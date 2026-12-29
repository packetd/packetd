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
	"time"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/zerocopy"
	"github.com/stretchr/testify/require"
)

func TestResponseTrailers(t *testing.T) {
	headers := func(id int, flags byte, fields map[string]string) []byte {
		return buildFrame(id, frameHeaders, flags, buildHeadersFramePayload(false, 0, fields))
	}
	initial := func(id int) []byte {
		return headers(id, flagEndHeaders, map[string]string{":status": "200", "x-first": "keep"})
	}
	final := buildHeadersFramePayload(false, 0, map[string]string{"grpc-status": "13", "grpc-message": "failed", "x-first": "ignore"})
	wire := bytes.Join([][]byte{
		initial(1), initial(3), initial(5), initial(7),
		buildFrame(7, frameRSTStream, 0, []byte{0, 0, 0, 8}),
		buildFrame(3, frameData, 0, []byte("abc")),
		headers(3, flagEndHeaders|flagEndStream, map[string]string{"grpc-status": "0"}),
		buildFrame(1, frameHeaders, flagEndStream, final[:3]),
		buildFrame(1, frameContinuation, 0, final[3:7]),
		buildFrame(1, frameContinuation, flagEndHeaders, final[7:]),
		headers(9, flagEndHeaders|flagEndStream, map[string]string{":status": "200", "grpc-status": "5"}),
		headers(5, flagEndHeaders|flagEndStream, map[string]string{"x-other": "ignored"}),
		headers(11, flagEndHeaders|flagEndStream, map[string]string{":status": "503"}),
	}, nil)
	for _, step := range []int{1, 7, 17, len(wire)} {
		d := NewDecoder(socket.Tuple{SrcPort: 80}, 80, common.Options{OptTrailerKeys: []string{"grpc-status", "grpc-message"}}).(*decoder)
		got := map[uint32]*Response{}
		for i := 0; i < len(wire); i += step {
			objects, err := d.Decode(zerocopy.NewBuffer(wire[i:min(i+step, len(wire))]), time.Unix(int64(i), 0))
			require.NoError(t, err)
			for _, o := range objects {
				r := o.Obj.(*Response)
				require.NotContains(t, got, r.StreamID)
				got[r.StreamID] = r
			}
		}
		require.Empty(t, d.streams)
		d.Free()
		require.Len(t, got, 5)
		for id, status := range map[uint32]string{1: "13", 3: "0", 5: "", 9: "5", 11: ""} {
			r := got[id]
			require.NotNil(t, r)
			require.Equal(t, status, r.Trailer.Get("grpc-status"))
			require.Empty(t, r.Header.Get("grpc-status"))
			if id == 11 {
				require.Equal(t, "503", r.Status)
			} else {
				require.Equal(t, "200", r.Status)
			}
			if id < 7 {
				require.Equal(t, "keep", r.Header.Get("x-first"))
			}
		}
		require.Equal(t, "failed", got[1].Trailer.Get("grpc-message"))
		require.Empty(t, got[1].Trailer.Get("x-first"))
	}
}

func TestPrefaceAndSplitEndStream(t *testing.T) {
	d := NewDecoder(socket.Tuple{DstPort: 80}, 80, nil)
	defer d.Free()
	block := buildHeadersFramePayload(false, 0, map[string]string{":method": "GET", ":path": "/check"})
	first := buildFrame(1, frameHeaders, flagEndStream, block[:3])
	end := buildFrame(1, frameContinuation, flagEndHeaders, block[3:])
	earlier := time.Unix(1, 0)
	for _, b := range [][]byte{connPreface[:10], bytes.Join([][]byte{connPreface[10:], first}, nil)} {
		objs, err := d.Decode(zerocopy.NewBuffer(b), earlier)
		require.NoError(t, err)
		require.Empty(t, objs)
	}
	objs, err := d.Decode(zerocopy.NewBuffer(end), earlier.Add(time.Second))
	require.NoError(t, err)
	require.Len(t, objs, 1)
	req := objs[0].Obj.(*Request)
	require.Equal(t, earlier, req.Time)
	require.Equal(t, "/check", req.Path)
}
