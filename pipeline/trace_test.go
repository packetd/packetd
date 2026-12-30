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

package pipeline_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/confengine"
	"github.com/packetd/packetd/pipeline"
	_ "github.com/packetd/packetd/processor/roundtripstometrics"
	_ "github.com/packetd/packetd/processor/roundtripstotraces"
	"github.com/packetd/packetd/protocol/phttp"
)

type testPair struct{ proto socket.L7Proto }

func (testPair) Request() any             { return &phttp.Request{Method: "GET"} }
func (testPair) Response() any            { return &phttp.Response{StatusCode: 200} }
func (testPair) Validate() bool           { return true }
func (rt testPair) Proto() socket.L7Proto { return rt.proto }
func (testPair) Duration() time.Duration  { return time.Millisecond }

func TestTraceAdmissionPreservesMetricsAndRange(t *testing.T) {
	cfg, err := confengine.LoadContent([]byte(`processor:
  - name: roundtripstotraces
    config: {}
  - name: roundtripstometrics
    config: {}
pipeline:
  - name: test
    processors: [roundtripstotraces, missing, roundtripstometrics]
  - name: repeat
    processors: [roundtripstotraces]
`))
	require.NoError(t, err)
	p, err := pipeline.New(cfg)
	require.NoError(t, err)
	src := common.NewRecord(common.RecordRoundTrips, testPair{socket.L7ProtoHTTP})
	var got []common.RecordType
	emit := func(r *common.Record) {
		got = append(got, r.RecordType)
		if r.RecordType == common.RecordTraces {
			require.Equal(t, "GET", r.Data.(*common.TracesData).Data.Name())
		}
	}
	p.Range(src, emit)
	require.Equal(t, []common.RecordType{common.RecordTraces, common.RecordMetrics, common.RecordTraces}, got)
	got = nil
	candidates := 0
	skip := func(rt socket.RoundTrip, conv common.SpanConverter) {
		require.Equal(t, src.Data, rt)
		require.NotNil(t, conv)
		candidates++
	}
	p.ProcessRoundTrip(src.Data.(socket.RoundTrip), emit, skip)
	p.ProcessRoundTrip(testPair{"unsupported"}, emit, skip)
	require.Equal(t, 2, candidates)
	require.Equal(t, []common.RecordType{common.RecordMetrics}, got)
}
