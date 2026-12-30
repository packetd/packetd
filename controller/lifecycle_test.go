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
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/internal/pubsub"
)

func TestConfigReloadAfterMultipleChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	c := &Controller{configPath: path}
	require.NoError(t, os.WriteFile(path, []byte("a"), 0o600))
	var calls int
	poll := c.configPoller(func() error {
		calls++
		if calls == 1 {
			return errors.New("temporary signal error")
		}
		return nil
	})
	poll()
	require.Zero(t, calls)
	stamp := time.Unix(1700000000, 0)
	require.NoError(t, os.Chtimes(path, stamp, stamp))
	poll()
	poll()
	poll()
	require.Equal(t, 2, calls, "retry failed reload only")
	stamp = stamp.Add(time.Minute)
	require.NoError(t, os.Chtimes(path, stamp, stamp))
	poll()
	poll()
	require.Equal(t, 3, calls, "second edit")
	require.NoError(t, os.WriteFile(path+".new", []byte("b"), 0o600))
	require.NoError(t, os.Chtimes(path+".new", stamp, stamp))
	require.NoError(t, os.Remove(path))
	poll()
	require.Equal(t, 3, calls)
	require.NoError(t, os.Rename(path+".new", path))
	poll()
	require.Equal(t, 4, calls, "replaced file with same timestamp")
}

type failedWriter struct {
	*httptest.ResponseRecorder
	writes int
}

func (w *failedWriter) Write(_ []byte) (int, error) {
	w.writes++
	return 0, errors.New("client disconnected")
}

func TestWatchStopsOnCancelOrWriteFailure(t *testing.T) {
	for _, reason := range []string{"request", "controller", "write", "complete"} {
		t.Run(reason, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c := &Controller{ctx: ctx, rtBus: pubsub.New()}
			client, disconnect := context.WithCancel(context.Background())
			defer disconnect()
			req := httptest.NewRequestWithContext(client, "GET", "/watch?timeout=1m&max_message=2", nil)
			rec := httptest.NewRecorder()
			failed := &failedWriter{ResponseRecorder: rec}
			done := make(chan struct{})
			go func() {
				defer close(done)
				if reason == "write" {
					c.routeWatch(failed, req)
				} else {
					c.routeWatch(rec, req)
				}
			}()
			require.Eventually(t, func() bool { return c.rtBus.Num() == 1 }, time.Second, time.Millisecond)
			switch reason {
			case "request":
				disconnect()
			case "controller":
				cancel()
			default:
				c.rtBus.Publish([]byte("one"))
				c.rtBus.Publish([]byte("two"))
			}
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("watch did not exit promptly")
			}
			require.Zero(t, c.rtBus.Num())
			if reason == "write" {
				require.Equal(t, 1, failed.writes)
			}
			if reason == "complete" {
				require.Equal(t, "one\ntwo\n", rec.Body.String())
			}
		})
	}
}

func TestPublishSkipsEncodingWithoutSubscribers(t *testing.T) {
	c := &Controller{rtBus: pubsub.New()}
	record := common.NewRecord(common.RecordRoundTrips, numberedCall(42))
	publish := func() { c.publish(record) }
	require.Zero(t, testing.AllocsPerRun(100, publish))
	q := c.rtBus.Subscribe(1)
	publish()
	b, ok := q.PopTimeout(time.Second)
	require.True(t, ok)
	require.Contains(t, string(b.([]byte)), `"Request":42`)
	c.rtBus.Unsubscribe(q)
	require.Zero(t, testing.AllocsPerRun(100, publish))
}
