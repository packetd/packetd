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
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/packetd/packetd/common"
)

var (
	results = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: common.App, Name: "roundtrip_output_records_total",
		Help: "JSON lines by final output result. A short or failed write leaves the batch unconfirmed.",
	}, []string{"result"})
	written   = results.WithLabelValues("written")
	failed    = results.WithLabelValues("unconfirmed")
	dropped   = results.WithLabelValues("queue_full")
	oversized = results.WithLabelValues("too_large")
	queueWait = promauto.NewHistogram(prometheus.HistogramOpts{
		Namespace: common.App, Name: "roundtrip_output_queue_wait_seconds",
		Help: "Age of the oldest JSON line in each asynchronous batch when dequeued.",
	})
	writeDuration = promauto.NewHistogram(prometheus.HistogramOpts{
		Namespace: common.App, Name: "roundtrip_output_write_seconds",
		Help: "Duration of each asynchronous output write.",
	})
	queues sync.Map
)

func init() {
	promauto.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: common.App, Name: "roundtrip_output_queue_oldest_seconds", Help: "Age of the oldest line waiting in any local output queue.",
	}, func() float64 {
		var age time.Duration
		queues.Range(func(k, _ any) bool {
			q := k.(*outputQueue)
			q.mu.Lock()
			if q.count > 0 {
				age = max(age, time.Since(q.lines[q.head].at))
			}
			q.mu.Unlock()
			return true
		})
		return age.Seconds()
	})
	queueGauge("size", "JSON lines waiting for local output.", func(q *outputQueue) int { return q.count })
	queueGauge("bytes", "JSON payload bytes waiting for local output, including line delimiters.", func(q *outputQueue) int { return q.bytes })
	queueGauge("capacity", "Local output queue capacity in lines.", func(q *outputQueue) int { return len(q.lines) })
	queueGauge("max_bytes", "Local output queue byte limit.", func(q *outputQueue) int { return q.limit })
}

func queueGauge(name, help string, value func(*outputQueue) int) {
	promauto.NewGaugeFunc(prometheus.GaugeOpts{Namespace: common.App, Name: "roundtrip_output_queue_" + name, Help: help}, func() float64 {
		var total int
		queues.Range(func(k, _ any) bool {
			q := k.(*outputQueue)
			q.mu.Lock()
			total += value(q)
			q.mu.Unlock()
			return true
		})
		return float64(total)
	})
}
