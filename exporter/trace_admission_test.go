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
	"fmt"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/confengine"
	"github.com/packetd/packetd/internal/tracestroage"
)

type countingConverter struct {
	calls atomic.Int64
	fail  bool
}

func (c *countingConverter) Convert(socket.RoundTrip) ptrace.Span {
	c.calls.Add(1)
	if c.fail {
		panic("test conversion failed")
	}
	return ptrace.NewSpan()
}

func traceCount(t *testing.T, c prometheus.Counter) float64 {
	t.Helper()
	reg := prometheus.NewRegistry()
	reg.MustRegister(c)
	f, err := reg.Gather()
	require.NoError(t, err)
	return f[0].Metric[0].GetCounter().GetValue()
}

func TestTraceSamplingConfig(t *testing.T) {
	for _, value := range []string{"", "0", "0.25", "1", "-0.1", "1.01"} {
		t.Run(value, func(t *testing.T) {
			extra := ""
			if value != "" {
				extra = fmt.Sprintf("    sampleRate: %s\n", value)
			}
			c, err := confengine.LoadContent([]byte("exporter:\n  traces:\n    enabled: true\n    endpoint: http://localhost\n" + extra))
			require.NoError(t, err)
			var cfg Config
			err = c.UnpackChild("exporter", &cfg)
			if value == "-0.1" || value == "1.01" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if value == "" {
				require.Nil(t, cfg.Traces.SampleRate)
				return
			}
			require.NotNil(t, cfg.Traces.SampleRate)
			require.Equal(t, map[string]float64{"0": 0, "0.25": 0.25, "1": 1}[value], *cfg.Traces.SampleRate)
		})
	}
	for _, v := range []float64{math.NaN(), math.Inf(-1), math.Inf(1)} {
		cfg := TracesConfig{SampleRate: &v}
		require.Error(t, cfg.Validate())
	}
}

func TestSamplingSkipsConversionAndDoesNotCountAsFull(t *testing.T) {
	before := traceCount(t, traceSampledOut)
	drops := traceCount(t, traceDropped)
	conv := new(countingConverter)
	rate := 0.0
	exp := Exporter{conf: Config{Traces: TracesConfig{SampleRate: &rate}}}
	exp.ExportTrace(nil, conv)
	exp.Export(common.NewRecord(common.RecordTraces, &common.TracesData{Data: ptrace.NewSpan()}))
	require.Equal(t, before, traceCount(t, traceSampledOut))
	exp.conf.Traces.Enabled = true
	exp.Export(common.NewRecord(common.RecordTraces, (*common.TracesData)(nil)))
	exp.Export(common.NewRecord(common.RecordTraces, &common.MetricsData{}))
	require.Equal(t, before, traceCount(t, traceSampledOut))
	exp.ExportTrace(nil, conv)
	exp.Export(common.NewRecord(common.RecordTraces, &common.TracesData{Data: ptrace.NewSpan()}))
	require.Zero(t, conv.calls.Load())
	require.Zero(t, exp.pendingSpans.Load())
	require.Equal(t, before+2, traceCount(t, traceSampledOut))
	require.Equal(t, drops, traceCount(t, traceDropped))
}

func TestLazyTraceCountsAndRecovery(t *testing.T) {
	before := spanCounts(t)
	failures := traceCount(t, traceBuildFailed)
	drops := traceCount(t, traceDropped)
	ctx, cancel := context.WithCancel(context.Background())
	rate := 1.0
	sink := &heldSink{resume: make(chan struct{})}
	exp := &Exporter{ctx: ctx, cancel: cancel, conf: Config{Traces: TracesConfig{Enabled: true, SampleRate: &rate, Timeout: time.Second}},
		tracesStorage: tracestroage.NewQueue(1, time.Hour, 1, true), tracesSinker: sink}
	exp.Start()
	t.Cleanup(exp.Close)
	t.Cleanup(sink.Close)
	bad := &countingConverter{fail: true}
	exp.ExportTrace(nil, bad)
	require.Equal(t, failures+1, traceCount(t, traceBuildFailed))
	require.Zero(t, exp.pendingSpans.Load())
	conv := new(countingConverter)
	for range 3 {
		exp.ExportTrace(nil, conv)
		require.Eventually(t, func() bool { return exp.tracesStorage.Size() == 0 }, time.Second, time.Millisecond)
	}
	for range 101 {
		exp.ExportTrace(nil, conv)
	}
	require.EqualValues(t, 4, conv.calls.Load())
	require.Equal(t, drops+100, traceCount(t, traceDropped))
	require.EqualValues(t, 4, exp.pendingSpans.Load())
	sink.Close()
	exp.Close()
	require.Equal(t, before["accepted"]+4, spanCounts(t)["accepted"])
	require.Zero(t, exp.pendingSpans.Load())
}
