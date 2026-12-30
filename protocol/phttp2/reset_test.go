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

package phttp2

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/zerocopy"
)

func TestReusedStreamDoesNotRetainMetadata(t *testing.T) {
	d := NewDecoder(socket.Tuple{DstPort: 8080}, 8080, common.NewOptions()).(*decoder)
	defer d.Free()
	q1 := buildFrame(1, frameHeaders, flagEndHeaders, []byte("\x82\x84\x00\x03x-a\x03one"))
	q3 := buildFrame(3, frameHeaders, flagEndHeaders, []byte("\x83\x85"))
	wire := append(q1, buildFrame(1, frameData, flagEndStream, []byte("first"))...)
	wire = append(wire, q3...)
	wire = append(wire, buildFrame(3, frameData, flagEndStream, nil)...)
	got, err := d.Decode(zerocopy.NewBuffer(wire), startTime)
	require.NoError(t, err)
	require.Len(t, got, 2)
	first, second := got[0].Obj.(*Request), got[1].Obj.(*Request)
	require.Equal(t, "one", first.Header.Get("X-A"))
	require.Empty(t, second.Header)
	require.Equal(t, "POST", second.Method)
	require.Equal(t, len(q3)+headerLength, second.Size)
	require.Empty(t, d.streams)
}

func TestStreamReuseAcrossConnections(t *testing.T) {
	for n := range 8 {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			t.Parallel()
			var requests []*Request
			for i := range 50 {
				d := NewDecoder(socket.Tuple{DstPort: 8080}, 8080, nil).(*decoder)
				value := strconv.Itoa(n*100 + i)
				block := buildHeadersFramePayload(false, 0, map[string]string{
					":method": "GET", ":path": "/", "x-id": value,
				})
				head := buildFrame(1, frameHeaders, flagEndHeaders, block)
				end := buildFrame(1, frameData, flagEndStream, nil)
				got, err := d.Decode(zerocopy.NewBuffer(append(head, end...)), startTime)
				d.Free()
				require.NoError(t, err)
				require.Len(t, got, 1)
				requests = append(requests, got[0].Obj.(*Request))
			}
			for i, req := range requests {
				require.Equal(t, strconv.Itoa(n*100+i), req.Header.Get("X-Id"))
				require.Equal(t, "GET", req.Method)
			}
		})
	}
}

func TestCrossDirectionResetKeepsHPACKContinuations(t *testing.T) {
	st := socket.Tuple{SrcPort: 52003, DstPort: 8080}
	client := NewDecoder(st, 8080, common.NewOptions()).(*decoder)
	server := NewDecoder(st.Mirror(), 8080, common.NewOptions()).(*decoder)
	defer client.Free()
	defer server.Free()
	m := NewStreamMatcher()
	client.BindMatcher(m)
	server.BindMatcher(m)
	// Insert :path = /test with incremental indexing. The reset can cross
	// the remaining CONTINUATION in flight from the opposite direction.
	b := []byte("\x82\x44\x05/test")
	first, err := client.Decode(zerocopy.NewBuffer(buildFrame(1, frameHeaders, flagEndStream, b[:4])), startTime)
	require.NoError(t, err)
	require.Empty(t, first)
	_, err = server.Decode(zerocopy.NewBuffer(buildFrame(1, frameRSTStream, 0, make([]byte, 4))), startTime)
	require.NoError(t, err)
	require.Empty(t, client.streams)
	cont := buildFrame(1, frameContinuation, flagEndHeaders, b[4:])
	follow := buildFrame(3, frameHeaders, flagEndHeaders|flagEndStream, []byte{0x82, 0xbe})
	got, err := client.Decode(zerocopy.NewBuffer(append(cont, follow...)), startTime)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "/test", got[0].Obj.(*Request).Path)
	require.Equal(t, uint32(3), got[0].Obj.(*Request).StreamID)
	require.Empty(t, client.pending)
}

func TestCompleteHeaderDoesNotEvictActiveStream(t *testing.T) {
	d := NewDecoder(socket.Tuple{DstPort: 8080}, 8080, common.NewOptions()).(*decoder)
	defer d.Free()
	for i := range MaxConcurrentStreams {
		b := buildFrame(i*2+1, frameHeaders, flagEndHeaders, []byte{0x82, 0x84})
		_, err := d.Decode(zerocopy.NewBuffer(b), startTime)
		require.NoError(t, err)
	}
	short := buildFrame(2*MaxConcurrentStreams+1, frameHeaders, flagEndHeaders|flagEndStream, []byte{0x82, 0x84})
	last := buildFrame(1, frameData, flagEndStream, nil)
	got, err := d.Decode(zerocopy.NewBuffer(append(short, last...)), startTime)
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, uint32(1), got[1].Obj.(*Request).StreamID)
}

func TestResetsDoNotEvictLongRequest(t *testing.T) {
	for _, mode := range []string{"server-cancel", "client-cancel", "early-response", "coalesced-reset", "partial-request", "partial-response"} {
		t.Run(mode, func(t *testing.T) {
			st := socket.Tuple{SrcPort: 52003, DstPort: 8080}
			pool := NewConnPool(common.NewOptions())
			defer pool.Clean()
			c := pool.GetOrCreate(st, 8080)
			out := make(chan socket.RoundTrip, MaxConcurrentStreams*2+2)
			cl, srv := socket.TCPSegment{Tuple: st, Seq: 1000}, socket.TCPSegment{Tuple: st.Mirror(), Seq: 2000}
			at := startTime
			send := func(p *socket.TCPSegment, b []byte) {
				t.Helper()
				at = at.Add(time.Millisecond)
				p.Time, p.Payload = at, b
				require.NoError(t, c.OnL4Packet(p, out))
				p.Seq += uint32(len(b))
			}
			const end = flagEndHeaders | flagEndStream
			q := []byte{0x83, 0x86, 0x84}
			early := []byte{0x08, 3, '4', '1', '3'}
			flags := byte(end)
			if mode == "partial-request" {
				flags = flagEndHeaders
			}
			send(&cl, buildFrame(1, frameHeaders, flags, q))
			if mode == "partial-response" {
				send(&srv, buildFrame(1, frameHeaders, flagEndHeaders, []byte{0x88}))
			}
			for i := range 2 * MaxConcurrentStreams {
				id := 3 + i*2
				reset := buildFrame(id, frameRSTStream, 0, make([]byte, 4))
				switch mode {
				case "server-cancel":
					send(&cl, buildFrame(id, frameHeaders, end, q))
					send(&srv, reset)
				case "partial-request":
					send(&cl, buildFrame(id, frameHeaders, flagEndHeaders, q))
					send(&srv, reset)
				case "partial-response":
					send(&cl, buildFrame(id, frameHeaders, end, q))
					send(&srv, buildFrame(id, frameHeaders, flagEndHeaders, []byte{0x88}))
					send(&cl, reset)
				case "early-response", "client-cancel", "coalesced-reset":
					send(&cl, buildFrame(id, frameHeaders, flagEndHeaders, q))
					response := buildFrame(id, frameHeaders, end, early)
					if mode == "coalesced-reset" {
						send(&srv, append(response, reset...))
					} else {
						send(&srv, response)
						if mode == "early-response" {
							send(&srv, reset)
						} else {
							send(&cl, reset)
						}
					}
				}
			}
			require.Empty(t, out)
			if mode == "partial-request" {
				send(&cl, buildFrame(1, frameData, flagEndStream, nil))
			}
			if mode == "partial-response" {
				send(&srv, buildFrame(1, frameData, flagEndStream, nil))
			} else {
				// A reset in the same read after a complete response must not undo the pair.
				send(&srv, append(buildFrame(1, frameHeaders, end, []byte{0x89}), buildFrame(1, frameRSTStream, 0, make([]byte, 4))...))
			}
			require.Len(t, out, 1)
			rt := <-out
			require.Equal(t, uint32(1), rt.Request().(*Request).StreamID)
			require.Equal(t, uint32(1), rt.Response().(*Response).StreamID)
		})
	}
}
