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

package pgrpc

import (
	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"net/http"
	"testing"
	"time"

	"github.com/packetd/packetd/protocol/phttp2"
	"github.com/stretchr/testify/require"
)

func TestRPCStatus(t *testing.T) {
	for _, tc := range []struct{ httpStatus, raw, code, outcome string }{
		{"200", "0", "0", "success"},
		{"200", "14", "14", "rpc_error"},
		{"200", "", "unknown", "unknown"},
		{"200", "-1", "unknown", "unknown"},
		{"200", "17", "unknown", "unknown"},
		{"200", "bad", "unknown", "unknown"},
		{"503", "", "unknown", "transport_error"},
		{"503", "0", "0", "transport_error"},
	} {
		h := http.Header{"Grpc-Message": {"private"}, "Content-Type": {"application/grpc"}}
		rsp := fromHTTP2Response(&phttp2.Response{Status: tc.httpStatus, Header: h, Trailer: http.Header{"Grpc-Status": {tc.raw}}})
		require.Equal(t, tc.httpStatus, rsp.Status)
		require.Equal(t, tc.code, rsp.GRPCStatus)
		require.Equal(t, tc.outcome, rsp.Outcome)
		require.Empty(t, rsp.Metadata.Get("grpc-message"))
		require.Equal(t, "private", h.Get("grpc-message"))
	}
}

// A real headers-only request and response using indexed HPACK pseudo headers.
func TestTrailersOnlyRoundTrip(t *testing.T) {
	opts := common.NewOptions()
	pool := NewConnPool(opts)
	defer pool.Clean()
	st := socket.Tuple{SrcPort: 50000, DstPort: 8080}
	c := pool.GetOrCreate(st, 8080)
	ch := make(chan socket.RoundTrip, 1)
	now := time.Now()
	req := []byte{0, 0, 3, 1, 5, 0, 0, 0, 1, 0x83, 0x86, 0x84}
	rsp := []byte{0, 0, 16, 1, 5, 0, 0, 0, 1, 0x88, 0, 11}
	rsp = append(rsp, "grpc-status"...)
	rsp = append(rsp, 1, '5')
	require.NoError(t, c.OnL4Packet(&socket.TCPSegment{Tuple: st, Time: now, Payload: req, Seq: 1}, ch))
	require.NoError(t, c.OnL4Packet(&socket.TCPSegment{Tuple: st.Mirror(), Time: now.Add(time.Millisecond), Payload: rsp, Seq: 1}, ch))
	require.Empty(t, opts)
	require.Len(t, ch, 1)
	rt := <-ch
	require.Equal(t, socket.L7ProtoGRPC, rt.Proto())
	require.Equal(t, time.Millisecond, rt.Duration())
	require.Equal(t, uint32(1), rt.Request().(*Request).StreamID)
	r := rt.Response().(*Response)
	require.Equal(t, "200", r.Status)
	require.Equal(t, "5", r.GRPCStatus)
	require.Equal(t, "rpc_error", r.Outcome)
}
