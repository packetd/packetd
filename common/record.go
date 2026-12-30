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

package common

import (
	"go.opentelemetry.io/collector/pdata/ptrace"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/metricstorage"
)

type RecordType string

const (
	RecordRoundTrips RecordType = "roundtrips"
	RecordMetrics    RecordType = "metrics"
	RecordTraces     RecordType = "traces"
)

type MetricsData struct {
	Data []metricstorage.ConstMetric
}

// SpanConverter builds a span synchronously from a decoded round trip.
// Each call transfers a fresh, mutable span to the caller. Queues retain
// only that result and never the input pair.
type SpanConverter interface {
	Convert(socket.RoundTrip) ptrace.Span
}

type TracesData struct {
	Data ptrace.Span
}

type Record struct {
	RecordType RecordType
	Data       any
}

func NewRecord(recordType RecordType, data any) *Record {
	return &Record{
		RecordType: recordType,
		Data:       data,
	}
}
