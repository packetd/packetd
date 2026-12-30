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
	"bytes"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2/hpack"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/zerocopy"
	"github.com/packetd/packetd/protocol/role"
)

var startTime = time.Unix(1700000000, 0).UTC()

func decodeParts(t *testing.T, server bool, parts ...[]byte) []*role.Object {
	t.Helper()
	return decodeWithTrailers(t, server, []string{"grpc-status", "grpc-message"}, parts...)
}

func decodeWithTrailers(t *testing.T, server bool, keys []string, parts ...[]byte) []*role.Object {
	t.Helper()
	st := socket.Tuple{SrcPort: 51000, DstPort: 8080}
	opts := common.NewOptions()
	if server {
		st = st.Mirror()
		opts.Merge(OptTrailerKeys, keys)
	}
	d := NewDecoder(st, 8080, opts)
	defer d.Free()
	var out []*role.Object
	for i, part := range parts {
		// A zero-copy reader may reuse the same bytes after each callback.
		data := bytes.Clone(part)
		objs, err := d.Decode(zerocopy.NewBuffer(data), startTime.Add(time.Duration(i)*time.Millisecond))
		require.NoError(t, err)
		out = append(out, objs...)
		clear(data)
	}
	return out
}

func TestFragmentedHeadersKeepHPACKTable(t *testing.T) {
	var buf bytes.Buffer
	enc := hpack.NewEncoder(&buf)
	encode := func(id int) []byte {
		buf.Reset()
		for _, f := range []hpack.HeaderField{
			{Name: ":method", Value: "POST"},
			{Name: ":scheme", Value: "https"},
			{Name: ":path", Value: "/echo.Echo/Call"},
			{Name: ":authority", Value: "example.test"},
			{Name: "x-route", Value: "route-one"},
		} {
			require.NoError(t, enc.WriteField(f))
		}
		return append(buildFrame(id, frameHeaders, flagEndHeaders, buf.Bytes()), buildFrame(id, frameData, flagEndStream, []byte("body"))...)
	}
	first, second := encode(1), encode(3)
	require.Less(t, len(second), len(first))
	wire := bytes.Join([][]byte{first, second}, nil)
	for split := 1; split < len(wire); split++ {
		objs := decodeParts(t, false, wire[:split], wire[split:])
		require.Len(t, objs, 2, "cut at byte %d", split)
		for j, obj := range objs {
			req := obj.Obj.(*Request)
			require.Equal(t, uint32(1+2*j), req.StreamID)
			require.Equal(t, "/echo.Echo/Call", req.Path)
			require.Equal(t, "route-one", req.Header.Get("X-Route"))
			require.Equal(t, []int{len(first), len(second)}[j], req.Size)
		}
		require.Equal(t, startTime, objs[0].Obj.(*Request).Time)
	}
}

func TestHeadersEndStream(t *testing.T) {
	fields := buildHeadersFramePayload(false, 0, map[string]string{":method": "GET", ":path": "/health"})
	query := buildFrame(1, frameHeaders, flagEndHeaders|flagEndStream, fields)
	res := buildFrame(1, frameHeaders, flagEndHeaders|flagEndStream, []byte{0x89}) // static :status 204
	objs := decodeParts(t, false, query)
	require.Len(t, objs, 1)
	req := objs[0].Obj.(*Request)
	require.Equal(t, "/health", req.Path)
	require.Equal(t, len(query), req.Size)
	objs = decodeParts(t, true, res)
	require.Len(t, objs, 1)
	require.Equal(t, "204", objs[0].Obj.(*Response).Status)
}

func TestContinuationRetainsEndStream(t *testing.T) {
	block := buildHeadersFramePayload(false, 0, map[string]string{":method": "GET", ":path": "/continuation"})
	first := buildFrame(1, frameHeaders, flagEndStream, block[:5])
	last := buildFrame(1, frameContinuation, flagEndHeaders, block[5:])
	require.Empty(t, decodeParts(t, false, first, last[:len(last)-1]))
	wire := append(first, last...)
	var parts [][]byte
	for i := range wire {
		parts = append(parts, wire[i:i+1])
	}
	objs := decodeParts(t, false, parts...)
	require.Len(t, objs, 1)
	req := objs[0].Obj.(*Request)
	require.Equal(t, "/continuation", req.Path)
	require.Equal(t, len(wire), req.Size)
	require.Equal(t, startTime, req.Time)
}

func TestSplitTrailersKeepResponseHeaders(t *testing.T) {
	header := buildHeadersFramePayload(false, 0, map[string]string{":status": "200", "content-type": "application/grpc"})
	trailer := buildHeadersFramePayload(false, 0, map[string]string{"grpc-status": "0"})
	wire := bytes.Join([][]byte{
		buildFrame(1, frameHeaders, flagEndHeaders, header),
		buildFrame(1, frameData, 0, []byte{0, 0, 0, 0, 0}),
		buildFrame(1, frameHeaders, flagEndStream, trailer[:3]),
		buildFrame(1, frameContinuation, flagEndHeaders, trailer[3:]),
	}, nil)
	for i := 1; i < len(wire); i++ {
		objs := decodeParts(t, true, wire[:i], wire[i:])
		require.Len(t, objs, 1, "cut at byte %d", i)
		res := objs[0].Obj.(*Response)
		require.Equal(t, "200", res.Status)
		require.Equal(t, http.Header{"Content-Type": {"application/grpc"}, "Grpc-Status": {"0"}}, res.Header)
		require.Equal(t, len(wire), res.Size)
		require.Equal(t, startTime.Add(time.Millisecond), res.Time)
	}
}

func TestSplitPaddedHeadersAndData(t *testing.T) {
	fields := buildHeadersFramePayload(true, 7, map[string]string{":method": "POST", ":path": "/padded"})
	wire := append(buildFrame(1, frameHeaders, flagEndHeaders|flagPriority|flagPadded, fields),
		buildFrame(1, frameData, flagEndStream|flagPadded, buildDataFramePayload(8, []byte("abc")))...)
	for i := 1; i < len(wire); i++ {
		objs := decodeParts(t, false, wire[:i], wire[i:])
		require.Len(t, objs, 1, "cut at byte %d", i)
		req := objs[0].Obj.(*Request)
		require.Equal(t, "/padded", req.Path)
		require.Equal(t, len(wire), req.Size)
	}
}

func TestSplitClientPreface(t *testing.T) {
	wire := append([]byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"), buildFrame(0, frameSettings, 0, nil)...)
	wire = append(wire, buildFrame(1, frameHeaders, flagEndHeaders|flagEndStream, []byte{0x82, 0x84})...)
	for i := 1; i < len(wire); i++ {
		objs := decodeParts(t, false, wire[:i], wire[i:])
		require.Len(t, objs, 1, "cut at byte %d", i)
		require.Equal(t, "GET", objs[0].Obj.(*Request).Method)
	}
}

func TestHeadersOnlyOnEstablishedConnection(t *testing.T) {
	// The capture can begin on an existing connection. IDs are not a count
	// of concurrently open streams.
	var wire []byte
	ids := []int{1001, 3001}
	for _, id := range ids {
		wire = append(wire, buildFrame(id, frameHeaders, flagEndStream, []byte{0x82, 0x86})...)
		wire = append(wire, buildFrame(id, frameContinuation, flagEndHeaders, []byte{0x84})...)
	}
	for i := 1; i < len(wire); i++ {
		got := decodeParts(t, false, wire[:i], wire[i:])
		require.Len(t, got, len(ids), "cut at byte %d", i)
		for k, obj := range got {
			r := obj.Obj.(*Request)
			require.Equal(t, uint32(ids[k]), r.StreamID)
			require.Equal(t, "GET", r.Method)
			require.Equal(t, "/", r.Path)
		}
	}
}

func TestPriorityDoesNotEvictOpenHeaders(t *testing.T) {
	for _, idleFirst := range []bool{false, true} {
		var wire []byte
		priority := buildFrame(2*MaxConcurrentStreams+1, framePriority, 0, make([]byte, 5))
		for i := 0; i < MaxConcurrentStreams; i++ {
			if i == 1 && idleFirst {
				wire = append(wire, priority...)
			}
			wire = append(wire, buildFrame(2*i+1, frameHeaders, flagEndHeaders, []byte{0x83, 0x86, 0x84})...)
		}
		if !idleFirst {
			wire = append(wire, priority...)
		}
		for i := 0; i < MaxConcurrentStreams; i++ {
			wire = append(wire, buildFrame(2*i+1, frameData, flagEndStream, nil)...)
		}
		got := decodeParts(t, false, wire)
		require.Equal(t, MaxConcurrentStreams, len(got), "priority before last headers: %v", idleFirst)
		require.Equal(t, uint32(1), got[0].Obj.(*Request).StreamID)
	}
}

func TestStreamMatcherBoundsAndDirection(t *testing.T) {
	m := NewStreamMatcher().(*streamMatcher)
	for i := range uint32(MaxConcurrentStreams) {
		id := 1001 + 2*i
		require.Nil(t, m.Match(role.NewResponseObject(&Response{StreamID: id})))
	}
	require.Len(t, m.pending, MaxConcurrentStreams)
	first := m.pending[1001].obj
	require.Nil(t, m.Match(role.NewResponseObject(&Response{StreamID: 1001})))
	pair := m.Match(role.NewRequestObject(&Request{StreamID: 1001}))
	require.NotNil(t, pair)
	require.Same(t, first, pair.Response)
	require.Len(t, m.pending, MaxConcurrentStreams-1)

	for _, id := range []uint32{1201, 1203} {
		require.Nil(t, m.Match(role.NewRequestObject(&Request{StreamID: id})))
	}
	require.Len(t, m.pending, MaxConcurrentStreams)
	require.NotContains(t, m.pending, uint32(1003))
	require.Nil(t, m.Match(role.NewRequestObject(&Request{StreamID: 1203})))
	pair = m.Match(role.NewResponseObject(&Response{StreamID: 1203}))
	require.NotNil(t, pair)
	require.Equal(t, uint32(1203), pair.Request.Obj.(*Request).StreamID)
}
