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

package traces

import (
	"compress/gzip"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/packetd/packetd/exporter"
)

func traceBatch(n int) ptrace.Traces {
	traces := ptrace.NewTraces()
	spans := traces.ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans()
	for range n {
		spans.AppendEmpty().SetName("call")
	}
	return traces
}

func receipt(t *testing.T, rejected int64, message string) []byte {
	t.Helper()
	resp := ptraceotlp.NewExportResponse()
	resp.PartialSuccess().SetRejectedSpans(rejected)
	resp.PartialSuccess().SetErrorMessage(message)
	body, err := resp.MarshalProto()
	require.NoError(t, err)
	return body
}

func warnings(t *testing.T) float64 {
	t.Helper()
	reg := prometheus.NewRegistry()
	reg.MustRegister(receiptWarnings)
	families, err := reg.Gather()
	require.NoError(t, err)
	for _, f := range families {
		if f.GetName() == "packetd_trace_export_warnings_total" {
			return f.GetMetric()[0].GetCounter().GetValue()
		}
	}
	t.Fatal("missing OTLP warning counter")
	return 0
}

func TestOTLPReceipts(t *testing.T) {
	const secret = "sensitive diagnostic"
	const proto = "application/x-protobuf"
	for _, tc := range []struct {
		name        string
		code        int
		contentType string
		body        []byte
		want        string
		rejected    int64
		warning     bool
	}{
		{name: "empty", code: 200},
		{name: "full", code: 200, contentType: proto, body: receipt(t, 0, "")},
		{name: "warning", code: 200, contentType: proto, body: receipt(t, 0, secret), warning: true},
		{name: "partial", code: 200, contentType: proto + "; charset=binary", body: receipt(t, 1, secret), rejected: 1},
		{name: "all rejected", code: 200, contentType: proto, body: receipt(t, 2, ""), rejected: 2},
		{name: "negative", code: 200, contentType: proto, body: receipt(t, -1, ""), want: "invalid OTLP"},
		{name: "excess", code: 200, contentType: proto, body: receipt(t, 3, ""), want: "invalid OTLP"},
		{name: "malformed", code: 200, contentType: proto, body: []byte{0x0a, 0x02, 0x08}, want: "malformed"},
		{name: "unexpected type", code: 200, contentType: "text/html", body: []byte(secret), want: "content type"},
		{name: "redirect", code: 307, want: "307"},
		{name: "accepted asynchronously", code: 202, want: "202"},
		{name: "no content", code: 204, want: "204"},
		{name: "bad request", code: 400, body: []byte(secret), want: "400"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tc.code == 307 {
					w.Header().Set("Location", "/redirected")
				}
				if tc.contentType != "" {
					w.Header().Set("Content-Type", tc.contentType)
				}
				w.WriteHeader(tc.code)
				if len(tc.body) > 0 {
					_, _ = w.Write(tc.body)
				}
			}))
			defer srv.Close()
			sink, err := New(exporter.Config{Traces: exporter.TracesConfig{Endpoint: srv.URL, MaxRetries: 2}})
			require.NoError(t, err)
			defer sink.Close()
			before := warnings(t)
			err = sink.Sink(traceBatch(2))
			require.EqualValues(t, 1, calls.Load())
			var partial *exporter.RejectedSpansError
			switch {
			case tc.rejected > 0:
				require.ErrorAs(t, err, &partial)
				require.Equal(t, tc.rejected, partial.Rejected)
			case tc.want != "":
				require.ErrorContains(t, err, tc.want)
				require.False(t, errors.As(err, &partial))
			default:
				require.NoError(t, err)
			}
			if err != nil {
				require.NotContains(t, err.Error(), secret)
			}
			if tc.warning {
				before++
			}
			require.Equal(t, before, warnings(t))
		})
	}
}

func TestOTLPBoundsDecodedResponse(t *testing.T) {
	for _, code := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/x-protobuf")
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(code)
			z := gzip.NewWriter(w)
			_, _ = z.Write(make([]byte, maxResponseBytes+1))
			_ = z.Close()
		}))
		sink, err := New(exporter.Config{Traces: exporter.TracesConfig{Endpoint: srv.URL, MaxRetries: 2}})
		require.NoError(t, err)
		require.ErrorContains(t, sink.Sink(traceBatch(2)), "exceeds")
		sink.Close()
		srv.Close()
	}
}
