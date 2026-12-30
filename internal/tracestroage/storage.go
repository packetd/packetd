// Copyright 2025 The packetd Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except spans compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to spans writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package tracestroage

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/packetd/packetd/common"
)

type PushResult uint8

const (
	Queued PushResult = iota
	Full
	Closed
	Skipped
)

// Push accepts shared spans. A lazy builder transfers exclusive ownership.
type queuedSpan struct {
	span  ptrace.Span
	owned bool
}

type Storage struct {
	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.RWMutex
	finished bool
	done     chan struct{}

	out      chan ptrace.Traces
	in       chan queuedSpan
	batch    int
	interval time.Duration
	// Each token represents one conversion in progress or span waiting in the input queue.
	// Blocking queues need no reservation channel.
	slots chan struct{}
}

func New(batch int, interval time.Duration) *Storage {
	return NewQueue(batch, interval, 0, false)
}

// NewQueue bounds the input separately from batches being packed and exported.
func NewQueue(batch int, interval time.Duration, capacity int, dropNewest bool) *Storage {
	if capacity == 0 {
		capacity = common.Concurrency()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Storage{
		ctx:      ctx,
		cancel:   cancel,
		done:     make(chan struct{}),
		batch:    batch,
		interval: interval,
		in:       make(chan queuedSpan, capacity),
		out:      make(chan ptrace.Traces, 1),
	}
	if dropNewest {
		s.slots = make(chan struct{}, capacity)
	}
	go s.pack()
	return s
}

func (s *Storage) Size() int {
	if s.slots != nil {
		return len(s.slots)
	}
	return len(s.in)
}

func (s *Storage) Capacity() int { return cap(s.in) }

func (s *Storage) Push(span ptrace.Span) PushResult {
	if s.slots == nil {
		return s.enqueue(queuedSpan{span: span})
	}
	return s.push(func() (ptrace.Span, bool) { return span, true }, false)
}

// PushLazy builds in the caller, outside all queue locks. A successful
// builder must return a new mutable span that it will not reuse.
func (s *Storage) PushLazy(build func() (ptrace.Span, bool)) PushResult {
	return s.push(build, true)
}

// In drop mode the packer returns one reserved slot on receive.
// An aborted build, panic or concurrent shutdown returns it here.
func (s *Storage) push(build func() (ptrace.Span, bool), owned bool) PushResult {
	s.mu.RLock()
	closed := s.finished || s.ctx.Err() != nil
	s.mu.RUnlock()
	if closed {
		return Closed
	}
	committed := false
	if s.slots != nil {
		select {
		case s.slots <- struct{}{}:
		default:
			return Full
		}
		defer func() {
			if !committed {
				<-s.slots
			}
		}()
	}
	span, ok := build()
	if !ok {
		return Skipped
	}
	result := s.enqueue(queuedSpan{span: span, owned: owned})
	committed = result == Queued
	return result
}

func (s *Storage) enqueue(span queuedSpan) PushResult {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.finished || s.ctx.Err() != nil {
		return Closed
	}
	select {
	case <-s.ctx.Done():
		return Closed
	case s.in <- span:
		return Queued
	}
}

// Finish seals the input queue. The packer will flush the last partial batch.
func (s *Storage) Finish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.finished {
		s.finished = true
		close(s.in)
	}
}

// Close also releases producers or a packer blocked by a slow collector.
func (s *Storage) Close() {
	s.cancel()
	<-s.done
}

func (s *Storage) Pop() <-chan ptrace.Traces {
	return s.out
}

func (s *Storage) sendOut(data []queuedSpan) {
	traces := ptrace.NewTraces()
	resourceSpans := traces.ResourceSpans().AppendEmpty()

	resources := resourceSpans.Resource().Attributes()
	resources.PutStr("service.name", common.App)
	resources.PutStr("telemetry.sdk.name", common.App)
	resources.PutStr("telemetry.sdk.version", common.GetBuildInfo().Version)
	resources.PutStr("telemetry.sdk.language", "golang")

	spans := resourceSpans.ScopeSpans().AppendEmpty().Spans()
	spans.EnsureCapacity(len(data))
	for _, item := range data {
		dst := spans.AppendEmpty()
		if item.owned {
			item.span.MoveTo(dst)
		} else {
			item.span.CopyTo(dst)
		}
	}
	select {
	case s.out <- traces:
	case <-s.ctx.Done():
	}
}

func (s *Storage) pack() {
	defer close(s.done)
	defer close(s.out)
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()

	data := make([]queuedSpan, 0, min(s.batch, 1024))
	flush := func() {
		if len(data) == 0 {
			return
		}
		s.sendOut(data)
		clear(data)
		data = data[:0]
	}
	for {
		select {
		case <-s.ctx.Done():
			return

		case span, ok := <-s.in:
			if !ok {
				flush()
				return
			}
			if s.slots != nil {
				<-s.slots
			}
			data = append(data, span)
			if len(data) >= s.batch {
				flush()
			}

		case <-ticker.C:
			flush()
		}
	}
}
