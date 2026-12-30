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

package integration

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
)

const (
	localWritten = `packetd_roundtrip_output_records_total{result="written"}`
	localDropped = `packetd_roundtrip_output_records_total{result="queue_full"}`
	localQueue   = "packetd_roundtrip_output_queue_"
	localWrites  = "packetd_roundtrip_output_write_seconds_count"
)

// A fixed UDP tuple and question keep connection count and metric
// cardinality constant. IDs let us detect duplicate or missing output.
func dnsTraffic(t *testing.T) (int, func(uint16)) {
	t.Helper()
	var query, answer []byte
	for _, ex := range examples(t) {
		if ex.protocol == "dns" {
			query, answer = ex.request, ex.response
		}
	}
	require.NotEmpty(t, query)
	server, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = server.Close() })
	client, err := net.DialUDP("udp4", nil, server.LocalAddr().(*net.UDPAddr))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	buf := make([]byte, 512)
	return server.LocalAddr().(*net.UDPAddr).Port, func(id uint16) {
		binary.BigEndian.PutUint16(query, id)
		binary.BigEndian.PutUint16(answer, id)
		deadline := time.Now().Add(2 * time.Second)
		if err := server.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		if err := client.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		if _, err := client.Write(query); err != nil {
			t.Fatal(err)
		}
		n, peer, err := server.ReadFromUDPAddrPort(buf)
		if err != nil || !bytes.Equal(query, buf[:n]) {
			t.Fatalf("DNS query %d, read %d bytes: %v", id, n, err)
		}
		if _, err := server.WriteToUDPAddrPort(answer, peer); err != nil {
			t.Fatal(err)
		}
		n, err = client.Read(buf)
		if err != nil || !bytes.Equal(answer, buf[:n]) {
			t.Fatalf("DNS answer %d, read %d bytes: %v", id, n, err)
		}
	}
}

// Use a real pipe whose reader can stop independently from the collector.
// The agent's own log goes to a separate file so it cannot fill the pipe.
func outputPipe(t *testing.T) (*os.File, func(), func() []byte) {
	t.Helper()
	reader, writer, err := os.Pipe()
	require.NoError(t, err)
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	done := make(chan struct{})
	var data []byte
	var readErr error
	go func() {
		defer close(done)
		<-gate
		data, readErr = io.ReadAll(io.LimitReader(reader, 16<<20))
	}()
	t.Cleanup(func() { release(); _ = writer.Close(); _ = reader.Close(); <-done })
	return writer, release, func() []byte {
		select {
		case <-done:
			require.NoError(t, readErr)
			return data
		case <-time.After(3 * time.Second):
			t.Fatal("output pipe still open")
			return nil
		}
	}
}

func TestOutputPressure(t *testing.T) {
	if os.Getenv("PACKETD_PRESSURE") != "1" {
		t.Skip("requires live loopback capture")
	}
	modes := []string{"off", "healthy", "slow_file", "slow_both"}
	rounds := 1
	if v := os.Getenv("PACKETD_PRESSURE_ROUNDS"); v != "" {
		n, err := strconv.Atoi(v)
		require.NoError(t, err)
		require.Positive(t, n)
		rounds = n
	}
	for i := range rounds {
		for _, mode := range modes {
			t.Run(fmt.Sprintf("round-%02d/%s", i+1, mode), func(t *testing.T) { runOutputPressure(t, mode) })
		}
		slices.Reverse(modes)
	}
}

const callsPerBurst = 2048

type burstTiming struct {
	elapsed, senderP99, visibleP99 time.Duration
}

// Track the time from starting each group of 16 calls to observing the
// corresponding cumulative count. This includes capture buffering, polling
// and scrape time. A worker may finish calls within a group out of order.
func measureBurst(t *testing.T, send func(uint16), count func() float64) burstTiming {
	t.Helper()
	const group = 16
	const groups = callsPerBurst / group
	var starts [groups]time.Time
	visible := make(chan [groups]time.Time, 1)
	done := make(chan struct{})
	defer close(done)
	go func() {
		var times [groups]time.Time
		ticker := time.NewTicker(2 * time.Millisecond)
		defer ticker.Stop()
		for seen := 0; seen < groups; {
			select {
			case <-done:
				return
			case <-ticker.C:
			}
			total := count()
			now := time.Now()
			for seen < groups && float64((seen+1)*group) <= total {
				times[seen] = now
				seen++
			}
		}
		visible <- times
	}()
	samples := make([]time.Duration, callsPerBurst)
	for id := uint16(1); id <= callsPerBurst; id++ {
		start := time.Now()
		if (id-1)%group == 0 {
			starts[(id-1)/group] = start
		}
		send(id)
		samples[id-1] = time.Since(start)
	}
	var ends [groups]time.Time
	select {
	case ends = <-visible:
	case <-time.After(6 * time.Second):
		t.Fatalf("protocol requests %.0f, expected %d", count(), callsPerBurst)
	}
	var latency [groups]time.Duration
	for i, end := range ends {
		latency[i] = end.Sub(starts[i])
	}
	slices.Sort(samples)
	slices.Sort(latency[:])
	return burstTiming{elapsed: ends[groups-1].Sub(starts[0]), senderP99: samples[(callsPerBurst*99+99)/100-1], visibleP99: latency[(groups*99+99)/100-1]}
}

func outputDrained(m map[string]float64, total, previousBatches float64, enabled bool) bool {
	if m["packetd_handled_roundtrips_total"] != total {
		return false
	}
	if !enabled {
		return true
	}
	// Prometheus samples each collector separately. Written records can
	// include the last batch before its duration or queue gauges are visible.
	// The recovery probe is sent after drain, so it must start a new batch.
	return m[localWritten]+m[localDropped] == total && m[acceptedSpans]+m[droppedSpans] == total &&
		m[localWrites] > previousBatches && m[localWrites] == m[localQueue+"wait_seconds_count"] &&
		m[localQueue+"size"] == 0 && m[localQueue+"bytes"] == 0 && m[localQueue+"oldest_seconds"] == 0 &&
		m["packetd_trace_export_queue_size"] == 0
}

func TestOutputDrainRequiresCompleteBatch(t *testing.T) {
	m := map[string]float64{
		"packetd_handled_roundtrips_total": 2049,
		localWritten:                       2049,
		acceptedSpans:                      2049,
		localQueue + "wait_seconds_count":  135,
		localWrites:                        134,
	}
	require.False(t, outputDrained(m, 2049, 134, true), "write histogram still pending")
	m[localWrites] = 135
	require.True(t, outputDrained(m, 2049, 134, true))
	require.False(t, outputDrained(m, 2049, 135, true), "no new batch for the recovery probe")
	for _, key := range []string{localQueue + "size", localQueue + "bytes", localQueue + "oldest_seconds", "packetd_trace_export_queue_size"} {
		m[key] = 1
		require.False(t, outputDrained(m, 2049, 134, true), "stale %s", key)
		m[key] = 0
	}
	m[acceptedSpans]--
	require.False(t, outputDrained(m, 2049, 134, true), "unconfirmed recovery probe")
	m = map[string]float64{"packetd_handled_roundtrips_total": 2049}
	require.True(t, outputDrained(m, 2049, 0, false))
	require.False(t, outputDrained(m, 2049, 0, true))
}

func runOutputPressure(t *testing.T, mode string) {
	const calls = callsPerBurst
	const capacity = 128
	enabled := mode != "off"
	slowLocal := mode == "slow_file" || mode == "slow_both"
	slowTrace := mode == "slow_both"
	port, send := dnsTraffic(t)
	writer, read, output := outputPipe(t)
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	if !slowLocal {
		read()
	}
	if !slowTrace {
		release()
	}
	var received atomic.Int64
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		req := ptraceotlp.NewExportRequest()
		if err != nil || req.UnmarshalProto(payload) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received.Add(int64(req.Traces().SpanCount()))
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	t.Cleanup(collector.Close)
	defer release()
	defer read()
	listener := listen(t)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	iface := "lo"
	if runtime.GOOS == "darwin" {
		iface = "lo0"
	}
	policy := func(slow bool) string {
		if slow {
			return "drop_newest"
		}
		return "block"
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "capture.log")
	cfg := fmt.Sprintf(`server:
  enabled: true
  address: %q
logger:
  filename: %q
  stdout: false
  level: info
controller:
  roundTripQueueSize: 256
  roundTripWorkers: 4
sniffer:
  ifaces: %s
  noPromisc: true
  protocols:
    rules:
      - protocol: dns
        ports: [%d]
processor:
  - name: roundtripstotraces
    config: {}
  - name: roundtripstometrics
    config: {}
pipeline:
  - name: outputs
    processors: [roundtripstotraces, roundtripstometrics]
metricsStorage:
exporter:
  roundtrips:
    enabled: %t
    console: true
    async: true
    queueFullPolicy: %s
    queueSize: %d
    maxQueueBytes: 131072
    batchSize: 16
    flushInterval: 10ms
  traces:
    enabled: %t
    endpoint: %s/v1/traces
    batch: 16
    interval: 20ms
    timeout: 20s
    queueFullPolicy: %s
    queueSize: %d
`, address, log, iface, port, enabled, policy(slowLocal), capacity, enabled, collector.URL, policy(slowTrace), capacity)
	config := filepath.Join(dir, "agent.yaml")
	require.NoError(t, os.WriteFile(config, []byte(cfg), 0600))
	_, stop, _ := startProcessTo(t, writer, "agent", "--config", config)
	require.NoError(t, writer.Close())
	client := &http.Client{Timeout: 2 * time.Second}
	defer client.CloseIdleConnections()
	metrics := func() map[string]float64 { return readMetrics(client, "http://"+address+"/metrics") }
	protocolCount := func() float64 {
		var n float64
		for k, v := range readMetrics(client, "http://"+address+"/protocol/metrics") {
			if k == "dns_requests_total" || strings.HasPrefix(k, "dns_requests_total{") {
				n += v
			}
		}
		return n
	}
	require.Eventually(t, func() bool {
		b, _ := os.ReadFile(log)
		return bytes.Contains(b, []byte("sniffer add device")) && metrics()["packetd_roundtrip_queue_capacity"] == 256
	}, 10*time.Second, 20*time.Millisecond)

	timing := measureBurst(t, send, protocolCount)
	var m map[string]float64
	require.Eventually(t, func() bool {
		m = metrics()
		return m["packetd_handled_roundtrips_total"] == calls && (!slowLocal || m[localDropped] > 0) && (!slowTrace || m[droppedSpans] > 0)
	}, 3*time.Second, 10*time.Millisecond)
	require.Zero(t, m["packetd_roundtrip_queue_size"])
	require.Zero(t, m["packetd_panic_total"])
	require.Zero(t, m["packetd_roundtrip_encoding_errors_total"])
	if slowLocal {
		require.Equal(t, float64(capacity), m[localQueue+"capacity"])
		require.LessOrEqual(t, m[localQueue+"size"], float64(capacity))
		require.Greater(t, m[localQueue+"oldest_seconds"], 0.)
		require.Positive(t, m[localQueue+"bytes"])
		require.LessOrEqual(t, m[localQueue+"bytes"], m[localQueue+"max_bytes"])
		inFlight := calls - m[localWritten] - m[localDropped] - m[localQueue+"size"]
		require.GreaterOrEqual(t, inFlight, 1.)
		require.LessOrEqual(t, inFlight, 16.)
	} else {
		require.Zero(t, m[localDropped])
	}
	if slowTrace {
		require.Equal(t, float64(capacity), m["packetd_trace_export_queue_size"])
		require.Zero(t, m[acceptedSpans])
	} else {
		require.Zero(t, m[droppedSpans])
	}
	var lost float64
	reported := false
	for k, v := range m {
		if strings.HasPrefix(k, "packetd_sniffer_dropped_packets_total{") {
			lost += v
			reported = true
		}
	}
	require.True(t, reported)
	require.Zero(t, lost)
	read()
	release()
	var drained map[string]float64
	waitForDrain := func(total float64) {
		t.Helper()
		previous := drained[localWrites]
		require.Eventually(t, func() bool {
			drained = metrics()
			return outputDrained(drained, total, previous, enabled)
		}, 5*time.Second, 10*time.Millisecond)
	}
	waitForDrain(calls)
	send(calls + 1)
	waitForDrain(calls + 1)
	require.Equal(t, float64(calls+1), protocolCount())
	require.Equal(t, m[localDropped], drained[localDropped])
	require.Equal(t, m[droppedSpans], drained[droppedSpans])
	require.Equal(t, float64(received.Load()), drained[acceptedSpans])
	require.Zero(t, drained[localQueue+"size"])
	require.Zero(t, drained[localQueue+"bytes"])
	require.Zero(t, drained[localQueue+"oldest_seconds"])
	require.Zero(t, drained["packetd_trace_export_queue_size"])
	shutdown := time.Now()
	stop()
	stopTime := time.Since(shutdown)
	seen := make(map[uint16]bool)
	for _, line := range bytes.Split(output(), []byte{'\n'}) {
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var row struct {
			Proto   string
			Request struct {
				Message struct{ Header struct{ ID uint16 } }
			}
		}
		require.NoError(t, json.Unmarshal(line, &row))
		require.Equal(t, "dns", row.Proto)
		id := row.Request.Message.Header.ID
		require.True(t, id > 0 && id <= calls+1 && !seen[id], "missing or duplicate DNS ID %d", id)
		seen[id] = true
	}
	require.Equal(t, drained[localWritten], float64(len(seen)))
	require.Equal(t, enabled, seen[calls+1])
	if enabled {
		require.Positive(t, drained[localQueue+"wait_seconds_count"])
		require.Equal(t, drained[localQueue+"wait_seconds_count"], drained[localWrites])
	}
	t.Logf("output=%s calls=%d recovery_probe=1 elapsed_ms=%.3f calls_per_second=%.1f sender_p99_us=%.2f visible_p99_ms=%.3f kernel_drops=%.0f json_written=%.0f json_dropped=%.0f accepted=%.0f trace_dropped=%.0f queued=%.0f queue_bytes=%.0f oldest_ms=%.2f wait_ms_sum=%.2f batches=%.0f heap=%.0f rss=%.0f goroutines=%.0f stop_ms=%.2f",
		mode, calls, timing.elapsed.Seconds()*1e3, calls/timing.elapsed.Seconds(), timing.senderP99.Seconds()*1e6, timing.visibleP99.Seconds()*1e3, lost, drained[localWritten], drained[localDropped], drained[acceptedSpans], drained[droppedSpans], m[localQueue+"size"], m[localQueue+"bytes"], m[localQueue+"oldest_seconds"]*1e3, drained[localQueue+"wait_seconds_sum"]*1e3, drained[localQueue+"wait_seconds_count"], m["go_memstats_heap_alloc_bytes"], m["process_resident_memory_bytes"], m["go_goroutines"], stopTime.Seconds()*1e3)
}
