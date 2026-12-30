package integration

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
)

type collectorDemo struct {
	project string
	dir     string
}

func (d collectorDemo) command(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	prefix := []string{"compose", "-p", d.project, "-f", "../../examples/otel-collector/compose.yaml"}
	cmd := exec.CommandContext(ctx, "docker", append(prefix, args...)...)
	cmd.Env = append(os.Environ(), "PACKETD_OTEL_DIR="+d.dir, fmt.Sprintf("PACKETD_OTEL_USER=%d:%d", os.Getuid(), os.Getgid()),
		"PACKETD_OTLP_PORT=", "PACKETD_TELEMETRY_PORT=", "PACKETD_QUEUE_REQUESTS=8")
	data, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(data)), err
}

func (d collectorDemo) run(t *testing.T, args ...string) string {
	t.Helper()
	out, err := d.command(args...)
	require.NoErrorf(t, err, "docker compose %v: %s", args, out)
	return out
}

func newDemo(t *testing.T) collectorDemo {
	t.Helper()
	if os.Getenv("PACKETD_COLLECTOR") != "1" {
		t.Skip("requires Docker Compose and loopback capture")
	}
	d := collectorDemo{project: fmt.Sprintf("packetd-test-%d-%d", os.Getpid(), time.Now().UnixNano()), dir: t.TempDir()}
	for _, dir := range []string{"backend", "queue"} {
		require.NoError(t, os.Mkdir(filepath.Join(d.dir, dir), 0700))
	}
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := d.command("logs", "--tail=40")
			t.Log(out)
		}
		out, err := d.command("down", "--timeout", "3", "--remove-orphans")
		if err != nil {
			t.Errorf("cleanup %s: %v %s", d.project, err, out)
		}
	})
	return d
}

func (d collectorDemo) queueDepth(t *testing.T) func() int {
	t.Helper()
	addr := d.run(t, "port", "collector", "8888")
	client := http.Client{Timeout: time.Second}
	return func() int {
		resp, err := client.Get("http://" + addr + "/metrics")
		if err != nil {
			return -1
		}
		defer func() { _ = resp.Body.Close() }()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			return -1
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			if strings.HasPrefix(line, "otelcol_exporter_queue_size{") {
				fields := strings.Fields(line)
				n, err := strconv.Atoi(fields[len(fields)-1])
				if err == nil {
					return n
				}
			}
		}
		return -1
	}
}

func spanIDs(req ptraceotlp.ExportRequest) []string {
	var ids []string
	res := req.Traces().ResourceSpans()
	for i := 0; i < res.Len(); i++ {
		scopes := res.At(i).ScopeSpans()
		for j := 0; j < scopes.Len(); j++ {
			spans := scopes.At(j).Spans()
			for k := 0; k < spans.Len(); k++ {
				s := spans.At(k)
				ids = append(ids, s.TraceID().String()+"/"+s.SpanID().String())
			}
		}
	}
	return ids
}

// Record only the identities for which the real collector returned a full receipt.
func observeReceipts(t *testing.T, endpoint string) (string, func() map[string]bool) {
	t.Helper()
	var mu sync.Mutex
	accepted := map[string]bool{}
	client := http.Client{Timeout: 5 * time.Second}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		req := ptraceotlp.NewExportRequest()
		if err != nil || req.UnmarshalProto(b) != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		response, err := client.Post(endpoint+"/v1/traces", "application/x-protobuf", bytes.NewReader(b))
		if err != nil {
			t.Errorf("forwarding to collector: %v", err)
			http.Error(w, "failed to forward", http.StatusBadGateway)
			return
		}
		defer func() { _ = response.Body.Close() }()
		result, err := io.ReadAll(response.Body)
		if err != nil {
			t.Error(err)
			http.Error(w, "invalid receipt", http.StatusBadGateway)
			return
		}
		receipt := ptraceotlp.NewExportResponse()
		if response.StatusCode == http.StatusOK && receipt.UnmarshalProto(result) == nil && receipt.PartialSuccess().RejectedSpans() == 0 {
			mu.Lock()
			for _, id := range spanIDs(req) {
				accepted[id] = true
			}
			mu.Unlock()
		}
		w.Header().Set("Content-Type", response.Header.Get("Content-Type"))
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(result)
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL, func() map[string]bool { mu.Lock(); defer mu.Unlock(); return maps.Clone(accepted) }
}

func (d collectorDemo) delivered() (map[string]bool, int, error) {
	data, err := os.ReadFile(filepath.Join(d.dir, "backend", "traces.jsonl"))
	if err != nil {
		return nil, 0, err
	}
	ids := map[string]bool{}
	var duplicates int
	for line := range bytes.Lines(data) {
		req := ptraceotlp.NewExportRequest()
		if err := req.UnmarshalJSON(line); err != nil {
			return nil, 0, err
		}
		for _, id := range spanIDs(req) {
			if ids[id] {
				duplicates++
			}
			ids[id] = true
		}
	}
	return ids, duplicates, nil
}

func TestCollectorRecovery(t *testing.T) {
	d := newDemo(t)
	t.Setenv("PACKETD_QUEUE_ACCESS", "rw")
	d.run(t, "up", "-d", "collector")
	depth := d.queueDepth(t)
	require.Eventually(t, func() bool { return depth() == 0 }, 20*time.Second, 200*time.Millisecond)
	otlp, accepted := observeReceipts(t, "http://"+d.run(t, "port", "collector", "4318"))
	agent := runTraceAgent(t, otlp, "", true)
	// No backend exists yet. Submit more single-span batches than the queue can hold.
	const offered = 18
	for range offered / 3 {
		agent.send()
	}
	var m map[string]float64
	require.Eventually(t, func() bool {
		m = agent.metrics()
		return m[acceptedSpans]+m[`packetd_trace_export_spans_total{result="unconfirmed"}`]+
			m[`packetd_trace_export_spans_total{result="rejected"}`] == offered
	}, 10*time.Second, 100*time.Millisecond)
	agent.stop()
	want := accepted()
	require.Len(t, want, 8, "the collector should accept exactly one queue of requests")
	require.Equal(t, float64(len(want)), m[acceptedSpans])
	require.Less(t, len(want), offered, "expected backpressure from the full collector queue")
	require.Equal(t, 8, depth())
	t.Logf("offered=%d confirmed=%d not_confirmed=%d queued=%d", offered, len(want), offered-len(want), depth())
	d.run(t, "kill", "-s", "SIGKILL", "collector")
	d.run(t, "up", "-d", "--force-recreate", "collector")
	depth = d.queueDepth(t)
	require.Eventually(t, func() bool { return depth() > 0 }, 20*time.Second, 200*time.Millisecond)
	d.run(t, "up", "-d", "backend")
	var got map[string]bool
	var duplicates int
	var err error
	require.Eventually(t, func() bool {
		got, duplicates, err = d.delivered()
		return err == nil && len(got) >= len(want) && depth() == 0
	}, 30*time.Second, 200*time.Millisecond)
	require.NoError(t, err)
	require.Equal(t, want, got)
	t.Logf("recovered=%d duplicates=%d missing=0", len(got), duplicates)
}

func TestCollectorReadOnlyQueue(t *testing.T) {
	d := newDemo(t)
	t.Setenv("PACKETD_QUEUE_ACCESS", "ro")
	d.run(t, "up", "-d", "collector")
	require.Eventually(t, func() bool {
		logs, _ := d.command("logs", "collector")
		return strings.Contains(logs, "read-only file system") || strings.Contains(logs, "permission denied")
	}, 15*time.Second, 300*time.Millisecond)
	require.Eventually(t, func() bool {
		out, err := d.command("ps", "--status", "exited", "-q", "collector")
		return err == nil && out != ""
	}, 10*time.Second, 300*time.Millisecond)
}

// A collector cannot restore what was still in the agent at process exit.
func TestCollectorBeforeHandoff(t *testing.T) {
	if os.Getenv("PACKETD_COLLECTOR") != "1" {
		t.Skip("requires loopback capture")
	}
	var requests atomic.Int64
	started := make(chan struct{})
	blocked := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if requests.Add(1) == 1 {
			close(started)
		}
		<-r.Context().Done()
	}))
	t.Cleanup(blocked.Close)
	agent := runTraceAgent(t, blocked.URL, "    queueSize: 8", true)
	agent.send()
	agent.send()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("missing initial request")
	}
	require.Eventually(t, func() bool {
		m := agent.metrics()
		return m["packetd_handled_roundtrips_total"] == 6 && m["packetd_trace_export_queue_size"] > 0 && m[acceptedSpans] == 0
	}, 5*time.Second, 100*time.Millisecond)
	agent.kill()
	require.EqualValues(t, 1, requests.Load())
	t.Log("six local calls, one in flight, zero acknowledged at forced agent exit")
}
