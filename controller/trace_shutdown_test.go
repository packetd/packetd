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
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gopacket/gopacket/layers"
	"github.com/gopacket/gopacket/pcapgo"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/confengine"
	"github.com/packetd/packetd/protocol/phttp"
)

type traceCall int

func (c traceCall) Request() any          { return &phttp.Request{Method: "GET", Path: fmt.Sprintf("/%d", c)} }
func (traceCall) Response() any           { return &phttp.Response{StatusCode: 204} }
func (traceCall) Validate() bool          { return true }
func (traceCall) Proto() socket.L7Proto   { return socket.L7ProtoHTTP }
func (traceCall) Duration() time.Duration { return time.Millisecond }

func traceController(t *testing.T, endpoint string, settings string) (*Controller, string) {
	t.Helper()
	dir := t.TempDir()
	input := filepath.Join(dir, "empty.pcap")
	out := filepath.Join(dir, "roundtrips.jsonl")
	f, err := os.Create(input)
	require.NoError(t, err)
	require.NoError(t, pcapgo.NewWriter(f).WriteFileHeader(65535, layers.LinkTypeEthernet))
	require.NoError(t, f.Close())
	cfg, err := confengine.LoadContent([]byte(fmt.Sprintf(`controller:
processor:
  - name: roundtripstotraces
    config: {}
pipeline:
  - name: traces/test
    processors: [roundtripstotraces]
metricsStorage:
server:
logger:
  stdout: true
sniffer:
  file: %q
  protocols:
    rules:
      - protocol: http
        ports: [8080]
exporter:
  roundtrips:
    enabled: true
    filename: %q
  traces:
    enabled: true
    endpoint: %s/v1/traces
    interval: 1h
%s
`, input, out, endpoint, settings)))
	require.NoError(t, err)
	c, err := New(cfg, "")
	require.NoError(t, err)
	t.Cleanup(c.Stop)
	require.NoError(t, c.Start())
	return c, out
}

func TestStopFlushesFinalTraceBatch(t *testing.T) {
	var mu sync.Mutex
	var sizes []int
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		export := ptraceotlp.NewExportRequest()
		if err != nil || export.UnmarshalProto(b) != nil {
			t.Error("invalid OTLP request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		sizes = append(sizes, export.Traces().SpanCount())
		mu.Unlock()
	}))
	t.Cleanup(receiver.Close)
	c, _ := traceController(t, receiver.URL, "    batch: 2\n    timeout: 2s")
	for i := range 5 {
		c.rtCh <- traceCall(i)
	}
	c.Stop()
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []int{2, 2, 1}, sizes)
}

func TestStopUsesConfiguredDefaultsForPartialBatch(t *testing.T) {
	var calls atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
	}))
	t.Cleanup(receiver.Close)
	c, _ := traceController(t, receiver.URL, "")
	c.rtCh <- traceCall(0)
	require.Eventually(t, func() bool {
		return c.Pending() == (Pending{Spans: 1})
	}, time.Second, time.Millisecond)
	c.Stop()
	require.Zero(t, c.Pending())
	require.Equal(t, int32(1), calls.Load())
}

func TestStopBoundsTraceDrainAndPreservesLocalRecords(t *testing.T) {
	var requests atomic.Int32
	started := make(chan struct{})
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			return
		}
		if requests.Add(1) == 1 {
			close(started)
		}
		<-r.Context().Done()
	}))
	t.Cleanup(receiver.Close)
	c, out := traceController(t, receiver.URL, "    batch: 1\n    timeout: 120ms")
	// One in flight, one queued batch, one blocked packer, and a full span queue.
	for range common.Concurrency() + 3 {
		c.exp.Export(common.NewRecord(common.RecordTraces, &common.TracesData{Data: ptrace.NewSpan()}))
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("missing first POST")
	}
	// Fill both the workers and the round-trip queue while the first POST is blocked.
	total := 2 * common.Concurrency()
	for i := range total {
		c.rtCh <- traceCall(i)
	}
	start := time.Now()
	c.Stop()
	require.Less(t, time.Since(start), 600*time.Millisecond)
	require.LessOrEqual(t, requests.Load(), int32(3))
	data, err := os.ReadFile(out)
	require.NoError(t, err)
	lines := bytes.Split(bytes.TrimSpace(data), []byte{'\n'})
	require.Len(t, lines, total)
	seen := make(map[string]bool)
	for _, line := range lines {
		var row struct{ Request struct{ Path string } }
		require.NoError(t, json.Unmarshal(line, &row))
		seen[row.Request.Path] = true
	}
	for i := range total {
		require.True(t, seen[fmt.Sprintf("/%d", i)])
	}
}
