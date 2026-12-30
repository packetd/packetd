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

package role

const maxPipeline = 1024

// FIFOMatcher matches ordered replies on a single connection. Keep the common
// one-request case inline and only grow the ring for actual pipelining.
type FIFOMatcher struct {
	first               [1]*Object
	slots               []*Object
	head, size, skipped int
}

func NewFIFOMatcher() Matcher {
	m := &FIFOMatcher{}
	m.slots = m.first[:]
	return m
}

// Pending lets a decoder determine the corresponding request before framing
// a reply, including previous replies emitted in the same decode call.
func (m *FIFOMatcher) Pending(index int) *Object {
	if index < m.skipped || index-m.skipped >= m.size {
		return nil
	}
	return m.slots[(m.head+index-m.skipped)&(len(m.slots)-1)]
}

func (m *FIFOMatcher) Match(o *Object) *Pair {
	if o.Role == Request {
		if m.size == maxPipeline {
			// Drop the oldest request but account for its eventual response.
			m.pop()
			m.skipped++
		} else if m.size == len(m.slots) {
			slots := make([]*Object, 2*m.size)
			n := copy(slots, m.slots[m.head:])
			copy(slots[n:], m.slots[:m.head])
			m.first[0] = nil
			m.head, m.slots = 0, slots
		}
		m.slots[(m.head+m.size)&(len(m.slots)-1)] = o
		m.size++
		return nil
	}
	if m.skipped > 0 {
		m.skipped--
		return nil
	}
	if m.size == 0 {
		return nil
	}
	return &Pair{Request: m.pop(), Response: o}
}

func (m *FIFOMatcher) pop() *Object {
	obj := m.slots[m.head]
	m.slots[m.head] = nil
	m.head = (m.head + 1) & (len(m.slots) - 1)
	m.size--
	return obj
}
