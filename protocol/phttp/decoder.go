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
	"encoding/json"
	"strings"
	"time"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/bufpool"
	"github.com/packetd/packetd/internal/zerocopy"
	"github.com/packetd/packetd/protocol"
	"github.com/packetd/packetd/protocol/role"
)

const (
	jsonBodyType       = "json"
	textBodyType       = "text"
	defaultMaxBodySize = 102400 // 100KB
)

// decoder 只缓存尚未解析的首部与分块控制行，正文按字节数消费。
// 仅在显式开启响应采样时，额外保存受 maxBodySize 限制的内容。
type decoder struct {
	st         socket.TupleRaw
	fifo       *role.FIFOMatcher
	state      state
	rbuf       *bytes.Buffer
	headers    *bufio.Reader
	reqTime    time.Time
	obj        *role.Object
	remaining  int
	drainBytes int
	chunked    bool

	enableBodyCapture bool
	maxBodySize       int
	bodyBuf           bytes.Buffer
	captureBody       bool
	bodyType          string
}

func NewDecoder(st socket.Tuple, _ socket.Port, options common.Options) protocol.Decoder {
	enableBodyCapture, _ := options.GetBool("enableBodyCapture")
	maxBodySize, err := options.GetInt("maxBodySize")
	if err != nil || maxBodySize <= 0 {
		maxBodySize = defaultMaxBodySize
	}
	return &decoder{
		st:                st.ToRaw(),
		rbuf:              bufpool.Acquire(),
		enableBodyCapture: enableBodyCapture,
		maxBodySize:       maxBodySize,
	}
}

// BindMatcher 使响应解码器可以在读正文前识别对应的 HEAD 请求。
func (d *decoder) BindMatcher(m role.Matcher) {
	d.fifo, _ = m.(*role.FIFOMatcher)
}

func (d *decoder) Free() {
	d.obj = nil
	d.fifo = nil
	d.headers = nil
	d.resetBuffer()
	bufpool.Release(d.rbuf)
}

func (d *decoder) resetBuffer() {
	if d.rbuf.Cap() > 16<<10 {
		// Do not keep an unusually large header on an idle connection.
		*d.rbuf = bytes.Buffer{}
		return
	}
	d.rbuf.Reset()
}

func (d *decoder) reset() {
	d.state = stateStart
	d.obj = nil
	d.remaining = 0
	d.drainBytes = 0
	d.chunked = false
	d.resetBuffer()
	d.captureBody = false
	d.bodyBuf.Reset()
	d.bodyType = ""
}

// Decode 支持任意 TCP 分片和单个分片中的多条消息。请求时间取首字节，响应时间取末字节。
func (d *decoder) Decode(r zerocopy.Reader, t time.Time) ([]*role.Object, error) {
	var out []*role.Object
	for {
		data, err := r.Read(common.ReadWriteBlockSize)
		n := len(data)
		for len(data) > 0 {
			used, parseErr := d.consume(data, t, len(out))
			if parseErr != nil {
				d.reset()
				// 连接池遇到错误会跳过整批输出，保留畸形消息之前已完成的消息。
				if len(out) > 0 {
					return out, nil
				}
				return nil, parseErr
			}
			data = data[used:]
			if d.state == stateBody && d.remaining == 0 {
				out = append(out, d.archive(t))
				d.reset()
			}
		}
		if err != nil || n < common.ReadWriteBlockSize {
			return out, nil
		}
	}
}

func (d *decoder) archive(t time.Time) *role.Object {
	switch obj := d.obj.Obj.(type) {
	case *Request:
		obj.Size = d.drainBytes
		obj.Host = d.st.SrcIP
		obj.Port = d.st.SrcPort
		obj.Chunked = d.chunked
		obj.Time = d.reqTime
	case *Response:
		obj.Size = d.drainBytes
		obj.Host = d.st.SrcIP
		obj.Port = d.st.SrcPort
		obj.Chunked = d.chunked
		obj.Time = t
		d.archiveResponseBody(obj)
	}
	return d.obj
}

func (d *decoder) appendBodyChunk(p []byte) {
	// 如果未启用 body 捕获 则直接返回
	if !d.enableBodyCapture {
		return
	}
	if !d.captureBody || d.bodyBuf.Len() >= d.maxBodySize {
		return
	}
	remain := d.maxBodySize - d.bodyBuf.Len()
	if len(p) > remain {
		p = p[:remain]
	}
	d.bodyBuf.Write(p)
}

// 归档响应时写入 JSON
func (d *decoder) archiveResponseBody(resp *Response) {
	if !d.enableBodyCapture {
		return
	}
	// 如果不符合捕获条件 则直接返回
	if !d.captureBody {
		return
	}
	b := d.bodyBuf.Bytes()
	// 去除尾部可能的 CRLF 与空白
	b = bytes.TrimSpace(bytes.TrimSuffix(b, []byte("\r\n")))
	if len(b) == 0 {
		return
	}

	switch d.bodyType {
	case jsonBodyType:
		if json.Valid(b) {
			resp.Body = json.RawMessage(append([]byte(nil), b...))
		} else {
			resp.Body = string(b)
		}
	case textBodyType:
		resp.Body = string(b)
	}
}

// detectAndSetBodyType 根据 Content-Type 探测 body 类型, 并设置 bodyType 字段
func (d *decoder) detectAndSetBodyType(contentType string) {
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "application/json") || strings.Contains(ct, "text/json") {
		d.bodyType = jsonBodyType
		d.captureBody = true
	}
	if strings.Contains(ct, "text/plain") || strings.Contains(ct, "text/html") {
		d.bodyType = textBodyType
		d.captureBody = true
	}
}
