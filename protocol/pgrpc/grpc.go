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

package pgrpc

import (
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/protocol"
	"github.com/packetd/packetd/protocol/internal/rpcstats"
	"github.com/packetd/packetd/protocol/phttp2"
	"github.com/packetd/packetd/protocol/role"
)

const (
	PROTO = "gRPC"
)

func init() {
	protocol.Register(socket.L7ProtoGRPC, NewConnPool)
}

const (
	trailersGrpcMessage = "grpc-message"
	trailersGrpcStatus  = "grpc-status"
)

// NewConnPool 创建 GRPC 协议连接池
func NewConnPool(opts common.Options) protocol.ConnPool {
	return NewHTTP2ConnPool(socket.L7ProtoGRPC, opts, func(req *phttp2.Request, rsp *phttp2.Response) socket.RoundTrip {
		return &RoundTrip{request: fromHTTP2Request(req), response: fromHTTP2Response(rsp)}
	})
}

// NewHTTP2ConnPool shares stream matching and trailer selection across gRPC-compatible protocols.
func NewHTTP2ConnPool(proto socket.L7Proto, opts common.Options, convert func(*phttp2.Request, *phttp2.Response) socket.RoundTrip) protocol.ConnPool {
	config := maps.Clone(opts)
	if config == nil {
		config = common.NewOptions()
	}
	config.Merge(phttp2.OptTrailerKeys, []string{trailersGrpcStatus})
	return protocol.NewL7TCPConnPool(
		func() role.Matcher {
			m := role.NewListMatcher(phttp2.MaxConcurrentStreams, func(req, rsp *role.Object) bool {
				return req.Obj.(*phttp2.Request).StreamID == rsp.Obj.(*phttp2.Response).StreamID
			})
			return &rpcMatcher{Matcher: m, proto: proto}
		},
		func(pair *role.Pair) socket.RoundTrip {
			return convert(pair.Request.Obj.(*phttp2.Request), pair.Response.Obj.(*phttp2.Response))
		},
		func(st socket.Tuple, serverPort socket.Port) protocol.Decoder {
			return phttp2.NewRPCDecoder(st, serverPort, config, proto)
		},
	)
}

type rpcMatcher struct {
	role.Matcher
	proto socket.L7Proto
}

func (m *rpcMatcher) Match(obj *role.Object) *role.Pair {
	pair := m.Matcher.Match(obj)
	if pair == nil && obj.Role == role.Response {
		rpcstats.Unmatched(m.proto)
	}
	return pair
}

// Request GRPC 请求
type Request struct {
	StreamID uint32
	Host     string
	Port     uint16
	Proto    string
	Service  string
	Scheme   string
	Target   string
	Metadata http.Header
	Size     int
	Time     time.Time
}

func fromHTTP2Request(req *phttp2.Request) *Request {
	return &Request{
		StreamID: req.StreamID,
		Host:     req.Host,
		Port:     req.Port,
		Proto:    PROTO,
		Service:  strings.ReplaceAll(strings.Trim(req.Path, "/"), "/", "."),
		Scheme:   req.Scheme,
		Target:   req.Authority,
		Metadata: req.Header,
		Size:     req.Size,
		Time:     req.Time,
	}
}

// Response GRPC 响应
type Response struct {
	StreamID   uint32
	Host       string
	Port       uint16
	Proto      string
	Status     string // HTTP status (kept for compatibility)
	GRPCStatus string
	Outcome    string
	Metadata   http.Header
	Size       int
	Time       time.Time
}

// FinalStatus returns the normalized RPC status and outcome independently of HTTP status.
func FinalStatus(rsp *phttp2.Response) (string, string) {
	status := rsp.Trailer.Get(trailersGrpcStatus)
	code, err := strconv.Atoi(status)
	if err != nil || code < 0 || code > 16 || strconv.Itoa(code) != status {
		status = "unknown"
	}
	outcome := "unknown"
	switch {
	case rsp.Status != "" && rsp.Status != "200":
		outcome = "transport_error"
	case rsp.Status == "200" && status == "0":
		outcome = "success"
	case rsp.Status == "200" && status != "unknown":
		outcome = "rpc_error"
	}
	return status, outcome
}

func fromHTTP2Response(rsp *phttp2.Response) *Response {
	status, outcome := FinalStatus(rsp)
	// Do not export arbitrary error text from trailers-only responses.
	metadata := rsp.Header
	if metadata.Get(trailersGrpcMessage) != "" || metadata.Get(trailersGrpcStatus) != "" {
		metadata = metadata.Clone()
		metadata.Del(trailersGrpcMessage)
		metadata.Del(trailersGrpcStatus)
	}
	return &Response{
		GRPCStatus: status, Outcome: outcome,
		StreamID: rsp.StreamID,
		Host:     rsp.Host,
		Port:     rsp.Port,
		Proto:    PROTO,
		Status:   rsp.Status,
		Metadata: metadata,
		Size:     rsp.Size,
		Time:     rsp.Time,
	}
}

var _ socket.RoundTrip = (*RoundTrip)(nil)

// RoundTrip GRPC 单次请求来回
//
// 实现了 socket.RoundTrip 接口
type RoundTrip struct {
	request  *Request
	response *Response
}

func (rt RoundTrip) Proto() socket.L7Proto {
	return socket.L7ProtoGRPC
}

func (rt RoundTrip) Request() any {
	return rt.request
}

func (rt RoundTrip) Response() any {
	return rt.response
}

func (rt RoundTrip) Duration() time.Duration {
	return rt.response.Time.Sub(rt.request.Time)
}

func (rt RoundTrip) Validate() bool {
	return rt.response.Time.After(rt.request.Time)
}
