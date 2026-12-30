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
	"errors"
	"fmt"
	"mime"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/exporter"
	"github.com/packetd/packetd/logger"
)

// https://opentelemetry.io/docs/specs/otlp/#otlphttp-response
const maxResponseBytes = 4 << 20

var receiptWarnings = promauto.NewCounter(prometheus.CounterOpts{
	Namespace: common.App,
	Name:      "trace_export_warnings_total",
	Help:      "OTLP receipts with a warning and no rejected spans.",
})

func checkReceipt(contentType string, body []byte, sent int64) error {
	// An empty protobuf message encodes a successful export. Some receivers
	// omit Content-Type when returning that zero-length message.
	if len(body) == 0 && contentType == "" {
		return nil
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || (mediaType != "application/x-protobuf" && mediaType != "application/octet-stream") {
		return errors.New("unexpected OTLP response content type")
	}
	resp := ptraceotlp.NewExportResponse()
	if err := resp.UnmarshalProto(body); err != nil {
		return errors.New("malformed OTLP trace response")
	}
	partial := resp.PartialSuccess()
	rejected := partial.RejectedSpans()
	switch {
	case rejected < 0 || rejected > sent:
		return fmt.Errorf("invalid OTLP rejected_spans=%d for %d spans", rejected, sent)
	case rejected > 0:
		return &exporter.RejectedSpansError{Rejected: rejected}
	case partial.ErrorMessage() != "":
		// Do not put arbitrary, potentially sensitive collector text into logs or labels.
		receiptWarnings.Inc()
		logger.Warnf("OTLP collector accepted %d spans with a warning", sent)
	}
	return nil
}
