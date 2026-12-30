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

package controller

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/confengine"
	"github.com/packetd/packetd/exporter"
	"github.com/packetd/packetd/internal/pubsub"
	"github.com/packetd/packetd/pipeline"
	"github.com/packetd/packetd/protocol/phttp"
)

// Reuse a decoded pair. Neither the application nor a network reader is
// timed here. Loopback and blocked writer tests cover those separately.
type outputCall struct {
	traceCall
	req phttp.Request
	rsp phttp.Response
}

func (c *outputCall) Request() any  { return &c.req }
func (c *outputCall) Response() any { return &c.rsp }

func outputPair() *outputCall {
	at := time.Unix(1700000000, 0)
	return &outputCall{req: phttp.Request{Method: "GET", Path: "/orders", Host: "127.0.0.1", Port: 8080, Time: at, Header: http.Header{"Accept": {"application/json"}}},
		rsp: phttp.Response{StatusCode: 200, Size: 1024, Time: at.Add(time.Millisecond)}}
}

func BenchmarkRoundTripOutputs(b *testing.B) {
	for _, mode := range []string{"Off", "Watch", "File", "FileWatch", "AsyncFile", "AsyncFileWatch", "TraceDisabled", "TraceFull"} {
		b.Run(mode, func(b *testing.B) {
			withTrace := mode == "TraceFull"
			async := mode == "AsyncFile" || mode == "AsyncFileWatch"
			file := async || mode == "File" || mode == "FileWatch"
			watch := mode == "Watch" || mode == "FileWatch" || mode == "AsyncFileWatch"
			processors := "[]"
			endpoint := ""
			var entered chan struct{}
			if withTrace || mode == "TraceDisabled" {
				processors = "[roundtripstotraces]"
			}
			if withTrace {
				entered = make(chan struct{})
				resume := make(chan struct{})
				var first sync.Once
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					first.Do(func() { close(entered); <-resume })
					w.WriteHeader(http.StatusOK)
				}))
				b.Cleanup(srv.Close)
				defer close(resume)
				endpoint = srv.URL
			}
			cfg, err := confengine.LoadContent([]byte(fmt.Sprintf(`processor:
  - name: roundtripstotraces
    config: {}
pipeline:
  - name: benchmark
    processors: %s
exporter:
  roundtrips:
    enabled: %t
    filename: %q
    async: %t
    queueSize: 1024
    maxSize: 32
    maxBackups: 1
  traces:
    enabled: %t
    endpoint: %q
    queueSize: 1
    queueFullPolicy: drop_newest
    interval: 1h
    timeout: 1m
    batch: 1
`, processors, file, filepath.Join(b.TempDir(), "out.jsonl"), async, withTrace, endpoint)))
			require.NoError(b, err)
			exp, err := exporter.New(cfg, nil)
			require.NoError(b, err)
			b.Cleanup(exp.Close)
			pl, err := pipeline.New(cfg)
			require.NoError(b, err)
			c := &Controller{rtBus: pubsub.New(), exp: exp, pl: pl}
			exp.Start()
			rt := outputPair()
			if watch {
				// A subscriber that has already stopped reading must never block the worker.
				c.rtBus.Subscribe(1)
				c.consumeRoundTrip(rt)
			}
			if withTrace {
				c.consumeRoundTrip(rt)
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					b.Fatal("collector did not receive a span")
				}
				for range 3 {
					require.Eventually(b, func() bool {
						families, err := prometheus.DefaultGatherer.Gather()
						if err != nil {
							return false
						}
						for _, family := range families {
							if family.GetName() == "packetd_trace_export_queue_size" {
								return family.Metric[0].GetGauge().GetValue() == 0
							}
						}
						return false
					}, time.Second, time.Millisecond)
					c.consumeRoundTrip(rt)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				c.consumeRoundTrip(rt)
			}
			// Include the final flush in all file measurements.
			if file {
				exp.Close()
			}
			b.StopTimer()
		})
	}
}
