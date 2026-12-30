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

package pdns

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/protocol"
)

type exchange struct {
	conn protocol.Conn
	out  chan socket.RoundTrip
	src  socket.Tuple
}

func newExchange(t testing.TB) *exchange {
	t.Helper()
	pool := NewConnPool(nil)
	t.Cleanup(pool.Clean)
	src := socket.Tuple{SrcPort: 53001, DstPort: 53}
	return &exchange{pool.GetOrCreate(src, 53), make(chan socket.RoundTrip, 4), src}
}

func (e *exchange) send(t testing.TB, wire []byte, at time.Duration) {
	t.Helper()
	st := e.src
	if wire[2]&0x80 != 0 {
		st = st.Mirror()
	}
	pkt := &socket.UDPDatagram{Tuple: st, Time: time.Unix(1700000000, int64(at)), Payload: wire}
	require.NoError(t, e.conn.OnL4Packet(pkt, e.out))
}

func (e *exchange) expect(t *testing.T, elapsed time.Duration) {
	t.Helper()
	require.Len(t, e.out, 1)
	require.Equal(t, elapsed, (<-e.out).Duration())
}

func reply(q []byte) []byte {
	b := append([]byte(nil), q...)
	b[2] |= 0x80
	return b
}

func TestMatchReusedID(t *testing.T) {
	q := dnsmessage.Question{Name: dnsmessage.MustNewName("first.test."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}
	first := buildQuestionMessage(t, q)
	for _, tc := range []struct {
		name string
		next dnsmessage.Question
	}{
		{"name", dnsmessage.Question{Name: dnsmessage.MustNewName("other.test."), Type: q.Type, Class: q.Class}},
		{"type", dnsmessage.Question{Name: q.Name, Type: dnsmessage.TypeAAAA, Class: q.Class}},
		{"class", dnsmessage.Question{Name: q.Name, Type: q.Type, Class: dnsmessage.ClassCHAOS}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newExchange(t)
			second := buildQuestionMessage(t, tc.next)
			e.send(t, first, 0)
			e.send(t, second, 5*time.Second)
			e.send(t, reply(second), 5001*time.Millisecond)
			e.expect(t, time.Millisecond)
			e.send(t, reply(first), 5002*time.Millisecond)
			e.expect(t, 5002*time.Millisecond)
		})
	}
}

func TestMatchRetry(t *testing.T) {
	e := newExchange(t)
	q := dnsmessage.Question{Name: dnsmessage.MustNewName("MiXeD.test."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}
	first := buildQuestionMessage(t, q)
	q.Name = dnsmessage.MustNewName("mixed.test.")
	retry := buildQuestionMessage(t, q)
	e.send(t, first, 0)
	e.send(t, retry, time.Second)
	e.send(t, reply(first), time.Second+time.Millisecond)
	e.expect(t, time.Millisecond)
	e.send(t, reply(retry), time.Second+2*time.Millisecond)
	require.Empty(t, e.out)
}

func TestMatchMissingQuestion(t *testing.T) {
	e := newExchange(t)
	q := dnsmessage.Question{Name: dnsmessage.MustNewName("demo.test."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}
	first := buildQuestionMessage(t, q)
	q.Type = dnsmessage.TypeAAAA
	second := buildQuestionMessage(t, q)
	missing := []byte{0, 1, 0x80, 1, 0, 0, 0, 0, 0, 0, 0, 0}
	e.send(t, first, 0)
	e.send(t, second, time.Second)
	e.send(t, missing, 2*time.Second)
	require.Empty(t, e.out, "a reply without a question cannot distinguish the two queries")
	e.send(t, reply(first), 3*time.Second)
	e.expect(t, 3*time.Second)
	e.send(t, missing, 4*time.Second)
	e.expect(t, 3*time.Second)
}

func TestMatchIgnoresUnrelatedResponses(t *testing.T) {
	q := buildQuestionMessage(t, dnsmessage.Question{Name: dnsmessage.MustNewName("demo.test."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
	opcode := reply(q)
	opcode[2] |= 0x08
	mismatch := reply(q)
	mismatch[13] = 'x'
	id := reply(q)
	id[1]++
	for name, wire := range map[string][]byte{
		"opcode": opcode, "name": mismatch, "id": id, "truncated": reply(q)[:len(q)-1],
	} {
		t.Run(name, func(t *testing.T) {
			e := newExchange(t)
			e.send(t, q, time.Second)
			e.send(t, wire, 2*time.Second)
			require.Empty(t, e.out)
			e.send(t, reply(q), 3*time.Second)
			e.expect(t, 2*time.Second)
		})
	}
}

func TestMatchUsesPacketTime(t *testing.T) {
	e := newExchange(t)
	q := buildQuestionMessage(t, dnsmessage.Question{Name: dnsmessage.MustNewName("demo.test."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
	e.send(t, q, time.Second)
	e.send(t, reply(q), 0)
	e.send(t, reply(q), 2*time.Second)
	e.expect(t, time.Second)
	e.send(t, q, 3*time.Second)
	e.send(t, reply(q), 2*time.Minute)
	require.Empty(t, e.out)
	e.send(t, q, 3*time.Minute)
	e.send(t, reply(q), 3*time.Minute+time.Millisecond)
	e.expect(t, time.Millisecond)
}

func TestMatchMissingQuestionIgnoresExpiredQueries(t *testing.T) {
	e := newExchange(t)
	q := dnsmessage.Question{Name: dnsmessage.MustNewName("demo.test."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}
	e.send(t, buildQuestionMessage(t, q), 0)
	q.Class = dnsmessage.ClassCHAOS
	e.send(t, buildQuestionMessage(t, q), 2*time.Minute)
	e.send(t, []byte{0, 1, 0x80, 1, 0, 0, 0, 0, 0, 0, 0, 0}, 2*time.Minute+time.Millisecond)
	e.expect(t, time.Millisecond)
}

func TestMatchEvictsOldestQuery(t *testing.T) {
	e := newExchange(t)
	q := buildQuestionMessage(t, dnsmessage.Question{Name: dnsmessage.MustNewName("demo.test."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
	for i := range maxRecordSize + 1 {
		q[1] = byte(i)
		e.send(t, q, time.Duration(i)*time.Millisecond)
	}
	q[1] = 0
	e.send(t, reply(q), time.Second)
	require.Empty(t, e.out)
	q[1] = 1
	e.send(t, reply(q), time.Second)
	e.expect(t, time.Second-time.Millisecond)
}

func TestMatchNamePreservesNonASCIIOctets(t *testing.T) {
	e := newExchange(t)
	q := buildQuestionMessage(t, dnsmessage.Question{Name: dnsmessage.MustNewName("a.test."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
	q[13] = 0xfe
	other := reply(q)
	other[13] = 0xff
	e.send(t, q, 0)
	e.send(t, other, time.Second)
	require.Empty(t, e.out)
	e.send(t, reply(q), 2*time.Second)
	e.expect(t, 2*time.Second)
}

func BenchmarkDNSRoundTrip(b *testing.B) {
	e := newExchange(b)
	q := []byte("\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x04demo\x04test\x00\x00\x01\x00\x01")
	req := &socket.UDPDatagram{Tuple: e.src, Time: time.Unix(1, 0), Payload: q}
	rsp := &socket.UDPDatagram{Tuple: e.src.Mirror(), Time: time.Unix(1, 1000), Payload: reply(q)}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := e.conn.OnL4Packet(req, e.out); err != nil {
			b.Fatal(err)
		}
		if err := e.conn.OnL4Packet(rsp, e.out); err != nil {
			b.Fatal(err)
		}
		if len(e.out) != 1 || (<-e.out).Duration() != time.Microsecond {
			b.Fatal("wrong round trip")
		}
	}
}
