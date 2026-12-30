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

package json

import (
	"bytes"

	gojson "github.com/goccy/go-json"
)

func Marshal(v interface{}) ([]byte, error) {
	return gojson.Marshal(v)
}

// MarshalLine copies the encoder's complete line into independently
// owned storage. The encoded value and LF never need a second copy.
func MarshalLine(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := gojson.NewEncoder(&buf).Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func Unmarshal(data []byte, v interface{}) error {
	return gojson.Unmarshal(data, v)
}
