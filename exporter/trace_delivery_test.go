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
	require.EqualValues(t, 3, exp.unconfirmedSpans)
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
	require.EqualValues(t, 1, exp.unconfirmedSpans)
	require.Equal(t, 1.0, spanCounts(t)["unconfirmed"]-before["unconfirmed"])
}
