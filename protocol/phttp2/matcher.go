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

package phttp2

import "github.com/packetd/packetd/protocol/role"

// Keep pending halves in arrival order. Stream zero is reserved, so it can
// terminate both links without another allocation for each stream.
type pendingHalf struct {
	obj        *role.Object
	prev, next uint32
}

type streamMatcher struct {
	pending        map[uint32]pendingHalf
	first, last    uint32
	client, server *decoder
}

// NewStreamMatcher also accepts an early response before the request ends.
func NewStreamMatcher() role.Matcher {
	return &streamMatcher{pending: make(map[uint32]pendingHalf)}
}

func (d *decoder) BindMatcher(m role.Matcher) {
	sm, ok := m.(*streamMatcher)
	if !ok {
		return
	}
	d.matcher = sm
	if uint16(d.serverPort) == d.st.DstPort {
		sm.client = d
	} else {
		sm.server = d
	}
}

type resetID uint32

func (m *streamMatcher) reset(id uint32) {
	for _, d := range [...]*decoder{m.client, m.server} {
		if d != nil {
			delete(d.streams, id)
			if d.pending.id == id {
				d.pending = headerBlock{}
			}
		}
	}
	if half, ok := m.pending[id]; ok {
		m.remove(id, half)
	}
}

func (m *streamMatcher) remove(id uint32, half pendingHalf) {
	if half.prev == 0 {
		m.first = half.next
	} else {
		p := m.pending[half.prev]
		p.next = half.next
		m.pending[half.prev] = p
	}
	if half.next == 0 {
		m.last = half.prev
	} else {
		n := m.pending[half.next]
		n.prev = half.prev
		m.pending[half.next] = n
	}
	delete(m.pending, id)
}

func (m *streamMatcher) Match(obj *role.Object) *role.Pair {
	var id uint32
	switch v := obj.Obj.(type) {
	case *Request:
		id = v.StreamID
	case *Response:
		id = v.StreamID
	case resetID:
		m.reset(uint32(v))
		return nil
	default:
		return nil
	}
	if id == 0 {
		return nil
	}
	if prev, ok := m.pending[id]; ok {
		if prev.obj.Role == obj.Role {
			return nil
		}
		m.remove(id, prev)
		if obj.Role == role.Request {
			return &role.Pair{Request: obj, Response: prev.obj}
		}
		return &role.Pair{Request: prev.obj, Response: obj}
	}
	if len(m.pending) >= MaxConcurrentStreams {
		m.remove(m.first, m.pending[m.first])
	}
	if m.last != 0 {
		tail := m.pending[m.last]
		tail.next = id
		m.pending[m.last] = tail
	} else {
		m.first = id
	}
	m.pending[id] = pendingHalf{obj: obj, prev: m.last}
	m.last = id
	return nil
}
