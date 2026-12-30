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
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type row map[string]any

func start(t *testing.T, args ...string) string {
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
	cmd.Stderr = out
	require.NoError(t, cmd.Start())
	require.NoError(t, out.Close())
	t.Cleanup(func() {
		defer cancel()
		_ = cmd.Process.Signal(os.Interrupt)
		timer := time.AfterFunc(5*time.Second, cancel)
		defer timer.Stop()
		if err := cmd.Wait(); err != nil {
			t.Errorf("packetd: %v", err)
		}
		if t.Failed() {
			data, _ := os.ReadFile(path)
			t.Logf("%s", data)
		}
	})
	return path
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

func assertCalls(t *testing.T, path string, cases []exchange) {
	raw, err := os.ReadFile("golden.json")
	require.NoError(t, err)
	var want map[string]row
	require.NoError(t, json.Unmarshal(raw, &want))
	require.Len(t, want, len(cases))
	require.Eventually(t, func() bool { r, e := records(path); return e == nil && len(r) >= len(cases) }, 10*time.Second, 100*time.Millisecond)
	rows, err := records(path)
	require.NoError(t, err)
	require.Len(t, rows, len(cases))
	for _, r := range rows {
		proto := r["Proto"].(string)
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
}

func TestReplay(t *testing.T) {
	cases := examples(t)
	args := []string{"watch", "--console", "--pcap-file", capture(t, cases)}
	for _, c := range cases {
		args = append(args, "--proto", fmt.Sprintf("%s;%d", c.protocol, c.port))
	}
	path := start(t, args...)
	assertCalls(t, path, cases)
}
