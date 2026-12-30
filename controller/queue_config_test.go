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
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/confengine"
)

func TestRoundTripConfig(t *testing.T) {
	for _, tc := range []struct {
		input         string
		size, workers int
	}{
		{"controller:\n", common.Concurrency(), common.Concurrency()},
		{"controller: {roundTripQueueSize: 2, roundTripWorkers: 1}", 2, 1},
		{"controller: {roundTripQueueSize: -1}", 0, 0},
		{"controller: {roundTripWorkers: 4097}", 0, 0},
	} {
		cfg, err := confengine.LoadContent([]byte(tc.input))
		require.NoError(t, err)
		var c Config
		err = cfg.UnpackChild("controller", &c)
		if tc.workers == 0 {
			require.Error(t, err)
			continue
		}
		require.NoError(t, err)
		require.Equal(t, tc.workers, c.RoundTripWorkers)
		require.Equal(t, tc.size, c.RoundTripQueueSize)
	}
}
