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

package role

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFIFOSequence(t *testing.T) {
	m := NewFIFOMatcher().(*FIFOMatcher)
	require.Nil(t, m.Match(NewResponseObject("stray")))
	require.Nil(t, m.Pending(-1))
	for batch := 0; batch < 10; batch++ {
		for i := 0; i < 23; i++ {
			require.Nil(t, m.Match(NewRequestObject(batch*23+i)))
		}
		require.Equal(t, batch*17, m.Pending(0).Obj)
		require.Equal(t, batch*23+22, m.Pending(batch*6+22).Obj)
		require.Nil(t, m.Pending(batch*6+23))
		for i := 0; i < 17; i++ {
			pair := m.Match(NewResponseObject("ok"))
			require.NotNil(t, pair)
			require.Equal(t, batch*17+i, pair.Request.Obj)
		}
	}
	for i := 170; i < 230; i++ {
		require.Equal(t, i, m.Match(NewResponseObject("ok")).Request.Obj)
	}
	require.Nil(t, m.Pending(0))
}

func TestFIFOOverflowDoesNotShiftResponses(t *testing.T) {
	m := NewFIFOMatcher().(*FIFOMatcher)
	for i := 0; i < maxPipeline+3; i++ {
		m.Match(NewRequestObject(i))
	}
	require.Nil(t, m.Pending(2))
	require.Equal(t, 3, m.Pending(3).Obj)
	for i := 0; i < 3; i++ {
		require.Nil(t, m.Match(NewResponseObject(i)))
	}
	for i := 3; i < maxPipeline+3; i++ {
		pair := m.Match(NewResponseObject(i))
		require.NotNil(t, pair)
		require.Equal(t, pair.Request.Obj, pair.Response.Obj)
	}
	require.Nil(t, m.Pending(0))
}
