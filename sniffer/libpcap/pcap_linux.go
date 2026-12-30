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

package libpcap

import (
	"fmt"
	"net"
	"regexp"

	"github.com/gopacket/gopacket/afpacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcap"
	"github.com/pkg/errors"
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/logger"
	"github.com/packetd/packetd/sniffer"
)

type handler struct {
	name           string
	filterLoopback bool
	handle         *afpacket.TPacket
	pfile          *pcapReader
}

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
			name:  fmt.Sprintf("pcap.file: %s", conf.File),
			pfile: &pcapReader{handle: tp},
		})
		logger.Infof("sniffer add pcap file (%s)", conf.File)
		return nil
	}

	for _, iface := range ifaces {
		tp, err := ps.getTpacket(iface.Name)
		if err != nil {
			logger.Errorf("make iface (%s) *afpacket failed: %v", iface.Name, err)
			continue
		}

		h := &handler{handle: tp, name: iface.Name, filterLoopback: iface.Flags&net.FlagLoopback != 0 || iface.Name == deviceAny}
		if bpfFilter != "" || h.filterLoopback {
			if err := h.setFilter(bpfFilter); err != nil {
				tp.Close()
				return errors.Wrapf(err, "set bpf-filter (%s) failed", bpfFilter)
			}
		}
		ps.handlers = append(ps.handlers, h)
		logger.Infof("sniffer add device (%s), address=%v", iface.Name, ifaceAddress(iface))
	}

	if len(ps.handlers) == 0 {
		return errors.New("no available devices found")
	}
	return nil
}

// verifyBlockNum 验证 blockNum 的合法性
//
// blockNum 仅能为 defaultBlockNum 的整数倍
func verifyBlockNum(n, def int) int {
	// 最小值为 defaultBlockNum
	if n < def {
		return def
	}

	// 非整数倍使用默认值
	if n%def != 0 {
		return def
	}

	const maxBlockSize = 1024
	if n > maxBlockSize {
		return maxBlockSize
	}
	return n
}

func (ps *pcapSniffer) getTpacket(device string) (*afpacket.TPacket, error) {
	blockNumOpt := afpacket.OptNumBlocks(verifyBlockNum(ps.conf.Load().BlockNum, defaultBlockNum))
	pollTimeout := afpacket.OptPollTimeout(defaultPollTimeout)

	if device == deviceAny {
		return afpacket.NewTPacket(blockNumOpt, pollTimeout)
	}
	return afpacket.NewTPacket(afpacket.OptInterface(device), blockNumOpt, pollTimeout)
}

func (h *handler) setFilter(filter string) error {
	if h.pfile != nil {
		return h.pfile.setFilter(filter)
	}
	code, err := compileFilter(filter, h.filterLoopback)
	if err != nil {
		return err
	}
	return h.handle.SetBPF(code)
}

func compileFilter(filter string, filterLoopback bool) ([]bpf.RawInstruction, error) {
	pcapBPF, err := pcap.CompileBPFFilter(layers.LinkTypeEthernet, socket.MaxIPV6PacketSize, filter)
	if err != nil {
		return nil, err
	}
	var code []bpf.RawInstruction
	if filterLoopback {
		// any 同时包含回环和真实设备，只过滤回环接口上的出站副本。
		code, err = bpf.Assemble([]bpf.Instruction{
			bpf.LoadExtension{Num: bpf.ExtLinkLayerType},
			bpf.JumpIf{Cond: bpf.JumpEqual, Val: unix.ARPHRD_LOOPBACK, SkipFalse: 3},
			bpf.LoadExtension{Num: bpf.ExtType},
			bpf.JumpIf{Cond: bpf.JumpEqual, Val: unix.PACKET_OUTGOING, SkipFalse: 1},
			bpf.RetConstant{Val: 0},
		})
		if err != nil {
			return nil, err
		}
	}
	for _, ins := range pcapBPF {
		code = append(code, bpf.RawInstruction{Op: ins.Code, Jt: ins.Jt, Jf: ins.Jf, K: ins.K})
	}
	return code, nil
}

func (ps *pcapSniffer) listen(ph *handler) {
	if ph.pfile != nil {
		ps.readPCAP(ph.name, ph.pfile)
		return
	}

	ps.listenAfPacket(ph)
}

func (ps *pcapSniffer) listenAfPacket(ph *handler) {
	defer ps.wg.Done()

	for {
		select {
		case <-ps.ctx.Done():
			logger.Infof("pcap handle (%s) closed", ph.name)
			return

		default:
			pkt, ci, err := ph.handle.ZeroCopyReadPacketData()
			if err != nil {
				if errors.Is(err, pcap.NextErrorNotActivated) {
					logger.Warnf("iface (%s) not active: %v", ph.name, err)
					return
				}
				continue
			}
			ps.parsePacket(pkt, ci.Timestamp)
		}
	}
}

func (ps *pcapSniffer) Stats() []sniffer.Stats {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.ctx.Err() != nil {
		return nil
	}
	lst := make([]sniffer.Stats, 0, len(ps.handlers))
	for _, ph := range ps.handlers {
		if ph.pfile != nil {
			continue
		}
		_, stats, err := ph.handle.SocketStats()
		if err != nil {
			continue
		}
		lst = append(lst, sniffer.Stats{
			Name:    ph.name,
			Packets: stats.Packets(),
			Drops:   stats.Drops(),
		})
	}
	return lst
}

func (ps *pcapSniffer) closeHandlers() {
	ps.wg.Wait()
	for _, h := range ps.handlers {
		if h.pfile != nil {
			h.pfile.handle.Close()
		} else {
			h.handle.Close()
		}
	}
}

// filterInterfaces 过滤指定网卡
func filterInterfaces(pattern string) ([]net.Interface, error) {
	if pattern == "any" {
		return []net.Interface{{Name: "any"}}, nil
	}
	if pattern == "" {
		pattern = ".*"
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
		if r.MatchString(iface.Name) {
			addrs, err := iface.Addrs()
			if err != nil || len(addrs) == 0 {
				continue
			}
			matched = append(matched, iface)
		}
	}
	return matched, nil
}
