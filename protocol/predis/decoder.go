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
	"bytes"
	"errors"
	"math"
	"strconv"
	"time"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/zerocopy"
	"github.com/packetd/packetd/protocol"
	"github.com/packetd/packetd/protocol/role"
)

const PROTO = "Redis"

var (
	errInvalidBytes     = errors.New("redis/decoder: invalid bytes")
	errDecodeBulkString = errors.New("redis/decoder: decode BulkString failed")
	errDecodeN          = errors.New("redis/decoder: decode NField failed")
)

type decoder struct {
	st         socket.TupleRaw
	serverPort socket.Port
	message
}

// RESP2 的数组只需要统计剩余元素数。遇到子数组时用其元素数替换该元素，
// 避免保留整条消息，也不需要随嵌套深度增加栈空间。
type message struct {
	first   time.Time
	kind    DataType
	pending int
	size    int
	command string

	// 跨包保留长度前缀与命令，不缓存 Bulk String 的值。
	line      [24]byte
	lineBytes int
	cr        bool
	bulkLeft  int // 含结尾的 CRLF
	arg       int // 1 为命令，2 为可能的子命令，0 为其他参数
	name      [maxCommandLen]byte
	nameLen   int
}

func NewDecoder(st socket.Tuple, serverPort socket.Port, _ common.Options) protocol.Decoder {
	return &decoder{st: st.ToRaw(), serverPort: serverPort}
}

func (d *decoder) Free() {}

// Decode 按流处理 RESP2，保留未结束的元素，返回本次读到的全部完整消息。
func (d *decoder) Decode(r zerocopy.Reader, t time.Time) ([]*role.Object, error) {
	var objs []*role.Object
	for {
		b, readErr := r.Read(common.ReadWriteBlockSize)
		n := len(b)
		for len(b) > 0 {
			if d.pending == 0 {
				d.message = message{first: t, pending: 1}
			}
			var err error
			if d.bulkLeft != 0 {
				b, err = d.readBulk(b)
			} else {
				b, err = d.readLine(b)
			}
			if err != nil {
				d.message = message{}
				if len(objs) > 0 {
					// 上层遇到错误会丢弃所有结果，保留已经完整的前缀。
					return objs, nil
				}
				return nil, err
			}
			if d.pending == 0 {
				objs = append(objs, d.archive(t))
			}
		}
		if readErr != nil || n < common.ReadWriteBlockSize {
			return objs, nil
		}
	}
}

func (d *decoder) archive(t time.Time) *role.Object {
	if d.command != "" {
		return role.NewRequestObject(&Request{
			Command: d.command,
			Size:    d.size,
			Time:    d.first,
			Proto:   PROTO,
			Host:    d.st.SrcIP,
			Port:    d.st.SrcPort,
		})
	}
	return role.NewResponseObject(&Response{
		DataType: string(d.kind),
		Size:     d.size,
		Time:     t,
		Proto:    PROTO,
		Host:     d.st.SrcIP,
		Port:     d.st.SrcPort,
	})
}

// readLine 只解析类型与长度。单行内容只计字节，CR、LF 可以分属两个包。
func (d *decoder) readLine(b []byte) ([]byte, error) {
	end := bytes.IndexByte(b, '\n')
	part := b
	if end >= 0 {
		part = b[:end]
	}
	if len(part) > 0 {
		if d.lineBytes < len(d.line) {
			copy(d.line[d.lineBytes:], part)
		}
		d.lineBytes += len(part)
		d.cr = part[len(part)-1] == '\r'
	}
	var kind DataType
	switch d.line[0] {
	case '*':
		kind = Array
	case '$':
		kind = BulkStrings
	case ':':
		kind = Integers
	case '+':
		kind = SimpleStrings
	case '-':
		kind = Errors
	default:
		return nil, errInvalidBytes
	}
	if d.lineBytes > len(d.line) && (kind == Array || kind == BulkStrings) {
		return nil, errDecodeN
	}
	if end < 0 {
		return nil, nil
	}
	size := d.lineBytes - 2 // 去掉类型标记和 CR
	d.lineBytes = 0
	if size < 0 || !d.cr {
		return nil, errInvalidBytes
	}
	return b[end+1:], d.startElement(kind, size)
}

func (d *decoder) startElement(kind DataType, size int) error {
	first := d.kind == ""
	if first {
		d.kind = kind
	}
	if kind != BulkStrings {
		d.arg = 0
	}
	if kind == Array || kind == BulkStrings {
		n, err := strconv.Atoi(string(d.line[1 : 1+size]))
		if err != nil || n < -1 {
			return errDecodeN
		}
		switch {
		case kind == Array && n > 0:
			if n > math.MaxInt32-d.pending {
				return errDecodeN
			}
			d.pending += n
			if first && d.st.DstPort == uint16(d.serverPort) {
				d.arg = 1
			}
		case kind == BulkStrings && n >= 0:
			if n > 512<<20 {
				return errDecodeBulkString
			}
			d.bulkLeft = n + 2
			d.size += n
			return nil
		default:
			d.arg = 0
		}
	} else {
		d.size += size
	}
	d.pending--
	return nil
}

// readBulk 按长度跳过二进制内容，内容中的换行符不是分隔符。
func (d *decoder) readBulk(b []byte) ([]byte, error) {
	if d.bulkLeft > 2 {
		n := min(d.bulkLeft-2, len(b))
		if d.arg != 0 {
			d.nameLen += copy(d.name[d.nameLen:], b[:n])
		}
		b = b[n:]
		d.bulkLeft -= n
	}
	for len(b) > 0 && d.bulkLeft > 0 {
		if b[0] != "\r\n"[2-d.bulkLeft] {
			return nil, errDecodeBulkString
		}
		b = b[1:]
		d.bulkLeft--
	}
	if d.bulkLeft == 0 {
		if d.arg != 0 {
			d.readCommand()
		}
		d.pending--
	}
	return b, nil
}

func (d *decoder) readCommand() {
	name := d.name[:d.nameLen]
	d.nameLen = 0
	if d.arg == 1 {
		d.command = normalizeCommand(name)
		if d.command == "" && d.serverPort != 0 {
			// 未知命令也占据 Pipeline 的一个请求位置，不把参数当成命令。
			d.command = "UNKNOWN"
		}
		if len(subCommands[d.command]) > 0 {
			d.arg = 2
			return
		}
	} else if sub := normalizeSubCommand(d.command, name); sub != "" {
		d.command += " " + sub
	}
	d.arg = 0
}
