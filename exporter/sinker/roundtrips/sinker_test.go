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

package roundtrips

import (
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/packetd/packetd/common/socket"
	"github.com/stretchr/testify/require"
)

type testRoundTrip struct{}

func (testRoundTrip) Request() any            { return "request" }
func (testRoundTrip) Response() any           { return "response" }
func (testRoundTrip) Validate() bool          { return true }
func (testRoundTrip) Proto() socket.L7Proto   { return socket.L7ProtoGRPC }
func (testRoundTrip) Duration() time.Duration { return time.Second }

type recordWriter struct {
	writes [][]byte
	err    error
}

func (w *recordWriter) Write(b []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	w.writes = append(w.writes, b)
	return len(b), nil
}
func (w *recordWriter) Close() error { return nil }

func TestSingleWritePerRecord(t *testing.T) {
	w := &recordWriter{}
	sink := &Sinker{wc: w}
	require.NoError(t, sink.Sink(testRoundTrip{}))
	require.Len(t, w.writes, 1)
	require.True(t, json.Valid(w.writes[0]))
	require.Equal(t, byte('\n'), w.writes[0][len(w.writes[0])-1])
	w.err = io.ErrClosedPipe
	require.ErrorIs(t, sink.Sink(testRoundTrip{}), io.ErrClosedPipe)
}
