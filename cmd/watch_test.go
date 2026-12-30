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

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/confengine"
	"github.com/packetd/packetd/controller"
	"github.com/packetd/packetd/exporter"
	"github.com/packetd/packetd/server"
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

func TestReferenceOutputDefaults(t *testing.T) {
	cfg, err := confengine.LoadConfigPath("static/packetd.reference.yaml")
	require.NoError(t, err)
	require.True(t, cfg.Has("shutdownTimeout"))
	timeout, err := shutdownTimeout(cfg)
	require.NoError(t, err)
	require.Zero(t, timeout)
	var c controller.Config
	var e exporter.Config
	var s server.Config
	require.NoError(t, cfg.UnpackChild("controller", &c))
	require.NoError(t, cfg.UnpackChild("exporter", &e))
	require.NoError(t, cfg.UnpackChild("server", &s))
	require.Equal(t, common.Concurrency(), c.RoundTripWorkers)
	require.Equal(t, common.Concurrency(), c.RoundTripQueueSize)
	require.False(t, e.RoundTrips.Async)
	require.Equal(t, "block", e.RoundTrips.QueueFullPolicy)
	require.Equal(t, 8192, e.RoundTrips.QueueSize)
	require.Equal(t, 16<<20, e.RoundTrips.MaxQueueBytes)
	require.Equal(t, 256, e.RoundTrips.BatchSize)
	require.Equal(t, 100*time.Millisecond, e.RoundTrips.FlushInterval)
	require.Equal(t, "block", e.Traces.QueueFullPolicy)
	require.NotNil(t, e.Traces.SampleRate)
	require.Equal(t, 1.0, *e.Traces.SampleRate)
	require.Equal(t, 32<<20, s.MaxSnapshotBytes)
	require.Equal(t, 2, s.MaxConcurrentScrapes)
}
