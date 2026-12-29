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
	"context"
	"fmt"
	"net"
	"regexp"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gopacket/gopacket"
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

func init() {
	sniffer.Register(New, Name, "")
}

type handler struct {
	name     string
	loopback bool
	handle   *afpacket.TPacket
	pfile    *pcap.Handle
}

type pcapSniffer struct {
	ctx        context.Context
	cancel     context.CancelFunc
	conf       *sniffer.Config
	handlers   []*handler
	wg         sync.WaitGroup
	start      sync.Once
	onL4Packet atomic.Pointer[sniffer.OnL4Packet]
}

func New(conf *sniffer.Config) (sniffer.Sniffer, error) {
	snif := &pcapSniffer{
		conf: conf,
	}

	snif.ctx, snif.cancel = context.WithCancel(context.Background())
	if err := snif.makeHandlers(); err != nil {
		return nil, err
	}

	return snif, nil
}

func (ps *pcapSniffer) L7Ports() []socket.L7Ports {
	return ps.conf.Protocols.L7Ports()
}

func (ps *pcapSniffer) SetOnL4Packet(f sniffer.OnL4Packet) {
	ps.onL4Packet.Store(&f)
	// A small capture may reach EOF before the controller has installed its callback.
	if f != nil {
		ps.start.Do(func() {
			for _, h := range ps.handlers {
				ps.wg.Add(1)
				go ps.listen(h)
			}
		})
	}
}

func (ps *pcapSniffer) Name() string {
	return Name
}

func (ps *pcapSniffer) makeHandlers() error {
	ifaces, err := filterInterfaces(ps.conf.Ifaces)
	if err != nil {
		return err
	}

	bpfFilter, err := ps.conf.Protocols.CompileBPFFilter()
	if err != nil {
		return err
	}

	if len(ps.conf.File) > 0 {
		tp, err := makeFileHandle(ps.conf.File, bpfFilter)
		if err != nil {
			return err
		}
		ps.handlers = append(ps.handlers, &handler{
			name:  fmt.Sprintf("pcap.file: %s", ps.conf.File),
			pfile: tp,
		})
		logger.Infof("sniffer add pcap file (%s)", ps.conf.File)
		return nil
	}

	for _, iface := range ifaces {
		tp, err := ps.getTpacket(iface.Name)
		if err != nil {
			logger.Errorf("make iface (%s) *afpacket failed: %v", iface.Name, err)
			continue
		}

		if bpfFilter != "" {
			if err = ps.setBPFFilter(tp, bpfFilter, iface.Flags&net.FlagLoopback != 0); err != nil {
				tp.Close()
				return errors.Wrapf(err, "set bpf-filter (%s) failed", bpfFilter)
			}
		}

		ps.handlers = append(ps.handlers, &handler{handle: tp, name: iface.Name, loopback: iface.Flags&net.FlagLoopback != 0})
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
	blockNumOpt := afpacket.OptNumBlocks(verifyBlockNum(ps.conf.BlockNum, defaultBlockNum))
	pollTimeout := afpacket.OptPollTimeout(defaultPollTimeout)

	if device == deviceAny {
		return afpacket.NewTPacket(blockNumOpt, pollTimeout)
	}
	return afpacket.NewTPacket(afpacket.OptInterface(device), blockNumOpt, pollTimeout)
}

func (ps *pcapSniffer) setBPFFilter(tp *afpacket.TPacket, filter string, loopback bool) error {
	pcapBPF, err := pcap.CompileBPFFilter(layers.LinkTypeEthernet, socket.MaxIPV6PacketSize, filter)
	if err != nil {
		return err
	}
	var bpfIns []bpf.RawInstruction
	// AF_PACKET sees both outgoing and incoming copies on a loopback device.
	// Keep one copy before UDP decoding, including after filter reload.
	if loopback {
		bpfIns, err = bpf.Assemble([]bpf.Instruction{
			bpf.LoadExtension{Num: bpf.ExtType},
			bpf.JumpIf{Cond: bpf.JumpEqual, Val: unix.PACKET_OUTGOING, SkipFalse: 1},
			bpf.RetConstant{Val: 0},
		})
		if err != nil {
			return err
		}
	}
	for _, ins := range pcapBPF {
		bpfIns = append(bpfIns, bpf.RawInstruction{
			Op: ins.Code,
			Jt: ins.Jt,
			Jf: ins.Jf,
			K:  ins.K,
		})
	}
	return tp.SetBPF(bpfIns)
}

func (ps *pcapSniffer) parsePacket(pkt []byte, ts time.Time) {
	payload, lyr, next, err := sniffer.DecodeIPLayer(pkt, sniffer.IPVPicker(ps.conf.IPVersion))
	if err != nil || lyr == nil {
		return
	}

	switch next {
	case layers.LayerTypeTCP:
		var tcpPkt layers.TCP
		err := tcpPkt.DecodeFromBytes(payload, gopacket.NilDecodeFeedback)
		if err != nil {
			return
		}

		if l4pkt := sniffer.ParseTCPPacket(ts, lyr, &tcpPkt); l4pkt != nil {
			if f := ps.onL4Packet.Load(); f != nil && *f != nil {
				(*f)(l4pkt)
			}
		}

	case layers.LayerTypeUDP:
		var udpPkt layers.UDP
		err := udpPkt.DecodeFromBytes(payload, gopacket.NilDecodeFeedback)
		if err != nil {
			return
		}

		if l4pkt := sniffer.ParseUDPDatagram(ts, lyr, &udpPkt); l4pkt != nil {
			if f := ps.onL4Packet.Load(); f != nil && *f != nil {
				(*f)(l4pkt)
			}
		}
	}
}

func (ps *pcapSniffer) listen(ph *handler) {
	if ph.pfile != nil {
		ps.listenPcapFile(ph)
		return
	}

	ps.listenAfPacket(ph)
}

func (ps *pcapSniffer) listenAfPacket(ph *handler) {
	defer ps.wg.Done()

	defer ph.handle.Close()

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

func (ps *pcapSniffer) listenPcapFile(ph *handler) {
	defer ps.wg.Done()

	packetSource := gopacket.NewPacketSource(ph.pfile, ph.pfile.LinkType())
	packetSource.Lazy = true
	packetSource.NoCopy = true

	for {
		select {
		case packet, ok := <-packetSource.Packets():
			if !ok {
				logger.Infof("pcap handle (%s) closed", ph.name)
				return
			}
			ps.parsePacket(packet.Data(), time.Now())
		}
	}
}

func (ps *pcapSniffer) Stats() []sniffer.Stats {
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

func (ps *pcapSniffer) Reload(conf *sniffer.Config) error {
	bpfFilter, err := conf.Protocols.CompileBPFFilter()
	if err != nil {
		return err
	}
	for _, h := range ps.handlers {
		if h.pfile != nil {
			if err := h.pfile.SetBPFFilter(bpfFilter); err != nil {
				return err
			}
			continue
		}
		if err := ps.setBPFFilter(h.handle, bpfFilter, h.loopback); err != nil {
			return err
		}
	}
	ps.conf = conf
	return nil
}

func (ps *pcapSniffer) Close() {
	ps.cancel()
	ps.wg.Wait()
	for _, h := range ps.handlers {
		if h.pfile != nil {
			h.pfile.Close()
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
