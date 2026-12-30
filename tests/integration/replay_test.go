package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type row map[string]any

func start(t *testing.T, args ...string) (string, func()) {
	t.Helper()
	path, stop, _ := startProcess(t, args...)
	return path, stop
}

func startProcess(t *testing.T, args ...string) (string, func(), func()) {
	t.Helper()
	return startProcessTo(t, nil, args...)
}

func startProcessTo(t *testing.T, stdout *os.File, args ...string) (string, func(), func()) {
	t.Helper()
	bin := os.Getenv("PACKETD_BIN")
	if bin == "" {
		t.Skip("set PACKETD_BIN or use make test-replay / test-e2e")
	}
	bin, err := filepath.Abs(bin)
	require.NoError(t, err)
	dir := t.TempDir()
	path := filepath.Join(dir, "agent.log")
	out, err := os.Create(path)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Stdout = out
	if stdout != nil {
		cmd.Stdout = stdout
	}
	cmd.Stderr = out
	require.NoError(t, cmd.Start())
	require.NoError(t, out.Close())
	var done sync.Once
	stop := func() {
		done.Do(func() {
			defer cancel()
			_ = cmd.Process.Signal(os.Interrupt)
			timer := time.AfterFunc(5*time.Second, cancel)
			defer timer.Stop()
			if err := cmd.Wait(); err != nil {
				t.Errorf("packetd: %v", err)
			}
		})
	}
	kill := func() {
		done.Do(func() {
			defer cancel()
			require.NoError(t, cmd.Process.Kill())
			require.Error(t, cmd.Wait())
		})
	}
	t.Cleanup(func() {
		stop()
		if t.Failed() {
			data, _ := os.ReadFile(path)
			t.Logf("%s", data)
		}
	})
	return path, stop, kill
}

func records(path string) ([]row, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rows []row
	for _, line := range bytes.Split(data, []byte("\n")) {
		if !bytes.HasPrefix(line, []byte("{")) {
			continue
		}
		var r row
		if err := json.Unmarshal(line, &r); err != nil {
			return nil, err
		}
		if r["Proto"] != nil {
			rows = append(rows, r)
		}
	}
	return rows, nil
}

func assertCalls(t *testing.T, path string, cases []exchange) []row {
	t.Helper()
	raw, err := os.ReadFile("golden.json")
	require.NoError(t, err)
	var want map[string]row
	require.NoError(t, json.Unmarshal(raw, &want))
	require.Len(t, want, len(cases))
	rows, err := records(path)
	require.NoError(t, err)
	require.Len(t, rows, len(cases))
	for _, r := range rows {
		proto, ok := r["Proto"].(string)
		require.True(t, ok, "missing protocol in %v", r)
		require.Contains(t, want, proto)
		for _, c := range cases {
			if c.protocol == proto && (proto == "http2" || proto == "grpc") {
				require.Equal(t, float64(len(c.request)), r["Request"].(map[string]any)["Size"])
				require.Equal(t, float64(len(c.response)), r["Response"].(map[string]any)["Size"])
			}
		}
		for key, value := range want[proto] {
			var actual any = map[string]any(r)
			for _, k := range strings.Split(key, ".") {
				m, ok := actual.(map[string]any)
				require.True(t, ok, "%s %s", proto, key)
				actual = m[k]
			}
			require.Equal(t, value, actual, "%s %s", proto, key)
		}
		delete(want, proto)
	}
	require.Empty(t, want)
	return rows
}

func TestReplay(t *testing.T) {
	cases := examples(t)
	pcap, times := capture(t, cases)
	args := []string{"watch", "--console", "--pcap-file", pcap}
	for _, c := range cases {
		args = append(args, "--proto", fmt.Sprintf("%s;%d", c.protocol, c.port))
	}
	for _, mode := range []string{"sync", "async"} {
		t.Run(mode, func(t *testing.T) {
			opts := args
			if mode == "async" {
				opts = append(opts, "--roundtrips.async", "--roundtrips.queue-size=2", "--roundtrips.batch-size=32", "--roundtrips.flush-interval=1m")
			}
			checkReplay(t, cases, times, opts)
		})
	}
}

func checkReplay(t *testing.T, cases []exchange, times map[string]interval, args []string) {
	t.Helper()
	path, stop := start(t, args...)
	// Wait for the offline reader to reach EOF, then drain the process before
	// checking the final file. A late or duplicated row must fail this test.
	require.Eventually(t, func() bool {
		b, err := os.ReadFile(path)
		return err == nil && bytes.Contains(b, []byte("pcap handle (")) && bytes.Contains(b, []byte(") closed"))
	}, 10*time.Second, 100*time.Millisecond)
	stop()
	for _, r := range assertCalls(t, path, cases) {
		proto := r["Proto"].(string)
		span := times[proto]
		for side, at := range map[string]time.Time{"Request": span.start, "Response": span.end} {
			got, err := time.Parse(time.RFC3339Nano, r[side].(map[string]any)["Time"].(string))
			require.NoError(t, err)
			require.True(t, at.Equal(got), "%s %s got %s, want %s", proto, side, got, at)
		}
		require.Equal(t, span.end.Sub(span.start).String(), r["Duration"], proto)
	}
}
