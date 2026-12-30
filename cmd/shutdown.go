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

package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/packetd/packetd/confengine"
	"github.com/packetd/packetd/controller"
	"github.com/packetd/packetd/internal/sigs"
)

func shutdownTimeout(cfg *confengine.Config) (time.Duration, error) {
	if !cfg.Has("shutdownTimeout") {
		return 0, nil
	}
	var opts struct {
		Timeout string `config:"shutdownTimeout"`
	}
	if err := cfg.Unpack(&opts); err != nil {
		return 0, fmt.Errorf("invalid shutdownTimeout: %w", err)
	}
	// Require a unit for non-zero durations, just like the watch flag.
	timeout, err := time.ParseDuration(opts.Timeout)
	if err != nil {
		return 0, fmt.Errorf("invalid shutdownTimeout: %w", err)
	}
	if timeout < 0 {
		return 0, errors.New("shutdownTimeout must be nonnegative")
	}
	return timeout, nil
}

// runCapture owns the process lifetime. Keep signal handling independent of
// reload, packet delivery and drain, any of which may be waiting on I/O.
func runCapture(cfg *confengine.Config, path string) error {
	timeout, err := shutdownTimeout(cfg)
	if err != nil {
		return err
	}
	ctr, err := controller.New(cfg, path)
	if err != nil {
		return fmt.Errorf("failed to create controller: %w", err)
	}
	terminate := sigs.Terminate()
	defer signal.Stop(terminate)
	var reload chan os.Signal
	if path != "" {
		reload = sigs.Reload()
		defer signal.Stop(reload)
	}

	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		if err := ctr.Start(); err != nil {
			done <- fmt.Errorf("failed to start controller: %w", err)
			return
		}
		waitForStop(ctr, path, stop, reload)
		ctr.Stop()
		done <- nil
	}()
	select {
	case err := <-done:
		return err
	case <-terminate:
	}

	// Start a single budget before asking the controller to stop. Waiting
	// until the file sink closes would miss producers blocked on enqueue.
	var expired <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		expired = timer.C
	}
	close(stop)
	select {
	case err := <-done:
		return err
	case <-expired:
		forceExit(ctr, 124, "timeout")
	case sig := <-terminate:
		if sig == os.Interrupt {
			forceExit(ctr, 130, "second_interrupt")
		} else {
			forceExit(ctr, 143, "second_terminate")
		}
	}
	return nil
}

// Only the CLI may abandon a write. Do not close a writer underneath a
// concurrent Write, or wait on the regular logger (which may share that pipe).
func forceExit(ctr *controller.Controller, code int, reason string) {
	pending := ctr.Pending()
	reported := make(chan struct{})
	go func() {
		defer close(reported)
		msg := fmt.Sprintf("packetd: forced shutdown reason=%s queued_roundtrips=%d pending_json=%d pending_spans=%d\n",
			reason, pending.RoundTrips, pending.JSONLines, pending.Spans)
		// A closed stderr pipe must not replace our exit status with SIGPIPE.
		_, _ = syscall.Write(syscall.Stderr, []byte(msg))
	}()
	// Even stderr can be redirected to a blocked pipe.
	select {
	case <-reported:
	case <-time.After(25 * time.Millisecond):
	}
	os.Exit(code)
}
