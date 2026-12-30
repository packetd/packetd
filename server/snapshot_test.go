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
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/confengine"
	"github.com/packetd/packetd/internal/metricstorage"
)

type stalledResponse struct {
	*httptest.ResponseRecorder
	entered, release chan struct{}
	once             sync.Once
}

func (w *stalledResponse) Write(b []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return w.ResponseRecorder.Write(b)
}

func TestSnapshotReleasesMetricLocksBeforeSend(t *testing.T) {
	for _, model := range []string{"counter", "classic", "vm"} {
		t.Run(model, func(t *testing.T) {
			cfg, err := confengine.LoadContent([]byte(fmt.Sprintf("metricsStorage:\n  vmHistogram: %t\nserver:\n  enabled: true\n  maxConcurrentScrapes: 1\n", model == "vm")))
			require.NoError(t, err)
			st, err := metricstorage.New(cfg)
			require.NoError(t, err)
			defer st.Close()
			sample := metricstorage.NewHistogramConstMetric("latency", 0.05, metricstorage.UnitSeconds, nil)
			if model == "counter" {
				sample = metricstorage.NewCounterConstMetric("calls", 1, nil)
			}
			st.Update(sample)
			before := httptest.NewRecorder()
			// Use a real storage implementation and stall the first client write.
			srv, err := New(cfg)
			require.NoError(t, err)
			w := &stalledResponse{ResponseRecorder: httptest.NewRecorder(), entered: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(w.release) })
			defer release()
			req := httptest.NewRequest(http.MethodGet, "/protocol/metrics", nil)
			done := make(chan struct{})
			go func() {
				defer close(done)
				srv.ServeSnapshot(w, req, st.WritePrometheus)
			}()
			select {
			case <-w.entered:
			case <-time.After(2 * time.Second):
				t.Fatal("no write")
			}
			updated := make(chan struct{})
			go func() { st.Update(sample); close(updated) }()
			select {
			case <-updated:
			case <-time.After(time.Second):
				t.Fatal("client blocked metrics")
			}
			srv.ServeSnapshot(before, req, func(io.Writer) { t.Fatal("rendered while busy") })
			require.Equal(t, http.StatusServiceUnavailable, before.Code)
			release()
			<-done
			require.Contains(t, w.Body.String(), "1.000000")
			after := httptest.NewRecorder()
			srv.ServeSnapshot(after, req, st.WritePrometheus)
			require.Equal(t, http.StatusOK, after.Code)
			require.Contains(t, after.Body.String(), "2.000000")
		})
	}
}

func TestSnapshotBoundAndReuse(t *testing.T) {
	for _, cfg := range []Config{{MaxConcurrentScrapes: -1}, {MaxConcurrentScrapes: 65}, {MaxSnapshotBytes: -1}, {MaxSnapshotBytes: 300 << 20, MaxConcurrentScrapes: 2}} {
		_, err := newSnapshots(cfg)
		require.Error(t, err)
	}
	slots, err := newSnapshots(Config{MaxSnapshotBytes: 10, MaxConcurrentScrapes: 1})
	require.NoError(t, err)
	s := Server{snapshots: slots}
	for _, size := range []int{11, 10, 0, 12, 9} {
		out := httptest.NewRecorder()
		s.ServeSnapshot(out, httptest.NewRequest("GET", "/", nil), func(dst io.Writer) {
			for range size {
				_, _ = dst.Write([]byte("x"))
			}
		})
		if size > 10 {
			require.Equal(t, http.StatusServiceUnavailable, out.Code)
			require.NotContains(t, out.Body.String(), "xxx")
		} else {
			require.Equal(t, http.StatusOK, out.Code)
			require.Equal(t, size, out.Body.Len())
		}
		b := <-slots
		require.LessOrEqual(t, cap(b.data), 10)
		slots <- b
	}
}
