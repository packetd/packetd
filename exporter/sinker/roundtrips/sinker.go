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
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"gopkg.in/natefinch/lumberjack.v2"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/exporter"
	"github.com/packetd/packetd/logger"
)

func init() { exporter.Register(common.RecordRoundTrips, New) }

var errTooLarge = errors.New("roundtrip JSON line exceeds exporter.roundtrips.maxQueueBytes")

type Sinker struct {
	wc        io.Writer
	owned     io.Closer
	queue     *outputQueue
	closeOnce sync.Once
	nextLog   atomic.Int64
	pending   atomic.Int64
}

func New(conf exporter.Config) (exporter.Sinker, error) {
	cfg := conf.RoundTrips
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.Console {
		return newSink(cfg, os.Stdout, nil), nil
	}
	wr := &lumberjack.Logger{Filename: cfg.Filename, MaxSize: cfg.MaxSize, MaxBackups: cfg.MaxBackups, MaxAge: cfg.MaxAge, LocalTime: true}
	return newSink(cfg, wr, wr), nil
}

func newSink(cfg exporter.RoundTripsConfig, w io.Writer, owned io.Closer) *Sinker {
	s := &Sinker{wc: w, owned: owned}
	if cfg.Async {
		s.queue = newOutputQueue(cfg)
		queues.Store(s.queue, struct{}{})
		go s.queue.run(s)
	}
	return s
}

func (s *Sinker) Name() common.RecordType { return common.RecordRoundTrips }

func (s *Sinker) DropIfFull() bool {
	if s.queue != nil && s.queue.full.Load() {
		dropped.Inc()
		return true
	}
	return false
}

func (s *Sinker) Sink(data any) error {
	rt, ok := data.(socket.RoundTrip)
	if !ok {
		return nil
	}
	b, err := socket.JSONMarshalRoundTripLine(rt)
	if err != nil {
		return err
	}
	return s.SinkJSON(b)
}

// PendingJSON includes producers waiting for space, queued lines and writes
// still in progress. Read without queue locks, even during a stalled shutdown.
func (s *Sinker) PendingJSON() int64 { return s.pending.Load() }

// SinkJSON accepts one immutable line including its delimiter. The caller
// must not reuse the backing array after handing it to this sink.
func (s *Sinker) SinkJSON(line []byte) error {
	// Reserve before handing off to the writer, which may finish first.
	s.pending.Add(1)
	if s.queue == nil {
		return s.write(line, 1)
	}
	queued, err := s.queue.enqueue(line)
	if !queued {
		s.pending.Add(-1)
	}
	return err
}

func (s *Sinker) write(b []byte, records int) error {
	n, err := s.wc.Write(b)
	s.pending.Add(-int64(records))
	if err == nil && n != len(b) {
		err = io.ErrShortWrite
	}
	if err != nil {
		failed.Add(float64(records))
		return err
	}
	written.Add(float64(records))
	return nil
}

func (s *Sinker) logError(err error) {
	now := time.Now().Unix()
	next := s.nextLog.Load()
	if now >= next && s.nextLog.CompareAndSwap(next, now+10) {
		logger.Errorf("asynchronous roundtrip write failed: %v", err)
	}
}

func (s *Sinker) Close() {
	s.closeOnce.Do(func() {
		if s.queue != nil {
			s.queue.finish()
			queues.Delete(s.queue)
		}
		if s.owned != nil {
			if err := s.owned.Close(); err != nil {
				logger.Errorf("close roundtrip file: %v", err)
			}
		}
	})
}
