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

package pubsub

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPubSub(t *testing.T) {
	bus := New()

	const workers = 10
	var total atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q := bus.Subscribe(10)
			defer bus.Unsubscribe(q)

			for n := 0; n < 20; n++ {
				q.Push(i)
			}

			var count int
			for {
				_, ok := q.PopTimeout(time.Second)
				if !ok {
					break
				}
				count++
			}
			total.Add(int64(count))
			assert.Equal(t, 10, count)
		}()
	}
	wg.Wait()

	assert.Equal(t, int64(100), total.Load())
	assert.Equal(t, 0, bus.Num())
}

func TestBoundedSubscribers(t *testing.T) {
	bus := New()
	slow := bus.TrySubscribe(1, 2)
	fast := bus.TrySubscribe(1, 2)
	require.Nil(t, bus.TrySubscribe(1, 2))
	require.Zero(t, bus.Publish("one"))
	for _, msg := range []string{"one", "two"} {
		got, ok := fast.PopTimeout(time.Second)
		require.True(t, ok)
		require.Equal(t, msg, got)
		if msg == "one" {
			require.Equal(t, 1, bus.Publish("two"))
		}
	}
	bus.Unsubscribe(slow)
	require.NotNil(t, bus.TrySubscribe(1, 2))
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() { defer wg.Done(); fast.Push(1); fast.Close() }()
	}
	wg.Wait()
	require.False(t, fast.Push(2))
}
