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
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/confengine"
	"github.com/packetd/packetd/internal/labels"
	"github.com/packetd/packetd/internal/metricstorage"
)

type signalWrite struct {
	http.ResponseWriter
	started chan struct{}
}

func (w signalWrite) Write(p []byte) (int, error) {
	close(w.started)
	return w.ResponseWriter.Write(p)
}

func TestSlowTCPReaderDoesNotBlockMetrics(t *testing.T) {
	cfg, err := confengine.LoadContent([]byte("metricsStorage:\nserver:\n  enabled: true\n  maxConcurrentScrapes: 1\n"))
	require.NoError(t, err)
	st, err := metricstorage.New(cfg)
	require.NoError(t, err)
	defer st.Close()
	srv, err := New(cfg)
	require.NoError(t, err)
	sample := metricstorage.NewCounterConstMetric("requests", 1, labels.Labels{{Name: "service", Value: strings.Repeat("a", 1<<20)}})
	st.Update(sample)
	started := make(chan struct{})
	finished := make(chan struct{})
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		srv.ServeSnapshot(signalWrite{w, started}, r, st.WritePrometheus)
	}))
	ts.Config.ConnState = func(c net.Conn, state http.ConnState) {
		if state == http.StateNew {
			if err := c.(*net.TCPConn).SetWriteBuffer(4096); err != nil {
				t.Error(err)
			}
		}
	}
	ts.Start()
	defer ts.Close()
	conn, err := net.DialTimeout("tcp", ts.Listener.Addr().String(), 2*time.Second)
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	require.NoError(t, conn.(*net.TCPConn).SetReadBuffer(4096))
	_, err = fmt.Fprintf(conn, "GET /protocol/metrics HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n")
	require.NoError(t, err)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no TCP write")
	}
	updated := make(chan float64, 1)
	go func() {
		st.Update(sample)
		req := st.WriteRequest()
		updated <- req.Timeseries[0].Samples[0].Value
	}()
	select {
	case v := <-updated:
		require.Equal(t, 2., v)
	case <-finished:
		t.Fatal("client did not hold a response")
	case <-time.After(2 * time.Second):
		t.Fatal("slow TCP reader stalled metric update or remote write snapshot")
	}
	busy := httptest.NewRecorder()
	srv.ServeSnapshot(busy, httptest.NewRequest(http.MethodGet, "/", nil), func(io.Writer) { t.Fatal("busy scrape acquired a lease") })
	require.Equal(t, http.StatusServiceUnavailable, busy.Code)
	require.NoError(t, conn.Close())
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("disconnected client retained a snapshot")
	}
	require.Len(t, srv.snapshots, 1)
}
