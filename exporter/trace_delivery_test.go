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

package exporter

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/internal/tracestroage"
)

func spanCounts(t *testing.T) map[string]float64 {
	t.Helper()
	reg := prometheus.NewRegistry()
	reg.MustRegister(traceExportSpans)
	families, err := reg.Gather()
	require.NoError(t, err)
	counts := map[string]float64{}
	for _, family := range families {
		require.Equal(t, "packetd_trace_export_spans_total", family.GetName())
		for _, metric := range family.GetMetric() {
			require.Len(t, metric.GetLabel(), 1)
			counts[metric.GetLabel()[0].GetValue()] = metric.GetCounter().GetValue()
		}
	}
	return counts
}

type receiptSink struct {
	Sinker
	calls int
}

func (s *receiptSink) Sink(data any) error {
	s.calls++
	switch s.calls {
	case 1:
		return nil
	case 2:
		return fmt.Errorf("test: %w", &RejectedSpansError{Rejected: 1})
	case 3:
		return errors.New("missing receipt")
	default:
		return &RejectedSpansError{Rejected: int64(data.(ptrace.Traces).SpanCount()) + 1}
	}
}

func (s *receiptSink) Close() {}

func TestTraceDeliveryCountsEachSpanOnce(t *testing.T) {
	before := spanCounts(t)
	ctx, cancel := context.WithCancel(context.Background())
	sink := &receiptSink{}
	exp := &Exporter{ctx: ctx, cancel: cancel, conf: Config{Traces: TracesConfig{Enabled: true, Timeout: time.Second}},
		tracesStorage: tracestroage.New(2, time.Hour), tracesSinker: sink}
	exp.Start()
	for range 7 {
		exp.Export(common.NewRecord(common.RecordTraces, &common.TracesData{Data: ptrace.NewSpan()}))
	}
	exp.Close()
	exp.Close()
	require.Equal(t, 4, sink.calls)
	require.Zero(t, exp.pendingSpans.Load())
	require.EqualValues(t, 1, exp.rejectedSpans)
	require.EqualValues(t, 3, exp.unconfirmedSpans.Load())
	after := spanCounts(t)
	for label, n := range map[string]float64{"accepted": 3, "rejected": 1, "unconfirmed": 3} {
		require.Equal(t, n, after[label]-before[label], label)
	}
}

func TestCancelledPackerCountsUnsentSpans(t *testing.T) {
	before := spanCounts(t)
	ctx, cancel := context.WithCancel(context.Background())
	sink := &receiptSink{}
	exp := &Exporter{ctx: ctx, cancel: cancel, conf: Config{Traces: TracesConfig{Enabled: true, Timeout: time.Second}},
		tracesStorage: tracestroage.New(10, time.Hour), tracesSinker: sink}
	exp.Start()
	exp.Export(common.NewRecord(common.RecordTraces, &common.TracesData{Data: ptrace.NewSpan()}))
	exp.stopTraces()
	exp.Close()
	exp.Close()
	require.Zero(t, sink.calls)
	require.Zero(t, exp.pendingSpans.Load())
	require.EqualValues(t, 1, exp.unconfirmedSpans.Load())
	require.Equal(t, 1.0, spanCounts(t)["unconfirmed"]-before["unconfirmed"])
}

func TestTraceQueueOptions(t *testing.T) {
	cfg := TracesConfig{}
	require.NoError(t, cfg.Validate())
	require.Zero(t, cfg.QueueSize)
	require.Equal(t, "block", cfg.QueueFullPolicy)
	for _, n := range []int{-1, maxTraceQueueSize + 1} {
		cfg.QueueSize = n
		require.ErrorContains(t, cfg.Validate(), "queueSize")
	}
	cfg.QueueSize = maxTraceQueueSize
	cfg.QueueFullPolicy = "discard"
	require.ErrorContains(t, cfg.Validate(), "queueFullPolicy")
	cfg.QueueFullPolicy = "drop_newest"
	require.NoError(t, cfg.Validate())
}

type heldSink struct {
	Sinker
	resume  chan struct{}
	release sync.Once
}

func (s *heldSink) Sink(any) error { <-s.resume; return nil }
func (s *heldSink) Close()         { s.release.Do(func() { close(s.resume) }) }

func queueMetrics(t *testing.T) map[string]float64 {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	values := map[string]float64{}
	for _, f := range families {
		name := strings.TrimPrefix(f.GetName(), "packetd_trace_export_")
		switch name {
		case "queue_capacity", "queue_size":
			values[name] = f.Metric[0].GetGauge().GetValue()
		case "dropped_spans_total":
			require.Equal(t, "queue_full", f.Metric[0].GetLabel()[0].GetValue())
			values[name] = f.Metric[0].GetCounter().GetValue()
		case "duration_seconds":
			values[name] = float64(f.Metric[0].GetHistogram().GetSampleCount())
		}
	}
	require.Len(t, values, 4)
	return values
}

func TestTraceFullQueueAccountsOnce(t *testing.T) {
	before := spanCounts(t)
	stats := queueMetrics(t)
	ctx, cancel := context.WithCancel(context.Background())
	sink := &heldSink{resume: make(chan struct{})}
	exp := &Exporter{ctx: ctx, cancel: cancel, conf: Config{Traces: TracesConfig{Enabled: true, Timeout: time.Second}},
		tracesStorage: tracestroage.NewQueue(1, time.Hour, 1, true), tracesSinker: sink}
	exp.Start()
	t.Cleanup(exp.Close)
	t.Cleanup(sink.Close)
	send := func() { exp.Export(common.NewRecord(common.RecordTraces, &common.TracesData{Data: ptrace.NewSpan()})) }
	// Wait until each of the first three spans is in the export pipeline.
	for range 3 {
		send()
		require.Eventually(t, func() bool { return exp.tracesStorage.Size() == 0 }, time.Second, time.Millisecond)
	}
	send()
	var producers sync.WaitGroup
	for range 8 {
		producers.Go(func() {
			for range 100 {
				send()
			}
		})
	}
	producers.Wait()
	full := queueMetrics(t)
	require.Equal(t, 1., full["queue_capacity"])
	require.Equal(t, 1., full["queue_size"])
	require.Equal(t, 800., full["dropped_spans_total"]-stats["dropped_spans_total"])
	require.EqualValues(t, 4, exp.pendingSpans.Load())
	sink.Close()
	exp.Close()
	after := queueMetrics(t)
	require.Zero(t, after["queue_capacity"])
	require.Zero(t, after["queue_size"])
	require.Equal(t, 4., after["duration_seconds"]-stats["duration_seconds"])
	require.Zero(t, exp.pendingSpans.Load())
	got := spanCounts(t)
	require.Equal(t, 4., got["accepted"]-before["accepted"])
	require.Equal(t, before["unconfirmed"], got["unconfirmed"])
	require.Equal(t, before["rejected"], got["rejected"])
}

func TestTraceCancellationReleasesProducers(t *testing.T) {
	before := spanCounts(t)
	ctx, cancel := context.WithCancel(context.Background())
	sink := &heldSink{resume: make(chan struct{})}
	exp := &Exporter{ctx: ctx, cancel: cancel, conf: Config{Traces: TracesConfig{Enabled: true, Timeout: 50 * time.Millisecond}},
		tracesStorage: tracestroage.NewQueue(1, time.Hour, 1, false), tracesSinker: sink}
	exp.Start()
	t.Cleanup(exp.Close)
	t.Cleanup(sink.Close)
	var producers sync.WaitGroup
	for range 8 {
		producers.Go(func() {
			for range 50 {
				exp.Export(common.NewRecord(common.RecordTraces, &common.TracesData{Data: ptrace.NewSpan()}))
			}
		})
	}
	require.Eventually(t, func() bool { return exp.pendingSpans.Load() > 4 }, time.Second, time.Millisecond)
	exp.BeginShutdown()
	done := make(chan struct{})
	go func() { producers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not release blocked producers")
	}
	exp.Close()
	require.Zero(t, exp.pendingSpans.Load())
	after := spanCounts(t)
	require.Positive(t, after["unconfirmed"]-before["unconfirmed"])
	require.Equal(t, 400., after["accepted"]-before["accepted"]+after["unconfirmed"]-before["unconfirmed"])
}
