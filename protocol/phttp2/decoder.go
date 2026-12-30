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

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/zerocopy"
	"github.com/packetd/packetd/protocol"
	"github.com/packetd/packetd/protocol/role"
)

const OptTrailerKeys = "trailerKeys"

// decoder 管理同一 TCP 方向的帧边界、HPACK 动态表和多路复用的流。
type decoder struct {
	st         socket.TupleRaw
	serverPort socket.Port

	frames      frameReader
	pending     headerBlock
	hfd         *HeaderFieldDecoder
	streams     map[uint32]*stream
	spare       *stream
	first, last uint32
	matcher     *streamMatcher
}

func NewDecoder(st socket.Tuple, serverPort socket.Port, opts common.Options) protocol.Decoder {
	trailerKeys, _ := opts.GetStringSlice(OptTrailerKeys)
	return &decoder{
		st:         st.ToRaw(),
		serverPort: serverPort,
		hfd:        NewHeaderFieldDecoder(trailerKeys...),
		streams:    make(map[uint32]*stream),
	}
}

func (d *decoder) Free() {
	if d.hfd != nil {
		d.hfd.Release()
	}
	*d = decoder{}
}

// Decode 从 zerocopy.Reader 解析 HTTP/2 二进制帧数据流 构建完整 RoundTrip
//
// # 协议特性要求
// - 处理多路复用的 Stream 数据交织 即同一连接中交错传输的多个 Request / Response
// - 支持头部压缩 HPACK 解码
// - 具备帧解析错误恢复能力 在协议错误时重置流
//
// # HTTP/2 支持链接的多路复用 交互示例 客户端发起的 Stream 为单数递增
//
// # Client                               # Server
// |                                      |
// |─── HEADERS[S1](:method=GET) ───────► | 启动 S1 请求
// |                                      |
// |────── HEADERS[S3](:method=POST) ───► | 同时启动 S3 请求
// |                                      |
// | ◄───── HEADERS[S1](status=200) ──────| S1 响应头到达
// |                                      |
// | ◄─── DATA[S1](chunk1) ───────────────| S1 数据分片
// |                                      |
// |─── DATA[S3](chunk3) ───────────────► | S3 请求体继续发送
// |                                      |
// | ◄─── HEADERS[S3](status=404) ────────| S3 响应头到达
// |                                      |
// | ◄───────── DATA[S3](error) ───────── | S3 错误数据
// |                                      |
// |─── RST_STREAM[S1] ─────────────────► | 主动终止 S1
// |                                      |
// | ◄───────── RST_STREAM[S3] ───────────| 服务端终止 S3
// |                                      |
//
// 每个 TCP 连接的两个方向分别使用独立的 decoder。
// 上层按流 ID 配对两个方向的 *role.Object。
//
// # Decoder 无法很好地测量流式通信 即建长链后一直处于数据的传输状态 由于客户端一直处于被动接收
// 数据的状态 所以无法确定 `请求发起的时间`
//
// 为了尽量模拟近似的 `请求时间`
// Request.Time 从发送的第一个数据包开始计时
// Response.Time 从接收的最后一个数据包停止计时
func (d *decoder) Decode(r zerocopy.Reader, t time.Time) ([]*role.Object, error) {
	var objs []*role.Object
	for {
		b, err := r.Read(common.ReadWriteBlockSize)
		n := len(b)
		b = d.frames.skipPreface(b)
		for len(b) > 0 {
			f, tail, complete := d.frames.next(b, t)
			if !complete {
				break
			}
			if obj := d.dispatch(f, t); obj != nil {
				objs = append(objs, obj)
			}
			if f.kind == frameRSTStream && f.id != 0 && f.length == 4 && d.matcher != nil {
				// Preserve wire order if a complete response and its reset
				// arrived in the same TCP segment.
				if len(objs) == 0 {
					d.matcher.reset(f.id)
				} else {
					objs = append(objs, &role.Object{Obj: resetID(f.id)})
				}
			}
			b = tail
		}
		if err != nil || n < common.ReadWriteBlockSize {
			return objs, nil
		}
	}
}

func (d *decoder) dispatch(f frame, t time.Time) *role.Object {
	// 一个方向最多有一个未结束的头块，后续帧必须是同一流的 CONTINUATION。
	if d.pending.id != 0 && (f.kind != frameContinuation || f.id != d.pending.id) {
		d.discardBlock(d.pending.id)
	}
	if f.id == 0 {
		return nil
	}
	if f.invalid || f.kind == frameRSTStream {
		if f.invalid && f.kind != frameData {
			d.discardBlock(f.id)
		} else {
			d.removeStream(f.id)
		}
		return nil
	}
	if f.kind == frameContinuation && d.pending.id == 0 {
		return nil
	}
	s := d.streams[f.id]
	if s == nil {
		switch f.kind {
		case frameContinuation:
			// A reset from the peer can cross a fragmented header block.
			// Finish updating HPACK without recreating the cancelled stream.
			d.readHeaders(nil, f)
			return nil
		case framePriority, frameWindowUpdate:
			// 控制帧可能先于 HEADERS 到达。仅在有空位时保留它的字节数。
			if len(d.streams) >= MaxConcurrentStreams {
				return nil
			}
			s = d.newStream(f.id, true)
		case frameHeaders, framePushPromise:
			const complete = flagEndStream | flagEndHeaders
			if f.kind == frameHeaders && f.flags&complete == complete {
				// A self-contained header needs no persistent stream slot.
				one := stream{size: headerLength + f.length}
				if d.readHeaders(&one, f) {
					return d.archive(f.id, &one, t)
				}
				return nil
			}
			s = d.newStream(f.id, false)
		default:
			return nil
		}
	} else if (f.kind == frameHeaders || f.kind == framePushPromise) && s.header.fields == nil && d.last != f.id {
		// A priority-only entry becomes an active stream on its first header.
		d.unlinkStream(s)
		d.appendStream(f.id, s)
	}
	s.size += headerLength + f.length
	switch f.kind {
	case frameHeaders, framePushPromise, frameContinuation:
		if !d.readHeaders(s, f) {
			return nil
		}
	case frameData:
		if f.flags&flagEndStream == 0 {
			return nil
		}
	default:
		return nil
	}
	obj := d.archive(f.id, s, t)
	d.removeStream(f.id)
	return obj
}

// Link idle control frames at the front and active streams at the back.
// Evicting the oldest entry is bounded even for long runs of partial headers.
func (d *decoder) newStream(id uint32, idle bool) *stream {
	if len(d.streams) >= MaxConcurrentStreams {
		d.removeStream(d.first)
	}
	s := d.spare
	if s == nil {
		s = &stream{}
	} else {
		d.spare = nil
	}
	d.streams[id] = s
	if idle && d.first != 0 {
		d.streams[d.first].prev = id
		s.next = d.first
		d.first = id
	} else {
		d.appendStream(id, s)
	}
	return s
}

func (d *decoder) appendStream(id uint32, s *stream) {
	if d.last == 0 {
		d.first = id
	} else {
		d.streams[d.last].next = id
	}
	s.prev, s.next = d.last, 0
	d.last = id
}

func (d *decoder) unlinkStream(s *stream) {
	if s.prev == 0 {
		d.first = s.next
	} else {
		d.streams[s.prev].next = s.next
	}
	if s.next == 0 {
		d.last = s.prev
	} else {
		d.streams[s.next].prev = s.prev
	}
}

func (d *decoder) removeStream(id uint32) {
	if s := d.streams[id]; s != nil {
		d.unlinkStream(s)
		delete(d.streams, id)
		// Reuse one cleared stream per direction. Do not retain its headers
		// or the high-water mark of a multiplexed connection.
		if d.spare == nil {
			*s = stream{}
			d.spare = s
		}
	}
}
