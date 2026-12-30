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
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/internal/tracestroage"
)

type blockedLocalDrain struct {
	Sinker
	entered, release chan struct{}
}

func (s *blockedLocalDrain) Close() { close(s.entered); <-s.release }

type reportDrain struct {
	Sinker
	sent chan int
}

func (s *reportDrain) Sink(batch any) error { s.sent <- batch.(ptrace.Traces).SpanCount(); return nil }
func (s *reportDrain) Close()               {}

func TestLocalDrainDoesNotDelayPartialTraceBatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	local := &blockedLocalDrain{entered: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(local.release) })
	defer release()
	remote := &reportDrain{sent: make(chan int, 1)}
	exp := &Exporter{ctx: ctx, cancel: cancel,
		conf:          Config{Traces: TracesConfig{Enabled: true, Timeout: 3 * time.Second}},
		tracesStorage: tracestroage.New(100, time.Hour), tracesSinker: remote, roundTripsSinker: local}
	exp.Start()
	exp.Export(common.NewRecord(common.RecordTraces, &common.TracesData{Data: ptrace.NewSpan()}))
	done := make(chan struct{})
	go func() { exp.Close(); close(done) }()
	select {
	case <-local.entered:
	case <-time.After(time.Second):
		t.Fatal("no local drain")
	}
	select {
	case n := <-remote.sent:
		require.Equal(t, 1, n)
	case <-time.After(time.Second):
		t.Fatal("partial trace batch was blocked by local output")
	}
	release()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("shutdown stuck after resuming local output")
	}
	require.Zero(t, exp.pendingSpans.Load())
}
