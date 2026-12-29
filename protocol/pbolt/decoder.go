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

package pbolt

import (
	"encoding/binary"
	"hash/crc32"
	"io"
	"time"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/zerocopy"
	"github.com/packetd/packetd/protocol/internal/rpcstats"
	"github.com/packetd/packetd/protocol/role"
)

const (
	maxFrame = 64 << 20
	maxScan  = 64 << 10
)

var be = binary.BigEndian

// Each TCP direction owns a decoder. Only the fixed header, request KV
// section and checksum can survive a Decode call; payloads are never retained.
type decoder struct {
	captureTraceID bool
	source         socket.TupleRaw
	response       bool
	skipped        int
	fixed          [24]byte
	n              int
	start          time.Time
	frame          *frame
}

type frame struct {
	msg                             Message
	timeout                         uint32
	status                          uint16
	ignore                          bool
	classLeft, headerLeft, bodyLeft int
	header                          []byte
	checked                         bool
	crc                             uint32
	tail                            [4]byte
	tailLen                         int
}

func (d *decoder) Free() { *d = decoder{} }

func (d *decoder) Decode(r zerocopy.Reader, t time.Time) ([]*role.Object, error) {
	var out []*role.Object
	for d.skipped < maxScan {
		b, err := r.Read(64 << 10)
		if len(b) == 0 && err == nil {
			break
		}
		for len(b) > 0 && d.skipped < maxScan {
			if d.frame == nil {
				b = d.readFixed(b, t)
				if d.frame == nil {
					continue
				}
			}
			var done bool
			b, done = d.frame.consume(b)
			if !done {
				continue
			}
			if obj := d.frame.object(d.response, t, d.captureTraceID); obj != nil {
				out = append(out, obj)
			}
			d.frame = nil
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// Search for a plausible command after a mid-stream capture or a broken
// header. Never scan inside a frame whose lengths have already been accepted.
func (d *decoder) readFixed(b []byte, t time.Time) []byte {
	if d.n == 0 {
		d.start = t
		d.fixed[0] = b[0]
		d.n = 1
		b = b[1:]
	}
	size := 22
	if d.response {
		size = 20
	}
	if d.fixed[0] == 2 {
		size += 2
	}
	if d.fixed[0] != 1 && d.fixed[0] != 2 {
		d.discard(t)
		return b
	}
	// Check the command before trusting any length from the wire.
	prefix := int(d.fixed[0]) + 3
	if d.n < prefix {
		n := copy(d.fixed[d.n:prefix], b)
		d.n += n
		b = b[n:]
		if d.n < prefix {
			return b
		}
	}
	if !d.validCommand(d.fixed[prefix-3], be.Uint16(d.fixed[prefix-2:])) {
		d.discard(t)
		return b
	}
	if d.n < size {
		n := copy(d.fixed[d.n:size], b)
		d.n += n
		b = b[n:]
		if d.n < size {
			return b
		}
	}
	d.frame = d.parseFixed(d.fixed[:size])
	// Do not reinterpret a rejected V2 header as a shifted V1 frame.
	d.n = 0
	if d.frame == nil {
		rpcstats.DecodeError(socket.L7ProtoBolt)
		d.skipped += size
	} else {
		d.skipped = 0
	}
	return b
}

func (d *decoder) discard(t time.Time) {
	d.skipped++
	d.n = copy(d.fixed[:], d.fixed[1:d.n])
	d.start = t
}

func (d *decoder) validCommand(typ byte, cmd uint16) bool {
	if d.response {
		return typ == 0 && (cmd == 0 || cmd == 2)
	}
	return (typ == 1 || typ == 2) && (cmd == 0 || cmd == 1)
}

func (d *decoder) parseFixed(h []byte) *frame {
	version := h[0]
	// V2 inserts a protocol version before type and a switch after codec.
	off := int(version)
	typ, cmd := h[off], be.Uint16(h[off+1:])
	lengths := h[len(h)-8:]
	class, header, body := be.Uint16(lengths), be.Uint16(lengths[2:]), be.Uint32(lengths[4:])
	checked := version == 2 && h[11]&1 != 0
	total := uint64(len(h)) + uint64(class) + uint64(header) + uint64(body)
	if checked {
		total += 4
	}
	if total > maxFrame {
		return nil
	}
	f := &frame{
		msg: Message{
			Version: version, RequestID: be.Uint32(h[off+4:]), Codec: h[off+8],
			Host: d.source.SrcIP, Port: d.source.SrcPort, Size: body, Time: d.start,
		},
		ignore:     cmd == 0 || typ == 2,
		classLeft:  int(class),
		headerLeft: int(header),
		bodyLeft:   int(body),
		checked:    checked,
	}
	if checked {
		f.crc = crc32.ChecksumIEEE(h)
	}
	if d.response {
		f.status = be.Uint16(h[len(h)-10:])
	} else {
		f.timeout = be.Uint32(h[len(h)-12:])
		if !f.ignore && header > 0 {
			f.header = make([]byte, 0, header)
		}
	}
	return f
}

func (f *frame) consume(b []byte) ([]byte, bool) {
	data := b
	n := min(len(b), f.classLeft)
	f.classLeft -= n
	b = b[n:]
	n = min(len(b), f.headerLeft)
	if f.header != nil {
		f.header = append(f.header, b[:n]...)
	}
	f.headerLeft -= n
	b = b[n:]
	n = min(len(b), f.bodyLeft)
	f.bodyLeft -= n
	b = b[n:]
	if f.checked {
		f.crc = crc32.Update(f.crc, crc32.IEEETable, data[:len(data)-len(b)])
	}
	if f.classLeft+f.headerLeft+f.bodyLeft > 0 {
		return b, false
	}
	if f.checked {
		n = copy(f.tail[f.tailLen:], b)
		f.tailLen += n
		b = b[n:]
		if f.tailLen < 4 {
			return b, false
		}
		if be.Uint32(f.tail[:]) != f.crc {
			rpcstats.DecodeError(socket.L7ProtoBolt)
			f.ignore = true
		}
	}
	return b, true
}

func (f *frame) object(response bool, t time.Time, capture bool) *role.Object {
	if f.ignore {
		return nil
	}
	if response {
		f.msg.Time = t
		return role.NewResponseObject(&Response{Message: f.msg, Status: f.status, BusinessStatus: "unknown"})
	}
	service, method, traceID, ok := metadata(f.header, capture)
	if !ok {
		rpcstats.DecodeError(socket.L7ProtoBolt)
		return nil
	}
	return role.NewRequestObject(&Request{SofaTraceID: traceID, Message: f.msg, Timeout: f.timeout, Service: service, Method: method})
}
