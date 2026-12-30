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

package connstream

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/zerocopy"
)

func TestTCPSequenceWrap(t *testing.T) {
	for _, start := range []uint32{0, 0x1000, 0xffffffef, 0xfffffff0, 0xfffffff3, 0xfffffffe} {
		t.Run(fmt.Sprintf("%08x", start), func(t *testing.T) {
			stream := NewTCPStream(socket.Tuple{})
			var got []byte
			write := func(seq uint32, data string) {
				t.Helper()
				err := stream.Write(&socket.TCPSegment{Seq: seq, Payload: []byte(data)}, func(r zerocopy.Reader) {
					b, err := r.Read(64)
					require.NoError(t, err)
					got = append(got, b...)
				})
				require.NoError(t, err)
			}
			write(start, "0123456789abcdef")
			write(start+16, "GH")
			write(start, "0123456789abcdef")
			write(start+14, "efGHIJK")
			write(start+21, "L")
			require.Equal(t, "0123456789abcdefGHIJKL", string(got))
			require.Equal(t, uint64(1), stream.Stats().SkippedPackets)
		})
	}
}

func TestTCPFastOpenPayloadStartsAfterSYN(t *testing.T) {
	stream := NewTCPStream(socket.Tuple{})
	var got []byte
	read := func(r zerocopy.Reader) {
		b, err := r.Read(128)
		require.NoError(t, err)
		got = append(got, b...)
	}
	require.NoError(t, stream.Write(&socket.TCPSegment{SYN: true, Seq: 100, Payload: []byte("hello")}, read))
	require.NoError(t, stream.Write(&socket.TCPSegment{Seq: 101, Payload: []byte("hello world")}, read))
	require.Equal(t, "hello world", string(got))
}
