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
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2/hpack"
)

func TestStreamHeaderMatchesPublicFields(t *testing.T) {
	fields := []hpack.HeaderField{
		{Name: ":method", Value: "POST"},
		{Name: ":scheme", Value: "https"},
		{Name: ":authority", Value: "example.test"},
		{Name: ":path", Value: "/v1/check"},
		{Name: "content-type", Value: "application/grpc"},
		{Name: "content-length", Value: "12"},
		{Name: "accept-encoding", Value: "gzip"},
		{Name: "user-agent", Value: "test-client"},
		{Name: "te", Value: "trailers"},
		{Name: "x-client", Value: "a"},
		{Name: "x-client", Value: "second"},
		{Name: "x-bin", Value: "\x00\x01\x7f\xff"},
	}
	var buf bytes.Buffer
	enc := hpack.NewEncoder(&buf)
	standard, direct := NewHeaderFieldDecoder(), NewHeaderFieldDecoder()
	defer standard.Release()
	defer direct.Release()
	response := []hpack.HeaderField{{Name: ":status", Value: "204"}, {Name: "server", Value: "demo"}, {Name: "x-client", Value: "second"}}
	for _, group := range [][]hpack.HeaderField{fields, fields, response} {
		buf.Reset()
		for _, field := range group {
			require.NoError(t, enc.WriteField(field))
		}
		want := standard.Decode(buf.Bytes())
		got, ok := direct.decodeStream(buf.Bytes())
		require.True(t, ok)
		req, hdr := want.RequestHeader()
		res, _ := want.ResponseHeader()
		require.Equal(t, req, got.RequestField)
		require.Equal(t, res, got.ResponseField)
		require.Equal(t, hdr, got.fields)
	}
}

func TestTrailersStillUpdateHPACK(t *testing.T) {
	var buf bytes.Buffer
	enc := hpack.NewEncoder(&buf)
	block := func(fields ...hpack.HeaderField) []byte {
		buf.Reset()
		for _, f := range fields {
			require.NoError(t, enc.WriteField(f))
		}
		return bytes.Clone(buf.Bytes())
	}
	status := hpack.HeaderField{Name: ":status", Value: "200"}
	route := hpack.HeaderField{Name: "x-route", Value: "from-trailer"}
	initial := block(status, hpack.HeaderField{Name: "x-route", Value: "initial"})
	trailers := block(route, hpack.HeaderField{Name: "grpc-status", Value: "0"})
	indexed := block(status, route)
	require.Len(t, indexed, 2)
	wire := bytes.Join([][]byte{
		buildFrame(1, frameHeaders, flagEndHeaders, initial),
		buildFrame(1, frameHeaders, flagEndHeaders|flagEndStream, trailers),
		buildFrame(3, frameHeaders, flagEndHeaders|flagEndStream, indexed),
	}, nil)
	objs := decodeParts(t, true, wire)
	require.Len(t, objs, 2)
	require.Equal(t, "initial", objs[0].Obj.(*Response).Header.Get("X-Route"))
	require.Equal(t, "from-trailer", objs[1].Obj.(*Response).Header.Get("X-Route"))
}

func TestCustomTrailersMatchRawNames(t *testing.T) {
	hfd := NewHeaderFieldDecoder("x-finish", "x-status")
	defer hfd.Release()
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"x-status", true},
		{"X-Status", false},
		{"other", false},
	} {
		raw := buildHeadersFramePayload(false, 0, map[string]string{"x-finish": "true", tc.name: "done"})
		got, ok := hfd.decodeStream(raw)
		require.True(t, ok)
		require.Equal(t, tc.want, got.trailers)
	}
}

func TestLargeFieldDoesNotPinScratchSpace(t *testing.T) {
	hfd := NewHeaderFieldDecoder()
	defer hfd.Release()
	var buf bytes.Buffer
	enc := hpack.NewEncoder(&buf)
	value := string(bytes.Repeat([]byte("r"), 32<<10))
	require.NoError(t, enc.WriteField(hpack.HeaderField{Name: "x-large", Value: value, Sensitive: true}))
	got, ok := hfd.decodeStream(buf.Bytes())
	require.True(t, ok)
	require.Equal(t, value, got.fields.Get("X-Large"))
	require.LessOrEqual(t, cap(hfd.field.ValueBytes()), 4096)
}
