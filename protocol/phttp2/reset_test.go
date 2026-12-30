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
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
)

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
