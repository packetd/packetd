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

package protocol_test

import (
	"testing"
	"time"

	"github.com/gopacket/gopacket/layers"
	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/protocol"
	"github.com/packetd/packetd/protocol/phttp2"
	"github.com/packetd/packetd/sniffer"
)

func TestTCPResetClosesBothDirections(t *testing.T) {
	st := socket.Tuple{SrcPort: 51000, DstPort: 8080}
	pool := phttp2.NewConnPool(common.NewOptions())
	defer pool.Clean()
	c := pool.GetOrCreate(st, 8080)
	require.NotNil(t, c)
	require.NoError(t, c.OnL4Packet(&socket.TCPSegment{Tuple: st, Seq: 10000, Payload: []byte{0, 0, 1}}, nil))
	reset := sniffer.ParseTCPPacket(time.Unix(1700000000, 0), &layers.TCP{SrcPort: 8080, DstPort: 51000, RST: true, ACK: true})
	require.NotNil(t, reset)
	require.ErrorIs(t, c.OnL4Packet(reset, nil), protocol.ErrConnClosed)
	require.True(t, c.IsClosed())
}

func TestTCPHalfCloseAllowsFinalResponse(t *testing.T) {
	st := socket.Tuple{SrcPort: 51000, DstPort: 8080}
	p := phttp2.NewConnPool(common.NewOptions())
	defer p.Clean()
	c := p.GetOrCreate(st, 8080)
	require.NotNil(t, c)
	t0 := time.Unix(1700000000, 0)
	req := []byte{0, 0, 2, 1, 5, 0, 0, 0, 1, 0x82, 0x84}
	rsp := []byte{0, 0, 1, 1, 5, 0, 0, 0, 1, 0x88}
	out := make(chan socket.RoundTrip, 1)
	require.NoError(t, c.OnL4Packet(&socket.TCPSegment{Tuple: st, Seq: 1, Time: t0, Payload: req, FIN: true}, out))
	require.False(t, c.IsClosed())
	require.NoError(t, c.OnL4Packet(&socket.TCPSegment{Tuple: st, Seq: 13, Time: t0}, out), "ACK following our FIN cannot close the peer direction")
	require.ErrorIs(t, c.OnL4Packet(&socket.TCPSegment{Tuple: st.Mirror(), Seq: 1, Time: t0.Add(time.Millisecond), Payload: rsp, FIN: true}, out), protocol.ErrConnClosed)
	require.True(t, c.IsClosed())
	require.Len(t, out, 1)
	require.Equal(t, time.Millisecond, (<-out).Duration())
}

// Capture time advances independently of the wall clock during PCAP replay.
func TestTCPReuseAfterCaptureGap(t *testing.T) {
	st := socket.Tuple{SrcPort: 51000, DstPort: 8080}
	p := phttp2.NewConnPool(common.NewOptions())
	defer p.Clean()
	t0 := time.Unix(1700000000, 0)
	idle := &socket.TCPSegment{Tuple: st, Time: t0, Seq: 11000, Payload: []byte{0, 0, 1}}
	c := protocol.ConnForPacket(p, idle, 8080)
	require.NotNil(t, c)
	require.NoError(t, c.OnL4Packet(idle, nil))
	require.Zero(t, p.RemoveExpired(5*time.Minute), "an active historical capture must survive wall-clock sweeps")
	for i, tu := range []socket.Tuple{st, st.Mirror()} {
		fin := &socket.TCPSegment{Tuple: tu, Time: t0, FIN: true}
		err := c.OnL4Packet(fin, nil)
		if i == 0 {
			require.NoError(t, err)
			continue
		}
		require.ErrorIs(t, err, protocol.ErrConnClosed)
		protocol.DeleteForPacket(p, c, fin)
	}
	for _, tu := range []socket.Tuple{st, st.Mirror()} {
		tail := &socket.TCPSegment{Tuple: tu, Time: t0.Add(time.Second), Seq: 100, Payload: []byte{1}}
		require.Nil(t, protocol.ConnForPacket(p, tail, 8080))
		ack := &socket.TCPSegment{Tuple: tu, Time: t0.Add(5 * time.Minute)}
		require.Nil(t, protocol.ConnForPacket(p, ack, 8080))
	}
	next := &socket.TCPSegment{Tuple: st, Time: t0.Add(5 * time.Minute), Seq: 100, Payload: []byte{1}}
	reused := protocol.ConnForPacket(p, next, 8080)
	require.NotNil(t, reused)
	require.NotSame(t, c, reused)
	protocol.DeleteForPacket(p, c, idle)
	require.Same(t, reused, protocol.ConnForPacket(p, next, 8080), "late cleanup cannot remove a different connection")
}

func TestTCPResetAndImmediateSYNReuse(t *testing.T) {
	st := socket.Tuple{SrcPort: 51000, DstPort: 8080}
	p := phttp2.NewConnPool(common.NewOptions())
	defer p.Clean()
	t0 := time.Unix(1700000000, 0)
	old := &socket.TCPSegment{Tuple: st, Time: t0, Seq: 123456, Payload: []byte{0, 0, 2, 1, 5, 0, 0, 0, 1, 0x82, 0x84}}
	c := protocol.ConnForPacket(p, old, 8080)
	require.NotNil(t, c)
	require.NoError(t, c.OnL4Packet(old, nil))
	reset := sniffer.ParseTCPPacket(t0.Add(time.Millisecond), &layers.TCP{SrcPort: 8080, DstPort: 51000, RST: true})
	require.NotNil(t, reset)
	require.ErrorIs(t, c.OnL4Packet(reset, nil), protocol.ErrConnClosed)
	protocol.DeleteForPacket(p, c, reset)
	handshake := &socket.TCPSegment{Tuple: st, Time: t0.Add(2 * time.Millisecond), Seq: 10, SYN: true}
	next := protocol.ConnForPacket(p, handshake, 8080)
	require.NotNil(t, next)
	require.NotSame(t, c, next)
	require.NoError(t, next.OnL4Packet(handshake, nil))
	require.Same(t, next, protocol.ConnForPacket(p, handshake, 8080))
	req := &socket.TCPSegment{Tuple: st, Time: t0.Add(3 * time.Millisecond), Seq: 11, Payload: []byte{0, 0, 2, 1, 5, 0, 0, 0, 1, 0x82, 0x84}}
	require.NoError(t, next.OnL4Packet(req, nil))
	out := make(chan socket.RoundTrip, 1)
	require.NoError(t, next.OnL4Packet(&socket.TCPSegment{Tuple: st.Mirror(), Seq: 42, Time: t0.Add(4 * time.Millisecond), Payload: []byte{0, 0, 1, 1, 5, 0, 0, 0, 1, 0x88}}, out))
	require.Len(t, out, 1)
	require.Equal(t, time.Millisecond, (<-out).Duration())
}

func TestSYNBeforePreviousCleanup(t *testing.T) {
	st := socket.Tuple{SrcPort: 51000, DstPort: 8080}
	p := phttp2.NewConnPool(common.NewOptions())
	defer p.Clean()
	t0 := time.Unix(1700000000, 0)
	old := p.GetOrCreate(st, 8080)
	require.NotNil(t, old)
	rst := &socket.TCPSegment{Tuple: st.Mirror(), Time: t0, RST: true}
	require.ErrorIs(t, old.OnL4Packet(rst, nil), protocol.ErrConnClosed)
	syn := &socket.TCPSegment{Tuple: st.Mirror(), Time: t0.Add(time.Millisecond), SYN: true}
	next := protocol.ConnForPacket(p, syn, 8080)
	require.NotNil(t, next)
	require.NotSame(t, old, next)
	protocol.DeleteForPacket(p, old, rst)
	require.Same(t, next, p.GetOrCreate(st, 8080))
	require.Equal(t, 1, p.ActiveConns())
}
