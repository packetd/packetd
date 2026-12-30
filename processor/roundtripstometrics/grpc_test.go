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

package roundtripstometrics

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/labels"
	"github.com/packetd/packetd/protocol/pgrpc"
)

func TestGRPCStatusLabels(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     string
		required []string
		rpc      int
		want     labels.Labels
	}{
		{"no labels", "", nil, 7, nil},
		{"default success", "", []string{"response.status_code"}, 0, labels.Labels{{Name: "status_code", Value: "0"}}},
		{"default error", "", []string{"response.status_code"}, 7, labels.Labels{{Name: "status_code", Value: "7"}}},
		{"unknown", "grpc", []string{"response.status_code", "response.http_status_code"}, 2, labels.Labels{
			{Name: "status_code", Value: "2"}, {Name: "http_status_code", Value: "200"},
		}},
		{"legacy success", "http", []string{"response.status_code"}, 0, labels.Labels{{Name: "status_code", Value: "200"}}},
		{"migration", "http", []string{"server.port", "request.service", "response.status_code", "response.grpc_status_code", "response.http_status_code"}, 7, labels.Labels{
			{Name: "server_port", Value: "50051"}, {Name: "service", Value: "Greeter.Hello"},
			{Name: "status_code", Value: "200"}, {Name: "grpc_status_code", Value: "7"}, {Name: "http_status_code", Value: "200"},
		}},
		{"explicit only", "http", []string{"response.grpc_status_code"}, 7, labels.Labels{{Name: "grpc_status_code", Value: "7"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := map[string]any{"requireLabels": tc.required}
			if tc.mode != "" {
				cfg["statusCodeMode"] = tc.mode
			}
			p, err := New(map[string]any{"grpc": cfg})
			require.NoError(t, err)
			conv := p.(*Factory).converters[socket.L7ProtoGRPC].(*grpcConverter)
			got := conv.matchLabels(&pgrpc.Request{Service: "Greeter.Hello"}, &pgrpc.Response{Port: 50051, Status: "200", GRPCStatusCode: tc.rpc})
			require.Equal(t, tc.want, got)
		})
	}
}

func TestGRPCInvalidMetricConfig(t *testing.T) {
	_, err := New(map[string]any{"grpc": map[string]any{"statusCodeMode": "auto"}})
	require.ErrorContains(t, err, "grpc.statusCodeMode")
	_, err = New(map[string]any{"grpc": map[string]any{"requireLabels": []string{"response.grpc_status_code", "response.grpc_status_code"}}})
	require.ErrorContains(t, err, "duplicate grpc.requireLabels")
}
