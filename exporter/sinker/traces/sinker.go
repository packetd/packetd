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

package traces

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/exporter"
	"github.com/packetd/packetd/exporter/sinker/internal/httpretry"
)

func init() {
	exporter.Register(common.RecordTraces, New)
}

type Sinker struct {
	ctx    context.Context
	cancel context.CancelFunc

	cli *http.Client
	cfg *exporter.TracesConfig
}

func New(conf exporter.Config) (exporter.Sinker, error) {
	cfg := &conf.Traces
	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	cli := &http.Client{
		// A redirect is not an OTLP receipt. Never forward the batch or custom headers.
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
	return common.RecordTraces
}

func (s *Sinker) Sink(data any) error {
	traces, ok := data.(ptrace.Traces)
	if !ok {
		return nil
	}

	tr := ptraceotlp.NewExportRequestFromTraces(traces)
	b, err := tr.MarshalProto()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(s.ctx, s.cfg.Timeout)
	defer cancel()

	sent := int64(traces.SpanCount())
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if attempt > 0 {
			exportRetries.Inc()
		}
		err := s.post(ctx, b, sent)
		if err == nil || attempt >= s.cfg.MaxRetries {
			return err
		}
		var transient *transientError
		if !errors.As(err, &transient) {
			return err
		}
		if err := httpretry.Wait(ctx, attempt, transient.after); err != nil {
			return err
		}
	}
}

func (s *Sinker) post(ctx context.Context, b []byte, sent int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.Endpoint, bytes.NewBuffer(b))
	if err != nil {
		return errors.New("invalid OTLP endpoint")
	}
	req.Header.Set("Content-Type", "application/x-protobuf")

	for k, v := range s.cfg.Header {
		req.Header.Add(k, v)
	}

	rsp, err := s.cli.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Do not include a URL with query parameters in exporter logs.
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		if retryableTransport(err) {
			return &transientError{err: err}
		}
		return err
	}

	// The transport transparently decompresses gzip before this limit is applied.
	body, readErr := io.ReadAll(io.LimitReader(rsp.Body, maxResponseBytes+1))
	if err := errors.Join(readErr, rsp.Body.Close()); err != nil {
		return err
	}
	if len(body) > maxResponseBytes {
		return fmt.Errorf("OTLP response exceeds %d bytes", maxResponseBytes)
	}
	if rsp.StatusCode != http.StatusOK {
		err := fmt.Errorf("OTLP export returned HTTP %d", rsp.StatusCode)
		if retryableStatus(rsp.StatusCode) {
			return &transientError{err: err, after: httpretry.After(rsp.Header.Get("Retry-After"), time.Now())}
		}
		return err
	}
	return checkReceipt(rsp.Header.Get("Content-Type"), body, sent)
}

func (s *Sinker) Close() {
	s.cancel()
	s.cli.CloseIdleConnections()
}
