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
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcap"
	"github.com/hashicorp/go-multierror"
	"github.com/pkg/errors"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/logger"
	"github.com/packetd/packetd/sniffer"
)

const (
	Name = "pcap"
)

const (
	// defaultBlockNum 默认的 block 数量
	//
	// 实际代表着生成的 buffer 区域空间为 (1/2 * blockNum) MB
	defaultBlockNum = 16

	// defaultPollTimeout 默认的 block 超时时间
	defaultPollTimeout = 500 * time.Millisecond

	// deviceAny 表示监听所有网卡
	//
	// 只在 Linux 平台生效
	deviceAny = "any"
)

func ifaceAddress(iface net.Interface) []string {
	addrs, err := iface.Addrs()
	if err != nil {
		return nil
	}

	var lst []string
	for _, addr := range addrs {
		s := addr.String()
		if s == "" {
			continue
		}
		lst = append(lst, s)
	}
	return lst
}

// libpcap 同一 handle 上的读包、统计和过滤器更新需要串行执行。
type pcapReader struct {
	mu     sync.Mutex
	handle *pcap.Handle
}

func (r *pcapReader) setFilter(filter string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.handle.SetBPFFilter(filter)
}

func (ps *pcapSniffer) readPCAP(name string, r *pcapReader) {
	defer ps.wg.Done()
	defer logger.Infof("pcap handle (%s) closed", name)
	for ps.ctx.Err() == nil {
		r.mu.Lock()
		data, info, err := r.handle.ReadPacketData()
		r.mu.Unlock()
		switch err {
		case nil:
			ps.parsePacket(data, info.Timestamp)
		case pcap.NextErrorTimeoutExpired:
			continue
		case io.EOF:
			return
		default:
			logger.Warnf("read pcap handle (%s) failed: %v", name, err)
			return
		}
	}
}

func makeFileHandle(path, bpfFilter string) (*pcap.Handle, error) {
	handle, err := pcap.OpenOffline(path)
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

func init() {
	sniffer.Register(New, Name, "")
}

type pcapSniffer struct {
	ctx        context.Context
	cancel     context.CancelFunc
	handlers   []*handler
	wg         sync.WaitGroup
	mu         sync.Mutex
	started    bool
	stop       sync.Once
	conf       atomic.Pointer[sniffer.Config]
	onL4Packet atomic.Pointer[sniffer.OnL4Packet]
}

func New(conf *sniffer.Config) (sniffer.Sniffer, error) {
	cfg, err := conf.Resolved()
	if err != nil {
		return nil, err
	}
	ps := &pcapSniffer{}
	ps.conf.Store(cfg)
	ps.ctx, ps.cancel = context.WithCancel(context.Background())
	if err := ps.makeHandlers(); err != nil {
		ps.Close()
		return nil, err
	}
	return ps, nil
}

func (ps *pcapSniffer) Name() string {
	return Name
}

func (ps *pcapSniffer) L7Ports() []socket.L7Ports {
	return ps.conf.Load().Protocols.L7Ports()
}

func (ps *pcapSniffer) SetOnL4Packet(f sniffer.OnL4Packet) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.ctx.Err() != nil {
		return
	}
	ps.onL4Packet.Store(&f)
	// 短 PCAP 可能在回调注册之前读完。回调首次就绪后只启动一次。
	if f == nil || ps.started {
		return
	}
	ps.started = true
	ps.wg.Add(len(ps.handlers))
	for _, h := range ps.handlers {
		go ps.listen(h)
	}
}

func (ps *pcapSniffer) Reload(conf *sniffer.Config) error {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if err := ps.ctx.Err(); err != nil {
		return err
	}
	cfg, err := conf.Resolved()
	if err != nil {
		return err
	}
	filter, err := cfg.Protocols.CompileBPFFilter()
	if err != nil {
		return err
	}
	for i, h := range ps.handlers {
		if err := h.setFilter(filter); err != nil {
			// 不同设备可能使用不同链路类型，后续设备失败时恢复先前的过滤器。
			previous, prevErr := ps.conf.Load().Protocols.CompileBPFFilter()
			if prevErr != nil {
				return multierror.Append(err, prevErr)
			}
			for _, changed := range ps.handlers[:i] {
				if rollbackErr := changed.setFilter(previous); rollbackErr != nil {
					err = multierror.Append(err, errors.Wrapf(rollbackErr, "restore filter on %s", changed.name))
				}
			}
			return err
		}
	}
	ps.conf.Store(cfg)
	return nil
}

func (ps *pcapSniffer) Close() {
	ps.stop.Do(func() {
		// 与首次注册互斥，等待回调退出时不持有锁。
		ps.mu.Lock()
		ps.cancel()
		ps.mu.Unlock()
		ps.closeHandlers()
	})
}

func (ps *pcapSniffer) parsePacket(pkt []byte, ts time.Time) {
	payload, lyr, next, err := sniffer.DecodeIPLayer(pkt, sniffer.IPVPicker(ps.conf.Load().IPVersion))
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
