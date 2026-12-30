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
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/connstream"
)

func TestReloadDuringPoolStats(t *testing.T) {
	ports := []socket.L7Ports{{Proto: socket.L7ProtoHTTP2, Ports: []socket.Port{8080}}}
	p, err := newPortPools(ports, DecoderConfig{})
	require.NoError(t, err)
	t.Cleanup(p.Close)
	st := socket.Tuple{SrcPort: 51000, DstPort: 8080}
	port, old := p.DecideProto(&socket.TCPSegment{Tuple: st})
	require.NotNil(t, old)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			p.DecideProto(&socket.TCPSegment{Tuple: st})
			p.ActivePoolConns()
			p.RangePoolStats(func(connstream.TupleStats) {})
			p.RemoveExpired(time.Minute)
		}
	}()
	for range 100 {
		require.NoError(t, p.Reload(ports, DecoderConfig{}))
	}
	<-done
	require.NoError(t, p.Reload(nil, DecoderConfig{}))
	require.Nil(t, old.GetOrCreate(st, port), "stale lookup must not revive a removed pool")
	old.Clean()
}

func TestPoolMetricsAccumulateAcrossProtocols(t *testing.T) {
	ports := []socket.L7Ports{
		{Proto: socket.L7ProtoHTTP2, Ports: []socket.Port{8080}},
		{Proto: socket.L7ProtoGRPC, Ports: []socket.Port{9090}},
	}
	p, err := newPortPools(ports, DecoderConfig{})
	require.NoError(t, err)
	t.Cleanup(p.Close)
	for i, port := range []socket.Port{8080, 9090, 9090} {
		st := socket.Tuple{SrcPort: socket.Port(51000 + i), DstPort: port}
		_, pool := p.DecideProto(&socket.TCPSegment{Tuple: st})
		require.NotNil(t, pool)
		require.NotNil(t, pool.GetOrCreate(st, port))
	}
	require.Equal(t, 3, p.ActivePoolConns()[socket.L4ProtoTCP])
	require.Equal(t, 3, p.RemoveExpired(-time.Second)[socket.L4ProtoTCP])
}

func TestReloadKeepsPreviousTableOnError(t *testing.T) {
	ports := []socket.L7Ports{{Proto: socket.L7ProtoHTTP2, Ports: []socket.Port{8080}}}
	p, err := newPortPools(ports, DecoderConfig{})
	require.NoError(t, err)
	t.Cleanup(p.Close)
	st := socket.Tuple{SrcPort: 51000, DstPort: 8080}
	port, pool := p.DecideProto(&socket.TCPSegment{Tuple: st})
	require.NotNil(t, pool)
	conn := pool.GetOrCreate(st, port)
	require.NotNil(t, conn)
	err = p.Reload([]socket.L7Ports{
		{Proto: socket.L7ProtoGRPC, Ports: []socket.Port{9090}},
		{Proto: "unsupported", Ports: []socket.Port{9091}},
	}, DecoderConfig{})
	require.Error(t, err)
	_, added := p.DecideProto(&socket.TCPSegment{Tuple: socket.Tuple{DstPort: 9090}})
	require.Nil(t, added)
	_, kept := p.DecideProto(&socket.TCPSegment{Tuple: st})
	require.NotNil(t, kept)
	require.Same(t, pool, kept)
	require.Same(t, conn, kept.GetOrCreate(st, port))

	p.Close()
	require.ErrorIs(t, p.Reload(ports, DecoderConfig{}), context.Canceled)
	_, removed := p.DecideProto(&socket.TCPSegment{Tuple: st})
	require.Nil(t, removed)
	require.Nil(t, kept.GetOrCreate(st, port))
}
