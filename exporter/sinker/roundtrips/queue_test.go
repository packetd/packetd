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

package roundtrips

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/exporter"
)

func outputCounts(t *testing.T) map[string]float64 {
	t.Helper()
	reg := prometheus.NewRegistry()
	reg.MustRegister(results)
	families, err := reg.Gather()
	require.NoError(t, err)
	counts := map[string]float64{}
	for _, family := range families {
		for _, m := range family.GetMetric() {
			counts[m.GetLabel()[0].GetValue()] = m.GetCounter().GetValue()
		}
	}
	return counts
}

type pausedWriter struct {
	start   chan struct{}
	release chan struct{}
	writes  chan string
	once    sync.Once
}

func (w *pausedWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.start) })
	<-w.release
	w.writes <- string(p)
	return len(p), nil
}

func pausedSink(t *testing.T, cfg exporter.RoundTripsConfig) (*Sinker, *pausedWriter, func()) {
	t.Helper()
	cfg.Async = true
	require.NoError(t, cfg.Validate())
	w := &pausedWriter{start: make(chan struct{}), release: make(chan struct{}), writes: make(chan string, 16)}
	release := sync.OnceFunc(func() { close(w.release) })
	s := newSink(cfg, w, nil)
	t.Cleanup(func() { release(); s.Close() })
	return s, w, release
}

func waitForWrite(t *testing.T, w *pausedWriter) {
	t.Helper()
	select {
	case <-w.start:
	case <-time.After(2 * time.Second):
		t.Fatal("writer not started")
	}
}

func TestOutputQueueLimits(t *testing.T) {
	for _, tc := range []struct {
		name           string
		records, limit int
	}{
		{"bytes", 4, 5}, {"records", 2, 4096},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := outputCounts(t)
			s, w, release := pausedSink(t, exporter.RoundTripsConfig{QueueSize: tc.records, MaxQueueBytes: tc.limit, QueueFullPolicy: "drop_newest", BatchSize: 1})
			require.NoError(t, s.SinkJSON([]byte("0\n")))
			waitForWrite(t, w)
			require.NoError(t, s.SinkJSON([]byte("11\n")))
			require.NoError(t, s.SinkJSON([]byte("2\n")))
			require.NoError(t, s.SinkJSON([]byte("3\n")))
			require.ErrorIs(t, s.SinkJSON(make([]byte, tc.limit+1)), errTooLarge)
			s.queue.mu.Lock()
			count, used := s.queue.count, s.queue.bytes
			s.queue.mu.Unlock()
			require.Equal(t, 2, count)
			require.Equal(t, 5, used)
			require.EqualValues(t, 3, s.PendingJSON(), "exclude full and oversized lines")
			release()
			s.Close()
			require.Len(t, w.writes, 3)
			require.Equal(t, "0\n11\n2\n", <-w.writes+<-w.writes+<-w.writes)
			after := outputCounts(t)
			require.Equal(t, 3.0, after["written"]-before["written"])
			require.Equal(t, 1.0, after["queue_full"]-before["queue_full"])
			require.Equal(t, 1.0, after["too_large"]-before["too_large"])
		})
	}
}

func TestOnlyDropModeSkipsEncodingWhenCompletelyFull(t *testing.T) {
	for _, policy := range []string{"block", "drop_newest"} {
		s, w, release := pausedSink(t, exporter.RoundTripsConfig{QueueSize: 1, BatchSize: 1, QueueFullPolicy: policy})
		require.False(t, s.DropIfFull())
		require.NoError(t, s.SinkJSON([]byte("0\n")))
		waitForWrite(t, w)
		require.NoError(t, s.SinkJSON([]byte("1\n")))
		before := outputCounts(t)
		require.Equal(t, policy == "drop_newest", s.DropIfFull())
		release()
		s.Close()
		require.False(t, s.DropIfFull())
		delta := outputCounts(t)["queue_full"] - before["queue_full"]
		if policy == "block" {
			require.Zero(t, delta)
		} else {
			require.Equal(t, 1.0, delta)
		}
	}
}

func TestBlockingQueueRecoveryAndClose(t *testing.T) {
	for _, stop := range []bool{false, true} {
		s, w, release := pausedSink(t, exporter.RoundTripsConfig{QueueSize: 1, BatchSize: 1})
		require.NoError(t, s.SinkJSON([]byte("0\n")))
		waitForWrite(t, w)
		require.NoError(t, s.SinkJSON([]byte("1\n")))
		result := make(chan error, 1)
		go func() { result <- s.SinkJSON([]byte("2\n")) }()
		require.Eventually(t, func() bool {
			s.queue.mu.Lock()
			defer s.queue.mu.Unlock()
			return s.queue.flush
		}, time.Second, time.Millisecond)
		require.EqualValues(t, 3, s.PendingJSON(), "writer, buffered line and blocked producer")
		if stop {
			go s.Close()
			select {
			case err := <-result:
				require.ErrorIs(t, err, io.ErrClosedPipe)
			case <-time.After(time.Second):
				t.Fatal("queue blocked producer after close")
			}
			release()
			s.Close()
			require.Len(t, w.writes, 2)
		} else {
			release()
			require.NoError(t, <-result)
			s.Close()
			require.Len(t, w.writes, 3)
		}
		require.ErrorIs(t, s.SinkJSON([]byte("3\n")), io.ErrClosedPipe)
		require.Zero(t, s.PendingJSON())
	}
}

func TestAsyncBatchTriggers(t *testing.T) {
	s, w, release := pausedSink(t, exporter.RoundTripsConfig{BatchSize: 3, FlushInterval: time.Minute})
	release()
	for _, line := range []string{"1\n", "2\n", "3\n", "4\n"} {
		require.NoError(t, s.SinkJSON([]byte(line)))
	}
	waitForWrite(t, w)
	s.Close()
	require.Len(t, w.writes, 2)
	require.Equal(t, "1\n2\n3\n", <-w.writes)
	require.Equal(t, "4\n", <-w.writes)

	s, w, release = pausedSink(t, exporter.RoundTripsConfig{BatchSize: 100, FlushInterval: 10 * time.Millisecond})
	release()
	require.NoError(t, s.SinkJSON([]byte("5\n")))
	waitForWrite(t, w)
	s.Close()
	require.Len(t, w.writes, 1)

	s, w, release = pausedSink(t, exporter.RoundTripsConfig{BatchSize: 100, FlushInterval: time.Minute})
	release()
	big := bytes.Repeat([]byte("x"), 300<<10)
	require.NoError(t, s.SinkJSON(big))
	waitForWrite(t, w)
	require.NoError(t, s.SinkJSON([]byte("6\n")))
	s.Close()
	require.Len(t, w.writes, 2)
	require.Equal(t, string(big), <-w.writes)
	require.Equal(t, "6\n", <-w.writes)
}

type shortWriter struct{}

func (shortWriter) Write(b []byte) (int, error) { return len(b) - 1, nil }

func TestShortWriteIsUnconfirmed(t *testing.T) {
	before := outputCounts(t)
	s := &Sinker{wc: shortWriter{}}
	require.ErrorIs(t, s.SinkJSON([]byte("x\n")), io.ErrShortWrite)
	require.Zero(t, s.PendingJSON())
	cfg := exporter.RoundTripsConfig{Async: true, BatchSize: 3, FlushInterval: time.Minute}
	require.NoError(t, cfg.Validate())
	s = newSink(cfg, shortWriter{}, nil)
	for range 3 {
		require.NoError(t, s.SinkJSON([]byte("x\n")))
	}
	s.Close()
	require.Zero(t, s.PendingJSON())
	after := outputCounts(t)
	require.Equal(t, 4.0, after["unconfirmed"]-before["unconfirmed"])
	require.Equal(t, before["written"], after["written"])
}

func TestAsyncConfiguration(t *testing.T) {
	cfg := exporter.RoundTripsConfig{}
	require.NoError(t, cfg.Validate())
	require.False(t, cfg.Async)
	require.Equal(t, "block", cfg.QueueFullPolicy)
	for _, bad := range []exporter.RoundTripsConfig{
		{QueueSize: -1}, {QueueSize: 1<<20 + 1}, {MaxQueueBytes: -1}, {MaxQueueBytes: 1<<30 + 1},
		{BatchSize: -1}, {BatchSize: 65537}, {FlushInterval: -1}, {FlushInterval: 2 * time.Minute},
		{QueueFullPolicy: "drop_newest"}, {QueueFullPolicy: "unknown"},
	} {
		require.Error(t, bad.Validate())
	}
}

func TestAsyncRotationPreservesLines(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "log.jsonl")
	s, err := New(exporter.Config{RoundTrips: exporter.RoundTripsConfig{Filename: file, Async: true, MaxSize: 1}})
	require.NoError(t, err)
	t.Cleanup(s.Close)
	first := append(bytes.Repeat([]byte("1"), 600<<10), '\n')
	second := append(bytes.Repeat([]byte("2"), 600<<10), '\n')
	require.NoError(t, s.(*Sinker).SinkJSON(first))
	require.NoError(t, s.(*Sinker).SinkJSON(second))
	s.Close()
	files, err := filepath.Glob(filepath.Join(dir, "log-*.jsonl"))
	require.NoError(t, err)
	require.Len(t, files, 1)
	for path, line := range map[string][]byte{files[0]: first, file: second} {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		require.True(t, bytes.Equal(line, data))
	}
}
