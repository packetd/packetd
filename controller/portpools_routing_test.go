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
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"
	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/confengine"
	"github.com/packetd/packetd/sniffer"
)

func TestRejectConflictingProtocolRules(t *testing.T) {
	for _, hosts := range [][2]string{{"", ""}, {"192.0.2.1", "192.0.2.1"}, {"", "192.0.2.2"}, {"192.0.2.2", ""}, {"::1", "0:0:0:0:0:0:0:1"}} {
		rules := sniffer.Protocols{Rules: []sniffer.ProtoRule{
			{Protocol: "http", Host: hosts[0], Ports: []uint16{80, 8080}},
			{Protocol: "redis", Host: hosts[1], Ports: []uint16{8080}},
		}}
		p, err := newPortPools(rules.L7Ports(), DecoderConfig{})
		if p != nil {
			p.Close()
		}
		require.ErrorContains(t, err, "8080")
	}
}

func TestInvalidReloadPreservesCaptureAndRoutes(t *testing.T) {
	file := filepath.Join(t.TempDir(), "empty.pcap")
	f, err := os.Create(file)
	require.NoError(t, err)
	require.NoError(t, pcapgo.NewWriter(f).WriteFileHeader(65535, layers.LinkTypeEthernet))
	require.NoError(t, f.Close())
	conf, err := confengine.LoadContent([]byte(fmt.Sprintf(`sniffer:
  file: %q
  protocols:
    rules: [{protocol: dns, ports: [53]}]
`, file)))
	require.NoError(t, err)
	s, err := sniffer.New(conf)
	require.NoError(t, err)
	t.Cleanup(s.Close)
	ports := s.L7Ports()
	p, err := newPortPools(ports, DecoderConfig{})
	require.NoError(t, err)
	t.Cleanup(p.Close)
	c := Controller{snif: s, pps: p}
	original := p.table.Load()
	for _, bad := range []string{
		"ipVersion: v5",
		"protocols: {rules: [{protocol: http, ports: [80]}, {protocol: redis, ports: [80]}]}",
		"protocols: {rules: [{protocol: unknown, ports: [80]}]}",
	} {
		cfg, err := confengine.LoadContent([]byte("sniffer:\n  " + bad + "\n"))
		require.NoError(t, err)
		require.Error(t, c.Reload(cfg))
		require.Equal(t, ports, s.L7Ports())
		require.Same(t, original, p.table.Load())
	}
}

func routeAddress(ip string) socket.IPV {
	address := net.ParseIP(ip)
	if v4 := address.To4(); v4 != nil {
		return socket.ToIPV4(v4)
	}
	return socket.ToIPV6(address)
}

func TestProtocolRoutingByHost(t *testing.T) {
	rules := sniffer.Protocols{Rules: []sniffer.ProtoRule{
		{Protocol: "http", Host: "192.0.2.10", Ports: []uint16{8080, 8080}},
		{Protocol: "redis", Host: "192.0.2.11", Ports: []uint16{8080}},
		{Protocol: "grpc", Host: "2001:db8::5", Ports: []uint16{8080}},
	}}
	p, err := newPortPools(rules.L7Ports(), DecoderConfig{})
	require.NoError(t, err)
	t.Cleanup(p.Close)
	for host, want := range map[string]socket.L7Proto{"192.0.2.10": "http", "192.0.2.11": "redis", "2001:db8::5": "grpc", "192.0.2.12": ""} {
		addr := routeAddress(host)
		client := routeAddress("192.0.2.1")
		if addr.Version == socket.V6 {
			client = routeAddress("2001:db8::1")
		}
		st := socket.Tuple{SrcIP: client, DstIP: addr, SrcPort: 50123, DstPort: 8080}
		for _, tuple := range []socket.Tuple{st, st.Mirror()} {
			port, pool := p.DecideProto(&socket.TCPSegment{Tuple: tuple})
			if want == "" {
				require.Nil(t, pool)
				continue
			}
			require.Equal(t, socket.Port(8080), port)
			require.Same(t, p.table.Load().pools[want], pool)
		}
	}
}

func TestProtocolRoutingSeparatesTransports(t *testing.T) {
	rules := []socket.L7Ports{
		{Proto: socket.L7ProtoHTTP, Ports: []socket.Port{10053}},
		{Proto: socket.L7ProtoDNS, Ports: []socket.Port{10053}},
	}
	st := socket.Tuple{SrcPort: 50200, DstPort: 10053}
	for range 2 {
		rules[0], rules[1] = rules[1], rules[0]
		p, err := newPortPools(rules, DecoderConfig{})
		require.NoError(t, err)
		t.Cleanup(p.Close)
		for _, tuple := range []socket.Tuple{st, st.Mirror()} {
			for _, pkt := range []socket.L4Packet{&socket.TCPSegment{Tuple: tuple}, &socket.UDPDatagram{Tuple: tuple}} {
				port, pool := p.DecideProto(pkt)
				require.NotNil(t, pool)
				require.Equal(t, socket.Port(10053), port)
				require.Equal(t, pkt.Proto(), pool.L4Proto())
			}
		}
	}
}

func TestHostRulePrefersEndpointWithServicePort(t *testing.T) {
	p, err := newPortPools([]socket.L7Ports{
		{Proto: socket.L7ProtoHTTP, Host: "192.0.2.1", Ports: []socket.Port{8080, 9000}},
		{Proto: socket.L7ProtoRedis, Host: "192.0.2.2", Ports: []socket.Port{8080}},
	}, DecoderConfig{})
	require.NoError(t, err)
	t.Cleanup(p.Close)
	for port, want := range map[socket.Port]socket.L7Proto{8080: socket.L7ProtoRedis, 9000: socket.L7ProtoHTTP} {
		st := socket.Tuple{SrcPort: 50100, SrcIP: routeAddress("192.0.2.1"), DstIP: routeAddress("192.0.2.2"), DstPort: port}
		for _, tuple := range []socket.Tuple{st, st.Mirror()} {
			got, pool := p.DecideProto(&socket.TCPSegment{Tuple: tuple})
			require.Equal(t, port, got)
			require.Same(t, p.table.Load().pools[want], pool)
		}
	}
}
