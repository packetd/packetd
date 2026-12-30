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
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/go-multierror"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/connstream"
	"github.com/packetd/packetd/protocol"
)

// portPools 记录了端口与协议池的映射关系
//
// 可通过 Reload 重新加载配置 pps 会对比新旧配置进行更新
type portPools struct {
	reload sync.Mutex
	closed bool
	table  atomic.Pointer[portTable]
}

// 端口和协议池必须来自同一版本，发布后不再修改两个 map。
type portTable struct {
	ports map[socket.Port]socket.L7Proto
	pools map[socket.L7Proto]protocol.ConnPool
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
	pps.reload.Lock()
	defer pps.reload.Unlock()
	if pps.closed {
		return context.Canceled
	}

	prev := pps.table.Load()
	next := &portTable{
		ports: make(map[socket.Port]socket.L7Proto),
		pools: make(map[socket.L7Proto]protocol.ConnPool),
	}
	var errs error
	for _, pp := range l7ports {
		if len(pp.Ports) == 0 {
			continue
		}
		for _, port := range pp.Ports {
			next.ports[port] = pp.Proto
		}
		if next.pools[pp.Proto] != nil {
			continue
		}
		if pool := prev.pools[pp.Proto]; pool != nil {
			next.pools[pp.Proto] = pool
			continue
		}
		create, err := protocol.Get(pp.Proto)
		if err != nil {
			errs = multierror.Append(errs, err)
			continue
		}
		next.pools[pp.Proto] = create(decoderConfig.Get(string(pp.Proto)))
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

func (pps *portPools) DecideProto(st socket.Tuple) (socket.Port, protocol.ConnPool) {
	table := pps.table.Load()
	if p, ok := table.ports[st.SrcPort]; ok {
		return st.SrcPort, table.pools[p]
	}
	if p, ok := table.ports[st.DstPort]; ok {
		return st.DstPort, table.pools[p]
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
