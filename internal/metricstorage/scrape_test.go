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

package metricstorage

import (
	"bytes"
	"io"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/internal/labels"
)

func TestConcurrentHistogramReaders(t *testing.T) {
	for _, vm := range []bool{false, true} {
		name := "classic"
		if vm {
			name = "vm"
		}
		t.Run(name, func(t *testing.T) {
			// gRPC counters and multiple histograms share this label slice.
			// A reader must never use its spare slot for le or vmrange.
			shared := make(labels.Labels, 3, 4)
			shared[0] = labels.Label{Name: "service", Value: "svc"}
			shared[1] = labels.Label{Name: "grpc_status_code", Value: "7"}
			shared[2] = labels.Label{Name: "http_status_code", Value: "200"}
			store := &Storage{cfg: Config{VmHistogram: vm}, set: newSet(time.Minute)}
			store.Update(NewHistogramConstMetric("latency", 0.1, UnitSeconds, shared),
				NewHistogramConstMetric("size", 1024, UnitBytes, shared))
			var readers sync.WaitGroup
			readers.Go(func() {
				for range 10 {
					store.WritePrometheus(io.Discard)
				}
			})
			readers.Go(func() {
				for range 10 {
					store.WriteRequest()
				}
			})
			readers.Wait()
			require.Zero(t, shared[:4][3])
		})
	}
}

func TestPrometheusSampleEncoding(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, WritePrometheus(&out,
		ConstMetric{Name: "first", Labels: labels.Labels{{Name: "service", Value: "a\\b\"c\nd"}, {Name: "code", Value: "200"}}, Value: 0.12345678},
		ConstMetric{Name: "next", Value: math.Inf(1)},
		ConstMetric{Name: "last", Value: math.NaN()}))
	require.Equal(t, "first{service=\"a\\\\b\\\"c\\nd\",code=\"200\"} 0.123457\nnext{} +Inf\nlast{} NaN\n", out.String())
}

func TestBucketLabelsStayIndependent(t *testing.T) {
	h := NewHistogram("duration", time.Minute, []float64{0.5, 1})
	h.Observe(0.7, labels.Labels{{Name: "service", Value: "test"}})
	var out bytes.Buffer
	require.NoError(t, h.WritePrometheus(&out))
	require.Equal(t, `duration_bucket{service="test",le="0.5"} 0.000000
duration_bucket{service="test",le="1"} 1.000000
duration_bucket{service="test",le="+Inf"} 1.000000
duration_sum{service="test"} 0.700000
duration_count{service="test"} 1.000000
`, out.String())
	series := h.PrompbSeriess()
	require.Len(t, series, 5)
	for i, le := range []string{"0.5", "1", "+Inf"} {
		require.Equal(t, le, series[i].Labels[2].Value)
	}
}
