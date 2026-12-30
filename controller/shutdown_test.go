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
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"
	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/confengine"
)

type numberedCall int

func (c numberedCall) Request() any          { return int(c) }
func (numberedCall) Response() any           { return "ok" }
func (numberedCall) Validate() bool          { return true }
func (numberedCall) Proto() socket.L7Proto   { return socket.L7ProtoHTTP2 }
func (numberedCall) Duration() time.Duration { return time.Millisecond }

func TestStopDrainsFileAndClosesPools(t *testing.T) {
	for _, async := range []bool{false, true} {
		t.Run(fmt.Sprintf("async=%t", async), func(t *testing.T) { testStopDrainsFile(t, async) })
	}
}

func testStopDrainsFile(t *testing.T, async bool) {
	dir := t.TempDir()
	input := filepath.Join(dir, "empty.pcap")
	output := filepath.Join(dir, "roundtrips.jsonl")
	f, err := os.Create(input)
	require.NoError(t, err)
	require.NoError(t, pcapgo.NewWriter(f).WriteFileHeader(65535, layers.LinkTypeEthernet))
	require.NoError(t, f.Close())
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	cfg, err := confengine.LoadContent([]byte(fmt.Sprintf(`controller:
processor:
pipeline:
metricsStorage:
server:
  enabled: true
  address: %q
logger:
  stdout: true
sniffer:
  file: %q
  protocols:
    rules:
      - protocol: http2
        ports: [18082]
exporter:
  roundtrips:
    enabled: true
    filename: %q
    async: %t
    batchSize: 32
    queueSize: 8
    flushInterval: 1m
`, addr, input, output, async)))
	require.NoError(t, err)
	c, err := New(cfg, "")
	require.NoError(t, err)
	t.Cleanup(c.Stop)
	c.rtCh <- numberedCall(0)
	require.Equal(t, Pending{RoundTrips: 1}, c.Pending())
	require.NoError(t, c.Start())
	reachable := func() bool {
		c, err := net.DialTimeout("tcp4", addr, 50*time.Millisecond)
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	}
	require.Eventually(t, reachable, time.Second, 10*time.Millisecond)
	st := socket.Tuple{SrcPort: 50111, DstPort: 18082}
	port, pool := c.pps.DecideProto(&socket.TCPSegment{Tuple: st})
	require.NotNil(t, pool)
	require.NotNil(t, pool.GetOrCreate(st, port))
	const total = 256
	for i := 1; i < total; i++ {
		c.rtCh <- numberedCall(i)
	}
	var stops sync.WaitGroup
	for range 8 {
		stops.Go(c.Stop)
	}
	stops.Wait()
	require.Zero(t, c.Pending())
	require.False(t, reachable(), "still listening on %s", addr)
	if active := pool.ActiveConns(); active != 0 {
		t.Errorf("active after stop = %d", active)
	}
	data, err := os.ReadFile(output)
	require.NoError(t, err)
	rows := bytes.Split(bytes.TrimSpace(data), []byte{'\n'})
	require.Equal(t, total, len(rows))
	seen := make(map[int]bool)
	for _, row := range rows {
		var record struct{ Request int }
		require.NoError(t, json.Unmarshal(row, &record))
		require.GreaterOrEqual(t, record.Request, 0)
		require.Less(t, record.Request, total)
		require.False(t, seen[record.Request])
		seen[record.Request] = true
	}
}
