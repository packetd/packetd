package integration

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
)

// Connect stderr to an unread pipe. Fill it before starting the child so
// even a single diagnostic would block. A closed reader exercises EPIPE.
func stalledStderr(t *testing.T, closed bool) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	if closed {
		require.NoError(t, r.Close())
		return w
	}
	fd := int(w.Fd())
	require.NoError(t, syscall.SetNonblock(fd, true))
	for _, size := range []int{4096, 1} {
		block := make([]byte, size)
		for {
			_, err = syscall.Write(fd, block)
			if err == syscall.EAGAIN {
				break
			}
			require.NoError(t, err)
		}
	}
	require.NoError(t, syscall.SetNonblock(fd, false))
	return w
}

func checkWatchShutdown(t *testing.T, mode, input string, port int) {
	t.Helper()
	// A FIFO with no reader blocks the actual file open, even for one record.
	fifo := filepath.Join(t.TempDir(), "blocked.jsonl")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	args := []string{"watch", "--pcap-file", input, "--proto", fmt.Sprintf("dns;%d", port), "--roundtrips.file", fifo}
	var stderr *os.File
	sig := os.Interrupt
	code := 124
	switch mode {
	case "second_interrupt":
		code = 130 // no timeout configured
	case "second_terminate":
		sig, code = syscall.SIGTERM, 143
		args = append(args, "--shutdown-timeout", "1m")
	default:
		args = append(args, "--shutdown-timeout", "300ms")
		if mode == "blocked_stderr" || mode == "closed_stderr" {
			stderr = stalledStderr(t, mode == "closed_stderr")
		}
	}
	log := filepath.Join(t.TempDir(), "stdout")
	f, err := os.Create(log)
	require.NoError(t, err)
	p := startShutdownProcess(t, f, stderr, args...)
	require.Eventually(t, func() bool {
		b, _ := os.ReadFile(log)
		return bytes.Contains(b, []byte(") closed"))
	}, 5*time.Second, 10*time.Millisecond)
	start := time.Now()
	p.signal(t, sig)
	if code != 124 {
		select {
		case <-p.done:
			t.Fatal("first signal should wait for the FIFO")
		case <-time.After(150 * time.Millisecond):
		}
		p.signal(t, sig)
		require.Contains(t, p.wait(t, code), "reason="+mode)
	} else {
		msg := p.wait(t, code)
		if stderr == nil {
			require.Contains(t, msg, "reason=timeout")
		}
		require.GreaterOrEqual(t, time.Since(start), 300*time.Millisecond)
	}
	t.Logf("mode=%s elapsed=%s exit=%d", mode, time.Since(start), code)
}

// Expiry must cover I/O both before Stop (SIGHUP) and inside Stop (OTLP).
func checkStalledAgent(t *testing.T, mode, input string) {
	t.Helper()
	received := make(chan int, 1)
	release := make(chan struct{})
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, err := io.ReadAll(r.Body)
		req := ptraceotlp.NewExportRequest()
		if err != nil || req.UnmarshalProto(payload) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		received <- req.Traces().SpanCount()
		if mode == "blocked_collector" {
			<-release
		}
		w.Header().Set("Content-Type", "application/x-protobuf")
	}))
	t.Cleanup(collector.Close)
	defer close(release)
	config := fmt.Sprintf(`shutdownTimeout: 300ms
logger:
  filename: capture.log
controller:
server:
metricsStorage:
sniffer:
  file: %q
  protocols:
    rules:
      - protocol: dns
        ports: [10053]
processor:
  - name: roundtripstotraces
    config: {}
pipeline:
  - name: traces
    processors: [roundtripstotraces]
exporter:
  traces:
    enabled: true
    endpoint: %s/v1/traces
    batch: 1
    timeout: 10s
`, input, collector.URL)
	path := filepath.Join(t.TempDir(), "agent.yaml")
	require.NoError(t, os.WriteFile(path, []byte(config), 0o600))
	p := startShutdownProcess(t, nil, nil, "agent", "--config", path)
	select {
	case n := <-received:
		require.Equal(t, 1, n)
	case <-time.After(5 * time.Second):
		t.Fatal("did not receive an OTLP request")
	}
	pending := 1
	if mode == "blocked_reload" {
		// A nonblocking open succeeds only once packetd has begun reloading.
		require.NoError(t, os.Remove(path))
		require.NoError(t, syscall.Mkfifo(path, 0o600))
		p.signal(t, syscall.SIGHUP)
		var writer *os.File
		require.Eventually(t, func() bool {
			f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
			if err != nil {
				return false
			}
			writer = f
			return true
		}, 3*time.Second, 10*time.Millisecond)
		defer func() { require.NoError(t, writer.Close()) }()
		pending = 0
	}
	start := time.Now()
	p.signal(t, syscall.SIGTERM)
	msg := p.wait(t, 124)
	require.GreaterOrEqual(t, time.Since(start), 300*time.Millisecond)
	require.Contains(t, msg, fmt.Sprintf("reason=timeout queued_roundtrips=0 pending_json=0 pending_spans=%d", pending))
	t.Logf("mode=%s elapsed=%s exit=124 %s", mode, time.Since(start), strings.TrimSpace(msg))
}
