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

package roundtripstotraces

import (
	"strconv"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/tracekit"
	"github.com/packetd/packetd/processor/internal/rpc"
	"github.com/packetd/packetd/protocol/pbolt"
	"github.com/packetd/packetd/protocol/ptriple"
)

func init() {
	for _, p := range []socket.L7Proto{socket.L7ProtoBolt, socket.L7ProtoTriple} {
		register(p, rpcConverter(p))
	}
}

type rpcConverter socket.L7Proto

func (c rpcConverter) Proto() socket.L7Proto { return socket.L7Proto(c) }

func (c rpcConverter) Convert(rt socket.RoundTrip) ptrace.Span {
	v := rpc.From(rt)
	span := ptrace.NewSpan()
	span.SetName(v.Service + "/" + v.Method)
	span.SetKind(ptrace.SpanKindClient)
	span.SetTraceID(tracekit.RandomTraceID())
	span.SetSpanID(tracekit.RandomSpanID())
	span.SetStartTimestamp(pcommon.NewTimestampFromTime(v.Start))
	// Use the same monotonic duration as the metrics even when wall time is rounded.
	span.SetEndTimestamp(pcommon.NewTimestampFromTime(v.Start.Add(rt.Duration())))
	if v.Failed() {
		span.Status().SetCode(ptrace.StatusCodeError)
	}
	a := span.Attributes()
	a.PutStr("rpc.system", v.Protocol)
	a.PutStr("rpc.service", v.Service)
	a.PutStr("rpc.method", v.Method)
	if v.Version != "" {
		a.PutStr("rpc.service.version", v.Version)
	}
	a.PutStr("rpc.outcome", v.Outcome)
	a.PutStr("server.address", v.Server)
	a.PutInt("server.port", int64(v.ServerPort))
	a.PutStr("client.address", v.Client)
	a.PutInt("client.port", int64(v.ClientPort))
	a.PutInt("rpc.request.size", int64(v.RequestBytes))
	a.PutInt("rpc.response.size", int64(v.ResponseBytes))
	if v.SofaTraceID != "" {
		a.PutStr("sofa.trace_id", v.SofaTraceID)
	}
	switch req := rt.Request().(type) {
	case *pbolt.Request:
		a.PutInt("rpc.bolt.version", int64(req.Version))
		a.PutInt("rpc.bolt.codec", int64(req.Codec))
		a.PutInt("rpc.bolt.timeout_ms", int64(req.Timeout))
		a.PutInt("rpc.bolt.status_code", int64(rt.Response().(*pbolt.Response).Status))
	case *ptriple.Request:
		if n, err := strconv.Atoi(v.Status); err == nil {
			a.PutInt("http.response.status_code", int64(n))
		}
		if n, err := strconv.Atoi(v.GRPCStatus); err == nil {
			a.PutInt("rpc.grpc.status_code", int64(n))
		}
		if req.InvokeType != "" {
			a.PutStr("rpc.triple.invoke_type", req.InvokeType)
		}
		if req.Group != "" {
			a.PutStr("rpc.triple.group", req.Group)
		}
	}
	return span
}
