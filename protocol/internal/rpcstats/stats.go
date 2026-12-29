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

// Package rpcstats records capture diagnostics independently of completed RPCs.
package rpcstats

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
)

var (
	decodeErrors = promauto.NewCounterVec(prometheus.CounterOpts{Namespace: common.App, Name: "rpc_decode_errors_total", Help: "Rejected RPC frames or header blocks."}, []string{"protocol"})
	unmatched    = promauto.NewCounterVec(prometheus.CounterOpts{Namespace: common.App, Name: "rpc_unmatched_total", Help: "RPC responses without a matching captured request."}, []string{"protocol"})
	resets       = promauto.NewCounterVec(prometheus.CounterOpts{Namespace: common.App, Name: "rpc_stream_resets_total", Help: "HTTP/2 RST_STREAM frames on monitored RPC ports."}, []string{"protocol"})
)

func DecodeError(proto socket.L7Proto) { decodeErrors.WithLabelValues(string(proto)).Inc() }
func Unmatched(proto socket.L7Proto)   { unmatched.WithLabelValues(string(proto)).Inc() }
func Reset(proto socket.L7Proto)       { resets.WithLabelValues(string(proto)).Inc() }
