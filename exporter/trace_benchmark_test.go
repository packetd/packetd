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
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/internal/tracestroage"
)

type benchmarkSink struct{ Sinker }

func (benchmarkSink) Sink(any) error { return nil }
func (benchmarkSink) Close()         {}

// Keep the input and sink identical across revisions. The real network and
// saturated-queue cases run separately in the loopback pressure test.
func BenchmarkTracePipeline(b *testing.B) {
	for _, enabled := range []bool{false, true} {
		name := "disabled"
		if enabled {
			name = "batch100"
		}
		b.Run(name, func(b *testing.B) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			exp := &Exporter{ctx: ctx, cancel: cancel, conf: Config{Traces: TracesConfig{Enabled: enabled, Timeout: time.Second}}, tracesSinker: benchmarkSink{}}
			if enabled {
				exp.tracesStorage = tracestroage.New(100, time.Hour)
			}
			exp.Start()
			span := ptrace.NewSpan()
			span.SetName("GET")
			span.Attributes().PutStr("http.request.method", "GET")
			record := common.NewRecord(common.RecordTraces, &common.TracesData{Data: span})
			for b.Loop() {
				exp.Export(record)
			}
			exp.Close()
			if exp.pendingSpans.Load() != 0 {
				b.Fatal("outstanding traces after drain")
			}
		})
	}
}
