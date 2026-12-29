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

package pbolt

import "bytes"

// SimpleMap encodes lengths as signed big-endian int32; -1 denotes a null value.
func field(b []byte, nullable bool) (value, rest []byte, ok bool) {
	if len(b) < 4 {
		return nil, nil, false
	}
	n := be.Uint32(b)
	b = b[4:]
	if nullable && n == 0xffffffff {
		return nil, b, true
	}
	if n > uint32(len(b)) {
		return nil, nil, false
	}
	return b[:n], b[n:], true
}

func metadata(b []byte, capture bool) (string, string, string, bool) {
	var service, sofa, method, traceID string
	for len(b) > 0 {
		key, rest, ok := field(b, false)
		if !ok {
			return "", "", "", false
		}
		value, next, ok := field(rest, true)
		if !ok {
			return "", "", "", false
		}
		b = next
		// Bound retained strings even for a full queue of unmatched requests.
		if len(value) > 1024 {
			continue
		}
		switch {
		case capture && traceID == "" && len(value) <= 128 && bytes.EqualFold(key, []byte("rpc_trace_context.sofatraceid")):
			traceID = string(value)
		case service == "" && bytes.EqualFold(key, []byte("service")):
			service = string(value)
		case sofa == "" && bytes.EqualFold(key, []byte("sofa_head_target_service")):
			sofa = string(value)
		case method == "" && bytes.EqualFold(key, []byte("sofa_head_method_name")):
			method = string(value)
		}
	}
	if service == "" {
		service = sofa
	}
	if service == "" {
		service = "unknown"
	}
	if method == "" {
		method = "unknown"
	}
	return service, method, traceID, true
}
