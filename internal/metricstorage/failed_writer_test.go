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
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/internal/labels"
)

type rejectSamples struct {
	writes int
	short  bool
}

func (w *rejectSamples) Write(p []byte) (int, error) {
	w.writes++
	if w.short {
		return len(p) - 1, nil
	}
	return 0, io.ErrShortBuffer
}

func TestFailedScrapeStopsFormatting(t *testing.T) {
	for _, kind := range []string{"counter", "gauge", "classic", "vm"} {
		t.Run(kind, func(t *testing.T) {
			st := &Storage{cfg: Config{VmHistogram: kind == "vm"}, set: newSet(time.Minute)}
			for _, v := range []string{"x", "y", "z"} {
				lbs := labels.Labels{{Name: "service", Value: v}}
				switch kind {
				case "counter":
					st.Update(NewCounterConstMetric("calls", 1, lbs))
				case "gauge":
					st.Update(NewGaugeConstMetric("depth", 1, lbs))
				default:
					st.Update(NewHistogramConstMetric("duration", .1, UnitSeconds, lbs), NewHistogramConstMetric("size", 2048, UnitBytes, lbs))
				}
			}
			for _, short := range []bool{false, true} {
				w := &rejectSamples{short: short}
				st.WritePrometheus(w)
				require.Equal(t, 1, w.writes)
			}
		})
	}
}
