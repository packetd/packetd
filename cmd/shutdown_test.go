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

package cmd

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/confengine"
)

func TestShutdownTimeout(t *testing.T) {
	for _, tc := range []struct {
		input   string
		timeout time.Duration
		invalid bool
	}{
		{"controller: {}", 0, false},
		{"shutdownTimeout: 0s", 0, false},
		{"shutdownTimeout: 0", 0, false},
		{"shutdownTimeout: 150", 0, true},
		{"shutdownTimeout: 0.1", 0, true},
		{"shutdownTimeout: 18446744074", 0, true},
		{"shutdownTimeout: 999999999999999h", 0, true},
		{"shutdownTimeout: true", 0, true},
		{"shutdownTimeout: 350ms", 350 * time.Millisecond, false},
		{"shutdownTimeout: 1m2s", 62 * time.Second, false},
		{"shutdownTimeout: -1s", 0, true},
		{"shutdownTimeout: forever", 0, true},
	} {
		t.Run(tc.input, func(t *testing.T) {
			cfg, err := confengine.LoadContent([]byte(tc.input))
			require.NoError(t, err)
			d, err := shutdownTimeout(cfg)
			if tc.invalid {
				require.ErrorContains(t, err, "shutdownTimeout")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.timeout, d)
		})
	}
}

func TestWatchShutdownTimeout(t *testing.T) {
	for _, d := range []time.Duration{0, 500 * time.Millisecond, -time.Second} {
		c := watchCmdConfig{Protocols: []string{"dns;53"}, ShutdownTimeout: d}
		b, err := c.Yaml()
		require.NoError(t, err)
		cfg, err := confengine.LoadContent(b)
		require.NoError(t, err)
		got, err := shutdownTimeout(cfg)
		if d < 0 {
			require.ErrorContains(t, err, "shutdownTimeout")
			continue
		}
		require.NoError(t, err)
		require.Equal(t, d, got)
	}
}
