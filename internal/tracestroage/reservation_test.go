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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

func TestLazyAdmissionIsBounded(t *testing.T) {
	const capacity = 3
	s := NewQueue(8, time.Hour, capacity, true)
	defer s.Close()
	var builds atomic.Int32
	resume := make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	defer release()
	var w sync.WaitGroup
	results := make(chan PushResult, 100)
	for range cap(results) {
		w.Go(func() {
			results <- s.PushLazy(func() (ptrace.Span, bool) {
				builds.Add(1)
				<-resume
				return ptrace.NewSpan(), true
			})
		})
	}
	require.Eventually(t, func() bool { return len(results) == cap(results)-capacity && builds.Load() == capacity }, 3*time.Second, time.Millisecond)
	require.Equal(t, capacity, s.Size())
	require.Equal(t, Full, s.Push(ptrace.NewSpan()))
	release()
	w.Wait()
	close(results)
	counts := map[PushResult]int{}
	for r := range results {
		counts[r]++
	}
	require.Equal(t, map[PushResult]int{Queued: capacity, Full: cap(results) - capacity}, counts)
	s.Finish()
	require.Equal(t, capacity, (<-s.Pop()).SpanCount())
	require.Zero(t, s.Size())
}

func TestAbortedConversionReleasesSlot(t *testing.T) {
	s := NewQueue(1, time.Hour, 1, true)
	t.Cleanup(s.Close)
	require.Equal(t, Skipped, s.PushLazy(func() (ptrace.Span, bool) { return ptrace.Span{}, false }))
	require.Panics(t, func() { s.PushLazy(func() (ptrace.Span, bool) { panic("decode failed") }) })
	require.Zero(t, s.Size())
	require.Equal(t, Queued, s.Push(ptrace.NewSpan()))
	s.Finish()
	require.Equal(t, 1, (<-s.Pop()).SpanCount())
}

func TestCloseDuringConversion(t *testing.T) {
	for _, stop := range []string{"finish", "cancel"} {
		t.Run(stop, func(t *testing.T) {
			s := NewQueue(1, time.Hour, 1, true)
			defer s.Close()
			building := make(chan struct{})
			resume := make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			result := make(chan PushResult, 1)
			go func() {
				result <- s.PushLazy(func() (ptrace.Span, bool) {
					close(building)
					<-resume
					return ptrace.NewSpan(), true
				})
			}()
			<-building
			closed := make(chan struct{})
			go func() {
				if stop == "finish" {
					s.Finish()
				} else {
					s.Close()
				}
				close(closed)
			}()
			select {
			case <-closed:
			case <-time.After(time.Second):
				t.Fatal("close waited on converter")
			}
			release()
			require.Equal(t, Closed, <-result)
			require.Zero(t, s.Size())
			require.Equal(t, Closed, s.PushLazy(func() (ptrace.Span, bool) { panic("conversion after shutdown") }))
		})
	}
}
