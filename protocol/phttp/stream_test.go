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

package phttp

import (
	"bytes"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/zerocopy"
)

func TestReusableReaderKeepsHeadersIndependent(t *testing.T) {
	for _, largeFirst := range []bool{false, true} {
		d := NewDecoder(socket.Tuple{}, 0, common.NewOptions()).(*decoder)
		large := strings.Repeat("a", 32<<10)
		for _, long := range []bool{largeFirst, !largeFirst, false} {
			value := "b"
			if long {
				value = large
			}
			wire := "GET /one HTTP/1.1\r\nX-Test: " + value + "\r\n\r\nGET /two HTTP/1.1\r\nX-Test: two\r\n\r\n"
			got, err := d.Decode(zerocopy.NewBuffer([]byte(wire)), time.Unix(1000, 0))
			require.NoError(t, err)
			require.Len(t, got, 2)
			require.Equal(t, value, got[0].Obj.(*Request).Header.Get("X-Test"))
			require.Equal(t, "two", got[1].Obj.(*Request).Header.Get("X-Test"))
			require.LessOrEqual(t, d.headers.Size(), 4096)
			require.LessOrEqual(t, d.rbuf.Cap(), 16<<10)
		}
		d.Free()
	}
}

func TestHTTPFragmentation(t *testing.T) {
	first := time.Unix(1000, 0)
	last := first.Add(15 * time.Millisecond)
	const chunks = "4;tag=x\r\na\r\nb\r\n1\r\n0\r\n00\r\nX-Trailer: end\r\n\r\n"
	for _, tt := range []struct {
		name, wire, method, body string
		code, size               int
		chunked                  bool
	}{
		{"get", "GET /probe HTTP/1.1\r\nHost: demo.test\r\n\r\n", "GET", "", 0, 0, false},
		{"post", "POST /probe HTTP/1.1\r\nHost: demo.test\r\nContent-Length: 5\r\n\r\na\r\nb0", "POST", "", 0, 5, false},
		{"no content", "HTTP/1.1 204 No Content\r\nContent-Length: 0\r\n\r\n", "", "", 204, 0, false},
		{"fixed", "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: 5\r\n\r\na\r\nb0", "", "a\r\nb0", 200, 5, false},
		{"chunked request", "POST /probe HTTP/1.1\r\nHost: demo.test\r\nTransfer-Encoding: chunked\r\n\r\n" + chunks, "POST", "", 0, 5, true},
		{"chunked response", "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nTransfer-Encoding: chunked\r\n\r\n" + chunks, "", "a\r\nb0", 200, 5, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := NewDecoder(socket.Tuple{}, 0, common.Options{"enableBodyCapture": true})
			defer d.Free()
			for cut := 1; cut < len(tt.wire); cut++ {
				prefix := []byte(tt.wire[:cut])
				rows, err := d.Decode(zerocopy.NewBuffer(prefix), first)
				require.NoError(t, err, "cut %d", cut)
				require.Empty(t, rows, "cut %d", cut)
				clear(prefix) // 捕获缓冲区在 Decode 返回后可能被重用。
				rows, err = d.Decode(zerocopy.NewBuffer([]byte(tt.wire[cut:])), last)
				require.NoError(t, err, "cut %d", cut)
				require.Len(t, rows, 1, "cut %d", cut)
				if tt.method != "" {
					req := rows[0].Obj.(*Request)
					require.Equal(t, tt.method, req.Method, "cut %d", cut)
					require.Equal(t, "/probe", req.Path)
					require.Equal(t, "demo.test", req.RemoteHost)
					require.Equal(t, tt.size, req.Size)
					require.Equal(t, tt.chunked, req.Chunked)
					require.Equal(t, first, req.Time)
					continue
				}
				rsp := rows[0].Obj.(*Response)
				require.Equal(t, tt.code, rsp.StatusCode)
				require.Equal(t, tt.size, rsp.Size)
				require.Equal(t, tt.chunked, rsp.Chunked)
				require.Equal(t, last, rsp.Time)
				if tt.body != "" {
					require.Equal(t, tt.body, rsp.Body)
				}
			}
		})
	}
}

func TestHTTPPipeline(t *testing.T) {
	requests := []string{"POST /one HTTP/1.1\r\nContent-Length: 2\r\n\r\nab", "HEAD /two HTTP/1.1\r\n\r\n", "GET /three HTTP/1.1\r\n\r\n"}
	responses := []string{"HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 201 Created\r\nContent-Length: 3\r\n\r\nfoo", "HTTP/1.1 200 OK\r\nContent-Length: 123\r\n\r\n", "HTTP/1.1 204 No Content\r\n\r\n"}
	for _, mode := range []string{"coalesced", "separate", "bytewise"} {
		t.Run(mode, func(t *testing.T) {
			p := NewConnPool(nil)
			defer p.Clean()
			st := socket.Tuple{SrcPort: 50789, DstPort: 8080}
			conn := p.GetOrCreate(st, 8080)
			ch := make(chan socket.RoundTrip, 8)
			now := time.Unix(1000, 0)
			send := func(st socket.Tuple, messages []string) {
				switch mode {
				case "coalesced":
					messages = []string{strings.Join(messages, "")}
				case "bytewise":
					messages = strings.Split(strings.Join(messages, ""), "")
				}
				seq := uint32(1001)
				for _, msg := range messages {
					now = now.Add(time.Millisecond)
					require.NoError(t, conn.OnL4Packet(&socket.TCPSegment{Tuple: st, Time: now, Seq: seq, Payload: []byte(msg)}, ch))
					seq += uint32(len(msg))
				}
			}
			send(st, requests)
			send(st.Mirror(), responses)
			require.Len(t, ch, 3)
			for i, path := range []string{"/one", "/two", "/three"} {
				pair := <-ch
				req, rsp := pair.Request().(*Request), pair.Response().(*Response)
				require.Equal(t, path, req.Path)
				require.Equal(t, []int{201, 200, 204}[i], rsp.StatusCode)
				require.Equal(t, []int{3, 0, 0}[i], rsp.Size)
			}
		})
	}
}

func TestHTTPBodyFraming(t *testing.T) {
	size := common.ReadWriteBlockSize*2 + 123
	data := []byte("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: " + strconv.Itoa(size) + "\r\n\r\n")
	data = append(data, bytes.Repeat([]byte{'x'}, size)...)
	data = append(data, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nab\r\n4\r\ncdef\r\n0\r\n\r\n"...)
	for _, enabled := range []bool{false, true} {
		d := NewDecoder(socket.Tuple{}, 0, common.Options{"enableBodyCapture": enabled, "maxBodySize": 4})
		rows, err := d.Decode(zerocopy.NewBuffer(data), time.Unix(1000, 0))
		d.Free()
		require.NoError(t, err)
		require.Len(t, rows, 2)
		for i, n := range []int{size, 6} {
			got := rows[i].Obj.(*Response)
			require.Equal(t, n, got.Size)
			if enabled {
				require.Equal(t, []string{"xxxx", "abcd"}[i], got.Body)
			} else {
				require.Nil(t, got.Body)
			}
		}
	}
}

func TestHTTPMalformedRecovery(t *testing.T) {
	d := NewDecoder(socket.Tuple{}, 0, nil)
	defer d.Free()
	for _, bad := range []string{
		"GET /probe HTTP/1.1\r\nX-Test: " + strings.Repeat("x", http.DefaultMaxHeaderBytes),
		"POST /bad HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\nZZ\r\n",
		"POST /bad HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\nFFFFFFFFFFFFFFFF\r\n",
		"POST /bad HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n2\r\nabX\r\n",
	} {
		rows, err := d.Decode(zerocopy.NewBuffer([]byte(bad)), time.Time{})
		require.Error(t, err)
		require.Empty(t, rows)
		rows, err = d.Decode(zerocopy.NewBuffer([]byte("GET /next HTTP/1.1\r\n\r\n")), time.Time{})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Equal(t, "/next", rows[0].Obj.(*Request).Path)
	}
}

func TestHTTPChunkedPayloadBoundaries(t *testing.T) {
	const prefix = "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nTransfer-Encoding: chunked\r\n\r\n"
	const payload = "a\r\n0\r\nb"
	const suffix = "HTTP/1.1 204 No Content\r\n\r\n"
	d := NewDecoder(socket.Tuple{}, 0, common.Options{"enableBodyCapture": true})
	defer d.Free()

	// 数据块内的换行与 0 均是正文，不能被识别为结束块。
	wire := prefix + "7 \t;key=value\r\n" + payload + "\r\n0\r\nX-Trace: demo\r\n\r\n" + suffix
	rows, err := d.Decode(zerocopy.NewBuffer([]byte(wire)), time.Time{})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	resp := rows[0].Obj.(*Response)
	require.Equal(t, len(payload), resp.Size)
	require.Equal(t, payload, resp.Body)
	require.Equal(t, 204, rows[1].Obj.(*Response).StatusCode)
}

func TestHTTPKeepCompletedPrefix(t *testing.T) {
	d := NewDecoder(socket.Tuple{}, 0, nil)
	defer d.Free()
	const good = "GET /kept HTTP/1.1\r\n\r\n"
	const bad = "POST /discard HTTP/1.1\r\nContent-Length: broken\r\n\r\n"
	rows, err := d.Decode(zerocopy.NewBuffer([]byte(good+bad)), time.Time{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "/kept", rows[0].Obj.(*Request).Path)
	rows, err = d.Decode(zerocopy.NewBuffer([]byte(good)), time.Time{})
	require.NoError(t, err)
	require.Len(t, rows, 1)
}
