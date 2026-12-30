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

package traces

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/exporter"
	"github.com/packetd/packetd/exporter/sinker/internal/httpretry"
)

func TestRetryStatusAndTransport(t *testing.T) {
	for code := 100; code < 600; code++ {
		require.Equal(t, code == 429 || code == 502 || code == 503 || code == 504, retryableStatus(code), "HTTP %d", code)
	}
	require.True(t, retryableTransport(io.EOF))
	require.True(t, retryableTransport(io.ErrUnexpectedEOF))
	require.True(t, retryableTransport(&net.OpError{Op: "dial", Err: errors.New("connection refused")}))
	require.False(t, retryableTransport(&net.OpError{Op: "dial", Err: &net.DNSError{IsNotFound: true}}))
	require.False(t, retryableTransport(errors.New("certificate rejected")))
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for header, want := range map[string]time.Duration{
		"": 0, "-1": 0, "1.5": 0, "bad": 0, "0": 0, "42": 42 * time.Second,
		"999999999999999999999999":                       time.Duration(1<<63 - 1),
		now.Add(3 * time.Second).Format(http.TimeFormat): 3 * time.Second,
		now.Add(-time.Hour).Format(http.TimeFormat):      0,
	} {
		require.Equal(t, want, httpretry.After(header, now), header)
	}
}

func TestRetryReplaysOneBatch(t *testing.T) {
	var mu sync.Mutex
	var bodies [][]byte
	var headers []string
	partial := receipt(t, 1, "rejected")
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		headers = append(headers, r.Header.Get("X-Exporter"))
		bodies = append(bodies, body)
		switch len(bodies) {
		case 1:
			w.WriteHeader(503)
		case 2:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(429)
		default:
			w.Header().Set("Content-Type", "application/x-protobuf")
			_, _ = w.Write(partial)
		}
	}))
	defer receiver.Close()
	sink, err := New(exporter.Config{Traces: exporter.TracesConfig{
		Endpoint: receiver.URL, MaxRetries: 5, Header: map[string]string{"X-Exporter": "test"},
	}})
	require.NoError(t, err)
	defer sink.Close()
	var rejected *exporter.RejectedSpansError
	require.ErrorAs(t, sink.Sink(traceBatch(2)), &rejected)
	require.EqualValues(t, 1, rejected.Rejected)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, bodies, 3)
	require.NotEmpty(t, bodies[0])
	require.Equal(t, bodies[0], bodies[1])
	require.Equal(t, bodies[0], bodies[2])
	require.Equal(t, []string{"test", "test", "test"}, headers)
}

func TestRetryBudget(t *testing.T) {
	for _, tc := range []struct {
		name          string
		code, retries int
		after         string
		timeout       time.Duration
		calls         int32
	}{
		{"disabled", 503, 0, "", time.Second, 1},
		{"exhausted", 502, 1, "", 3 * time.Second, 2},
		{"permanent", 500, 3, "", time.Second, 1},
		{"retry after exceeds total timeout", 429, 5, "60", 400 * time.Millisecond, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", tc.after)
				w.WriteHeader(tc.code)
			}))
			defer receiver.Close()
			sink, err := New(exporter.Config{Traces: exporter.TracesConfig{Endpoint: receiver.URL, MaxRetries: tc.retries, Timeout: tc.timeout}})
			require.NoError(t, err)
			defer sink.Close()
			start := time.Now()
			err = sink.Sink(traceBatch(2))
			if tc.after != "" {
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.Less(t, time.Since(start), 2*time.Second)
			} else {
				require.Error(t, err)
				require.NotErrorIs(t, err, context.DeadlineExceeded)
			}
			require.Equal(t, tc.calls, calls.Load())
		})
	}
}

func TestCloseInterruptsBackoff(t *testing.T) {
	responded := make(chan struct{}, 1)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(503)
		select {
		case responded <- struct{}{}:
		default:
		}
	}))
	defer receiver.Close()
	sink, err := New(exporter.Config{Traces: exporter.TracesConfig{Endpoint: receiver.URL, MaxRetries: 5, Timeout: time.Minute}})
	require.NoError(t, err)
	defer sink.Close()
	done := make(chan error, 1)
	go func() { done <- sink.Sink(traceBatch(1)) }()
	select {
	case <-responded:
	case <-time.After(3 * time.Second):
		t.Fatal("no request")
	}
	sink.Close()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("backoff outlived Close")
	}
}

func TestTraceConfig(t *testing.T) {
	cfg := exporter.TracesConfig{Enabled: true}
	require.ErrorContains(t, cfg.Validate(), "endpoint")
	cfg.Endpoint = "file:///tmp/traces"
	require.ErrorContains(t, cfg.Validate(), "endpoint")
	cfg.Endpoint = "https://collector.example/v1/traces"
	require.NoError(t, cfg.Validate())
	require.Zero(t, cfg.MaxRetries)
	for _, retries := range []int{-1, 6} {
		cfg.MaxRetries = retries
		require.ErrorContains(t, cfg.Validate(), "maxRetries")
	}
}
