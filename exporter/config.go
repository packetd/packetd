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

package exporter

import (
	"errors"
	"math"
	"net/url"
	"time"
)

const (
	defaultTimeout    = 15 * time.Second
	maxTraceQueueSize = 1 << 20
	dropNewest        = "drop_newest"
)

type Config struct {
	Traces     TracesConfig     `config:"traces"`
	Metrics    MetricsConfig    `config:"metrics"`
	RoundTrips RoundTripsConfig `config:"roundtrips"`
}

type TracesConfig struct {
	Enabled         bool              `config:"enabled"`
	Batch           int               `config:"batch"`
	Endpoint        string            `config:"endpoint"`
	Header          map[string]string `config:"header"`
	Interval        time.Duration     `config:"interval"`
	Timeout         time.Duration     `config:"timeout"`
	SampleRate      *float64          `config:"sampleRate"`
	MaxRetries      int               `config:"maxRetries"`
	QueueSize       int               `config:"queueSize"`
	QueueFullPolicy string            `config:"queueFullPolicy"`
}

func (tc *TracesConfig) Validate() error {
	endpoint, err := url.Parse(tc.Endpoint)
	if err != nil || (tc.Enabled && (endpoint.Hostname() == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https"))) {
		return errors.New("exporter.traces.endpoint must be an absolute HTTP or HTTPS URL")
	}
	if r := tc.SampleRate; r != nil && (math.IsNaN(*r) || *r < 0 || *r > 1) {
		return errors.New("exporter.traces.sampleRate must be between 0 and 1")
	}
	if tc.MaxRetries < 0 || tc.MaxRetries > 5 {
		return errors.New("exporter.traces.maxRetries must be between 0 and 5")
	}

	if tc.QueueSize < 0 || tc.QueueSize > maxTraceQueueSize {
		return errors.New("exporter.traces.queueSize must be between 0 and 1048576")
	}
	switch tc.QueueFullPolicy {
	case "", "block":
		tc.QueueFullPolicy = "block"
	case dropNewest:
	default:
		return errors.New("exporter.traces.queueFullPolicy must be block or drop_newest")
	}

	if tc.Batch <= 0 {
		tc.Batch = 100
	}
	if tc.Timeout <= 0 {
		tc.Timeout = defaultTimeout
	}
	if tc.Interval <= 0 {
		tc.Interval = 3 * time.Second
	}
	return nil
}

type MetricsConfig struct {
	Enabled  bool              `config:"enabled"`
	Endpoint string            `config:"endpoint"`
	Header   map[string]string `config:"header"`
	Interval time.Duration     `config:"interval"`
	Timeout  time.Duration     `config:"timeout"`
}

func (mc *MetricsConfig) Validate() error {
	_, err := url.Parse(mc.Endpoint)
	if err != nil {
		return err
	}

	if mc.Timeout <= 0 {
		mc.Timeout = defaultTimeout
	}
	if mc.Interval <= 0 {
		mc.Interval = time.Minute
	}
	return nil
}

type RoundTripsConfig struct {
	Async           bool          `config:"async"`
	QueueSize       int           `config:"queueSize"`
	MaxQueueBytes   int           `config:"maxQueueBytes"`
	QueueFullPolicy string        `config:"queueFullPolicy"`
	BatchSize       int           `config:"batchSize"`
	FlushInterval   time.Duration `config:"flushInterval"`
	Enabled         bool          `config:"enabled"`
	Console         bool          `config:"console"`
	Filename        string        `config:"filename"`
	MaxSize         int           `config:"maxSize"`
	MaxBackups      int           `config:"maxBackups"`
	MaxAge          int           `config:"maxAge"`
}

func (rc *RoundTripsConfig) Validate() error {
	if rc.QueueSize < 0 || rc.QueueSize > 1<<20 {
		return errors.New("exporter.roundtrips.queueSize must be between 0 and 1048576")
	}
	if rc.MaxQueueBytes < 0 || rc.MaxQueueBytes > 1<<30 {
		return errors.New("exporter.roundtrips.maxQueueBytes must be between 0 and 1073741824")
	}
	if rc.BatchSize < 0 || rc.BatchSize > 65536 {
		return errors.New("exporter.roundtrips.batchSize must be between 0 and 65536")
	}
	if rc.FlushInterval < 0 || rc.FlushInterval > time.Minute {
		return errors.New("exporter.roundtrips.flushInterval must be between 0 and 1m")
	}
	switch rc.QueueFullPolicy {
	case "", "block":
		rc.QueueFullPolicy = "block"
	case dropNewest:
		if !rc.Async {
			return errors.New("exporter.roundtrips.queueFullPolicy drop_newest requires async")
		}
	default:
		return errors.New("exporter.roundtrips.queueFullPolicy must be block or drop_newest")
	}
	if rc.QueueSize == 0 {
		rc.QueueSize = 8192
	}
	if rc.MaxQueueBytes == 0 {
		rc.MaxQueueBytes = 16 << 20
	}
	if rc.BatchSize == 0 {
		rc.BatchSize = 256
	}
	if rc.FlushInterval == 0 {
		rc.FlushInterval = 100 * time.Millisecond
	}
	if rc.Filename == "" {
		rc.Filename = "roundtrips.log"
	}
	if rc.MaxSize <= 0 {
		rc.MaxSize = 100
	}
	if rc.MaxAge <= 0 {
		rc.MaxAge = 7
	}
	if rc.MaxBackups <= 0 {
		rc.MaxBackups = 10
	}
	return nil
}
