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
	"time"

	"github.com/packetd/packetd/protocol/role"
)

const PROTO = "HTTP/2"

const (
	headerMethod    = ":method"
	headerScheme    = ":scheme"
	headerPath      = ":path"
	headerAuthority = ":authority"
	headerStatus    = ":status"
)

type stream struct {
	header *HeaderFields
	first  time.Time
	size   int
}

// headerBlock 记录起始帧的语义。CONTINUATION 只能结束头块，不能改变 END_STREAM。
type headerBlock struct {
	id        uint32
	kind      byte
	endStream bool
	buf       []byte
}

func (d *decoder) discardBlock(id uint32) {
	delete(d.streams, id)
	d.pending = headerBlock{}
	// 丢失头块后旧索引可能指向错误的字段。
	d.hfd.reset()
}

// readHeaders 返回当前流是否已经完整。HPACK 动态表对同一方向的所有流共享，
// 即使是 trailers 或 PUSH_PROMISE，也必须按线上的顺序解码。
func (d *decoder) readHeaders(s *stream, f frame) bool {
	fragment, ok := f.fragment()
	if !ok || len(fragment) > maxHeaderBlockSize-len(d.pending.buf) {
		d.discardBlock(f.id)
		return false
	}

	if f.kind != frameContinuation {
		if s.header == nil {
			s.first = f.first
		}
		d.pending = headerBlock{
			id:        f.id,
			kind:      f.kind,
			endStream: f.kind == frameHeaders && f.flags&flagEndStream != 0,
		}
	}
	if f.flags&flagEndHeaders == 0 {
		d.pending.buf = append(d.pending.buf, fragment...)
		return false
	}
	block := d.pending
	d.pending = headerBlock{}
	if f.kind == frameContinuation {
		fragment = append(block.buf, fragment...)
	}
	h, ok := d.hfd.decode(fragment)
	if !ok {
		d.discardBlock(f.id)
		return false
	}
	// 服务端推送的请求头不能覆盖父流的响应头。
	if block.kind == framePushPromise && uint16(d.serverPort) != d.st.DstPort {
		return false
	}
	// 普通 trailers 不含伪头，gRPC 成功响应可能只有 grpc-status。
	// Trailers-Only 响应则自带 :status，需要保留该初始响应。
	if h.Exist(headerMethod) || h.Exist(headerStatus) {
		s.header = h
	} else if s.header == nil || (!block.endStream && !h.IsTrailers()) {
		delete(d.streams, f.id)
		return false
	}
	return block.endStream
}

func (d *decoder) archive(id uint32, s *stream, t time.Time) *role.Object {
	if s.header == nil {
		return nil
	}
	if uint16(d.serverPort) == d.st.DstPort {
		field, hdr := s.header.RequestHeader()
		if field.Method == "" {
			return nil
		}
		return role.NewRequestObject(&Request{
			StreamID:  id,
			Proto:     PROTO,
			Host:      d.st.SrcIP,
			Port:      d.st.SrcPort,
			Method:    field.Method,
			Scheme:    field.Scheme,
			Path:      field.Path,
			Authority: field.Authority,
			Header:    hdr,
			Size:      s.size,
			Time:      s.first,
		})
	}
	field, hdr := s.header.ResponseHeader()
	if field.Status == "" {
		return nil
	}
	return role.NewResponseObject(&Response{
		StreamID: id,
		Proto:    PROTO,
		Host:     d.st.SrcIP,
		Port:     d.st.SrcPort,
		Status:   field.Status,
		Header:   hdr,
		Size:     s.size,
		Time:     t,
	})
}
