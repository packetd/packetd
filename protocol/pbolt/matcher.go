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

package pbolt

import (
	"container/list"
	"time"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/protocol/internal/rpcstats"
	"github.com/packetd/packetd/protocol/role"
)

const (
	maxPending = 4096
	pendingTTL = time.Minute
)

// One matcher per connection. Keep ambiguous IDs quarantined until expiry.
type matcher struct {
	byID  map[uint32]*list.Element
	order list.List
}

type pending struct {
	id      uint32
	at      time.Time
	request *role.Object
}

func newMatcher() role.Matcher {
	return &matcher{byID: make(map[uint32]*list.Element)}
}

func (m *matcher) remove(e *list.Element) {
	delete(m.byID, m.order.Remove(e).(*pending).id)
}

func (m *matcher) Match(obj *role.Object) *role.Pair {
	var msg Message
	if obj.Role == role.Request {
		msg = obj.Obj.(*Request).Message
	} else {
		msg = obj.Obj.(*Response).Message
	}
	for m.order.Len() > 0 {
		first := m.order.Front()
		if msg.Time.Sub(first.Value.(*pending).at) < pendingTTL {
			break
		}
		m.remove(first)
	}
	e := m.byID[msg.RequestID]
	if obj.Role == role.Request {
		if e != nil {
			p := e.Value.(*pending)
			p.request = nil
			p.at = msg.Time
			m.order.MoveToBack(e)
			return nil
		}
		if m.order.Len() >= maxPending {
			m.remove(m.order.Front())
		}
		m.byID[msg.RequestID] = m.order.PushBack(&pending{msg.RequestID, msg.Time, obj})
		return nil
	}
	if e == nil {
		rpcstats.Unmatched(socket.L7ProtoBolt)
		return nil
	}
	p := e.Value.(*pending)
	if p.request == nil || p.request.Obj.(*Request).Version != msg.Version {
		rpcstats.Unmatched(socket.L7ProtoBolt)
		return nil
	}
	m.remove(e)
	return &role.Pair{Request: p.request, Response: obj}
}
