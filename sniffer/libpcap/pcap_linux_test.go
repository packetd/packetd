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
	"net"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/bpf"
	"golang.org/x/sys/unix"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/sniffer"
)

func requireLoopbackNamespace(t *testing.T) {
	t.Helper()
	if os.Getenv("PACKETD_LOOPBACK_TEST") != "1" {
		t.Skip("requires an isolated Linux network namespace and CAP_NET_RAW")
	}
	ifaces, err := net.Interfaces()
	require.NoError(t, err)
	for _, iface := range ifaces {
		require.NotZero(t, iface.Flags&net.FlagLoopback, "requires a loopback-only namespace")
	}
}

func TestLiveLoopbackDirection(t *testing.T) {
	requireLoopbackNamespace(t)
	for _, device := range []string{"lo", "any"} {
		for _, mode := range []string{"empty", "filtered", "reload-empty", "reload-filtered"} {
			t.Run(device+"/"+mode, func(t *testing.T) { checkLoopbackDirection(t, device, mode) })
		}
	}
}

func checkLoopbackDirection(t *testing.T, device, mode string) {
	t.Helper()
	listener, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()
	addr := listener.LocalAddr().(*net.UDPAddr)
	conn, err := net.DialUDP("udp4", nil, addr)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	cfg := &sniffer.Config{Ifaces: device}
	filter := *cfg
	filter.Protocols.Rules = []sniffer.ProtoRule{{Protocol: "dns", Ports: []uint16{uint16(addr.Port)}}}
	initial := cfg
	if mode == "filtered" || mode == "reload-empty" {
		initial = &filter
	}
	s, err := New(initial)
	require.NoError(t, err)
	defer s.Close()
	switch mode {
	case "reload-empty":
		require.NoError(t, s.Reload(cfg))
	case "reload-filtered":
		require.NoError(t, s.Reload(&filter))
	}
	got := make(chan string, 8)
	s.SetOnL4Packet(func(pkt socket.L4Packet) {
		if udp, ok := pkt.(*socket.UDPDatagram); ok && int(udp.Tuple.DstPort) == addr.Port {
			got <- string(udp.Payload)
		}
	})
	// The second datagram is a barrier. Count every copy before it without a sleep.
	for _, payload := range []string{"one", "barrier"} {
		_, err = conn.Write([]byte(payload))
		require.NoError(t, err)
	}
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	count := 0
	for {
		select {
		case payload := <-got:
			if payload == "barrier" {
				require.Equal(t, 1, count)
				return
			}
			if payload == "one" {
				count++
			}
		case <-timer.C:
			t.Fatalf("no barrier after %d callbacks", count)
		}
	}
}

func TestLiveCloseBeforeCallback(t *testing.T) {
	requireLoopbackNamespace(t)
	sockets := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		require.NoError(t, err)
		n := 0
		for _, e := range entries {
			target, _ := os.Readlink("/proc/self/fd/" + e.Name())
			if strings.HasPrefix(target, "socket:") {
				n++
			}
		}
		return n
	}
	before := sockets()
	s, err := New(&sniffer.Config{Ifaces: "lo"})
	require.NoError(t, err)
	require.Greater(t, sockets(), before)
	s.Close()
	require.Equal(t, before, sockets())
	runtime.KeepAlive(s)
}

func TestLoopbackFilterPreservesEthernet(t *testing.T) {
	data := udpFrame(t)
	for _, filter := range []string{"", "udp and port 53", "udp and port 54"} {
		raw, err := compileFilter(filter, true)
		require.NoError(t, err)
		for _, family := range []uint32{unix.ARPHRD_LOOPBACK, unix.ARPHRD_ETHER} {
			for _, direction := range []uint32{unix.PACKET_HOST, unix.PACKET_OUTGOING} {
				code, ok := bpf.Disassemble(raw)
				require.True(t, ok)
				// The userspace VM does not supply Linux socket metadata.
				for i, instruction := range code {
					switch instruction {
					case bpf.LoadExtension{Num: bpf.ExtLinkLayerType}:
						code[i] = bpf.LoadConstant{Val: family}
					case bpf.LoadExtension{Num: bpf.ExtType}:
						code[i] = bpf.LoadConstant{Val: direction}
					}
				}
				vm, err := bpf.NewVM(code)
				require.NoError(t, err)
				n, err := vm.Run(data)
				require.NoError(t, err)
				want := filter != "udp and port 54" && (family != unix.ARPHRD_LOOPBACK || direction != unix.PACKET_OUTGOING)
				require.Equal(t, want, n > 0, "filter=%q link=%d type=%d", filter, family, direction)
			}
		}
	}
}
