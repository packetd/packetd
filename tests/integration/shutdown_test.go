package integration

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Keep the real process, signal handling and file descriptors in the test.
// An outer timeout kills regressions, but a killed process cannot pass.
type shutdownProcess struct {
	cmd    *exec.Cmd
	done   chan struct{}
	stderr string
	err    error
}

func startShutdownProcess(t *testing.T, stdout, stderr *os.File, args ...string) *shutdownProcess {
	t.Helper()
	bin, err := filepath.Abs(os.Getenv("PACKETD_BIN"))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = t.TempDir()
	p := &shutdownProcess{cmd: cmd, done: make(chan struct{})}
	if stderr == nil {
		p.stderr = filepath.Join(cmd.Dir, "stderr")
		stderr, err = os.Create(p.stderr)
		require.NoError(t, err)
	}
	defer func() { require.NoError(t, stderr.Close()) }()
	if stdout != nil {
		defer func() { require.NoError(t, stdout.Close()) }()
	}
	cmd.Stderr = stderr
	cmd.Stdout = stdout
	require.NoError(t, cmd.Start())
	go func() { p.err = cmd.Wait(); close(p.done) }()
	t.Cleanup(func() {
		cancel()
		<-p.done
		if t.Failed() && p.stderr != "" {
			msg, _ := os.ReadFile(p.stderr)
			t.Logf("child exit=%v stderr=%s", p.err, msg)
		}
	})
	return p
}

func (p *shutdownProcess) signal(t *testing.T, s os.Signal) {
	t.Helper()
	require.NoError(t, p.cmd.Process.Signal(s))
}

func (p *shutdownProcess) wait(t *testing.T, code int) string {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(3 * time.Second):
		t.Fatal("packetd did not exit within 3s")
	}
	var b []byte
	if p.stderr != "" {
		var err error
		b, err = os.ReadFile(p.stderr)
		require.NoError(t, err)
	}
	require.Equal(t, code, p.cmd.ProcessState.ExitCode(), "stderr: %s", b)
	require.NotContains(t, string(b), "DATA RACE")
	return string(b)
}

func TestShutdown(t *testing.T) {
	if os.Getenv("PACKETD_BIN") == "" {
		t.Skip("set PACKETD_BIN or use make test-shutdown")
	}
	var dns exchange
	for _, ex := range examples(t) {
		if ex.protocol == "dns" {
			dns = ex
		}
	}
	require.NotEmpty(t, dns.protocol)
	cases := make([]exchange, 2048)
	for i := range cases {
		cases[i] = dns
		cases[i].request = bytes.Clone(dns.request)
		cases[i].response = bytes.Clone(dns.response)
		binary.BigEndian.PutUint16(cases[i].request, uint16(i+1))
		binary.BigEndian.PutUint16(cases[i].response, uint16(i+1))
	}
	input, _ := capture(t, cases)
	for _, mode := range []string{"sync", "async", "recover"} {
		t.Run(mode, func(t *testing.T) { checkAgentShutdown(t, mode, input, len(cases)) })
	}

	single, _ := capture(t, []exchange{dns})
	for _, mode := range []string{"second_interrupt", "second_terminate", "watch_timeout", "blocked_stderr", "closed_stderr"} {
		t.Run(mode, func(t *testing.T) { checkWatchShutdown(t, mode, single, dns.port) })
	}
	for _, mode := range []string{"blocked_collector", "blocked_reload"} {
		t.Run(mode, func(t *testing.T) { checkStalledAgent(t, mode, single) })
	}
	t.Run("invalid_flag", func(t *testing.T) {
		p := startShutdownProcess(t, nil, nil, "watch", "--shutdown-timeout=invalid")
		require.Contains(t, p.wait(t, 1), "--shutdown-timeout")
	})
}

func checkAgentShutdown(t *testing.T, mode, input string, total int) {
	t.Helper()
	l := listen(t)
	addr := l.Addr().String()
	require.NoError(t, l.Close())
	capacity, timeout := 2, 300*time.Millisecond
	if mode == "recover" {
		capacity, timeout = total, 5*time.Second
	}
	config := fmt.Sprintf(`shutdownTimeout: %s
server:
  enabled: true
  address: %q
logger:
  filename: capture.log
controller:
  roundTripQueueSize: 2
  roundTripWorkers: 1
processor:
pipeline:
metricsStorage:
sniffer:
  file: %q
  protocols:
    rules:
      - protocol: dns
        ports: [10053]
exporter:
  roundtrips:
    enabled: true
    console: true
    async: %t
    batchSize: 1
    queueSize: %d
`, timeout, addr, input, mode != "sync", capacity)
	path := filepath.Join(t.TempDir(), "agent.yaml")
	require.NoError(t, os.WriteFile(path, []byte(config), 0o600))
	writer, read, output := outputPipe(t)
	p := startShutdownProcess(t, writer, nil, "agent", "--config", path)
	client := &http.Client{Timeout: 500 * time.Millisecond}
	defer client.CloseIdleConnections()
	metrics := func() map[string]float64 { return readMetrics(client, "http://"+addr+"/metrics") }
	pending := 1
	if mode == "async" {
		pending = 4 // writing, two queued, one producer waiting
	}
	require.Eventually(t, func() bool {
		m := metrics()
		if m[localWritten] == 0 {
			return false
		}
		handled := m["packetd_handled_roundtrips_total"]
		if mode == "recover" {
			return handled == float64(total) && m[localQueue+"size"] > 0
		}
		return m["packetd_roundtrip_queue_size"] == 2 && handled == m[localWritten]+float64(pending)
	}, 6*time.Second, 20*time.Millisecond)
	start := time.Now()
	p.signal(t, syscall.SIGTERM)
	if mode == "recover" {
		require.Eventually(t, func() bool { return metrics() == nil }, time.Second, 10*time.Millisecond)
		read()
		require.Empty(t, p.wait(t, 0))
		lines := bytes.Split(output(), []byte{'\n'})
		require.Len(t, lines, total+1)
		require.Empty(t, lines[total])
		seen := make(map[int]bool, total)
		for _, line := range lines[:total] {
			var row struct {
				Request struct {
					Message struct{ Header struct{ ID int } }
				}
			}
			require.NoError(t, json.Unmarshal(line, &row))
			id := row.Request.Message.Header.ID
			require.True(t, id > 0 && id <= total && !seen[id], "invalid or duplicate DNS ID %d", id)
			seen[id] = true
		}
		t.Logf("drained %d distinct DNS IDs", len(seen))
	} else {
		msg := p.wait(t, 124)
		require.GreaterOrEqual(t, time.Since(start), timeout)
		require.Contains(t, msg, "reason=timeout")
		require.Contains(t, msg, fmt.Sprintf("queued_roundtrips=2 pending_json=%d pending_spans=0", pending))
		require.NotContains(t, strings.ToLower(msg), "demo.test")
		t.Log(strings.TrimSpace(msg))
	}
	t.Logf("mode=%s elapsed=%s exit=%d", mode, time.Since(start), p.cmd.ProcessState.ExitCode())
}
