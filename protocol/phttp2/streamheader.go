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

package phttp2

import (
	"net/http"

	fasthttp2 "github.com/dgrr/http2"
)

// streamHeader 直接保存交付给 Request 或 Response 的字段，避免第二次遍历和中间 map。
type streamHeader struct {
	RequestField
	ResponseField
	fields   http.Header
	trailers bool
}

func (hfd *HeaderFieldDecoder) readTrailers(b []byte, fields http.Header, keep bool) bool {
	if !keep || len(hfd.trailerKeys) == 0 {
		return hfd.walk(b, nil)
	}
	return hfd.walk(b, func(f *fasthttp2.HeaderField) {
		for i, key := range hfd.trailerKeys {
			if key == string(f.KeyBytes()) {
				fields[hfd.trailerNames[i]] = []string{f.Value()}
				return
			}
		}
	})
}

func (h *streamHeader) final() bool {
	return h.Method != "" || (h.Status != "" && h.Status[0] != '1')
}

func (hfd *HeaderFieldDecoder) decodeStream(b []byte) (streamHeader, bool) {
	h := streamHeader{fields: make(http.Header)}
	seen := make(map[string]struct{})
	ok := hfd.walk(b, func(f *fasthttp2.HeaderField) {
		v := f.Value()
		switch string(f.KeyBytes()) {
		case headerMethod:
			h.Method = v
		case headerScheme:
			h.Scheme = v
		case headerPath:
			h.Path = v
		case headerAuthority:
			h.Authority = v
		case headerStatus:
			h.Status = v
		default:
			name := f.Key()
			h.fields.Set(name, v)
			// 自定义 trailers 仍按原始字段名匹配，不受规范化影响。
			if h.Method == "" && h.Status == "" {
				for _, key := range hfd.trailerKeys {
					if name == key {
						seen[key] = struct{}{}
					}
				}
			}
		}
	})
	if !ok {
		return streamHeader{}, false
	}
	if len(seen) != 0 {
		for _, key := range hfd.trailerKeys {
			if _, ok := seen[key]; !ok {
				return h, true
			}
		}
		h.trailers = true
	}
	return h, true
}
