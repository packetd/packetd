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

package controller

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/go-multierror"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/connstream"
	"github.com/packetd/packetd/protocol"
)

// portPools 记录了端口与协议池的映射关系
type portPools struct {
	reload sync.Mutex
	closed bool
	table  atomic.Pointer[portTable]
}

// 路由和协议池必须来自同一版本，发布后不再修改。
type portTable struct {
	tcp, udp map[socket.Port]*portRules
	pools    map[socket.L7Proto]protocol.ConnPool
}

type portRules struct {
	wildcard *protocolRoute
	hosts    map[socket.IPV]*protocolRoute
}

type protocolRoute struct {
	proto socket.L7Proto
	pool  protocol.ConnPool
}

func (pt *portTable) routes(l4 socket.L4Proto) map[socket.Port]*portRules {
	switch l4 {
	case socket.L4ProtoTCP:
		return pt.tcp
	case socket.L4ProtoUDP:
		return pt.udp
	default:
		return nil
	}
}

func (pt *portTable) bind(rule socket.L7Ports) error {
	target := &protocolRoute{proto: rule.Proto, pool: pt.pools[rule.Proto]}
	l4 := target.pool.L4Proto()
	ports := pt.routes(l4)
	if ports == nil {
		return fmt.Errorf("unsupported transport %q", l4)
	}
	var host socket.IPV
	if rule.Host != "" {
		address := net.ParseIP(rule.Host)
		if address == nil {
			return fmt.Errorf("unresolved protocol host %q", rule.Host)
		}
		if v4 := address.To4(); v4 != nil {
			host = socket.ToIPV4(v4)
		} else {
			host = socket.ToIPV6(address)
		}
	}
	for _, port := range rule.Ports {
		routes := ports[port]
		if routes == nil {
			routes = &portRules{}
			ports[port] = routes
		}
		if old := routes.add(host, rule.Host == "", target); old != nil && old.proto != rule.Proto {
			return fmt.Errorf("conflicting protocol rules for %s port %d: %s and %s", l4, port, old.proto, rule.Proto)
		}
	}
	return nil
}

// add 返回与新规则重叠的已有目标。同一协议的重复规则可以共存。
func (r *portRules) add(host socket.IPV, wildcard bool, target *protocolRoute) *protocolRoute {
	if r.wildcard != nil {
		return r.wildcard
	}
	if wildcard {
		for _, old := range r.hosts {
			if old.proto != target.proto {
				return old
			}
		}
		r.wildcard = target
		r.hosts = nil
		return nil
	}
	if old := r.hosts[host]; old != nil {
		return old
	}
	if r.hosts == nil {
		r.hosts = make(map[socket.IPV]*protocolRoute)
	}
	r.hosts[host] = target
	return nil
}

func newPortPools(l7ports []socket.L7Ports, decoderConfig DecoderConfig) (*portPools, error) {
	pps := &portPools{}
	pps.table.Store(&portTable{})
	if err := pps.Reload(l7ports, decoderConfig); err != nil {
		return nil, err
	}
	return pps, nil
}

func (pps *portPools) Reload(l7ports []socket.L7Ports, decoderConfig DecoderConfig) error {
	return pps.reloadWith(l7ports, decoderConfig, nil)
}

// 先验证新表，过滤器更新成功后再发布。失败时只释放本次创建的池。
func (pps *portPools) reloadWith(l7ports []socket.L7Ports, decoderConfig DecoderConfig, apply func() error) error {
	pps.reload.Lock()
	defer pps.reload.Unlock()
	if pps.closed {
		return context.Canceled
	}
	prev := pps.table.Load()
	next := &portTable{
		tcp:   make(map[socket.Port]*portRules),
		udp:   make(map[socket.Port]*portRules),
		pools: make(map[socket.L7Proto]protocol.ConnPool),
	}
	var errs error
	for _, pp := range l7ports {
		if len(pp.Ports) == 0 {
			continue
		}
		if next.pools[pp.Proto] == nil {
			pool := prev.pools[pp.Proto]
			if pool == nil {
				create, err := protocol.Get(pp.Proto)
				if err != nil {
					errs = multierror.Append(errs, err)
					continue
				}
				pool = create(decoderConfig.Get(string(pp.Proto)))
			}
			next.pools[pp.Proto] = pool
		}
		if err := next.bind(pp); err != nil {
			errs = multierror.Append(errs, err)
		}
	}
	if errs == nil && apply != nil {
		errs = apply()
	}
	if errs != nil {
		next.cleanRemoved(prev)
		return errs
	}
	pps.table.Store(next)
	prev.cleanRemoved(next)
	return nil
}

func (pps *portPools) Close() {
	pps.reload.Lock()
	defer pps.reload.Unlock()
	pps.closed = true
	empty := &portTable{}
	prev := pps.table.Swap(empty)
	prev.cleanRemoved(empty)
}

func (pt *portTable) cleanRemoved(keep *portTable) {
	for proto, pool := range pt.pools {
		if keep.pools[proto] == nil {
			pool.Clean()
		}
	}
}

func (r *portRules) match(endpoint, peer socket.IPV) *protocolRoute {
	if r == nil {
		return nil
	}
	if r.wildcard != nil {
		return r.wildcard
	}
	// BPF 的 host 可匹配任意一端，优先匹配配置端口所在端。
	if target := r.hosts[endpoint]; target != nil {
		return target
	}
	return r.hosts[peer]
}

func (pps *portPools) DecideProto(pkt socket.L4Packet) (socket.Port, protocol.ConnPool) {
	table := pps.table.Load()
	ports := table.routes(pkt.Proto())
	st := pkt.SocketTuple()
	if route := ports[st.SrcPort].match(st.SrcIP, st.DstIP); route != nil {
		return st.SrcPort, route.pool
	}
	if route := ports[st.DstPort].match(st.DstIP, st.SrcIP); route != nil {
		return st.DstPort, route.pool
	}
	return 0, nil
}

func (pps *portPools) RangePoolStats(f func(stats connstream.TupleStats)) {
	for _, pool := range pps.table.Load().pools {
		pool.OnStats(f)
	}
}

func (pps *portPools) RemoveExpired(duration time.Duration) map[socket.L4Proto]int {
	stats := make(map[socket.L4Proto]int)
	for _, pool := range pps.table.Load().pools {
		n := pool.RemoveExpired(duration)
		stats[pool.L4Proto()] += n
	}
	return stats
}

func (pps *portPools) ActivePoolConns() map[socket.L4Proto]int {
	stats := make(map[socket.L4Proto]int)
	for _, pool := range pps.table.Load().pools {
		stats[pool.L4Proto()] += pool.ActiveConns()
	}
	return stats
}
