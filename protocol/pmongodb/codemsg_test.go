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

package pmongodb

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseCodeMessages(t *testing.T) {
	const input = `0: OK
 -2147483648 : Minimum
2147483647: Maximum
2147483648: Must not replace minimum
-2147483649: Must not replace maximum
4294967296: Must not replace OK
invalid: Not a code
missing separator`
	assert.Equal(t, map[int32]string{
		0:             "OK",
		math.MinInt32: "Minimum",
		math.MaxInt32: "Maximum",
	}, parseCodeMessages(input))
	assert.Equal(t, "OK", codeMessages[0])
	assert.Equal(t, "Unauthorized", codeMessages[13])
}
