// Copyright 2025 The packetd Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package pbolt

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"testing"
	"time"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/zerocopy"
	"github.com/packetd/packetd/protocol"
	"github.com/packetd/packetd/protocol/role"
)

func kv(key, value string) []byte {
	b := binary.BigEndian.AppendUint32(nil, uint32(len(key)))
	b = append(b, key...)
	b = binary.BigEndian.AppendUint32(b, uint32(len(value)))
	return append(b, value...)
}

// Encode in field order, independently of the decoder's fixed offsets.
func wire(version, kind byte, id uint32, hdr, body []byte, crc bool) []byte {
	b := []byte{version}
	if version == 2 {
		b = append(b, 1)
	}
	cmd := byte(1)
	if kind == 0 {
		cmd = 2
	}
	b = append(b, kind, 0, cmd, 1)
	b = be.AppendUint32(b, id)
	b = append(b, 1)
	if version == 2 {
		flag := byte(0)
		if crc {
			flag = 1
		}
		b = append(b, flag)
	}
	if kind == 0 {
		b = be.AppendUint16(b, 7)
	} else {
		b = be.AppendUint32(b, 3000)
	}
	b = be.AppendUint16(b, 3)
	b = be.AppendUint16(b, uint16(len(hdr)))
	b = be.AppendUint32(b, uint32(len(body)))
	b = append(b, "rpc"...)
	b = append(b, hdr...)
	b = append(b, body...)
	if crc {
		b = be.AppendUint32(b, crc32.ChecksumIEEE(b))
	}
	return b
}

var now = time.Unix(100, 0)

func decode(t testing.TB, d *decoder, b []byte, at time.Time) []*role.Object {
	t.Helper()
	objs, err := d.Decode(zerocopy.NewBuffer(b), at)
	if err != nil {
		t.Fatal(err)
	}
	return objs
}

func TestEverySplit(t *testing.T) {
	hdr := append(kv("SOFA_HEAD_target_service", "svc"), kv("sofa_head_method_name", "read")...)
	for _, tc := range []struct {
		v   byte
		crc bool
	}{{1, false}, {2, false}, {2, true}} {
		for _, kind := range []byte{0, 1} {
			b := wire(tc.v, kind, 0xfffffffe, hdr, []byte("body"), tc.crc)
			for i := 1; i < len(b); i++ {
				d := &decoder{response: kind == 0}
				if got := decode(t, d, b[:i], now); len(got) != 0 {
					t.Fatalf("early frame at %d", i)
				}
				end := now.Add(time.Second)
				got := decode(t, d, b[i:], end)
				if len(got) != 1 {
					t.Fatalf("split %d: %v", i, got)
				}
				var msg Message
				if kind == 0 {
					r := got[0].Obj.(*Response)
					if r.Status != 7 || !r.Time.Equal(end) || r.BusinessStatus != "unknown" {
						t.Fatal(r)
					}
					msg = r.Message
				} else {
					r := got[0].Obj.(*Request)
					if r.Timeout != 3000 || r.Service != "svc" || r.Method != "read" || !r.Time.Equal(now) {
						t.Fatal(r)
					}
					msg = r.Message
				}
				if msg.RequestID != 0xfffffffe || msg.Size != 4 || msg.Version != tc.v || msg.Codec != 1 {
					t.Fatal(msg)
				}
			}
		}
	}
}

func TestStreamRecovery(t *testing.T) {
	bad := wire(2, 1, 9, nil, []byte("wrong"), true)
	bad[len(bad)-1] ^= 1
	huge := wire(2, 1, 9, nil, nil, false)[:24]
	be.PutUint32(huge[20:], 0xffffffff)
	hb := make([]byte, 22)
	hb[0], hb[1] = 1, 1
	good := wire(1, 1, 1, nil, nil, false)
	data := bytes.Join([][]byte{{0xfe, 0x01, 0xff, 0xff}, huge, bad, hb, wire(1, 2, 4, nil, nil, false), wire(1, 1, 5, []byte{1}, nil, false), good, good}, nil)
	for _, step := range []int{1, len(data)} {
		d := new(decoder)
		var out []*role.Object
		for i := 0; i < len(data); i += step {
			out = append(out, decode(t, d, data[i:min(i+step, len(data))], now)...)
		}
		if len(out) != 2 {
			t.Fatalf("step=%d got %v", step, out)
		}
		for _, o := range out {
			r := o.Obj.(*Request)
			if r.RequestID != 1 || r.Service != "unknown" || r.Method != "unknown" {
				t.Fatal(r)
			}
		}
	}
}

func TestMetadata(t *testing.T) {
	null := kv("other", "")
	be.PutUint32(null[len(null)-4:], 0xffffffff)
	hdr := bytes.Join([][]byte{null, kv("sofa_head_target_service", "fallback"), kv("SERVICE", "first"), kv("service", "second"), kv("sofa_head_method_name", "get")}, nil)
	if s, m, _, ok := metadata(hdr, false); !ok || s != "first" || m != "get" {
		t.Fatal(s, m, ok)
	}
	for _, bad := range [][]byte{{0xff, 0xff, 0xff, 0xff}, hdr[:len(hdr)-1], {0, 0, 0, 0, 0, 0, 0, 9}} {
		if _, _, _, ok := metadata(bad, false); ok {
			t.Fatal("malformed KV accepted")
		}
	}
}

func TestBounds(t *testing.T) {
	d := new(decoder)
	h := wire(1, 1, 7, nil, nil, false)[:22]
	be.PutUint32(h[18:], maxFrame-25)
	decode(t, d, h, now)
	decode(t, d, make([]byte, 1<<20), now)
	if d.frame == nil || d.frame.header != nil || d.frame.bodyLeft != maxFrame-25-(1<<20)+3 {
		t.Fatal(d.frame)
	}
	d.Free()
	if d.frame != nil {
		t.Fatal("frame retained")
	}
	decode(t, d, make([]byte, maxScan+1), now)
	if d.skipped != maxScan {
		t.Fatal(d.skipped)
	}
}

func TestMatcher(t *testing.T) {
	req := func(id uint32, at time.Time) *role.Object {
		return role.NewRequestObject(&Request{Message: Message{RequestID: id, Time: at, Version: 1}})
	}
	rsp := func(id uint32, at time.Time) *role.Object {
		return role.NewResponseObject(&Response{Message: Message{RequestID: id, Time: at, Version: 1}})
	}
	m := newMatcher().(*matcher)
	a, b := req(1, now), req(2, now)
	m.Match(a)
	m.Match(b)
	if newMatcher().Match(rsp(1, now)) != nil {
		t.Fatal("cross-connection match")
	}
	for _, r := range []*role.Object{b, a} {
		id := r.Obj.(*Request).RequestID
		if p := m.Match(rsp(id, now)); p == nil || p.Request != r {
			t.Fatal("wrong pair")
		}
	}
	m.Match(a)
	m.Match(a)
	for i := 1; i <= 2; i++ {
		if m.Match(rsp(1, now)) != nil {
			t.Fatalf("ambiguous match on response %d", i)
		}
	}
	m.Match(b)
	if m.Match(rsp(2, now.Add(pendingTTL))) != nil || len(m.byID) != 0 {
		t.Fatal("expired")
	}
	for i := 0; i <= maxPending; i++ {
		m.Match(req(uint32(i), now))
	}
	if len(m.byID) != maxPending || m.Match(rsp(0, now)) != nil {
		t.Fatal("unbounded queue")
	}
}

func TestRegistration(t *testing.T) {
	f, err := protocol.Get(socket.L7ProtoBolt)
	if err != nil {
		t.Fatal(err)
	}
	pool := f(nil)
	defer pool.Clean()
	if pool.L4Proto() != socket.L4ProtoTCP {
		t.Fatal("expected TCP")
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(wire(2, 1, 10, kv("service", "demo"), nil, true), false)
	f.Add(wire(1, 0, 0, nil, nil, false), true)
	f.Fuzz(func(t *testing.T, b []byte, response bool) {
		d := &decoder{response: response}
		decode(t, d, b[:len(b)/2], now)
		decode(t, d, b[len(b)/2:], now)
		d.Free()
	})
}

func TestConcurrentConnections(t *testing.T) {
	pool := NewConnPool(nil)
	defer pool.Clean()
	t.Run("clients", func(t *testing.T) {
		for i := 0; i < 8; i++ {
			t.Run(string(rune('a'+i)), func(t *testing.T) {
				t.Parallel()
				st := socket.Tuple{SrcPort: socket.Port(50000 + i), DstPort: 12200}
				defer pool.Delete(st)
				ch := make(chan socket.RoundTrip, 2)
				name := t.Name()
				for _, pkt := range []*socket.TCPSegment{
					{Tuple: st, Seq: 1, Time: now, Payload: wire(2, 1, 42, kv("service", name), nil, true)},
					{Tuple: st.Mirror(), Seq: 1, Time: now.Add(time.Millisecond), Payload: wire(2, 0, 42, nil, nil, true)},
				} {
					c := pool.GetOrCreate(pkt.Tuple, st.DstPort)
					if err := c.OnL4Packet(pkt, ch); err != nil {
						t.Fatal(err)
					}
				}
				select {
				case rt := <-ch:
					if rt.Proto() != socket.L7ProtoBolt || rt.Duration() != time.Millisecond ||
						rt.Request().(*Request).Service != name || rt.Response().(*Response).Port != 12200 {
						t.Fatal(rt)
					}
				default:
					t.Fatal("missing round trip")
				}
			})
		}
	})
	if pool.ActiveConns() != 0 {
		t.Fatal("connection retained")
	}
}

func TestTraceIDOptIn(t *testing.T) {
	b := wire(1, 1, 1, kv("rpc_trace_context.sofaTraceId", "private-trace"), nil, false)
	for _, capture := range []bool{false, true} {
		req := decode(t, &decoder{captureTraceID: capture}, b, now)[0].Obj.(*Request)
		if capture && req.SofaTraceID != "private-trace" || !capture && req.SofaTraceID != "" {
			t.Fatal("unexpected trace ID")
		}
		encoded, err := socket.JSONMarshalRoundTrip(&RoundTrip{request: req, response: &Response{}})
		if err != nil || bytes.Contains(encoded, []byte("private-trace")) {
			t.Fatal("trace ID must not appear in round trips")
		}
	}
}
