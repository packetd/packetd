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
	"encoding/binary"
	"time"
)

const (
	connPreface  = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"
	headerLength = 9
	headerMask   = 0x7fffffff

	// 限制待拼接的压缩头块大小，不按帧中声明的 24 位长度预分配内存。
	maxHeaderBlockSize = 64 << 10
)

const (
	frameData         = 0x0
	frameHeaders      = 0x1
	framePriority     = 0x2
	frameRSTStream    = 0x3
	frameSettings     = 0x4
	framePushPromise  = 0x5
	framePing         = 0x6
	frameGoAway       = 0x7
	frameWindowUpdate = 0x8
	frameContinuation = 0x9
)

const (
	flagEndStream  = 0x1
	flagEndHeaders = 0x4
	flagPadded     = 0x8
	flagPriority   = 0x20
)

// frame 的 payload 仅在本次分发中有效，DATA 帧只记录长度。
type frame struct {
	id          uint32
	kind, flags byte
	length      int
	first       time.Time
	payload     []byte
	invalid     bool
}

// frameReader 只保留尚未读完的帧。一次 Read 可能包含多帧，也可能只有一个字节。
type frameReader struct {
	preface   int
	head      [headerLength]byte
	n         int
	current   frame
	remaining int
}

// 客户端连接前言可与 SETTINGS 同包，也可能跨多个 TCP 分片。
func (r *frameReader) skipPreface(b []byte) []byte {
	for r.preface < len(connPreface) && len(b) != 0 {
		if b[0] != connPreface[r.preface] {
			// 从连接中途抓包时，帧长度也可能以 'P' 开头。仅完整匹配才跳过前言。
			if r.preface > 0 {
				b = append([]byte(connPreface[:r.preface]), b...)
			}
			r.preface = len(connPreface)
			break
		}
		r.preface++
		b = b[1:]
	}
	return b
}

func (r *frameReader) next(b []byte, t time.Time) (frame, []byte, bool) {
	if r.remaining == 0 {
		if r.n == 0 {
			r.current = frame{first: t}
		}
		head := b
		if r.n != 0 || len(b) < headerLength {
			n := copy(r.head[r.n:], b)
			r.n += n
			if r.n < headerLength {
				return frame{}, nil, false
			}
			r.n = 0
			head, b = r.head[:], b[n:]
		} else {
			b = b[headerLength:]
		}
		r.current.length = int(head[0])<<16 | int(head[1])<<8 | int(head[2])
		r.current.kind, r.current.flags = head[3], head[4]
		r.current.id = binary.BigEndian.Uint32(head[5:9]) & headerMask
		r.remaining = r.current.length
	}

	n := min(len(b), r.remaining)
	f := &r.current
	switch f.kind {
	case frameHeaders, framePushPromise, frameContinuation:
		switch {
		case f.length > maxHeaderBlockSize:
			f.invalid = true
		case n == f.length:
			// 完整帧直接借用本次 Read 的数据。跨包时只拷贝已经收到的片段。
			f.payload = b[:n]
		default:
			f.payload = append(f.payload, b[:n]...)
		}
	case frameData:
		if f.flags&flagPadded != 0 && r.remaining == f.length {
			f.invalid = f.length == 0 || (n > 0 && int(b[0]) >= f.length)
		}
	}
	r.remaining -= n
	if r.remaining != 0 {
		return frame{}, nil, false
	}
	complete := *f
	f.payload = nil
	return complete, b[n:], true
}

// fragment 去掉 HEADERS / PUSH_PROMISE 头块前后的非 HPACK 数据。
func (f frame) fragment() ([]byte, bool) {
	b := f.payload
	if f.kind == frameContinuation {
		return b, true
	}
	if f.flags&flagPadded != 0 {
		if len(b) == 0 || int(b[0]) >= len(b) {
			return nil, false
		}
		b = b[1 : len(b)-int(b[0])]
	}
	var skip int
	switch {
	case f.kind == framePushPromise:
		skip = 4 // Promised Stream ID
	case f.flags&flagPriority != 0:
		skip = 5 // Stream Dependency + Weight
	}
	if len(b) < skip {
		return nil, false
	}
	return b[skip:], true
}
