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

package roundtripstometrics

import (
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/internal/labels"
	"github.com/packetd/packetd/internal/metricstorage"
	"github.com/packetd/packetd/processor/internal/rpc"
)

func init() {
	register(socket.L7ProtoBolt, func(cfg Config) converter { return newRPCConverter(socket.L7ProtoBolt, cfg.Bolt) })
	register(socket.L7ProtoTriple, func(cfg Config) converter { return newRPCConverter(socket.L7ProtoTriple, cfg.Triple) })
}

type rpcConverter struct {
	proto   socket.L7Proto
	config  CommonConfig
	metrics commonMetrics
	mu      sync.Mutex
	seen    map[uint64]struct{}
}

func newRPCConverter(proto socket.L7Proto, cfg CommonConfig) *rpcConverter {
	// Repeated selectors must not produce duplicate Prometheus label names.
	unique := make([]string, 0, len(cfg.RequireLabels))
	seen := make(map[string]bool)
	for _, key := range cfg.RequireLabels {
		if !seen[key] {
			unique = append(unique, key)
			seen[key] = true
		}
	}
	cfg.RequireLabels = unique
	prefix := string(proto)
	return &rpcConverter{proto: proto, config: cfg, seen: make(map[uint64]struct{}), metrics: commonMetrics{
		requestTotal:           prefix + "_requests_total",
		requestDurationSeconds: prefix + "_request_duration_seconds",
		requestBodySizeBytes:   prefix + "_request_body_bytes",
		responseBodySizeBytes:  prefix + "_response_body_bytes",
	}}
}

func (c *rpcConverter) Proto() socket.L7Proto { return c.proto }

const maxRPCLabelSets = 1024

// Bound the complete combination, including optional client/server labels.
func (c *rpcConverter) limit(lbs labels.Labels) labels.Labels {
	if len(lbs) == 0 {
		return nil
	}
	for i, l := range lbs {
		if len(l.Value) > 256 || !utf8.ValidString(l.Value) || strings.ContainsAny(l.Value, "\r\n\"\\") {
			lbs[i].Value = "other"
		}
	}
	hash := lbs.Hash()
	c.mu.Lock()
	_, known := c.seen[hash]
	if !known && len(c.seen) < maxRPCLabelSets {
		c.seen[hash] = struct{}{}
		known = true
	}
	c.mu.Unlock()
	if !known {
		for i := range lbs {
			lbs[i].Value = "other"
		}
	}
	return lbs[:len(lbs):len(lbs)]
}

func (c *rpcConverter) Convert(rt socket.RoundTrip) []metricstorage.ConstMetric {
	v := rpc.From(rt)
	lbs := matchCommonLabels(c.config.RequireLabels, v.Client, v.Server, v.ClientPort, v.ServerPort)
	for _, key := range c.config.RequireLabels {
		var name, value string
		switch key {
		case "request.service":
			name, value = "service", v.Service
		case "request.method":
			name, value = "method", v.Method
		case "request.protocol":
			name, value = "protocol", v.Protocol
		case "request.service_version":
			name, value = "service_version", v.Version
		case "response.status_code":
			name, value = "status_code", v.Status
		case "response.grpc_status_code":
			if c.proto != socket.L7ProtoTriple {
				continue
			}
			name, value = "grpc_status_code", v.GRPCStatus
		case "response.outcome":
			name, value = "outcome", v.Outcome
		default:
			continue
		}
		lbs = append(lbs, labels.Label{Name: name, Value: value})
	}
	lbs = c.limit(lbs)
	metrics := generateCommonMetrics(c.metrics, lbs, rt.Duration().Seconds(), v.RequestBytes, v.ResponseBytes)
	var errors float64
	if v.Failed() {
		errors = 1
	}
	return append(metrics, metricstorage.NewCounterConstMetric(string(c.proto)+"_errors_total", errors, lbs))
}
