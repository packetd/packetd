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

package metrics

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang/snappy"
	"github.com/prometheus/prometheus/prompb"
	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/exporter"
)

func receiver(t *testing.T, timeout time.Duration, handler http.HandlerFunc) exporter.Sinker {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	s, err := New(exporter.Config{Metrics: exporter.MetricsConfig{
		Endpoint: srv.URL + "/write?token=secret", Enabled: true, Timeout: timeout,
		Header: map[string]string{"X-Custom": "test"},
	}})
	require.NoError(t, err)
	t.Cleanup(s.Close)
	return s
}

func TestRemoteWriteReceipts(t *testing.T) {
	message := &prompb.WriteRequest{Timeseries: []prompb.TimeSeries{{
		Labels:  []prompb.Label{{Name: "__name__", Value: "test_total"}},
		Samples: []prompb.Sample{{Timestamp: 1000, Value: 1}},
	}}}
	original, err := message.Marshal()
	require.NoError(t, err)
	for _, tc := range []struct {
		name    string
		status  []int
		failure bool
	}{
		{"accepted", []int{204}, false},
		{"bad_request", []int{400}, true},
		{"redirect", []int{307}, true},
		{"overloaded", []int{429, 204}, false},
		{"recover", []int{503, 502, 200}, false},
		{"unavailable", []int{500, 500, 500}, true},
		{"throttled", []int{429, 429, 429}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			s := receiver(t, 5*time.Second, func(w http.ResponseWriter, r *http.Request) {
				i := int(calls.Add(1)) - 1
				if r.Method != "POST" || r.Header.Get("X-Custom") != "test" || r.Header.Get("Content-Encoding") != "snappy" || r.Header.Get("X-Prometheus-Remote-Write-Version") != "0.1.0" {
					t.Error("wrong remote write headers")
				}
				b, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				decoded, err := snappy.Decode(nil, b)
				if err != nil || string(decoded) != string(original) {
					t.Error("payload changed")
				}
				if i >= len(tc.status) {
					t.Error("unexpected retry or redirect")
					w.WriteHeader(400)
					return
				}
				w.Header().Set("Location", "/unexpected")
				w.WriteHeader(tc.status[i])
			})
			err := s.Sink(message)
			if tc.failure {
				require.Error(t, err)
				require.NotContains(t, err.Error(), "secret")
			} else {
				require.NoError(t, err)
			}
			require.EqualValues(t, len(tc.status), calls.Load())
		})
	}
}

func TestRemoteWriteDeadlineAndClose(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(map[bool]string{true: "close", false: "deadline"}[stop], func(t *testing.T) {
			var calls atomic.Int32
			received := make(chan struct{}, 4)
			timeout := 250 * time.Millisecond
			if stop {
				timeout = 10 * time.Second
			}
			s := receiver(t, timeout, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(503)
				received <- struct{}{}
			})
			result := make(chan error, 1)
			go func() { result <- s.Sink(&prompb.WriteRequest{}) }()
			select {
			case <-received:
			case <-time.After(2 * time.Second):
				t.Fatal("no request")
			}
			want := context.DeadlineExceeded
			if stop {
				s.Close()
				want = context.Canceled
			}
			select {
			case err := <-result:
				require.ErrorIs(t, err, want)
			case <-time.After(2 * time.Second):
				t.Fatal("retry did not honor cancellation or deadline")
			}
			require.EqualValues(t, 1, calls.Load())
		})
	}
}
