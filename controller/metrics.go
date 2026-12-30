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

package controller

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/packetd/packetd/common"
)

// Pending is a best-effort shutdown snapshot. The counts are at different
// stages of the pipeline and must not be added together as a loss estimate.
type Pending struct {
	RoundTrips int
	JSONLines  int64
	Spans      int64
}

// Pending snapshots queue depths and in-flight work without waiting for Stop.
func (c *Controller) Pending() Pending {
	lines, spans := c.exp.Pending()
	return Pending{RoundTrips: len(c.rtCh), JSONLines: lines, Spans: spans}
}

var (
	uptime = promauto.NewGauge(
		prometheus.GaugeOpts{
			Namespace: common.App,
			Name:      "uptime",
			Help:      "Uptime in seconds",
		},
	)

	buildInfo = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: common.App,
			Name:      "build_info",
			Help:      "Build information",
		},
		[]string{"version", "git_hash", "build_time"},
	)

	snifferReceivedPackets = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: common.App,
			Name:      "sniffer_received_packets_total",
			Help:      "Sniffer received packets total",
		},
		[]string{"iface"},
	)

	snifferDroppedPackets = promauto.NewGaugeVec(
		prometheus.GaugeOpts{
			Namespace: common.App,
			Name:      "sniffer_dropped_packets_total",
			Help:      "Sniffer dropped packets total",
		},
		[]string{"iface"},
	)

	roundTripQueueSize     = promauto.NewGauge(prometheus.GaugeOpts{Namespace: common.App, Name: "roundtrip_queue_size", Help: "Paired round trips waiting for a processor."})
	roundTripQueueCapacity = promauto.NewGauge(prometheus.GaugeOpts{Namespace: common.App, Name: "roundtrip_queue_capacity", Help: "Capacity of the shared round trip queue."})
	watchSubscribers       = promauto.NewGauge(prometheus.GaugeOpts{Namespace: common.App, Name: "watch_subscribers", Help: "Active HTTP watch subscriptions."})
	watchDropped           = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: common.App, Name: "watch_dropped_messages_total", Help: "Messages skipped for full or closed watch subscribers.",
	})
	encodingErrors = promauto.NewCounter(prometheus.CounterOpts{
		Namespace: common.App, Name: "roundtrip_encoding_errors_total", Help: "Round trips that could not be encoded for local output or watch subscribers.",
	})
	handledRoundtrips = promauto.NewCounter(
		prometheus.CounterOpts{
			Namespace: common.App,
			Name:      "handled_roundtrips_total",
			Help:      "Handled roundtrips total",
		},
	)
)
