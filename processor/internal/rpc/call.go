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

// Package rpc projects only allowlisted fields into metrics and traces.
package rpc

import (
	"strconv"
	"strings"
	"time"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/protocol/pbolt"
	"github.com/packetd/packetd/protocol/ptriple"
)

type Call struct {
	Service, Method, Version, Protocol string
	Client, Server                     string
	ClientPort, ServerPort             uint16
	Start                              time.Time
	RequestBytes, ResponseBytes        int
	Status, GRPCStatus, Outcome        string
	SofaTraceID                        string
}

func (c Call) Failed() bool { return c.Outcome == "rpc_error" || c.Outcome == "transport_error" }

func From(rt socket.RoundTrip) Call {
	switch rt.Proto() {
	case socket.L7ProtoBolt:
		r, s := rt.Request().(*pbolt.Request), rt.Response().(*pbolt.Response)
		service, version, _ := strings.Cut(r.Service, ":")
		outcome := "transport_ok"
		if s.Status != 0 {
			outcome = "transport_error"
		}
		return Call{
			Service: service, Method: r.Method, Version: version, Protocol: "bolt",
			Client: r.Host, ClientPort: r.Port, Server: s.Host, ServerPort: s.Port,
			Start: r.Time, RequestBytes: int(r.Size), ResponseBytes: int(s.Size),
			Status: strconv.Itoa(int(s.Status)), Outcome: outcome, SofaTraceID: r.SofaTraceID,
		}
	case socket.L7ProtoTriple:
		r, s := rt.Request().(*ptriple.Request), rt.Response().(*ptriple.Response)
		return Call{
			Service: r.Service, Method: r.Method, Version: r.ServiceVersion, Protocol: r.Protocol,
			Client: r.Host, ClientPort: r.Port, Server: s.Host, ServerPort: s.Port,
			Start: r.Time, RequestBytes: r.Size, ResponseBytes: s.Size,
			Status: s.HTTPStatus, GRPCStatus: s.GRPCStatus, Outcome: s.Outcome, SofaTraceID: r.SofaTraceID,
		}
	}
	panic("unsupported RPC protocol")
}
