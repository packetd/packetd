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

package connstream

import (
	"sync/atomic"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/zerocopy"
)

/*
* TCP Layout
 0                   1                   2                   3
 0 1 2 3 4 5 6 7 8 9 0 1 2 3 4 5 6 7 8 9 0 1 2 3 4 5 6 7 8 9 0 1
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|          Source Port (2)      |       Destination Port (2)    |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|                        Sequence Number (4)                   |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|                    Acknowledgment Number (4)                  |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|  Data |           |U|A|P|R|S|F|                               |
|Offset | Reserved  |R|C|S|S|Y|I|            Window (2)         |
|  (4)  |   (6)     |G|K|H|T|N|N|                               |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|           Checksum (2)        |         Urgent Pointer (2)    |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|                    Options (var, 0-40)        |    Padding    |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
|                             Data (var)                        |
+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+-+
*/

type tcpStream struct {
	st      socket.Tuple // 使用 st 作为 Stream 的唯一标识
	seen    bool
	lastAck uint32          // 虚拟的数据流最后一次 ack 序号
	zb      zerocopy.Buffer // chunk 分批写入
	closed  atomic.Bool     // 链接是否结束态标识
	stats   Stats
}

// NewTCPStream 根据 socket.Tuple 创建 TCPStream 实例
func NewTCPStream(st socket.Tuple) Stream {
	stream := &tcpStream{
		st: st,
		zb: zerocopy.NewBuffer(nil),
	}
	return stream
}

func (s *tcpStream) SocketTuple() socket.Tuple {
	return s.st
}

func (s *tcpStream) IsClosed() bool {
	return s.closed.Load()
}

func (s *tcpStream) Stats() Stats {
	stats := s.stats
	s.stats = Stats{}

	stats.Proto = socket.L4ProtoTCP
	return stats
}

func (s *tcpStream) Write(pkt socket.L4Packet, decodeFunc DecodeFunc) error {
	seg, ok := pkt.(*socket.TCPSegment)
	if !ok {
		return nil
	}

	// 已经关闭的数据流不允许再写入
	if s.closed.Load() {
		return ErrClosed
	}
	s.stats.ReceivedPackets++

	if seg.RST {
		s.closed.Store(true)
		return ErrClosed
	}
	if seg.FIN {
		// FIN 之前仍可携带本方向的最后一段数据。
		s.closed.Store(true)
	}

	payload := seg.Payload
	if len(payload) == 0 {
		return nil
	}
	s.stats.ReceivedBytes += uint64(len(payload))
	seq := seg.Seq
	if seg.SYN {
		// TCP Fast Open 的 SYN 自身先占用一个序号。
		seq++
	}
	// 在 32 位序号空间作差。相邻序号的有符号距离可跨过 0，
	// 首段的任意初始序号不能和未初始化的 lastAck 作比较。
	end := seq + uint32(len(payload))
	if overlap := int32(s.lastAck - seq); s.seen && overlap > 0 {
		if int(overlap) >= len(payload) {
			s.stats.SkippedPackets++
			return nil
		}
		payload = payload[overlap:]
	}
	s.zb.Write(payload)
	if decodeFunc != nil {
		decodeFunc(s.zb)
	}
	s.lastAck = end
	s.seen = true
	return nil
}
