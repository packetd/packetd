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

package metrics

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/gogo/protobuf/proto"
	"github.com/golang/snappy"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/exporter"
	"github.com/packetd/packetd/exporter/sinker/internal/httpretry"
)

var writeAttempts = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: common.App, Name: "remote_write_attempts_total",
	Help: "Remote write HTTP attempts, including retries, by outcome.",
}, []string{"result"})

func init() {
	exporter.Register(common.RecordMetrics, New)
}

type Sinker struct {
	ctx    context.Context
	cancel context.CancelFunc

	cli *http.Client
	cfg *exporter.MetricsConfig
}

func New(conf exporter.Config) (exporter.Sinker, error) {
	cfg := &conf.Metrics
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	cli := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			MaxIdleConnsPerHost: 10,
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	return &Sinker{
		ctx:    ctx,
		cancel: cancel,
		cfg:    cfg,
		cli:    cli,
	}, nil
}

func (s *Sinker) Name() common.RecordType {
	return common.RecordMetrics
}

func (s *Sinker) Sink(data any) error {
	wr, ok := data.(proto.Message)
	if !ok {
		return nil
	}

	b, err := proto.Marshal(wr)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(s.ctx, s.cfg.Timeout)
	defer cancel()

	compressed := snappy.Encode(nil, b)
	// Send a single immutable snapshot. Exhaustion never queues stale snapshots.
	const maxRetries = 2
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		status, after, err := s.post(ctx, compressed)
		if err != nil {
			writeAttempts.WithLabelValues("transport_error").Inc()
			return err
		}
		switch {
		case status >= 200 && status < 300:
			writeAttempts.WithLabelValues("accepted").Inc()
			return nil
		case status == http.StatusTooManyRequests:
			writeAttempts.WithLabelValues("rate_limited").Inc()
		case status >= 500 && status < 600:
			writeAttempts.WithLabelValues("server_error").Inc()
		default:
			writeAttempts.WithLabelValues("rejected").Inc()
			return fmt.Errorf("remote write returned HTTP %d", status)
		}
		if attempt >= maxRetries {
			return fmt.Errorf("remote write returned HTTP %d after %d attempts", status, attempt+1)
		}
		if err := httpretry.Wait(ctx, attempt, after); err != nil {
			return err
		}
	}
}

func (s *Sinker) post(ctx context.Context, compressed []byte) (int, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.Endpoint, bytes.NewReader(compressed))
	if err != nil {
		return 0, 0, errors.New("invalid remote write endpoint")
	}
	for k, v := range s.cfg.Header {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Encoding", "snappy")
	req.Header.Set("Content-Type", "application/x-protobuf")
	req.Header.Set("X-Prometheus-Remote-Write-Version", "0.1.0")

	rsp, err := s.cli.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, 0, ctx.Err()
		}
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		return 0, 0, err
	}
	// The response body isn't a receipt. Bound the drain for connection reuse.
	_, readErr := io.Copy(io.Discard, io.LimitReader(rsp.Body, 64<<10))
	closeErr := rsp.Body.Close()
	if ctx.Err() != nil {
		return 0, 0, ctx.Err()
	}
	if rsp.StatusCode >= 200 && rsp.StatusCode < 300 {
		return rsp.StatusCode, 0, errors.Join(readErr, closeErr)
	}
	return rsp.StatusCode, httpretry.After(rsp.Header.Get("Retry-After"), time.Now()), nil
}

func (s *Sinker) Close() {
	s.cancel()
	s.cli.CloseIdleConnections()
}
