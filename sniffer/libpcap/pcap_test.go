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
	"encoding/hex"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopacket/gopacket"
	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"
	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/sniffer"
)

// Ethernet, IPv4, UDP from 192.0.2.1:43537 to 192.0.2.2:53 and payload "one".
func udpFrame(t *testing.T) []byte {
	t.Helper()
	b, err := hex.DecodeString("02000000000202000000000108004500001f1234000040110000c0000201c0000202aa110035000b00006f6e65")
	require.NoError(t, err)
	return b
}

func offlineConfig(t *testing.T) *sniffer.Config {
	t.Helper()
	name := filepath.Join(t.TempDir(), "one.pcap")
	f, err := os.Create(name)
	require.NoError(t, err)
	w := pcapgo.NewWriter(f)
	require.NoError(t, w.WriteFileHeader(65535, layers.LinkTypeEthernet))
	b := udpFrame(t)
	info := gopacket.CaptureInfo{Timestamp: time.Unix(1700000000, 0), CaptureLength: len(b), Length: len(b)}
	require.NoError(t, w.WritePacket(info, b))
	require.NoError(t, f.Close())
	return &sniffer.Config{File: name, Ifaces: "any"}
}

func TestOfflineCaptureWaitsForCallback(t *testing.T) {
	cfg := offlineConfig(t)
	s, err := New(cfg)
	require.NoError(t, err)
	defer s.Close()
	s.SetOnL4Packet(nil)
	filter := *cfg
	filter.Protocols.Rules = []sniffer.ProtoRule{{Protocol: "dns", Ports: []uint16{53}}}
	require.NoError(t, s.Reload(&filter))
	var count atomic.Int32
	f := func(pkt socket.L4Packet) {
		if udp, ok := pkt.(*socket.UDPDatagram); ok && string(udp.Payload) == "one" {
			count.Add(1)
		}
	}
	s.SetOnL4Packet(f)
	s.SetOnL4Packet(f)
	s.(*pcapSniffer).wg.Wait()
	require.Equal(t, int32(1), count.Load())
}

func TestReloadDuringLookup(t *testing.T) {
	cfg := offlineConfig(t)
	s, err := New(cfg)
	require.NoError(t, err)
	defer s.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 1000 {
			_ = s.L7Ports()
		}
	}()
	for range 10 {
		updated := *cfg
		updated.Protocols.Rules = []sniffer.ProtoRule{{Protocol: "dns", Ports: []uint16{53}}}
		require.NoError(t, s.Reload(&updated))
	}
	<-done
	require.Len(t, s.L7Ports(), 1)
}

func TestCloseImmediatelyAfterRegistration(t *testing.T) {
	cfg := offlineConfig(t)
	s, err := New(cfg)
	require.NoError(t, err)
	s.SetOnL4Packet(func(socket.L4Packet) {})
	s.Close()
	s.SetOnL4Packet(func(socket.L4Packet) { t.Error("started after close") })
	require.ErrorIs(t, s.Reload(cfg), context.Canceled)
	require.Empty(t, s.Stats())
	s.Close()
}

func TestOfflineCapturePreservesTimestamp(t *testing.T) {
	s, err := New(offlineConfig(t))
	require.NoError(t, err)
	defer s.Close()
	var at time.Time
	s.SetOnL4Packet(func(pkt socket.L4Packet) { at = pkt.ArrivedTime() })
	s.(*pcapSniffer).wg.Wait()
	require.Equal(t, time.Unix(1700000000, 0), at)
}

func TestInvalidIPVersionPreservesCapture(t *testing.T) {
	cfg := offlineConfig(t)
	cfg.IPVersion = "v4"
	s, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(s.Close)
	bad := *cfg
	bad.IPVersion = "v5"
	bad.Protocols.Rules = []sniffer.ProtoRule{{Protocol: "http", Ports: []uint16{80}}}
	if invalid, err := New(&bad); err == nil {
		invalid.Close()
		t.Error("expected invalid ipVersion at startup to fail")
	}
	require.ErrorContains(t, s.Reload(&bad), "ipVersion")
	var count atomic.Int32
	s.SetOnL4Packet(func(socket.L4Packet) { count.Add(1) })
	s.(*pcapSniffer).wg.Wait()
	require.Equal(t, int32(1), count.Load())
}

func TestReloadSnapshotsProtocolPorts(t *testing.T) {
	cfg := offlineConfig(t)
	s, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(s.Close)
	cfg.Protocols.Rules = []sniffer.ProtoRule{{Protocol: "dns", Host: "192.0.2.2", Ports: []uint16{53}}}
	require.NoError(t, s.Reload(cfg))
	cfg.Protocols.Rules[0].Ports[0] = 54
	cfg.Protocols.Rules[0].Host = "192.0.2.3"
	require.Equal(t, []socket.L7Ports{{Host: "192.0.2.2", Proto: socket.L7ProtoDNS, Ports: []socket.Port{53}}}, s.L7Ports())
}

func TestRejectedReloadRestoresEarlierFilters(t *testing.T) {
	cfg := offlineConfig(t)
	s, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(s.Close)
	ps := s.(*pcapSniffer)

	// The second handle cannot compile a TCP port filter.
	path := filepath.Join(t.TempDir(), "usb.pcap")
	f, err := os.Create(path)
	require.NoError(t, err)
	require.NoError(t, pcapgo.NewWriter(f).WriteFileHeader(65535, layers.LinkTypeLinuxUSB))
	require.NoError(t, f.Close())
	other, err := New(&sniffer.Config{File: path})
	require.NoError(t, err)
	t.Cleanup(other.Close)
	ps.handlers = append(ps.handlers, other.(*pcapSniffer).handlers...)
	other.(*pcapSniffer).handlers = nil

	next := *cfg
	next.Protocols.Rules = []sniffer.ProtoRule{{Protocol: "http", Ports: []uint16{80}}}
	require.Error(t, s.Reload(&next))
	var count atomic.Int32
	s.SetOnL4Packet(func(socket.L4Packet) { count.Add(1) })
	ps.wg.Wait()
	require.Equal(t, int32(1), count.Load(), "the earlier Ethernet handle must keep accepting UDP")
}
