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
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/confengine"
	"github.com/packetd/packetd/exporter"
	"github.com/packetd/packetd/internal/pubsub"
	"github.com/packetd/packetd/pipeline"
)

type observedCall struct {
	numberedCall
	reads int
}

func (c *observedCall) Request() any {
	c.reads++
	return c.numberedCall.Request()
}

func TestWatchSharesImmutableJSONWithFile(t *testing.T) {
	for _, async := range []bool{false, true} {
		t.Run(fmt.Sprintf("async=%t", async), func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "out.jsonl")
			cfg, err := confengine.LoadContent([]byte(fmt.Sprintf("exporter:\n  roundtrips:\n    enabled: true\n    async: %t\n    filename: %q\n", async, file)))
			require.NoError(t, err)
			exp, err := exporter.New(cfg, nil)
			require.NoError(t, err)
			t.Cleanup(exp.Close)
			exp.Start()
			c := &Controller{rtBus: pubsub.New(), exp: exp, pl: &pipeline.Pipeline{}}
			q := c.rtBus.Subscribe(1)
			defer c.rtBus.Unsubscribe(q)
			rt := &observedCall{numberedCall: 42}
			c.consumeRoundTrip(rt)
			require.Equal(t, 1, rt.reads)
			data, ok := q.PopTimeout(time.Second)
			require.True(t, ok)
			msg := data.([]byte)
			require.Equal(t, len(msg), cap(msg))
			require.JSONEq(t, `{"Proto":"http2","Request":42,"Response":"ok","Duration":"1ms"}`, string(msg))
			want := string(msg) + "\n"
			_ = append(msg, '!')
			exp.Close()
			got, err := os.ReadFile(file)
			require.NoError(t, err)
			require.Equal(t, want, string(got))
		})
	}
}

func TestWatchOmitsFileDelimiter(t *testing.T) {
	c := &Controller{rtBus: pubsub.New(), exp: &exporter.Exporter{}, pl: &pipeline.Pipeline{}}
	q := c.rtBus.Subscribe(1)
	defer c.rtBus.Unsubscribe(q)
	c.consumeRoundTrip(numberedCall(7))
	b, ok := q.PopTimeout(time.Second)
	require.True(t, ok)
	require.NotContains(t, string(b.([]byte)), "\n")
}

func TestNoSubscribersOrFileSkipsJSON(t *testing.T) {
	c := &Controller{rtBus: pubsub.New(), exp: &exporter.Exporter{}, pl: &pipeline.Pipeline{}}
	rt := &observedCall{}
	c.consumeRoundTrip(rt)
	require.Zero(t, rt.reads)
}

func TestWatchLimit(t *testing.T) {
	c := &Controller{ctx: context.Background(), rtBus: pubsub.New()}
	for range 64 {
		c.rtBus.Subscribe(1)
	}
	w := httptest.NewRecorder()
	c.routeWatch(w, httptest.NewRequest(http.MethodGet, "/watch", nil))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	require.Equal(t, 64, c.rtBus.Num())
}

func TestInactiveOutputPathDoesNotAllocate(t *testing.T) {
	for _, processors := range []string{"[]", "[roundtripstotraces]"} {
		cfg, err := confengine.LoadContent([]byte("processor:\n  - name: roundtripstotraces\n    config: {}\npipeline:\n  - name: test\n    processors: " + processors + "\n"))
		require.NoError(t, err)
		pl, err := pipeline.New(cfg)
		require.NoError(t, err)
		c := &Controller{rtBus: pubsub.New(), exp: &exporter.Exporter{}, pl: pl}
		rt := outputPair()
		require.Zero(t, testing.AllocsPerRun(100, func() { c.consumeRoundTrip(rt) }))
	}
}
