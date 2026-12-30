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
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
)

func TestFragmentedUnaryRPC(t *testing.T) {
	var req, res bytes.Buffer
	writeHeaders := func(w *bytes.Buffer, end bool, fields ...string) {
		t.Helper()
		var block bytes.Buffer
		enc := hpack.NewEncoder(&block)
		for i := 0; i < len(fields); i += 2 {
			require.NoError(t, enc.WriteField(hpack.HeaderField{Name: fields[i], Value: fields[i+1]}))
		}
		require.NoError(t, http2.NewFramer(w, nil).WriteHeaders(http2.HeadersFrameParam{
			StreamID: 1, EndHeaders: true, EndStream: end, BlockFragment: block.Bytes(),
		}))
	}
	writeHeaders(&req, false, ":method", "POST", ":path", "/demo.Health/Check", ":authority", "test",
		":scheme", "http", "content-type", "application/grpc", "x-route", "one")
	require.NoError(t, http2.NewFramer(&req, nil).WriteData(1, true, make([]byte, 5)))
	writeHeaders(&res, false, ":status", "200", "content-type", "application/grpc")
	require.NoError(t, http2.NewFramer(&res, nil).WriteData(1, false, make([]byte, 5)))
	writeHeaders(&res, true, "grpc-status", "0")

	opts := common.NewOptions()
	pool := NewConnPool(opts)
	defer pool.Clean()
	st := socket.Tuple{SrcPort: 50101, DstPort: 8080}
	conn := pool.GetOrCreate(st, 8080)
	require.NotNil(t, conn)
	ch := make(chan socket.RoundTrip, 2)
	start := time.Unix(1700000000, 0)
	at := start
	send := func(tuple socket.Tuple, data []byte) {
		t.Helper()
		for i := range data {
			require.Empty(t, ch, "RPC completed before the final byte")
			pkt := &socket.TCPSegment{Tuple: tuple, Time: at, Seq: uint32(i + 1), Payload: data[i : i+1]}
			require.NoError(t, conn.OnL4Packet(pkt, ch))
			at = at.Add(time.Millisecond)
		}
	}
	send(st, req.Bytes())
	send(st.Mirror(), res.Bytes())
	require.Len(t, ch, 1)
	rt := <-ch
	q, r := rt.Request().(*Request), rt.Response().(*Response)
	require.Equal(t, "demo.Health.Check", q.Service)
	require.Equal(t, "one", q.Metadata.Get("X-Route"))
	require.Equal(t, "200", r.Status)
	require.Equal(t, "0", r.Metadata.Get("Grpc-Status"))
	require.Zero(t, r.GRPCStatusCode)
	require.Equal(t, "application/grpc", r.Metadata.Get("Content-Type"))
	require.Equal(t, req.Len(), q.Size)
	require.Equal(t, res.Len(), r.Size)
	require.Equal(t, start, q.Time)
	require.Equal(t, at.Add(-time.Millisecond), r.Time)
	require.Empty(t, opts, "per-connection decoder must not mutate caller options")
}

func TestRPCStatusCode(t *testing.T) {
	for _, tc := range []struct {
		http, trailer string
		want          int
	}{
		{"200", "0", 0},
		{"200", "7", 7},
		{"503", "16", 16},
		{"200", "", 2},
		{"400", "", 13},
		{"401", "", 16},
		{"403", "", 7},
		{"404", "", 12},
		{"429", "", 14},
		{"502", "", 14},
		{"503", "", 14},
		{"504", "", 14},
		{"200", "bad", 2},
		{"200", "-1", 2},
		{"200", "17", 2},
	} {
		require.Equal(t, tc.want, grpcStatusCode(tc.http, tc.trailer), "%+v", tc)
	}
}
