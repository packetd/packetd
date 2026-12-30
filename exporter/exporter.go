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
	"sync"
	"sync/atomic"
	"time"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/confengine"
	"github.com/packetd/packetd/internal/metricstorage"
	"github.com/packetd/packetd/internal/tracestroage"
	"github.com/packetd/packetd/logger"
)

type Exporter struct {
	ctx    context.Context
	cancel context.CancelFunc
	conf   Config

	workers        sync.WaitGroup
	shutdown       sync.Once
	traceDrain     sync.Once
	traceStop      sync.Once
	traceTimer     *time.Timer
	pendingSpans   atomic.Int64
	nextLocalError atomic.Int64
	// Only the export worker records partial rejections. Cancellation can also affect producers.
	rejectedSpans    int64
	unconfirmedSpans atomic.Int64

	metricsStorage *metricstorage.Storage
	tracesStorage  *tracestroage.Storage

	metricsSinker    Sinker
	tracesSinker     Sinker
	roundTripsSinker Sinker
}

func New(conf *confengine.Config, metricsStorage *metricstorage.Storage) (*Exporter, error) {
	var cfg Config
	if err := conf.UnpackChild("exporter", &cfg); err != nil {
		return nil, err
	}

	var err error
	var metricsSinker Sinker
	if cfg.Metrics.Enabled {
		f := Get(common.RecordMetrics)
		if metricsSinker, err = f(cfg); err != nil {
			return nil, err
		}
	}

	var tracesSinker Sinker
	if cfg.Traces.Enabled {
		f := Get(common.RecordTraces)
		if tracesSinker, err = f(cfg); err != nil {
			return nil, err
		}
	}

	var roundTripsSinker Sinker
	if cfg.RoundTrips.Enabled {
		f := Get(common.RecordRoundTrips)
		if roundTripsSinker, err = f(cfg); err != nil {
			return nil, err
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	exp := &Exporter{
		ctx:              ctx,
		cancel:           cancel,
		conf:             cfg,
		metricsStorage:   metricsStorage,
		metricsSinker:    metricsSinker,
		tracesSinker:     tracesSinker,
		roundTripsSinker: roundTripsSinker,
	}
	if cfg.Traces.Enabled {
		tc := cfg.Traces
		exp.tracesStorage = tracestroage.NewQueue(tc.Batch, tc.Interval, tc.QueueSize, tc.QueueFullPolicy == dropNewest)
	}
	return exp, nil
}

func (e *Exporter) Start() {
	if e.conf.Traces.Enabled {
		e.workers.Add(1)
		activeTraceQueues.Store(e.tracesStorage, struct{}{})
		go e.loopExportTraces()
	}
	if e.conf.Metrics.Enabled {
		e.workers.Add(1)
		go e.loopExportMetrics()
	}
}

func (e *Exporter) Export(record *common.Record) {
	switch record.RecordType {
	case common.RecordMetrics:
		if e.metricsStorage == nil {
			return
		}

		data, ok := record.Data.(*common.MetricsData)
		if !ok {
			return
		}
		e.metricsStorage.Update(data.Data...)

	case common.RecordTraces:
		if !e.conf.Traces.Enabled {
			return
		}
		data, ok := record.Data.(*common.TracesData)
		if !ok || data == nil || !e.sampleTrace() {
			return
		}
		e.pendingSpans.Add(1)
		e.accountPush(e.tracesStorage.Push(data.Data))

	case common.RecordRoundTrips:
		if rt, ok := record.Data.(socket.RoundTrip); ok {
			e.ExportRoundTrip(rt, nil)
		}
	}
}

type jsonSink interface {
	SinkJSON([]byte) error
}

// AcceptRoundTrip counts a local drop when there is already no space for
// any line. Enqueue still checks both limits against the final encoded size.
func (e *Exporter) AcceptRoundTrip() bool {
	if e.roundTripsSinker == nil {
		return false
	}
	gate, ok := e.roundTripsSinker.(interface{ DropIfFull() bool })
	return !ok || !gate.DropIfFull()
}

func (e *Exporter) NeedsJSON() bool {
	_, ok := e.roundTripsSinker.(jsonSink)
	return ok
}

// ExportRoundTrip reuses JSON already produced for watch subscribers.
// Custom sinks can continue to receive the original record.
func (e *Exporter) ExportRoundTrip(rt socket.RoundTrip, line []byte) {
	if e.roundTripsSinker == nil {
		return
	}
	var err error
	if s, ok := e.roundTripsSinker.(jsonSink); ok && line != nil {
		err = s.SinkJSON(line)
	} else {
		err = e.roundTripsSinker.Sink(rt)
	}
	if err != nil {
		now := time.Now().Unix()
		next := e.nextLocalError.Load()
		if now >= next && e.nextLocalError.CompareAndSwap(next, now+10) {
			logger.Errorf("sink round trips failed: %v", err)
		}
	}
}

func (e *Exporter) loopExportMetrics() {
	defer e.workers.Done()

	ticker := time.NewTicker(e.conf.Metrics.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-e.ctx.Done():
			return

		case <-ticker.C:
			if err := e.metricsSinker.Sink(e.metricsStorage.WriteRequest()); err != nil {
				logger.Errorf("sink metrics failed: %v", err)
			}
		}
	}
}

func (e *Exporter) loopExportTraces() {
	defer e.workers.Done()
	for traces := range e.tracesStorage.Pop() {
		start := time.Now()
		err := e.tracesSinker.Sink(traces)
		traceExportDuration.Observe(time.Since(start).Seconds())
		e.recordTraceResult(int64(traces.SpanCount()), err)
	}
}

// Pending samples outstanding work without waiting on a writer or collector.
// Custom round-trip sinks may opt in to reporting their pending JSON lines.
func (e *Exporter) Pending() (jsonLines, spans int64) {
	if s, ok := e.roundTripsSinker.(interface{ PendingJSON() int64 }); ok {
		jsonLines = s.PendingJSON()
	}
	return jsonLines, e.pendingSpans.Load()
}

// BeginShutdown starts a single budget for outstanding and queued HTTP requests.
// Arm it before stopping capture, which may already be blocked by the trace queue.
func (e *Exporter) BeginShutdown() {
	if e.tracesStorage != nil {
		e.traceDrain.Do(func() {
			e.traceTimer = time.AfterFunc(e.conf.Traces.Timeout, e.stopTraces)
		})
	}
}

func (e *Exporter) stopTraces() {
	e.traceStop.Do(func() {
		e.tracesStorage.Close()
		e.tracesSinker.Close()
	})
}

// Close runs after the producers have stopped. Local output always drains, even
// when the time budget for flushing remote spans has already expired.
func (e *Exporter) Close() {
	e.shutdown.Do(func() {
		e.BeginShutdown()
		e.cancel()
		if e.metricsSinker != nil {
			e.metricsSinker.Close()
		}
		if e.tracesStorage != nil {
			e.tracesStorage.Finish()
		}
		if e.roundTripsSinker != nil {
			e.roundTripsSinker.Close()
		}
		e.workers.Wait()
		if e.tracesStorage != nil {
			activeTraceQueues.Delete(e.tracesStorage)
			e.traceTimer.Stop()
			e.stopTraces()
			// The drain deadline may have cancelled the packer or blocked producers.
			if n := e.pendingSpans.Load(); n > 0 {
				e.recordTraceResult(n, context.Canceled)
			}
			if e.rejectedSpans != 0 || e.unconfirmedSpans.Load() != 0 {
				logger.Warnf("trace export summary: rejected=%d unconfirmed=%d", e.rejectedSpans, e.unconfirmedSpans.Load())
			}
		}
	})
}
