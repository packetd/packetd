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
	header     streamHeader
	first      time.Time
	size       int
	prev, next uint32
}

// headerBlock 记录起始帧的语义。CONTINUATION 只能结束头块，不能改变 END_STREAM。
type headerBlock struct {
	id        uint32
	kind      byte
	endStream bool
	buf       []byte
}

func (d *decoder) discardBlock(id uint32) {
	d.removeStream(id)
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
		if s.header.fields == nil {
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
	if s == nil {
		if !d.hfd.walk(fragment, nil) {
			d.discardBlock(f.id)
		}
		return false
	}
	// 始终更新 HPACK 动态表。仅把显式指定的响应尾部字段合并到元数据。
	// 1xx 后的最终响应和 gRPC Trailers-Only 响应仍需解析 :status。
	promise := block.kind == framePushPromise && uint16(d.serverPort) != d.st.DstPort
	if promise || (block.endStream && s.header.final()) {
		if !d.hfd.readTrailers(fragment, s.header.fields, !promise && s.header.Status != "") {
			d.discardBlock(f.id)
			return false
		}
		return block.endStream
	}
	h, ok := d.hfd.decodeStream(fragment)
	if !ok {
		d.discardBlock(f.id)
		return false
	}
	if h.Method != "" || h.Status != "" {
		s.header = h
	} else if s.header.fields == nil || !h.trailers {
		d.removeStream(f.id)
		return false
	}
	return block.endStream
}

func (d *decoder) archive(id uint32, s *stream, t time.Time) *role.Object {
	if s.header.fields == nil {
		return nil
	}
	if uint16(d.serverPort) == d.st.DstPort {
		field, hdr := s.header.RequestField, s.header.fields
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
	field, hdr := s.header.ResponseField, s.header.fields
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
