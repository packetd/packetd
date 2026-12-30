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

package controller

import (
	"testing"

	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/packetd/packetd/processor/roundtripstotraces"
)

// Use the same HTTP pair for conversion, copying into a batch and encoding.
// Per-batch HTTP waiting is measured independently by the live tests.
func BenchmarkSpanStages(b *testing.B) {
	rt := outputPair()
	conv := new(roundtripstotraces.Factory).TraceConverter(rt.Proto())
	b.Run("Convert", func(b *testing.B) {
		for b.Loop() {
			_ = conv.Convert(rt)
		}
	})
	span := conv.Convert(rt)
	req := ptraceotlp.NewExportRequest()
	spans := req.Traces().ResourceSpans().AppendEmpty().ScopeSpans().AppendEmpty().Spans()
	b.Run("Copy", func(b *testing.B) {
		for b.Loop() {
			span.CopyTo(ptrace.NewSpan())
		}
	})
	for _, mode := range []string{"ConvertAndCopy", "ConvertAndMove"} {
		b.Run(mode, func(b *testing.B) {
			for b.Loop() {
				src := conv.Convert(rt)
				dst := ptrace.NewSpan()
				if mode == "ConvertAndMove" {
					src.MoveTo(dst)
				} else {
					src.CopyTo(dst)
				}
			}
		})
	}
	for range 100 {
		span.CopyTo(spans.AppendEmpty())
	}
	b.Run("Encode100", func(b *testing.B) {
		for b.Loop() {
			if _, err := req.MarshalProto(); err != nil {
				b.Fatal(err)
			}
		}
	})
}
