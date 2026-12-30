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

package tracestroage

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

func TestFinishDrainsQueuedSpans(t *testing.T) {
	s := New(3, time.Hour)
	t.Cleanup(s.Close)
	for _, name := range []string{"a", "b"} {
		span := ptrace.NewSpan()
		span.SetName(name)
		s.Push(span)
	}
	s.Finish()
	s.Finish()
	s.Push(ptrace.NewSpan())

	select {
	case batch, ok := <-s.Pop():
		require.True(t, ok)
		require.Equal(t, 2, batch.SpanCount())
		spans := batch.ResourceSpans().At(0).ScopeSpans().At(0).Spans()
		require.Equal(t, "a", spans.At(0).Name())
		require.Equal(t, "b", spans.At(1).Name())
	case <-time.After(2 * time.Second):
		t.Fatal("no partial batch")
	}
	select {
	case _, ok := <-s.Pop():
		require.False(t, ok)
	case <-time.After(2 * time.Second):
		t.Fatal("output was not closed")
	}
}

func TestCloseUnblocksFullQueue(t *testing.T) {
	s := New(1, time.Hour)
	// Nothing reads the output. Fill both channels and block the packer.
	for range cap(s.in) + cap(s.out) + 1 {
		s.Push(ptrace.NewSpan())
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Push(ptrace.NewSpan())
		s.Finish()
	}()
	s.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("producer blocked after cancellation")
	}
	s.Close()
}
