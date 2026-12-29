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
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/labels"
	"github.com/packetd/packetd/processor/roundtripstotraces"
	"github.com/packetd/packetd/protocol/pbolt"
	"github.com/packetd/packetd/protocol/ptriple"
)

type rpcSample struct {
	proto    socket.L7Proto
	req, rsp any
}

func (r rpcSample) Proto() socket.L7Proto   { return r.proto }
func (r rpcSample) Request() any            { return r.req }
func (r rpcSample) Response() any           { return r.rsp }
func (r rpcSample) Validate() bool          { return true }
func (r rpcSample) Duration() time.Duration { return 1234567 * time.Nanosecond }

func TestRPCProcessors(t *testing.T) {
	cfg := map[string]any{"requireLabels": []string{"request.service", "request.method", "request.protocol", "request.service_version", "response.status_code", "response.grpc_status_code", "response.outcome", "server.port", "request.trace_id"}}
	metrics, err := New(map[string]any{"bolt": cfg, "triple": cfg})
	require.NoError(t, err)
	traces, err := roundtripstotraces.New(nil)
	require.NoError(t, err)
	start := time.Unix(42, 0)
	for _, tc := range []struct {
		proto                 socket.L7Proto
		status, grpc, outcome string
		failed                bool
	}{
		{"bolt", "0", "", "transport_ok", false},
		{"bolt", "7", "", "transport_error", true},
		{"triple", "200", "0", "success", false},
		{"triple", "200", "5", "rpc_error", true},
		{"triple", "503", "unknown", "transport_error", true},
		{"triple", "200", "unknown", "unknown", false},
	} {
		r := rpcSample{proto: tc.proto}
		if tc.proto == "bolt" {
			n, err := strconv.Atoi(tc.status)
			require.NoError(t, err)
			r.req = &pbolt.Request{Message: pbolt.Message{Time: start, Size: 100}, Service: "demo.Echo:1.0", Method: "echo", SofaTraceID: "private"}
			r.rsp = &pbolt.Response{Message: pbolt.Message{Size: 200, Port: 123}, Status: uint16(n)}
		} else {
			r.req = &ptriple.Request{Service: "demo.Echo", Method: "echo", ServiceVersion: "1.0", Time: start, Size: 100, Protocol: "triple", Group: "g", InvokeType: "sync", SofaTraceID: "private"}
			r.rsp = &ptriple.Response{HTTPStatus: tc.status, GRPCStatus: tc.grpc, Outcome: tc.outcome, Size: 200, Port: 123}
		}
		record := common.NewRecord(common.RecordRoundTrips, r)
		result, err := metrics.Process(record)
		require.NoError(t, err)
		ms := result.Data.(*common.MetricsData).Data
		require.Len(t, ms, 5)
		expected := map[string]float64{"requests_total": 1, "errors_total": 0, "request_duration_seconds": r.Duration().Seconds(), "request_body_bytes": 100, "response_body_bytes": 200}
		if tc.failed {
			expected["errors_total"] = 1
		}
		for _, m := range ms {
			key := m.Name[len(tc.proto)+1:]
			require.Equal(t, string(tc.proto)+"_"+key, m.Name)
			require.Contains(t, expected, key)
			require.Equal(t, expected[key], m.Value)
			delete(expected, key)
			byName := map[string]string{}
			for _, l := range m.Labels {
				byName[l.Name] = l.Value
			}
			require.Equal(t, "demo.Echo", byName["service"])
			require.Equal(t, "echo", byName["method"])
			require.Equal(t, "1.0", byName["service_version"])
			require.Equal(t, "123", byName["server_port"])
			require.Equal(t, tc.outcome, byName["outcome"])
			require.Equal(t, tc.status, byName["status_code"])
			require.Equal(t, tc.grpc, byName["grpc_status_code"])
			require.NotContains(t, byName, "trace_id")
		}
		result, err = traces.Process(record)
		require.NoError(t, err)
		span := result.Data.(*common.TracesData).Data
		require.Equal(t, "demo.Echo/echo", span.Name())
		require.Equal(t, r.Duration(), time.Duration(span.EndTimestamp()-span.StartTimestamp()))
		require.False(t, span.TraceID().IsEmpty())
		require.False(t, span.SpanID().IsEmpty())
		require.True(t, span.ParentSpanID().IsEmpty())
		require.Equal(t, tc.failed, span.Status().Code() == ptrace.StatusCodeError)
		a := span.Attributes().AsRaw()
		require.Equal(t, "private", a["sofa.trace_id"])
		require.Equal(t, tc.outcome, a["rpc.outcome"])
		require.Equal(t, string(tc.proto), a["rpc.system"])
		if tc.grpc == "unknown" {
			require.NotContains(t, a, "rpc.grpc.status_code")
		}
		if tc.grpc == "5" {
			require.Equal(t, int64(5), a["rpc.grpc.status_code"])
			require.Equal(t, int64(200), a["http.response.status_code"])
		}
	}
}

func TestRPCLabelLimit(t *testing.T) {
	c := newRPCConverter(socket.L7ProtoBolt, CommonConfig{})
	value := func(s string) string { return c.limit(labels.Labels{{Name: "service", Value: s}})[0].Value }
	require.Equal(t, "other", value("invalid\nlabel"))
	require.Equal(t, "other", value(string(make([]byte, 257))))
	require.Equal(t, "first", value("first"))
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range maxRPCLabelSets {
				value(strconv.Itoa(i*maxRPCLabelSets + j))
			}
		}()
	}
	wg.Wait()
	require.Len(t, c.seen, maxRPCLabelSets)
	require.Equal(t, "other", value("late"))
	require.Equal(t, "first", value("first"))
}
