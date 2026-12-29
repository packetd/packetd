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
	"time"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/protocol"
	"github.com/packetd/packetd/protocol/role"
)

func init() { protocol.Register(socket.L7ProtoBolt, NewConnPool) }

func NewConnPool(opts common.Options) protocol.ConnPool {
	capture, _ := opts.GetBool("captureSofaTraceID")
	return protocol.NewL7TCPConnPool(newMatcher, func(p *role.Pair) socket.RoundTrip {
		return &RoundTrip{p.Request.Obj.(*Request), p.Response.Obj.(*Response)}
	}, func(st socket.Tuple, port socket.Port) protocol.Decoder {
		return &decoder{captureTraceID: capture, source: st.ToRaw(), response: st.SrcPort == port}
	})
}

// Message contains wire metadata only. Size excludes class, headers and CRC.
type Message struct {
	Version   byte
	RequestID uint32
	Codec     byte
	Host      string
	Port      uint16
	Size      uint32
	Time      time.Time
}

type Request struct {
	SofaTraceID string `json:"-"`
	Message
	Service string
	Method  string
	Timeout uint32 // milliseconds
}

type Response struct {
	Message
	Status         uint16 // Bolt transport status, not the application result
	BusinessStatus string
}

type RoundTrip struct {
	request  *Request
	response *Response
}

func (rt *RoundTrip) Proto() socket.L7Proto   { return socket.L7ProtoBolt }
func (rt *RoundTrip) Request() any            { return rt.request }
func (rt *RoundTrip) Response() any           { return rt.response }
func (rt *RoundTrip) Duration() time.Duration { return rt.response.Time.Sub(rt.request.Time) }
func (rt *RoundTrip) Validate() bool          { return rt.Duration() >= 0 }
