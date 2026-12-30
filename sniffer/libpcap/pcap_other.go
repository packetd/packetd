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

//go:build !linux

package libpcap

import (
	"fmt"
	"net"
	"regexp"
	"time"

	"github.com/gopacket/gopacket/pcap"
	"github.com/pkg/errors"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/logger"
	"github.com/packetd/packetd/sniffer"
)

type handler struct {
	name string
	pcapReader
}

// 非 Linux 系统仅在启动时确定网卡列表。
func (ps *pcapSniffer) makeHandlers() error {
	conf := ps.conf.Load()
	ifaces, err := filterInterfaces(conf.Ifaces)
	if err != nil {
		return err
	}

	bpfFilter, err := conf.Protocols.CompileBPFFilter()
	if err != nil {
		return err
	}

	if len(conf.File) > 0 {
		tp, err := makeFileHandle(conf.File, bpfFilter)
		if err != nil {
			return err
		}
		ps.handlers = append(ps.handlers, &handler{
			name:       fmt.Sprintf("pcap.file: %s", conf.File),
			pcapReader: pcapReader{handle: tp},
		})
		logger.Infof("sniffer add pcap file (%s)", conf.File)
		return nil
	}

	for _, iface := range ifaces {
		tp, err := ps.getHandle(iface.Name, bpfFilter)
		if err != nil {
			logger.Errorf("make iface (%s) *TPPacket failed: %v", iface.Name, err)
			continue
		}

		ps.handlers = append(ps.handlers, &handler{
			name:       fmt.Sprintf("pcap.device: %s", iface.Name),
			pcapReader: pcapReader{handle: tp},
		})
		logger.Infof("sniffer add device (%s), address=%v", iface.Name, ifaceAddress(iface))
	}

	if len(ps.handlers) == 0 {
		return errors.New("no available devices found")
	}
	return nil
}

func (ps *pcapSniffer) getHandle(device, bpfFilter string) (*pcap.Handle, error) {
	handle, err := pcap.OpenLive(device, socket.MaxIPV6PacketSize, !ps.conf.Load().NoPromisc, 10*time.Millisecond)
	if err != nil {
		return nil, err
	}

	if bpfFilter != "" {
		if err := handle.SetBPFFilter(bpfFilter); err != nil {
			handle.Close()
			return nil, errors.Wrapf(err, "set bpf-filter (%s) failed", bpfFilter)
		}
	}
	return handle, nil
}

func (ps *pcapSniffer) listen(ph *handler) {
	ps.readPCAP(ph.name, &ph.pcapReader)
}

func (ps *pcapSniffer) Stats() []sniffer.Stats {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.ctx.Err() != nil {
		return nil
	}
	lst := make([]sniffer.Stats, 0, len(ps.handlers))
	for _, ph := range ps.handlers {
		ph.mu.Lock()
		stats, err := ph.handle.Stats()
		ph.mu.Unlock()
		if err != nil {
			continue
		}
		lst = append(lst, sniffer.Stats{
			Name:    ph.name,
			Packets: uint(stats.PacketsReceived),
			Drops:   uint(stats.PacketsDropped),
		})
	}
	return lst
}

func (ps *pcapSniffer) closeHandlers() {
	ps.wg.Wait()
	for _, h := range ps.handlers {
		h.handle.Close()
	}
}

// filterInterfaces 过滤指定网卡
//
// 同一块网卡可能同时包含多个 IP 地址 v4/v6 所以这里只做初步筛选 允许筛除只含 ipv6 地址的网卡
func filterInterfaces(pattern string) ([]net.Interface, error) {
	var all bool
	if pattern == "" || pattern == "any" {
		all = true // 代表监听所有网卡
	}

	var matched []net.Interface
	r, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}

	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	for _, iface := range ifaces {
		if r.MatchString(iface.Name) || all {
			addrs, err := iface.Addrs()
			if err != nil || len(addrs) == 0 {
				continue
			}
			matched = append(matched, iface)
		}
	}
	return matched, nil
}
