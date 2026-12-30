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
	"github.com/packetd/packetd/exporter"
)

func TestWatchOutputOptions(t *testing.T) {
	for _, async := range []bool{false, true} {
		c := watchCmdConfig{Protocols: []string{"http;8080"}, Output: exporter.RoundTripsConfig{Filename: "roundtrips.log", Async: async, QueueSize: 7, MaxQueueBytes: 2048, BatchSize: 3, FlushInterval: time.Millisecond}}
		if async {
			c.Output.QueueFullPolicy = "drop_newest"
		}
		yaml, err := c.Yaml()
		require.NoError(t, err)
		cfg, err := confengine.LoadContent(yaml)
		require.NoError(t, err)
		var e exporter.Config
		require.NoError(t, cfg.UnpackChild("exporter", &e))
		c.Output.Enabled = true
		require.NoError(t, c.Output.Validate())
		require.Equal(t, c.Output, e.RoundTrips)
	}
	c := watchCmdConfig{Protocols: []string{"http;8080"}, Output: exporter.RoundTripsConfig{QueueFullPolicy: "drop_newest"}}
	_, err := c.Yaml()
	require.Error(t, err)
}
