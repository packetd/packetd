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

package predis

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/zerocopy"
	"github.com/packetd/packetd/protocol/role"
)

const (
	getKey     = "*2\r\n$3\r\nGET\r\n$3\r\nkey\r\n"
	clientInfo = "*2\r\n$6\r\nclient\r\n$4\r\ninfo\r\n"
)

func TestRESPFragmentation(t *testing.T) {
	client := socket.Tuple{SrcPort: 51337, DstPort: 6379}
	start := time.Unix(1730000000, 0)
	end := start.Add(time.Millisecond)
	for _, tc := range []struct {
		name    string
		wire    string
		command string
		resp    DataType
		size    int
	}{
		{"GET", getKey, "GET", "", 6},
		{"subcommand", clientInfo, "CLIENT INFO", "", 10},
		{"binary", "$5\r\na\r\nb\x00\r\n", "", BulkStrings, 5},
		{"empty", "$0\r\n\r\n", "", BulkStrings, 0},
		{"simple", "+OK\r\n", "", SimpleStrings, 2},
		{"error", "-ERR failed\r\n", "", Errors, 10},
		{"nested", "*3\r\n*2\r\n$5\r\nhello\r\n:42\r\n*-1\r\n+OK\r\n", "", Array, 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := client
			if tc.command == "" {
				st = client.Mirror()
			}
			for cut := 1; cut < len(tc.wire); cut++ {
				d := NewDecoder(st, 6379, common.NewOptions())
				part := []byte(tc.wire[:cut])
				first, err := d.Decode(zerocopy.NewBuffer(part), start)
				require.NoError(t, err, "split %d", cut)
				require.Empty(t, first, "split %d", cut)
				clear(part) // capture buffers can be reused after Decode returns
				out, err := d.Decode(zerocopy.NewBuffer([]byte(tc.wire[cut:])), end)
				require.NoError(t, err, "split %d", cut)
				require.Len(t, out, 1, "split %d", cut)
				if tc.command != "" {
					require.Equal(t, role.Role(role.Request), out[0].Role)
					require.Equal(t, &Request{Command: tc.command, Size: tc.size, Proto: PROTO, Host: st.ToRaw().SrcIP, Port: uint16(st.SrcPort), Time: start}, out[0].Obj)
				} else {
					require.Equal(t, role.Role(role.Response), out[0].Role)
					require.Equal(t, &Response{DataType: string(tc.resp), Size: tc.size, Proto: PROTO, Host: st.ToRaw().SrcIP, Port: uint16(st.SrcPort), Time: end}, out[0].Obj)
				}
				d.Free()
			}
		})
	}
}

func TestRESPPipeline(t *testing.T) {
	for _, mode := range []string{"coalesced", "separate", "bytewise"} {
		t.Run(mode, func(t *testing.T) {
			client := socket.Tuple{SrcPort: 51337, DstPort: 6379}
			p := NewConnPool(common.NewOptions())
			defer p.Clean()
			c := p.GetOrCreate(client, 6379)
			ch := make(chan socket.RoundTrip, 8)
			now := time.Unix(1730000000, 0)
			send := func(st socket.Tuple, first, second string) {
				parts := []string{first, second}
				switch mode {
				case "coalesced":
					parts = []string{first + second}
				case "bytewise":
					parts = strings.Split(first+second, "")
				}
				seq := uint32(400)
				for _, part := range parts {
					now = now.Add(time.Millisecond)
					require.NoError(t, c.OnL4Packet(&socket.TCPSegment{Tuple: st, Time: now, Seq: seq, Payload: []byte(part)}, ch))
					seq += uint32(len(part))
				}
			}
			send(client, getKey, clientInfo)
			require.Empty(t, ch)
			send(client.Mirror(), "$4\r\npong\r\n", "-ERR not allowed\r\n")
			require.Len(t, ch, 2)
			first, second := <-ch, <-ch
			require.Equal(t, "GET", first.Request().(*Request).Command)
			require.Equal(t, string(BulkStrings), first.Response().(*Response).DataType)
			require.Equal(t, "CLIENT INFO", second.Request().(*Request).Command)
			require.Equal(t, string(Errors), second.Response().(*Response).DataType)
		})
	}
}

func TestRESPUnknownCommandDoesNotExposeArguments(t *testing.T) {
	d := NewDecoder(socket.Tuple{SrcPort: 51337, DstPort: 6379}, 6379, common.NewOptions())
	defer d.Free()
	out, err := d.Decode(zerocopy.NewBuffer([]byte("*2\r\n$9\r\nmy.module\r\n$3\r\nGET\r\n"+getKey)), time.Time{})
	require.NoError(t, err)
	require.Len(t, out, 2)
	require.Equal(t, role.Role(role.Request), out[0].Role)
	require.Equal(t, "UNKNOWN", out[0].Obj.(*Request).Command)
	require.Equal(t, "GET", out[1].Obj.(*Request).Command)
}

func TestRESPLargeBinaryAndPartialNext(t *testing.T) {
	d := NewDecoder(socket.Tuple{SrcPort: 6379, DstPort: 51337}, 6379, common.NewOptions())
	defer d.Free()
	payload := strings.Repeat("\x00\r\n*", common.ReadWriteBlockSize)
	data := fmt.Sprintf("$%d\r\n%s\r\n$0\r\n\r\n+PO", len(payload), payload)
	out, err := d.Decode(zerocopy.NewBuffer([]byte(data)), time.Time{})
	require.NoError(t, err)
	require.Len(t, out, 2)
	require.Equal(t, len(payload), out[0].Obj.(*Response).Size)
	require.Zero(t, out[1].Obj.(*Response).Size)
	out, err = d.Decode(zerocopy.NewBuffer([]byte("NG\r\n")), time.Time{})
	require.NoError(t, err)
	require.Len(t, out, 1)
	require.Equal(t, 4, out[0].Obj.(*Response).Size)
}

func TestRESPMalformedRecovery(t *testing.T) {
	d := NewDecoder(socket.Tuple{SrcPort: 6379, DstPort: 51337}, 6379, common.NewOptions())
	defer d.Free()
	for _, wire := range []string{"$-2\r\n", "$9999999999999999999999\r\n", "$3\r\nabc!\n", "*abc\r\n", "+OK\n", "$0\r\n\r?"} {
		out, err := d.Decode(zerocopy.NewBuffer([]byte(wire)), time.Time{})
		require.Error(t, err, "%q", wire)
		require.Empty(t, out)
		out, err = d.Decode(zerocopy.NewBuffer([]byte("+OK\r\n")), time.Time{})
		require.NoError(t, err)
		require.Len(t, out, 1)
		require.Equal(t, 2, out[0].Obj.(*Response).Size)
	}
}

func TestRESPCompletePrefixSurvivesInvalidTail(t *testing.T) {
	d := NewDecoder(socket.Tuple{SrcPort: 6379, DstPort: 51337}, 6379, common.NewOptions())
	defer d.Free()
	for _, wire := range []string{"+OK\r\nbad", "+OK\r\nbad\r\n", "+OK\r\n$-2\r\n"} {
		out, err := d.Decode(zerocopy.NewBuffer([]byte(wire)), time.Time{})
		require.NoError(t, err)
		require.Len(t, out, 1)
		require.Equal(t, 2, out[0].Obj.(*Response).Size)
		out, err = d.Decode(zerocopy.NewBuffer([]byte("+PONG\r\n")), time.Time{})
		require.NoError(t, err)
		require.Len(t, out, 1)
		require.Equal(t, 4, out[0].Obj.(*Response).Size)
	}
}

func TestRESPDeepNesting(t *testing.T) {
	d := NewDecoder(socket.Tuple{SrcPort: 6379, DstPort: 51337}, 6379, common.NewOptions())
	defer d.Free()
	wire := strings.Repeat("*1\r\n", 20000) + "$-1\r\n:1\r\n"
	out, err := d.Decode(zerocopy.NewBuffer([]byte(wire)), time.Time{})
	require.NoError(t, err)
	require.Len(t, out, 2)
	require.Equal(t, string(Array), out[0].Obj.(*Response).DataType)
	require.Zero(t, out[0].Obj.(*Response).Size)
	require.Equal(t, string(Integers), out[1].Obj.(*Response).DataType)
}
