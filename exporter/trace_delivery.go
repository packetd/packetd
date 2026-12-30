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
	"math/rand/v2"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/rescue"
	"github.com/packetd/packetd/internal/tracestroage"
	"github.com/packetd/packetd/logger"
)

// RejectedSpansError is a final partial receipt. All other spans were accepted.
type RejectedSpansError struct {
	Rejected int64
}

func (e *RejectedSpansError) Error() string {
	return fmt.Sprintf("OTLP collector rejected %d spans", e.Rejected)
}

// Keep every outcome visible from the first scrape, before any failures occur.
var (
	traceExportSpans = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: common.App,
		Name:      "trace_export_spans_total",
		Help:      "Spans by final export outcome, counted once regardless of retries.",
	}, []string{"result"})
	traceAccepted    = traceExportSpans.WithLabelValues("accepted")
	traceRejected    = traceExportSpans.WithLabelValues("rejected")
	traceUnconfirmed = traceExportSpans.WithLabelValues("unconfirmed")
	traceSampledOut  = promauto.NewCounter(prometheus.CounterOpts{Namespace: common.App, Name: "trace_export_sampled_out_spans_total", Help: "Trace candidates excluded by the configured sampling probability."})
	traceBuildFailed = promauto.NewCounter(prometheus.CounterOpts{Namespace: common.App, Name: "trace_export_build_errors_total", Help: "Failed conversions before trace enqueue."})
	traceDropped     = promauto.NewCounter(prometheus.CounterOpts{
		Namespace:   common.App,
		Name:        "trace_export_dropped_spans_total",
		Help:        "Spans discarded before enqueue because the trace input queue was full.",
		ConstLabels: prometheus.Labels{"reason": "queue_full"},
	})
	traceExportDuration = promauto.NewHistogram(prometheus.HistogramOpts{
		Namespace: common.App,
		Name:      "trace_export_duration_seconds",
		Help:      "Time per exported batch, including retries and backoff.",
		Buckets:   []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 2, 5, 10, 15, 30, 60},
	})
	activeTraceQueues sync.Map // *tracestroage.Storage -> struct{}
)

// Read channel depth at scrape time. Updating a gauge on every send and
// receive adds contention, and concurrent updates can publish stale depths.
func init() {
	registerQueueGauge("size", "Trace input capacity in use, including reserved conversions in drop mode.", (*tracestroage.Storage).Size)
	registerQueueGauge("capacity", "Trace input queue capacity in spans.", (*tracestroage.Storage).Capacity)
}

func registerQueueGauge(name, help string, value func(*tracestroage.Storage) int) {
	promauto.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: common.App, Name: "trace_export_queue_" + name, Help: help,
	}, func() float64 {
		var total int
		activeTraceQueues.Range(func(key, _ any) bool {
			total += value(key.(*tracestroage.Storage))
			return true
		})
		return float64(total)
	})
}

func (e *Exporter) wantsTrace() bool {
	if !e.conf.Traces.Enabled {
		return false
	}
	rate := e.conf.Traces.SampleRate
	if rate != nil && *rate < 1 && (*rate == 0 || rand.Float64() >= *rate) {
		traceSampledOut.Inc()
		return false
	}
	return true
}

// ExportTrace builds a span only after sampling and admission. Account before
// enqueue since the worker can finish before PushLazy returns.
func (e *Exporter) ExportTrace(rt socket.RoundTrip, converter common.SpanConverter) {
	if !e.wantsTrace() {
		return
	}
	e.pendingSpans.Add(1)
	result := e.tracesStorage.PushLazy(func() (ptrace.Span, bool) {
		// A broken converter must not suppress later processors or leak capacity.
		defer rescue.HandleCrash()
		return converter.Convert(rt), true
	})
	e.accountPush(result)
}

func (e *Exporter) accountPush(result tracestroage.PushResult) {
	switch result {
	case tracestroage.Full:
		e.pendingSpans.Add(-1)
		traceDropped.Inc()
	case tracestroage.Skipped:
		e.pendingSpans.Add(-1)
		traceBuildFailed.Inc()
	case tracestroage.Closed:
		e.recordTraceResult(1, context.Canceled)
	}
}

func (e *Exporter) recordTraceResult(n int64, err error) {
	e.pendingSpans.Add(-n)
	var partial *RejectedSpansError
	switch {
	case err == nil:
		traceAccepted.Add(float64(n))
	case errors.As(err, &partial) && partial.Rejected > 0 && partial.Rejected <= n:
		e.rejectedSpans += partial.Rejected
		traceAccepted.Add(float64(n - partial.Rejected))
		traceRejected.Add(float64(partial.Rejected))
		logger.Warnf("OTLP collector rejected %d of %d spans", partial.Rejected, n)
	default:
		e.unconfirmedSpans.Add(n)
		traceUnconfirmed.Add(float64(n))
		if !errors.Is(err, context.Canceled) {
			logger.Errorf("trace export unconfirmed for %d spans: %v", n, err)
		}
	}
}
