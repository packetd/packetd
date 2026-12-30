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
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
)

// Queue PubSub 返回的订阅队列实例
type Queue interface {
	// ID 队列唯一标识
	ID() string

	// PopTimeout 从队列中弹出一个元素 操作会 block 直到有元素或者超时
	PopTimeout(timeout time.Duration) (any, bool)

	// PopContext 等待消息，调用方取消或超时时立即返回。
	PopContext(ctx context.Context, timeout time.Duration) (any, bool)

	// Push 推送一个元素至队列中
	Push(data any) bool

	// Close 关闭并清理队列
	Close()
}

// channel 为 Queue 的一种实现
type channel struct {
	id     string
	ch     chan any
	closed atomic.Bool
	mu     sync.RWMutex
}

func newChannel(size int) Queue {
	if size <= 0 {
		size = 1
	}

	return &channel{
		id: uuid.New().String(),
		ch: make(chan any, size),
	}
}

func (ch *channel) ID() string {
	return ch.id
}

func (ch *channel) PopTimeout(timeout time.Duration) (any, bool) {
	return ch.PopContext(context.Background(), timeout)
}

func (ch *channel) PopContext(ctx context.Context, timeout time.Duration) (any, bool) {
	if ch.closed.Load() || ctx.Err() != nil {
		return nil, false
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	select {
	case data, ok := <-ch.ch:
		return data, ok

	case <-ctx.Done():
		return nil, false
	}
}

func (ch *channel) Push(data any) bool {
	ch.mu.RLock()
	defer ch.mu.RUnlock()
	if ch.closed.Load() {
		return false
	}
	select {
	case ch.ch <- data:
		return true
	default:
		return false
	}
}

func (ch *channel) Close() {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if ch.closed.CompareAndSwap(false, true) {
		close(ch.ch)
	}
}

type PubSub struct {
	mut    sync.RWMutex
	queues map[string]Queue
	// Most workers only need the zero-subscriber fast path.
	count atomic.Int64
}

func New() *PubSub {
	return &PubSub{
		queues: make(map[string]Queue),
	}
}

func (p *PubSub) Num() int {
	return int(p.count.Load())
}

func (p *PubSub) Subscribe(size int) Queue { return p.TrySubscribe(size, 0) }

func (p *PubSub) TrySubscribe(size, limit int) Queue {
	p.mut.Lock()
	defer p.mut.Unlock()

	if limit > 0 && len(p.queues) >= limit {
		return nil
	}
	ch := newChannel(size)
	p.queues[ch.ID()] = ch
	p.count.Store(int64(len(p.queues)))
	return ch
}

func (p *PubSub) Publish(msg any) (dropped int) {
	p.mut.RLock()
	defer p.mut.RUnlock()

	for _, q := range p.queues {
		if !q.Push(msg) {
			dropped++
		}
	}
	return dropped
}

func (p *PubSub) Unsubscribe(q Queue) {
	p.mut.Lock()
	defer p.mut.Unlock()

	delete(p.queues, q.ID())
	p.count.Store(int64(len(p.queues)))
}
