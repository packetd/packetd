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

package ptriple

import (
	"mime"
	"strings"
	"time"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/protocol"
	"github.com/packetd/packetd/protocol/pgrpc"
	"github.com/packetd/packetd/protocol/phttp2"
)

func init() { protocol.Register(socket.L7ProtoTriple, NewConnPool) }

func NewConnPool(opts common.Options) protocol.ConnPool {
	capture, _ := opts.GetBool("captureSofaTraceID")
	return pgrpc.NewHTTP2ConnPool(socket.L7ProtoTriple, opts, func(req *phttp2.Request, rsp *phttp2.Response) socket.RoundTrip {
		rt := newRoundTrip(req, rsp)
		if capture && rt.request != nil {
			id := first(req.Header.Get("rpc_trace_context.sofatraceid"), req.Header.Get("tri-trace-traceid"), req.Header.Get("sofa-traceid"))
			if len(id) <= 128 {
				rt.request.SofaTraceID = id
			}
		}
		return rt
	})
}

// Request keeps routing metadata separate from the observed HTTP/2 path.
type Request struct {
	SofaTraceID      string `json:"-"`
	StreamID         uint32
	Host             string
	Port             uint16
	Target           string
	Protocol         string
	Path             string
	Service          string
	Method           string
	ServiceVersion   string `json:",omitempty"`
	Group            string `json:",omitempty"`
	InvokeType       string `json:",omitempty"`
	ProtocolType     string `json:",omitempty"`
	SofaTarget       string `json:",omitempty"`
	MetadataConflict bool   `json:",omitempty"`
	Size             int
	Time             time.Time
}

type Response struct {
	StreamID   uint32
	Host       string
	Port       uint16
	HTTPStatus string
	GRPCStatus string
	Outcome    string
	Size       int
	Time       time.Time
}

type RoundTrip struct {
	request  *Request
	response *Response
}

func (rt *RoundTrip) Proto() socket.L7Proto   { return socket.L7ProtoTriple }
func (rt *RoundTrip) Request() any            { return rt.request }
func (rt *RoundTrip) Response() any           { return rt.response }
func (rt *RoundTrip) Duration() time.Duration { return rt.response.Time.Sub(rt.request.Time) }
func (rt *RoundTrip) Validate() bool          { return rt.request != nil && rt.Duration() >= 0 }

func newRoundTrip(req *phttp2.Request, rsp *phttp2.Response) *RoundTrip {
	r := parseRequest(req)
	if r == nil {
		return &RoundTrip{}
	}
	status, outcome := pgrpc.FinalStatus(rsp)
	return &RoundTrip{request: r, response: &Response{
		StreamID: rsp.StreamID, Host: rsp.Host, Port: rsp.Port,
		HTTPStatus: rsp.Status, GRPCStatus: status, Outcome: outcome,
		Size: rsp.DataBytes, Time: rsp.Time,
	}}
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func differs(a, b string) bool { return a != "" && b != "" && a != b }

func parseRequest(req *phttp2.Request) *Request {
	if req.Method != "POST" {
		return nil
	}
	h := req.Header
	media, _, err := mime.ParseMediaType(h.Get("content-type"))
	if err != nil || (media != "application/grpc" && !strings.HasPrefix(media, "application/grpc+")) {
		return nil
	}

	// SOFA sends the unique service name as interface:version, whereas
	// Triple clients may send the name and version separately.
	target := h.Get("sofa_head_target_service")
	sofa, version, _ := strings.Cut(target, ":")
	name := h.Get("tri-service-name")
	method := h.Get("sofa_head_method_name")
	path, _, _ := strings.Cut(req.Path, "?")
	var pathService, pathMethod string
	if i := strings.LastIndexByte(path, '/'); i > 1 && i < len(path)-1 && path[0] == '/' {
		pathService, pathMethod = path[1:i], path[i+1:]
	}
	service := first(name, sofa, pathService)
	rpcMethod := first(method, pathMethod)
	if service == "" || rpcMethod == "" {
		return nil
	}
	r := &Request{
		StreamID: req.StreamID, Host: req.Host, Port: req.Port, Target: req.Authority,
		Protocol: "grpc-compatible", Path: path, Service: service, Method: rpcMethod,
		ServiceVersion: first(h.Get("tri-service-version"), version),
		Group:          h.Get("tri-service-group"), InvokeType: h.Get("tri-trace-invoke-type"),
		ProtocolType: first(h.Get("tri-trace-protocol-type"), h.Get("tri-type")),
		SofaTarget:   target, Size: req.DataBytes, Time: req.Time,
	}
	r.MetadataConflict = differs(service, pathService) || differs(rpcMethod, pathMethod) || differs(name, sofa) || differs(r.ServiceVersion, version)
	if name != "" || h.Get("tri-service-version") != "" || r.Group != "" || r.InvokeType != "" || r.ProtocolType != "" {
		r.Protocol = "triple"
	}
	return r
}
