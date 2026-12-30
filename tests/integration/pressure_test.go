package integration

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
)

type traceAgent struct {
	log     string
	stop    func()
	kill    func()
	metrics func() map[string]float64
	send    func()
}

func runTraceAgent(t *testing.T, endpoint, options string, enabled bool) traceAgent {
	t.Helper()
	addr := listen(t)
	server := addr.Addr().String()
	require.NoError(t, addr.Close())
	iface := "lo"
	if runtime.GOOS == "darwin" {
		iface = "lo0"
	}
	var rules strings.Builder
	var sends []func()
	for _, c := range examples(t) {
		if c.protocol != "http" && c.protocol != "redis" && c.protocol != "dns" {
			continue
		}
		sends = append(sends, bind(t, &c))
		fmt.Fprintf(&rules, "      - protocol: %s\n        ports: [%d]\n", c.protocol, c.port)
	}
	cfg := fmt.Sprintf(`server:
  enabled: true
  address: %q
logger:
  stdout: true
controller:
sniffer:
  ifaces: %s
  noPromisc: true
  protocols:
    rules:
%s
processor:
  - name: roundtripstotraces
    config: {}
pipeline:
  - name: traces/test
    processors: [roundtripstotraces]
metricsStorage:
exporter:
  traces:
    enabled: %t
    endpoint: %s/v1/traces
    batch: 1
    interval: 1s
    timeout: 15s
%s
  roundtrips:
    enabled: true
    console: true
`, server, iface, rules.String(), enabled, endpoint, options)
	path := filepath.Join(t.TempDir(), "agent.yaml")
	require.NoError(t, os.WriteFile(path, []byte(cfg), 0600))
	log, stop, kill := startProcess(t, "agent", "--config", path)
	client := http.Client{Timeout: time.Second}
	metrics := func() map[string]float64 { return readMetrics(&client, "http://"+server+"/metrics") }
	require.Eventually(t, func() bool {
		b, _ := os.ReadFile(log)
		return bytes.Contains(b, []byte("sniffer add device")) && len(metrics()) > 0
	}, 10*time.Second, 50*time.Millisecond)
	return traceAgent{log: log, stop: stop, kill: kill, metrics: metrics, send: func() {
		for _, send := range sends {
			send()
		}
	}}
}

func readMetrics(client *http.Client, url string) map[string]float64 {
	r, err := client.Get(url)
	if err != nil {
		return nil
	}
	defer func() { _ = r.Body.Close() }()
	b, err := io.ReadAll(r.Body)
	if err != nil || r.StatusCode != http.StatusOK {
		return nil
	}
	m := map[string]float64{}
	for line := range strings.SplitSeq(string(b), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		// Interface names such as "pcap.device: lo0" contain spaces inside quotes.
		if sep := strings.LastIndexByte(line, ' '); sep > 0 {
			if v, err := strconv.ParseFloat(line[sep+1:], 64); err == nil {
				m[line[:sep]] = v
			}
		}
	}
	return m
}

const sampledOutSpans = "packetd_trace_export_sampled_out_spans_total"

const acceptedSpans = `packetd_trace_export_spans_total{result="accepted"}`
const droppedSpans = `packetd_trace_export_dropped_spans_total{reason="queue_full"}`

func TestTracePressure(t *testing.T) {
	if os.Getenv("PACKETD_PRESSURE") != "1" {
		t.Skip("requires live loopback capture")
	}
	for _, mode := range []string{"disabled", "sampled_out", "healthy", "block", "block_small", "drop_newest"} {
		t.Run(mode, func(t *testing.T) {
			const calls = 96
			var received atomic.Int64
			gate := make(chan struct{})
			release := sync.OnceFunc(func() { close(gate) })
			if mode == "disabled" || mode == "healthy" || mode == "sampled_out" {
				release()
			}
			sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, err := io.ReadAll(r.Body)
				req := ptraceotlp.NewExportRequest()
				if err != nil || req.UnmarshalProto(b) != nil {
					http.Error(w, "bad request", http.StatusBadRequest)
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
			t.Cleanup(sink.Close)
			defer release()
			options := ""
			if mode == "sampled_out" {
				options = "    sampleRate: 0"
			}
			if mode == "block_small" {
				options = "    queueSize: 2"
			}
			if mode == "drop_newest" {
				options = "    queueSize: 2\n    queueFullPolicy: drop_newest"
			}
			agent := runTraceAgent(t, sink.URL, options, mode != "disabled")
			startTime := time.Now()
			for range calls / 3 {
				agent.send()
			}
			// Inject the same minimum outage after the first in-flight request.
			// For drop_newest keep the gate closed until we've sampled the full queue.
			var outage *time.Timer
			if mode == "block" || mode == "block_small" || mode == "drop_newest" {
				require.Eventually(t, func() bool { return received.Load() == 1 }, 5*time.Second, 10*time.Millisecond)
				if mode == "drop_newest" {
					outage = time.NewTimer(500 * time.Millisecond)
					defer outage.Stop()
				} else {
					timer := time.AfterFunc(500*time.Millisecond, release)
					defer timer.Stop()
				}
			}
			require.Eventually(t, func() bool {
				rows, err := records(agent.log)
				return err == nil && len(rows) >= calls
			}, 10*time.Second, 10*time.Millisecond)
			elapsed := time.Since(startTime)
			if mode == "drop_newest" {
				var stalled map[string]float64
				require.Eventually(t, func() bool {
					stalled = agent.metrics()
					return stalled[droppedSpans] > 0 && stalled["packetd_trace_export_queue_size"] == 2
				}, 3*time.Second, 20*time.Millisecond)
				<-outage.C
				require.Equal(t, 2.0, stalled["packetd_trace_export_queue_capacity"])
			}
			release()
			var m map[string]float64
			require.Eventually(t, func() bool {
				m = agent.metrics()
				return m["packetd_handled_roundtrips_total"] == calls && (mode == "disabled" || m[acceptedSpans]+m[droppedSpans]+m[sampledOutSpans] == calls)
			}, 8*time.Second, 20*time.Millisecond)
			require.Equal(t, float64(received.Load()), m[acceptedSpans])
			require.Zero(t, m["packetd_trace_export_queue_size"])
			require.Equal(t, m[acceptedSpans], m["packetd_trace_export_duration_seconds_count"])
			require.Contains(t, m, sampledOutSpans)
			require.Zero(t, m["packetd_trace_export_build_errors_total"])
			if mode == "sampled_out" {
				require.Equal(t, float64(calls), m[sampledOutSpans])
				require.Zero(t, received.Load())
			} else {
				require.Zero(t, m[sampledOutSpans])
			}
			require.Contains(t, m, droppedSpans)
			if mode != "drop_newest" {
				require.Zero(t, m[droppedSpans])
			}
			var lost float64
			var reported bool
			for key, v := range m {
				if strings.HasPrefix(key, "packetd_sniffer_dropped_packets_total{") {
					lost += v
					reported = true
				}
			}
			require.True(t, reported, "no sniffer drop metric")
			require.Zero(t, lost, "loopback capture reported a kernel drop")
			shutdown := time.Now()
			agent.stop()
			stop := time.Since(shutdown)
			rows, err := records(agent.log)
			require.NoError(t, err)
			counts := map[string]int{}
			for _, r := range rows {
				counts[r["Proto"].(string)]++
			}
			require.Equal(t, map[string]int{"http": calls / 3, "redis": calls / 3, "dns": calls / 3}, counts)
			t.Logf("mode=%s calls=%d elapsed_ms=%.2f calls_per_second=%.2f accepted=%.0f dropped=%.0f sampled_out=%.0f kernel_drops=%.0f heap=%.0f rss=%.0f stop_ms=%.2f", mode, calls, elapsed.Seconds()*1000, calls/elapsed.Seconds(), m[acceptedSpans], m[droppedSpans], m[sampledOutSpans], lost, m["go_memstats_heap_alloc_bytes"], m["process_resident_memory_bytes"], stop.Seconds()*1000)
		})
	}
}
