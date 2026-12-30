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

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/zerocopy"
)

func TestDiscardBrokenStream(t *testing.T) {
	const end = flagEndHeaders | flagEndStream
	open := buildFrame(1, frameHeaders, flagEndHeaders, []byte{0x82, 0x84})
	partial := buildFrame(1, frameHeaders, flagEndStream, []byte{0x82})
	data := buildFrame(1, frameData, flagEndStream, nil)
	valid := buildFrame(5, frameHeaders, end, []byte{0x82, 0x84})
	cases := map[string][][]byte{
		"reset":                 {open, buildFrame(1, frameRSTStream, 0, make([]byte, 4)), data},
		"missing pseudo fields": {buildFrame(1, frameHeaders, end, []byte{0x90})},
		"bad HPACK index":       {buildFrame(1, frameHeaders, end, []byte{0x82, 0x84, 0x80})},
		"bad header padding":    {buildFrame(1, frameHeaders, end|flagPadded, []byte{3, 0x82, 0x84})},
		"short priority":        {buildFrame(1, frameHeaders, end|flagPriority, []byte{0x82, 0x84})},
		"short promise":         {buildFrame(1, framePushPromise, end, []byte{0x82, 0x84}), data},
		"bad data padding":      {open, buildFrame(1, frameData, flagEndStream|flagPadded, []byte{1})},
		"empty padded data":     {open, buildFrame(1, frameData, flagEndStream|flagPadded, nil)},
		"interrupted":           {partial, buildFrame(0, frameSettings, 0, nil), buildFrame(1, frameContinuation, flagEndHeaders, []byte{0x84}), data},
		"orphan":                {buildFrame(1, frameContinuation, flagEndHeaders, []byte{0x82, 0x84}), data},
		"foreign":               {partial, buildFrame(3, frameContinuation, flagEndHeaders, []byte{0x84}), data},
		"oversize frame":        {buildFrame(1, frameHeaders, end, bytes.Repeat([]byte{0x82}, maxHeaderBlockSize+1))},
		"oversize block":        {partial, buildFrame(1, frameContinuation, flagEndHeaders, bytes.Repeat([]byte{0x84}, maxHeaderBlockSize))},
	}
	for name, parts := range cases {
		t.Run(name, func(t *testing.T) {
			wire := bytes.Join(append(parts, valid), nil)
			for _, cut := range []int{1, 9, len(wire) - len(valid) - 1} {
				objs := decodeParts(t, false, wire[:cut], wire[cut:])
				require.Len(t, objs, 1)
				require.Equal(t, uint32(5), objs[0].Obj.(*Request).StreamID)
			}
		})
	}
}

func TestFrameBufferLimits(t *testing.T) {
	for _, kind := range []byte{frameData, frameHeaders, frameContinuation, framePushPromise} {
		var r frameReader
		raw := buildFrame(1, kind, 0, []byte{0})
		raw[0], raw[1], raw[2] = 0xff, 0xff, 0xff
		_, _, complete := r.next(raw, time.Time{})
		require.False(t, complete)
		require.Zero(t, cap(r.current.payload))
	}
}

func TestPartialPrefaceMatchKeepsFrameLength(t *testing.T) {
	// A capture can start with a large DATA frame whose length starts with 'P'.
	d := NewDecoder(socket.Tuple{}, 0, common.NewOptions()).(*decoder)
	defer d.Free()
	for _, b := range [][]byte{{'P'}, {0, 1, frameData, 0, 0, 0, 0, 1, 0}} {
		out, err := d.Decode(zerocopy.NewBuffer(b), startTime)
		require.NoError(t, err)
		require.Empty(t, out)
	}
	require.Equal(t, 0x500000, d.frames.remaining)
	require.Zero(t, cap(d.frames.current.payload))
}

func TestStreamAndBlockCleanup(t *testing.T) {
	d := NewDecoder(socket.Tuple{}, 0, common.NewOptions()).(*decoder)
	defer d.Free()
	send := func(b []byte) {
		t.Helper()
		out, err := d.Decode(zerocopy.NewBuffer(b), startTime)
		require.NoError(t, err)
		require.Empty(t, out)
	}
	for i := 1; i <= 2*MaxConcurrentStreams+1; i += 2 {
		send(buildFrame(i, frameHeaders, flagEndHeaders, []byte{0x82, 0x84}))
	}
	require.Len(t, d.streams, MaxConcurrentStreams)
	require.NotContains(t, d.streams, uint32(1))
	send(buildFrame(3, frameRSTStream, 0, make([]byte, 4)))
	require.NotContains(t, d.streams, uint32(3))
	send(buildFrame(5, frameHeaders, flagEndStream, []byte{0x82}))
	require.NotEmpty(t, d.pending.buf)
	send(buildFrame(5, frameRSTStream, 0, make([]byte, 4)))
	require.Empty(t, d.pending)
	require.NotContains(t, d.streams, uint32(5))
}

func TestTrailersOnlyAndInformationalHeaders(t *testing.T) {
	final := buildHeadersFramePayload(false, 0, map[string]string{
		":status": "200", "content-type": "application/grpc", "grpc-status": "13", "grpc-message": "unavailable",
	})
	response := buildFrame(1, frameHeaders, flagEndHeaders|flagEndStream, final)
	objs := decodeParts(t, true, response)
	require.Len(t, objs, 1)
	res := objs[0].Obj.(*Response)
	require.Equal(t, "200", res.Status)
	require.Equal(t, "13", res.Header.Get("Grpc-Status"))

	early := buildHeadersFramePayload(false, 0, map[string]string{":status": "103", "link": "test"})
	objs = decodeParts(t, true, buildFrame(1, frameHeaders, flagEndHeaders, early), response)
	require.Len(t, objs, 1)
	require.Equal(t, "200", objs[0].Obj.(*Response).Status)
}

func TestServerPushKeepsParentResponse(t *testing.T) {
	initial := buildFrame(1, frameHeaders, flagEndHeaders, []byte{0x88})
	promise := []byte{1, 0, 0, 0, 2, 0x82, 0x84, 0}
	wire := bytes.Join([][]byte{
		initial,
		buildFrame(1, framePushPromise, flagPadded, promise),
		buildFrame(1, frameContinuation, flagEndHeaders, []byte{0x86}),
		buildFrame(1, frameData, flagEndStream, nil),
	}, nil)
	for cut := 1; cut < len(wire); cut++ {
		objs := decodeParts(t, true, wire[:cut], wire[cut:])
		require.Len(t, objs, 1)
		res := objs[0].Obj.(*Response)
		require.Equal(t, "200", res.Status)
		require.Equal(t, len(wire), res.Size)
	}
}
