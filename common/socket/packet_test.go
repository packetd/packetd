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

package socket

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type jsonPair struct{ request any }

func (rt jsonPair) Request() any         { return rt.request }
func (jsonPair) Response() any           { return nil }
func (jsonPair) Proto() L7Proto          { return L7ProtoHTTP }
func (jsonPair) Duration() time.Duration { return 42 * time.Microsecond }
func (jsonPair) Validate() bool          { return true }

func TestRoundTripLineMatchesJSON(t *testing.T) {
	for _, v := range []any{nil, "<&>\r\n🤝\u2028", string([]byte{0xd0, 0xff}), map[string]any{"z": 1, "a": []string{"a", "b"}}, bytes.Repeat([]byte("x"), 64<<10)} {
		rt := jsonPair{request: v}
		body, err := JSONMarshalRoundTrip(rt)
		require.NoError(t, err)
		line, err := JSONMarshalRoundTripLine(rt)
		require.NoError(t, err)
		require.Equal(t, append(body, '\n'), line)
		require.Equal(t, 1, bytes.Count(line, []byte{'\n'}))
	}
	line, err := JSONMarshalRoundTripLine(jsonPair{request: make(chan int)})
	require.Error(t, err)
	require.Nil(t, line)
}
