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

package pipeline

import (
	"github.com/packetd/packetd/common"
	"github.com/packetd/packetd/common/socket"
	"github.com/packetd/packetd/confengine"
	"github.com/packetd/packetd/processor"
)

type Config struct {
	Name       string   `config:"name"`
	Processors []string `config:"processors"`
}

type Configs []Config

type traceProcessor interface {
	TraceConverter(socket.L7Proto) common.SpanConverter
}

type step struct {
	processor processor.Processor
	traces    traceProcessor
}

type Pipeline struct{ steps []step }

func New(conf *confengine.Config) (*Pipeline, error) {
	var configs Configs
	if err := conf.UnpackChild("pipeline", &configs); err != nil {
		return nil, err
	}
	mgr, err := processor.NewManager(conf)
	if err != nil {
		return nil, err
	}
	// Resolve the configured order once, including repeated processors.
	p := new(Pipeline)
	for _, cfg := range configs {
		for _, name := range cfg.Processors {
			if ps, ok := mgr.Get(name); ok {
				tp, _ := ps.(traceProcessor)
				p.steps = append(p.steps, step{processor: ps, traces: tp})
			}
		}
	}
	return p, nil
}

func (s step) emit(src *common.Record, f func(*common.Record)) {
	if r, err := s.processor.Process(src); err == nil && r != nil {
		f(r)
	}
}

func (p *Pipeline) Range(src *common.Record, f func(*common.Record)) {
	for _, s := range p.steps {
		s.emit(src, f)
	}
}

// ProcessRoundTrip defers span conversion to the exporter's admission
// policy. Only ordinary processors need a record wrapper.
func (p *Pipeline) ProcessRoundTrip(rt socket.RoundTrip, f func(*common.Record), trace func(socket.RoundTrip, common.SpanConverter)) {
	var record *common.Record
	for _, s := range p.steps {
		if s.traces != nil && trace != nil {
			if conv := s.traces.TraceConverter(rt.Proto()); conv != nil {
				trace(rt, conv)
			}
			continue
		}
		if record == nil {
			record = common.NewRecord(common.RecordRoundTrips, rt)
		}
		s.emit(record, f)
	}
}
