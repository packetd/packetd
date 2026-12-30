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

package pdns

import (
	"slices"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/packetd/packetd/protocol/role"
)

// Use capture time so replay speed does not change which query is eligible.
const maxQueryAge = time.Minute

type matcher struct {
	pending []pendingQuery
}

// Keep IDs adjacent to the references. A busy resolver usually has distinct
// transaction IDs, so lookup need not dereference every pending message.
type pendingQuery struct {
	id  uint16
	obj *role.Object
}

func (m *matcher) Match(obj *role.Object) *role.Pair {
	if obj.Role == role.Request {
		m.add(obj)
		return nil
	}
	rsp := obj.Obj.(*Response)
	index := -1
	for i, pending := range m.pending {
		if pending.id != rsp.Message.Header.ID {
			continue
		}
		req := pending.obj.Obj.(*Request)
		if !req.matches(&rsp.Message, rsp.qclass) {
			continue
		}
		if age := rsp.Time.Sub(req.Time); age < 0 || age > maxQueryAge {
			continue
		}
		if index >= 0 {
			return nil // A reply without a question has multiple possible callers.
		}
		index = i
		if rsp.Message.QuestionSec.Name != "" {
			break
		}
	}
	if index < 0 {
		return nil
	}
	req := m.pending[index].obj
	m.pending = slices.Delete(m.pending, index, index+1)
	return &role.Pair{Request: req, Response: obj}
}

func (m *matcher) add(obj *role.Object) {
	req := obj.Obj.(*Request)
	id := req.Message.Header.ID
	for i := len(m.pending) - 1; i >= 0; i-- {
		if m.pending[i].id != id {
			continue
		}
		prev := m.pending[i].obj.Obj.(*Request)
		if !prev.matches(&req.Message, req.qclass) {
			continue
		}
		if req.Time.Before(prev.Time) {
			return
		}
		// Replace identical retries; a late duplicate response cannot match twice.
		m.pending = slices.Delete(m.pending, i, i+1)
		break
	}
	if len(m.pending) == maxRecordSize {
		m.pending = slices.Delete(m.pending, 0, 1)
	}
	m.pending = append(m.pending, pendingQuery{id: id, obj: obj})
}

func (req *Request) matches(msg *Message, class dnsmessage.Class) bool {
	if req.Message.Header.OpCode != msg.Header.OpCode {
		return false
	}
	if msg.Header.Response && msg.QuestionSec.Name == "" {
		return true
	}
	q := req.Message.QuestionSec
	return req.qclass == class && q.Type == msg.QuestionSec.Type && equalName(q.Name, msg.QuestionSec.Name)
}

// RFC 4343 folds only ASCII letters. All other octets must match exactly.
func equalName(a, b string) bool {
	if a == b {
		return true
	}
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		x, y := a[i], b[i]
		if x == y {
			continue
		}
		if x > y {
			x, y = y, x
		}
		if x < 'A' || x > 'Z' || y != x+('a'-'A') {
			return false
		}
	}
	return true
}
