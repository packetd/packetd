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
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/packetd/packetd/exporter"
)

type queuedLine struct {
	data []byte
	at   time.Time
}

// One writer per sink. The ring owns immutable JSON lines, never references
// into a packet or a decoder. No queue lock is held during a file write.
type outputQueue struct {
	mu     sync.Mutex
	space  *sync.Cond
	wake   chan struct{}
	done   chan struct{}
	full   atomic.Bool
	closed bool
	flush  bool

	lines                        []queuedLine
	head, count, bytes           int
	limit, batchSize, batchBytes int
	interval                     time.Duration
	drop                         bool
}

func newOutputQueue(cfg exporter.RoundTripsConfig) *outputQueue {
	q := &outputQueue{
		wake: make(chan struct{}, 1), done: make(chan struct{}),
		lines: make([]queuedLine, cfg.QueueSize), limit: cfg.MaxQueueBytes,
		batchSize: min(cfg.BatchSize, cfg.QueueSize), batchBytes: min(cfg.MaxQueueBytes, 256<<10),
		interval: cfg.FlushInterval, drop: cfg.QueueFullPolicy == "drop_newest",
	}
	q.space = sync.NewCond(&q.mu)
	return q
}

func (q *outputQueue) notify() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *outputQueue) enqueue(line []byte) (queued bool, err error) {
	if len(line) > q.limit {
		oversized.Inc()
		return false, errTooLarge
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for !q.closed && (q.count == len(q.lines) || len(line) > q.limit-q.bytes) {
		q.flush = true
		q.notify()
		if q.drop {
			dropped.Inc()
			return false, nil
		}
		q.space.Wait()
	}
	if q.closed {
		return false, io.ErrClosedPipe
	}
	q.lines[(q.head+q.count)%len(q.lines)] = queuedLine{data: line, at: time.Now()}
	q.count++
	q.bytes += len(line)
	if q.drop && (q.count == len(q.lines) || q.bytes == q.limit) {
		q.full.Store(true)
	}
	if q.count == 1 || q.count == q.batchSize || q.bytes >= q.batchBytes {
		q.notify()
	}
	return true, nil
}

func (q *outputQueue) finish() {
	q.mu.Lock()
	q.closed = true
	q.space.Broadcast()
	q.notify()
	q.mu.Unlock()
	<-q.done
}

// Take a contiguous batch in enqueue order. A single large line is written
// directly, so a batch buffer never has to grow beyond batchBytes.
func (q *outputQueue) take(buf []byte) (data []byte, n int) {
	data = buf[:0]
	for n < q.batchSize && q.count > 0 {
		item := &q.lines[q.head]
		if n > 0 && len(data)+len(item.data) > q.batchBytes {
			break
		}
		if n == 0 && len(item.data) >= q.batchBytes {
			data = item.data
		} else {
			data = append(data, item.data...)
		}
		q.bytes -= len(item.data)
		*item = queuedLine{}
		q.head = (q.head + 1) % len(q.lines)
		q.count--
		n++
		if len(data) >= q.batchBytes {
			break
		}
	}
	if q.drop {
		q.full.Store(false)
	}
	q.flush = false
	q.space.Broadcast()
	return data, n
}

func (q *outputQueue) run(s *Sinker) {
	defer close(q.done)
	buf := make([]byte, 0, q.batchBytes)
	timer := time.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	for {
		q.mu.Lock()
		if q.count == 0 {
			closed := q.closed
			q.mu.Unlock()
			if closed {
				return
			}
			<-q.wake
			continue
		}
		oldest := q.lines[q.head].at
		remaining := q.interval - time.Since(oldest)
		if !q.closed && !q.flush && q.count < q.batchSize && q.bytes < q.batchBytes && remaining > 0 {
			q.mu.Unlock()
			timer.Reset(remaining)
			select {
			case <-timer.C:
			case <-q.wake:
				timer.Stop()
			}
			continue
		}
		data, n := q.take(buf)
		q.mu.Unlock()
		queueWait.Observe(time.Since(oldest).Seconds())
		started := time.Now()
		if err := s.write(data, n); err != nil {
			s.logError(err)
		}
		writeDuration.Observe(time.Since(started).Seconds())
	}
}
