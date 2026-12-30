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

package protocol

import (
	"sync"
	"time"

	"github.com/pkg/errors"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/connstream"
	"github.com/packetd/packetd/internal/zerocopy"
	"github.com/packetd/packetd/protocol/role"
)

var ErrConnClosed = errors.New("connection closed")

type CreateConnPool func(opts common.Options) ConnPool

var poolFactory = map[socket.L7Proto]CreateConnPool{}

// Register 注册 ConnPool 实现函数
func Register(name socket.L7Proto, f CreateConnPool) {
	poolFactory[name] = f
}

// Get 获取 ConnPool 实现函数
func Get(name socket.L7Proto) (CreateConnPool, error) {
	f, ok := poolFactory[name]
	if !ok {
		return nil, errors.Errorf("connpool factory (%s) not found", name)
	}
	return f, nil
}

// CreateConnFunc 根据传入的 socket.Tuple 创建对应协议的 Conn
type CreateConnFunc func(st socket.Tuple, serverPort socket.Port) Conn

// ConnPool 定义了 ConnPool 应该实现的接口
//
// Pool 应该具备删除和创建链接的能力 同时执行 Clean 时应该释放链接持有的任何资源
type ConnPool interface {
	// L4Proto 返回链接 Layer Protocol 类型
	L4Proto() socket.L4Proto

	// Delete 删除一个链接
	Delete(st socket.Tuple)

	// GetOrCreate 获取或创建一个新链接
	GetOrCreate(st socket.Tuple, serverPort socket.Port) Conn

	// OnStats 触发 Stats 统计事件
	//
	// 读取即重置 counter 需要重新计数
	OnStats(f func(connstream.TupleStats))

	// ActiveConns 返回活跃的 Connection 数量
	ActiveConns() int

	// RemoveExpired 清理超过 duration 未收到任何数据包的 Conn
	//
	// 返回被删除的过期链接数量
	RemoveExpired(duration time.Duration) int

	// Clean 释放链接资源
	Clean()
}

// connPool 实现了通用的链接管理池 负责链接的创建和释放
//
// frozen 存储了已经标记为 Closed 状态的链接 用于正确处理链接销毁边界情况
//
// TCP 协议中 链接的结束需要有四次挥手的过程 如下图所示
//
//	           Client                           Server
//	           |                                |
//	           |          FIN (seq=x)           |
//	FIN_WAIT_1 | -----------------------------> |
//	           |                                | CLOSE_WAIT
//	           |         ACK (ack=x+1)          |
//	FIN_WAIT_2 | <----------------------------- |
//	           |                                |
//	           |          FIN (seq=y)           |
//	           | <----------------------------- | LAST_ACK
//	           |                                |
//	           |         ACK (ack=y+1)          |
//	 TIME_WAIT | -----------------------------> |
//	           |                                | CLOSED
//
// conn 在收到 FIN Flags 数据包的时候就已经标记为 Closed 即链接不可写
// 但实际上两端都会再收到对端的 ACK Flags 此时如果前面的 conn 已经被删除则会被
// 认为是新创建的 conn 从而造成链接泄漏 所以应该有一个 TTL 机制用户保障此段时间
// 内链接不会被错误地 `复用`
//
// 因此需要一个 frozen 机制 不同协议可能有不同的周期 frozen 为空则代表无需此机制
type connPool struct {
	l4Proto    socket.L4Proto
	createConn CreateConnFunc
	mut        sync.RWMutex
	conns      map[socket.Tuple]Conn
	frozen     *socket.TTLCache
}

func (cp *connPool) L4Proto() socket.L4Proto {
	return cp.l4Proto
}

// NewConnPool 创建并返回一个连接池
//
// createConn 由具体的应用层协议定制并传入
// 对于 socket 和 socket.Mirror 的操作要保证原子性
func NewConnPool(l4Proto socket.L4Proto, createConn CreateConnFunc, ttl *socket.TTLCache) ConnPool {
	return &connPool{
		l4Proto:    l4Proto,
		createConn: createConn,
		conns:      make(map[socket.Tuple]Conn),
		frozen:     ttl,
	}
}

// Delete 删除一个链接实例
func (cp *connPool) Delete(st socket.Tuple) {
	cp.delete(st, nil, time.Time{})
}

// DeleteForPacket 按关闭报文时间冻结四元组。迟到的清理不能删除已复用的新连接。
func DeleteForPacket(pool ConnPool, conn Conn, pkt socket.L4Packet) {
	if cp, ok := pool.(*connPool); ok {
		cp.delete(pkt.SocketTuple(), conn, pkt.ArrivedTime())
		return
	}
	pool.Delete(pkt.SocketTuple())
}

func (cp *connPool) delete(st socket.Tuple, expected Conn, at time.Time) {
	cp.mut.Lock()
	defer cp.mut.Unlock()

	conn := cp.getConnLocked(st)
	if conn == nil || expected != nil && conn != expected {
		return
	}

	cp.releaseLocked(st, conn)
	if cp.frozen != nil {
		cp.frozen.SetAt(st, at)
	}
}

func (cp *connPool) releaseLocked(st socket.Tuple, conn Conn) {
	// 只保存首次看到的方向，从任一方向都可以关闭连接。
	conn.Free()
	delete(cp.conns, st)
	delete(cp.conns, st.Mirror())
}

// ConnForPacket 根据报文查找或创建连接。
func ConnForPacket(pool ConnPool, pkt socket.L4Packet, serverPort socket.Port) Conn {
	if tcp, ok := pkt.(*socket.TCPSegment); ok {
		if cp, ok := pool.(*connPool); ok {
			return cp.getOrCreate(tcp.Tuple, serverPort, tcp)
		}
	}
	return pool.GetOrCreate(pkt.SocketTuple(), serverPort)
}

// GetOrCreate 获取或者创建一个新链接
func (cp *connPool) GetOrCreate(st socket.Tuple, serverPort socket.Port) Conn {
	return cp.getOrCreate(st, serverPort, nil)
}

func (cp *connPool) getOrCreate(st socket.Tuple, serverPort socket.Port, tcp *socket.TCPSegment) Conn {
	handshake := tcp != nil && tcp.SYN
	if !handshake {
		cp.mut.RLock()
		conn := cp.getConnLocked(st)
		cp.mut.RUnlock()
		// 不为孤立的 ACK、FIN 或 RST 新建连接。
		if conn != nil || tcp != nil && len(tcp.Payload) == 0 {
			return conn
		}
	}
	cp.mut.Lock()
	defer cp.mut.Unlock()

	if conn := cp.getConnLocked(st); conn != nil {
		if !handshake || !conn.IsClosed() {
			return conn
		}
		// 新 SYN 可能先于旧连接的统计与清理到达。
		cp.releaseLocked(st, conn)
	}
	if cp.conns == nil {
		return nil
	}
	if cp.frozen != nil && !handshake {
		var at time.Time
		if tcp != nil {
			at = tcp.Time
		}
		if cp.frozen.HasAt(st, at) || cp.frozen.HasAt(st.Mirror(), at) {
			return nil
		}
	}
	conn := cp.createConn(st, serverPort)
	cp.conns[st] = conn
	return conn
}

// OnStats 触发 Stats 统计事件
func (cp *connPool) OnStats(f func(connstream.TupleStats)) {
	cp.mut.RLock()
	defer cp.mut.RUnlock()

	for _, conn := range cp.conns {
		stats := conn.Stats()
		for i := 0; i < len(stats); i++ {
			f(stats[i])
		}
	}
}

// Clean 清理资源 调用后请勿再次使用
func (cp *connPool) Clean() {
	cp.mut.Lock()
	defer cp.mut.Unlock()
	if cp.conns == nil {
		return
	}
	if cp.frozen != nil {
		cp.frozen.Close()
	}
	for _, conn := range cp.conns {
		conn.Free()
	}
	cp.conns = nil
}

// ActiveConns 返回活跃的 Connection 数量
func (cp *connPool) ActiveConns() int {
	cp.mut.RLock()
	defer cp.mut.RUnlock()
	return len(cp.conns)
}

// RemoveExpired 清理超过 duration 时间未有任何活跃数据包的 Conn
func (cp *connPool) RemoveExpired(duration time.Duration) int {
	cp.mut.Lock()
	defer cp.mut.Unlock()

	var total int
	now := time.Now()
	for st, conn := range cp.conns {
		if conn.ActiveAt().Add(duration).Before(now) {
			conn.Free()
			delete(cp.conns, st)
			total++
		}
	}

	return total
}

func (cp *connPool) getConnLocked(st socket.Tuple) Conn {
	if conn, ok := cp.conns[st]; ok {
		return conn
	}
	if conn, ok := cp.conns[st.Mirror()]; ok {
		return conn
	}
	return nil
}

type (
	// CreateRoundTripFunc 根据传入的 *role.Pair 对象创建 Data 实例
	CreateRoundTripFunc func(pair *role.Pair) socket.RoundTrip

	// CreateDecoderFunc 根据 socket.Tuple 以及 serverPort 创建 Decoder 实例
	CreateDecoderFunc func(st socket.Tuple, serverPort socket.Port) Decoder

	// CreateMatcherFunc 创建 role.Matcher 实例
	CreateMatcherFunc func() role.Matcher
)

// NewL7TCPConnPool 创建基于 TCP 协议的 Layer7 连接池
//
// 默认注册 2*MSL 的 TTL 缓存
func NewL7TCPConnPool(createMatcher CreateMatcherFunc, createRoundTrip CreateRoundTripFunc, createDecoder CreateDecoderFunc) ConnPool {
	return NewConnPool(
		socket.L4ProtoTCP,
		func(st socket.Tuple, serverPort socket.Port) Conn {
			matcher := createMatcher()
			return NewL7Conn(
				connstream.NewConn(st, connstream.NewTCPStream),
				serverPort,
				matcher,
				createRoundTrip,
				createDecoder,
			)
		},
		socket.NewTTLCache(socket.TCPMsl*2),
	)
}

// NewL7UDPConnPool 创建基于 UDP 协议的 Layer7 连接池
//
// 无需提供 TLL 缓存
func NewL7UDPConnPool(createMatcher CreateMatcherFunc, createRoundTrip CreateRoundTripFunc, createDecoder CreateDecoderFunc) ConnPool {
	return NewConnPool(
		socket.L4ProtoUDP,
		func(st socket.Tuple, serverPort socket.Port) Conn {
			matcher := createMatcher()
			return NewL7Conn(
				connstream.NewConn(st, connstream.NewUDPStream),
				serverPort,
				matcher,
				createRoundTrip,
				createDecoder,
			)
		},
		nil,
	)
}

type socketDecoder struct {
	st socket.Tuple
	d  Decoder
}

// L7TCPConn 基于 Layer4 协议的 Layer7 连接
//
// conn 内置 connstream.Conn 且根据传入的 CreateDecoderFunc 注册解析函数
type L7TCPConn struct {
	// 按连接串行处理和交付数据包，等待下游时不占用状态锁。
	packets sync.Mutex
	ready   []socket.RoundTrip

	mut        sync.Mutex
	conn       *connstream.Conn
	serverPort socket.Port
	matcher    role.Matcher

	l, r *socketDecoder

	released bool // 与解码器的创建、使用和释放一起由 mut 保护

	createRoundTrip CreateRoundTripFunc
	createDecoder   CreateDecoderFunc
}

// NewL7Conn 创建并返回链接实例
func NewL7Conn(conn *connstream.Conn, serverPort socket.Port, matcher role.Matcher, createRoundTrip CreateRoundTripFunc, createDecoder CreateDecoderFunc) *L7TCPConn {
	return &L7TCPConn{
		conn:            conn,
		serverPort:      serverPort,
		matcher:         matcher,
		createDecoder:   createDecoder,
		createRoundTrip: createRoundTrip,
	}
}

// IsClosed 判断链接是否已经关闭
func (c *L7TCPConn) IsClosed() bool {
	c.mut.Lock()
	defer c.mut.Unlock()
	return c.conn.IsClosed()
}

// Free 释放资源
func (c *L7TCPConn) Free() {
	c.mut.Lock()
	defer c.mut.Unlock()
	if c.released {
		return
	}
	c.released = true
	if c.l != nil && c.l.d != nil {
		c.l.d.Free()
	}
	if c.r != nil && c.r.d != nil {
		c.r.d.Free()
	}
}

func (c *L7TCPConn) ActiveAt() time.Time {
	c.mut.Lock()
	defer c.mut.Unlock()
	return c.conn.ActiveAt()
}

func (c *L7TCPConn) Stats() []connstream.TupleStats {
	c.mut.Lock()
	defer c.mut.Unlock()
	return c.conn.Stats()
}

// OnL4Packet 处理 L4 数据包
func (c *L7TCPConn) OnL4Packet(pkt socket.L4Packet, ch chan<- socket.RoundTrip) error {
	c.packets.Lock()
	defer c.packets.Unlock()
	err := c.decodePacket(pkt)
	for i, rt := range c.ready {
		ch <- rt
		c.ready[i] = nil
	}
	// 常见的单次配对复用槽位，避免多路复用峰值常驻连接。
	if cap(c.ready) > 1 {
		c.ready = nil
	} else {
		c.ready = c.ready[:0]
	}
	return err
}

func (c *L7TCPConn) decodePacket(pkt socket.L4Packet) error {
	c.mut.Lock()
	defer c.mut.Unlock()
	if c.released {
		return nil
	}

	d := c.getDecoder(pkt.SocketTuple())
	err := c.conn.Write(pkt, func(r zerocopy.Reader) {
		objs, err := d.Decode(r, pkt.ArrivedTime())
		if err != nil {
			return
		}

		for i := 0; i < len(objs); i++ {
			obj := objs[i]
			if obj == nil {
				continue
			}

			pair := c.matcher.Match(obj)
			if pair == nil {
				continue
			}

			roundTrip := c.createRoundTrip(pair)
			if !roundTrip.Validate() {
				continue
			}
			c.ready = append(c.ready, roundTrip)
		}
	})

	if errors.Is(err, connstream.ErrClosed) {
		return ErrConnClosed
	}
	return err
}

// getDecoder 匹配 Decoder
//
// 从 l->r 顺序匹配 会比 Map 更高效
func (c *L7TCPConn) getDecoder(st socket.Tuple) Decoder {
	if c.l != nil && c.l.st == st {
		return c.l.d
	}
	if c.r != nil && c.r.st == st {
		return c.r.d
	}

	if c.l != nil && c.r != nil {
		return nil
	}
	d := c.createDecoder(st, c.serverPort)
	// Some protocols need the connection's request state to frame a reply
	// or to cancel a stream. Both directions run under the same lock.
	if aware, ok := d.(interface{ BindMatcher(role.Matcher) }); ok {
		aware.BindMatcher(c.matcher)
	}
	s := &socketDecoder{st: st, d: d}
	if c.l == nil {
		c.l = s
	} else {
		c.r = s
	}
	return d
}
