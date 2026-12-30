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

package server

import (
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/packetd/packetd/common"
)

var (
	snapshotSize = promauto.NewGauge(prometheus.GaugeOpts{
		Namespace: common.App, Name: "metrics_snapshot_bytes", Help: "Size of the last complete protocol metrics snapshot.",
	})
	scrapeErrors = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: common.App, Name: "metrics_scrape_errors_total", Help: "Protocol scrapes refused or interrupted by reason.",
	}, []string{"reason"})
)

// A slot owns its buffer until the last HTTP write returns. Never stream a
// partial exposition to the client when a snapshot is too large.
type snapshot struct {
	limit    int
	data     []byte
	overflow bool
}

func newSnapshots(cfg Config) (chan *snapshot, error) {
	n, size := cfg.MaxConcurrentScrapes, cfg.MaxSnapshotBytes
	if n == 0 {
		n = 2
	}
	if size == 0 {
		size = 32 << 20
	}
	if n < 1 || n > 64 {
		return nil, errors.New("server.maxConcurrentScrapes must be between 0 and 64")
	}
	if size < 1 || size > (512<<20)/n {
		return nil, errors.New("server.maxSnapshotBytes must be nonnegative and the total snapshot budget at most 512 MiB")
	}
	slots := make(chan *snapshot, n)
	for range n {
		slots <- &snapshot{limit: size}
	}
	return slots, nil
}

func (b *snapshot) Write(p []byte) (int, error) {
	if b.overflow || len(p) > b.limit-len(b.data) {
		b.overflow = true
		return 0, io.ErrShortBuffer
	}
	if need := len(b.data) + len(p); need > cap(b.data) {
		buf := make([]byte, len(b.data), min(b.limit, max(4096, need, 2*cap(b.data))))
		copy(buf, b.data)
		b.data = buf
	}
	b.data = append(b.data, p...)
	return len(p), nil
}

// ServeSnapshot keeps client I/O outside all metric and connection locks.
func (s *Server) ServeSnapshot(w http.ResponseWriter, r *http.Request, render func(io.Writer)) {
	if s.config.Timeout <= 0 {
		// Only bound this endpoint when the server has no write deadline.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute))
	}
	var b *snapshot
	select {
	case b = <-s.snapshots:
		defer func() {
			b.data = b.data[:0]
			b.overflow = false
			s.snapshots <- b
		}()
	default:
		scrapeErrors.WithLabelValues("busy").Inc()
		http.Error(w, "protocol metrics scrape concurrency limit reached", http.StatusServiceUnavailable)
		return
	}
	if r.Context().Err() != nil {
		return
	}
	render(b)
	if b.overflow {
		scrapeErrors.WithLabelValues("size").Inc()
		http.Error(w, "protocol metrics exceed server.maxSnapshotBytes", http.StatusServiceUnavailable)
		return
	}
	snapshotSize.Set(float64(len(b.data)))
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	if n, err := w.Write(b.data); err != nil || n != len(b.data) {
		scrapeErrors.WithLabelValues("write").Inc()
	}
}
