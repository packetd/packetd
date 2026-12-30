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
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/connstream"
	"github.com/packetd/packetd/protocol"
	"github.com/packetd/packetd/protocol/phttp2"
)

type trackedDecoder struct {
	protocol.Decoder
	releases int
}

func (d *trackedDecoder) Free() {
	d.releases++
	d.Decoder.Free()
}

func TestReleaseDuringFirstPacket(t *testing.T) {
	st := socket.Tuple{SrcPort: 51000, DstPort: 8080}
	d := &trackedDecoder{Decoder: phttp2.NewDecoder(st, 8080, common.NewOptions())}
	creating := make(chan struct{})
	conn := protocol.NewL7Conn(connstream.NewConn(st, connstream.NewTCPStream), 8080, nil, nil,
		func(socket.Tuple, socket.Port) protocol.Decoder {
			close(creating)
			return d
		})

	// Expiration and the first packet can run on separate goroutines. Never
	// release the HPACK table while it is being installed or used.
	var wg sync.WaitGroup
	for _, inspect := range []func(){
		func() { _ = conn.ActiveAt() },
		func() { _ = conn.Stats() },
		func() { _ = conn.IsClosed() },
		conn.Free,
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-creating
			inspect()
		}()
	}
	packet := &socket.TCPSegment{Tuple: st, Seq: 1, Payload: []byte{0, 0, 2}}
	require.NoError(t, conn.OnL4Packet(packet, nil))
	wg.Wait()
	conn.Free()
	require.Equal(t, 1, d.releases)
	// A queued packet must not create another decoder after cleanup.
	packet.Tuple = st.Mirror()
	require.NoError(t, conn.OnL4Packet(packet, nil))
}

func TestBackpressureAllowsConnectionCleanup(t *testing.T) {
	pool := phttp2.NewConnPool(common.NewOptions())
	defer pool.Clean()
	st := socket.Tuple{SrcPort: 51000, DstPort: 8080}
	conn := pool.GetOrCreate(st, 8080)
	require.NotNil(t, conn)
	t0 := time.Unix(1700000000, 0)
	// Two headers-only requests followed by two responses in one TCP segment.
	req := []byte{0, 0, 2, 1, 5, 0, 0, 0, 1, 0x82, 0x84, 0, 0, 2, 1, 5, 0, 0, 0, 3, 0x82, 0x84}
	res := []byte{0, 0, 1, 1, 5, 0, 0, 0, 1, 0x88, 0, 0, 1, 1, 5, 0, 0, 0, 3, 0x88}
	out := make(chan socket.RoundTrip)
	require.NoError(t, conn.OnL4Packet(&socket.TCPSegment{Tuple: st, Seq: 1, Time: t0, Payload: req}, out))
	done := make(chan error, 1)
	go func() {
		done <- conn.OnL4Packet(&socket.TCPSegment{Tuple: st.Mirror(), Seq: 1, Time: t0.Add(time.Millisecond), Payload: res}, out)
	}()
	select {
	case first := <-out:
		require.Equal(t, uint32(1), first.Request().(*phttp2.Request).StreamID)
	case err := <-done:
		t.Fatalf("missing first pair, error %v", err)
	}
	// The second send cannot proceed until this consumer reads again.
	cleaned := make(chan struct{})
	go func() {
		_ = conn.Stats()
		conn.Free()
		close(cleaned)
	}()
	select {
	case <-cleaned:
	case <-time.After(2 * time.Second):
		t.Error("cleanup blocked on the output channel")
	}
	select {
	case second := <-out:
		require.Equal(t, uint32(3), second.Request().(*phttp2.Request).StreamID)
	case err := <-done:
		t.Fatalf("missing second pair, error %v", err)
	}
	require.NoError(t, <-done)
}
