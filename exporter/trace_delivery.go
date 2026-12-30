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

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/packetd/packetd/common"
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
)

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
		e.unconfirmedSpans += n
		traceUnconfirmed.Add(float64(n))
		if !errors.Is(err, context.Canceled) {
			logger.Errorf("trace export unconfirmed for %d spans: %v", n, err)
		}
	}
}
