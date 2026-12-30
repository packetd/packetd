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
	"bufio"
	"bytes"
	"errors"
	"math"
	"net/http"
	"time"

	"github.com/packetd/packetd/protocol/role"
)

type state uint8

const (
	stateStart state = iota
	stateRequest
	stateResponse
	stateBody
	stateChunkSize
	stateChunkEnd
	stateTrailers
)

const (
	maxHeaderBytes = 64 << 10
	maxChunkLine   = 4096
)

// consume 每次消费一行控制数据或正文的一部分，正文内的 CRLF 不能当作消息边界。
func (d *decoder) consume(p []byte, t time.Time, offset int) (int, error) {
	if d.state == stateBody {
		n := min(d.remaining, len(p))
		d.appendBodyChunk(p[:n])
		d.drainBytes += n
		d.remaining -= n
		if d.chunked && d.remaining == 0 {
			d.state = stateChunkEnd
		}
		return n, nil
	}
	if d.state == stateStart && d.rbuf.Len() == 0 {
		d.reqTime = t
	}

	end := bytes.IndexByte(p, '\n')
	n := end + 1
	if end < 0 {
		n = len(p)
	}
	limit := maxHeaderBytes
	switch d.state {
	case stateChunkSize:
		limit = maxChunkLine
	case stateChunkEnd:
		limit = 2
	}
	if n > limit-d.rbuf.Len() {
		return n, errors.New("http/decoder: oversized header or chunk line")
	}
	d.rbuf.Write(p[:n])
	if end < 0 {
		return n, nil
	}
	return n, d.control(offset)
}

func (d *decoder) control(offset int) error {
	b := d.rbuf.Bytes()
	switch d.state {
	case stateStart:
		switch {
		case bytes.HasPrefix(b, []byte("HTTP/1.1")):
			d.state = stateResponse
		case bytes.HasSuffix(b, []byte(" HTTP/1.1\r\n")):
			d.state = stateRequest
		default:
			d.rbuf.Reset()
		}
	case stateRequest, stateResponse:
		if bytes.HasSuffix(b, []byte("\r\n\r\n")) {
			return d.readHeader(offset)
		}
	case stateChunkSize:
		defer d.rbuf.Reset()
		if !bytes.HasSuffix(b, []byte("\r\n")) {
			return errors.New("http/decoder: missing chunk size delimiter")
		}
		size, _, _ := bytes.Cut(b[:len(b)-2], []byte(";"))
		length, err := parseHexUint(bytes.TrimRight(size, " \t"))
		if err != nil {
			return err
		}
		if length > uint64(math.MaxInt-d.drainBytes) {
			return errors.New("http/decoder: chunked body too large")
		}
		if length == 0 {
			d.state = stateTrailers
			return nil
		}
		d.remaining = int(length)
		d.state = stateBody
	case stateChunkEnd:
		if !bytes.Equal(b, []byte("\r\n")) {
			return errors.New("http/decoder: invalid chunk delimiter")
		}
		d.rbuf.Reset()
		d.state = stateChunkSize
	case stateTrailers:
		if bytes.Equal(b, []byte("\r\n")) || bytes.HasSuffix(b, []byte("\r\n\r\n")) {
			d.state = stateBody
		}
	}
	return nil
}

func (d *decoder) readHeader(offset int) error {
	defer d.resetBuffer()
	// The reader only sees a complete header. Body framing consumes the
	// original TCP bytes separately and no returned object retains the reader.
	if d.headers == nil {
		d.headers = bufio.NewReaderSize(d.rbuf, min(d.rbuf.Len(), 4096))
	} else {
		d.headers.Reset(d.rbuf)
	}
	br := d.headers
	if d.state == stateRequest {
		req, err := http.ReadRequest(br)
		if err != nil {
			return err
		}
		d.obj = role.NewRequestObject(fromHTTPRequest(req))
		return d.startBody(req.ContentLength, req.TransferEncoding)
	}

	rsp, err := http.ReadResponse(br, nil)
	if err != nil {
		return err
	}
	// 100/103 等中间响应不应占用一次请求配对。101 结束当前 HTTP 协议交换。
	if rsp.StatusCode >= 100 && rsp.StatusCode < 200 && rsp.StatusCode != http.StatusSwitchingProtocols {
		d.reset()
		return nil
	}
	resp := fromHTTTResponse(rsp)
	d.obj = role.NewResponseObject(resp)
	if d.enableBodyCapture {
		d.detectAndSetBodyType(resp.Header.Get("Content-Type"))
	}
	if d.isHEAD(offset) || rsp.StatusCode == http.StatusSwitchingProtocols || rsp.StatusCode == http.StatusNoContent || rsp.StatusCode == http.StatusNotModified {
		d.state = stateBody
		return nil
	}
	return d.startBody(rsp.ContentLength, rsp.TransferEncoding)
}

func (d *decoder) startBody(size int64, te []string) error {
	if len(te) > 0 && te[0] == "chunked" {
		d.chunked = true
		d.state = stateChunkSize
		return nil
	}
	if size > math.MaxInt {
		return errors.New("http/decoder: content length too large")
	}
	d.remaining = max(0, int(size))
	d.state = stateBody
	return nil
}

func (d *decoder) isHEAD(offset int) bool {
	if d.fifo == nil {
		return false
	}
	pending := d.fifo.Pending(offset)
	if pending == nil {
		return false
	}
	req, ok := pending.Obj.(*Request)
	return ok && req.Method == http.MethodHead
}

// parseHexUint 将 16 进制所代表的字节解析成 uint64 数据类型
func parseHexUint(v []byte) (uint64, error) {
	if len(v) == 0 {
		return 0, errors.New("empty hex number for chunk length")
	}

	var n uint64
	for i, b := range v {
		switch {
		case '0' <= b && b <= '9':
			b = b - '0'
		case 'a' <= b && b <= 'f':
			b = b - 'a' + 10
		case 'A' <= b && b <= 'F':
			b = b - 'A' + 10
		default:
			return 0, errors.New("invalid byte in chunk length")
		}
		if i == 16 {
			return 0, errors.New("http chunk length too large")
		}
		n <<= 4
		n |= uint64(b)
	}
	return n, nil
}
