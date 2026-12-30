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

package roundtripstometrics

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/confengine"
	"github.com/packetd/packetd/internal/metricstorage"
	"github.com/packetd/packetd/protocol/pgrpc"
)

type metricRPC struct {
	req pgrpc.Request
	rsp pgrpc.Response
}

func (r *metricRPC) Request() any          { return &r.req }
func (r *metricRPC) Response() any         { return &r.rsp }
func (*metricRPC) Duration() time.Duration { return 3 * time.Millisecond }
func (*metricRPC) Proto() socket.L7Proto   { return socket.L7ProtoGRPC }
func (*metricRPC) Validate() bool          { return true }

var grpcLabelCases = []struct {
	name   string
	labels []string
	series int
}{
	{"service", nil, 1},
	{"legacy", []string{"response.status_code"}, 2},
	{"explicit", []string{"response.grpc_status_code", "response.http_status_code"}, 3},
	{"migration", []string{"response.status_code", "response.grpc_status_code", "response.http_status_code"}, 3},
}

func sampleRPCs(n int) []*metricRPC {
	var calls []*metricRPC
	for i := range n {
		for _, status := range []struct {
			http string
			rpc  int
		}{{"200", 0}, {"200", 7}, {"503", 14}} {
			calls = append(calls, &metricRPC{
				req: pgrpc.Request{Service: fmt.Sprintf("demo.Service%d.Check", i), Size: 24},
				rsp: pgrpc.Response{Status: status.http, GRPCStatusCode: status.rpc, Size: 32},
			})
		}
	}
	return calls
}

func metricsFixture(t testing.TB, required []string) (*grpcConverter, *metricstorage.Storage) {
	t.Helper()
	cfg, err := confengine.LoadContent([]byte("metricsStorage:\n  expired: 1h\n"))
	require.NoError(t, err)
	store, err := metricstorage.New(cfg)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	return &grpcConverter{config: GRPCConfig{StatusCodeMode: "http", RequireLabels: append([]string{"request.service"}, required...)}}, store
}

func TestGRPCSeriesBudget(t *testing.T) {
	const services = 64
	for _, tc := range grpcLabelCases {
		t.Run(tc.name, func(t *testing.T) {
			conv, store := metricsFixture(t, tc.labels)
			calls := sampleRPCs(services)
			// A single request should produce just one label set in every mode.
			perSet := 1 + 9 + len(metricstorage.DefObserveDuration) + 2*len(metricstorage.DefSizeDistribution)
			_, single := metricsFixture(t, tc.labels)
			single.Update(conv.Convert(calls[0])...)
			require.Equal(t, perSet, len(single.WriteRequest().Timeseries))
			var before, after runtime.MemStats
			if testing.Verbose() {
				runtime.GC()
				runtime.ReadMemStats(&before)
			}
			for repeat := 1; repeat <= 2; repeat++ {
				for _, call := range calls {
					store.Update(conv.Convert(call)...)
				}
				if repeat == 1 && testing.Verbose() {
					runtime.GC()
					runtime.ReadMemStats(&after)
					t.Logf("estimated retained heap change=%d bytes", int64(after.HeapAlloc)-int64(before.HeapAlloc))
				}
				var buf bytes.Buffer
				store.WritePrometheus(&buf)
				seen := map[string]bool{}
				var count float64
				for line := range strings.SplitSeq(strings.TrimSpace(buf.String()), "\n") {
					key, value, _ := strings.Cut(line, " ")
					if seen[key] {
						t.Fatalf("duplicate series %s", key)
					}
					seen[key] = true
					if strings.HasPrefix(key, "grpc_requests_total{") {
						var v float64
						_, err := fmt.Sscan(value, &v)
						require.NoError(t, err)
						count += v
					}
				}
				// One counter and three histograms with +Inf, sum and count each.
				require.Equal(t, services*tc.series*perSet, len(seen))
				require.Equal(t, float64(len(calls)*repeat), count)
				require.Equal(t, len(seen), len(store.WriteRequest().Timeseries))
				t.Logf("round=%d services=%d series=%d bytes=%d", repeat, services, len(seen), buf.Len())
			}
		})
	}
}

func BenchmarkGRPCMetrics(b *testing.B) {
	for _, tc := range grpcLabelCases {
		b.Run(tc.name, func(b *testing.B) {
			conv, store := metricsFixture(b, tc.labels)
			calls := sampleRPCs(64)
			for _, r := range calls {
				store.Update(conv.Convert(r)...)
			}
			b.Run("convert", func(b *testing.B) {
				i := 0
				for b.Loop() {
					conv.Convert(calls[i%len(calls)])
					i++
				}
			})
			b.Run("update", func(b *testing.B) {
				i := 0
				for b.Loop() {
					store.Update(conv.Convert(calls[i%len(calls)])...)
					i++
				}
			})
			b.Run("scrape", func(b *testing.B) {
				// Use a fixed data set independent of update benchmark calibration.
				_, store := metricsFixture(b, tc.labels)
				for _, r := range calls {
					store.Update(conv.Convert(r)...)
				}
				var buf bytes.Buffer
				store.WritePrometheus(&buf)
				for b.Loop() {
					buf.Reset()
					store.WritePrometheus(&buf)
				}
				b.ReportMetric(float64(buf.Len()), "bytes/scrape")
				b.ReportMetric(float64(bytes.Count(buf.Bytes(), []byte("\n"))), "series")
			})
		})
	}
}
