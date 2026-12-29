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

package ptriple

import (
	"bytes"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/protocol"
	"github.com/packetd/packetd/protocol/phttp2"
)

func TestMetadata(t *testing.T) {
	req := &phttp2.Request{Path: "/demo.Echo/read?token=secret", Method: "POST", Header: http.Header{}}
	h := req.Header
	h.Set("content-type", "application/grpc+proto; charset=utf-8")
	h.Set("authorization", "secret")
	h.Set("sofa_head_target_service", "demo.Echo:1.0")
	h.Set("sofa_head_method_name", "read")
	h.Set("tri-type", "rpc")
	h.Set("tri-trace-protocol-type", "tri")
	h.Set("tri-trace-invoke-type", "sync")
	r := parseRequest(req)
	require.Equal(t, "triple", r.Protocol)
	require.Equal(t, "demo.Echo", r.Service)
	require.Equal(t, "1.0", r.ServiceVersion)
	require.Equal(t, "demo.Echo:1.0", r.SofaTarget)
	require.Equal(t, "read", r.Method)
	require.Equal(t, "tri", r.ProtocolType)
	require.Equal(t, "sync", r.InvokeType)
	require.False(t, r.MetadataConflict)
	h.Set("tri-service-name", "other.Service")
	h.Set("tri-service-version", "2.0")
	h.Set("tri-service-group", "canary")
	h.Set("sofa_head_method_name", "write")
	h.Del("tri-trace-protocol-type")
	rt := newRoundTrip(req, &phttp2.Response{Status: "503"})
	r = rt.Request().(*Request)
	require.True(t, r.MetadataConflict)
	require.Equal(t, "other.Service", r.Service)
	require.Equal(t, "2.0", r.ServiceVersion)
	require.Equal(t, "canary", r.Group)
	require.Equal(t, "write", r.Method)
	require.Equal(t, "rpc", r.ProtocolType)
	require.Equal(t, "/demo.Echo/read", r.Path)
	require.Equal(t, "transport_error", rt.Response().(*Response).Outcome)
	b, err := socket.JSONMarshalRoundTrip(rt)
	require.NoError(t, err)
	require.NotContains(t, string(b), "secret")
}

func TestClassification(t *testing.T) {
	for _, tc := range []struct {
		method, media, path string
		valid               bool
	}{
		{"POST", "application/grpc", "/demo.Svc/get", true},
		{"POST", "application/grpc+proto", "/demo.Svc/get", true},
		{"GET", "application/grpc", "/demo.Svc/get", false},
		{"POST", "application/grpc-web", "/demo.Svc/get", false},
		{"POST", "application/json", "/demo.Svc/get", false},
		{"POST", "application/grpc", "/", false},
		{"POST", "application/grpc", "/demo.Svc/", false},
		{"POST", "application/grpc", "/get", false},
	} {
		req := &phttp2.Request{Path: tc.path, Method: tc.method, Header: http.Header{"Content-Type": {tc.media}}}
		rt := newRoundTrip(req, &phttp2.Response{Status: "200"})
		require.Equal(t, tc.valid, rt.Validate(), tc)
		if !tc.valid {
			continue
		}
		r := rt.Request().(*Request)
		require.Equal(t, "grpc-compatible", r.Protocol)
		require.Equal(t, "demo.Svc", r.Service)
		require.Equal(t, "get", r.Method)
		require.Equal(t, "unknown", rt.Response().(*Response).Outcome)
	}
}

func TestMultiplexedRPC(t *testing.T) {
	factory, err := protocol.Get(socket.L7ProtoTriple)
	require.NoError(t, err)
	for _, capture := range []bool{false, true} {
		testMultiplexedRPC(t, factory, capture)
	}
}
func testMultiplexedRPC(t *testing.T, factory protocol.CreateConnPool, capture bool) {
	pool := factory(common.Options{"captureSofaTraceID": capture})
	defer pool.Clean()
	st := socket.Tuple{SrcPort: 50000, DstPort: 50051}
	conn := pool.GetOrCreate(st, st.DstPort)
	output := make(chan socket.RoundTrip, 8)
	start := time.Unix(42, 0)
	// Generate real HPACK blocks and split every frame at TCP byte boundaries.
	send := func(tuple socket.Tuple, data []byte, at time.Time) {
		t.Helper()
		for i := range data {
			pkt := &socket.TCPSegment{Tuple: tuple, Time: at, Seq: uint32(i + 1), Payload: data[i : i+1]}
			require.NoError(t, conn.OnL4Packet(pkt, output))
		}
	}
	var buf bytes.Buffer
	fr := http2.NewFramer(&buf, nil)
	headers := func(id uint32, end bool, fields ...string) {
		t.Helper()
		var block bytes.Buffer
		enc := hpack.NewEncoder(&block)
		for i := 0; i < len(fields); i += 2 {
			require.NoError(t, enc.WriteField(hpack.HeaderField{Name: fields[i], Value: fields[i+1]}))
		}
		require.NoError(t, fr.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: block.Bytes(), EndHeaders: true, EndStream: end}))
	}
	buf.WriteString(http2.ClientPreface)
	headers(1, false, ":method", "POST", ":path", "/demo.Svc/read", "content-type", "application/grpc", "tri-service-name", "demo.Svc", "tri-trace-traceid", "private-trace")
	require.NoError(t, fr.WriteData(1, false, []byte("ab")))
	headers(3, true, ":method", "POST", ":path", "/demo.Svc/write", "content-type", "application/grpc")
	headers(5, true, ":method", "POST", ":path", "/demo.Svc/cancel", "content-type", "application/grpc", "tri-type", "rpc")
	headers(7, true, ":method", "GET", ":path", "/index", "content-type", "text/html")
	require.NoError(t, fr.WriteDataPadded(1, true, []byte("cde"), make([]byte, 6)))
	send(st, buf.Bytes(), start)
	buf.Reset()
	require.NoError(t, fr.WriteRSTStream(5, http2.ErrCodeCancel))
	headers(7, true, ":status", "200")
	headers(1, false, ":status", "200", "content-type", "application/grpc")
	headers(3, true, ":status", "200", "grpc-status", "5", "grpc-message", "private")
	require.NoError(t, fr.WriteData(1, false, []byte("hello")))
	require.NoError(t, fr.WriteData(1, false, []byte("world")))
	headers(1, true, "grpc-status", "0")
	send(st.Mirror(), buf.Bytes(), start.Add(time.Millisecond))
	require.Len(t, output, 2)
	failed, ok := <-output, <-output
	require.Equal(t, "grpc-compatible", failed.Request().(*Request).Protocol)
	require.Equal(t, "rpc_error", failed.Response().(*Response).Outcome)
	require.Equal(t, "5", failed.Response().(*Response).GRPCStatus)
	require.Equal(t, socket.L7ProtoTriple, ok.Proto())
	require.Equal(t, time.Millisecond, ok.Duration())
	r, s := ok.Request().(*Request), ok.Response().(*Response)
	require.Equal(t, uint32(1), r.StreamID)
	require.Equal(t, r.StreamID, s.StreamID)
	require.Equal(t, "triple", r.Protocol)
	require.Equal(t, "success", s.Outcome)
	require.Equal(t, "200", s.HTTPStatus)
	require.Equal(t, 5, r.Size)
	require.Equal(t, 10, s.Size)
	if capture {
		require.Equal(t, "private-trace", r.SofaTraceID)
	} else {
		require.Empty(t, r.SofaTraceID)
	}
	b, err := socket.JSONMarshalRoundTrip(ok)
	require.NoError(t, err)
	require.NotContains(t, string(b), "private-trace")
}
