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
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/exporter"
)

func TestPendingJSONDuringWrite(t *testing.T) {
	for _, tc := range []struct {
		name  string
		async bool
		lines int
	}{
		{"sync", false, 1},
		{"whole_batch", true, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := exporter.RoundTripsConfig{Async: tc.async, BatchSize: tc.lines, FlushInterval: time.Minute}
			require.NoError(t, cfg.Validate())
			w := &pausedWriter{start: make(chan struct{}), release: make(chan struct{}), writes: make(chan string, 1)}
			release := sync.OnceFunc(func() { close(w.release) })
			s := newSink(cfg, w, nil)
			t.Cleanup(func() { release(); s.Close() })
			submitted := make(chan error, 1)
			go func() {
				for range tc.lines {
					if err := s.SinkJSON([]byte("x\n")); err != nil {
						submitted <- err
						return
					}
				}
				submitted <- nil
			}()
			waitForWrite(t, w)
			require.EqualValues(t, tc.lines, s.PendingJSON())
			release()
			require.NoError(t, <-submitted)
			s.Close()
			require.Zero(t, s.PendingJSON())
		})
	}
}
