GO ?= go
SHELL = bash
PKG = github.com/packetd/packetd

COMMIT ?= $(shell git rev-parse HEAD)
VERSION := $(shell cat VERSION)
IMAGE ?= packetd/packetd:$(VERSION)

.PHONY: help
help:
	@echo "Make Targets: "
	@echo " mod: Download and tidy dependencies"
	@echo " lint: Lint Go code"
	@echo " test: Run unit tests"
	@echo " build: Build Go package"
	@echo " install-tools: Install dev tools"
	@echo " image: Build a Docker image with the current Git revision"
	@echo " push-images: Push Docker images"

.PHONY: lint
lint:
	gofumpt -w .
	goimports-reviser -project-name "github.com/packetd/packetd" ./...
	find ./ -type f \( -iname \*.go -o -iname \*.sh \) | xargs addlicense -v -f LICENSE

.PHONY: test
test:
	$(GO) test ./... -buildmode=pie -parallel=4 -cover

.PHONY: mod
mod:
	$(GO) mod download
	$(GO) mod tidy

.PHONY: install-tools
tools:
	$(GO) install mvdan.cc/gofumpt@latest
	$(GO) install github.com/incu6us/goimports-reviser/v3@v3.1.1
	$(GO) install github.com/google/addlicense@latest

.PHONY: build
build:
	$(GO) build -ldflags " \
	-s -w \
	-X $(PKG)/common.buildVersion=$(VERSION) \
	-X $(PKG)/common.buildTime=$(shell date -u '+%Y-%m-%d_%I:%M:%S%p') \
	-X $(PKG)/common.buildHash=$(COMMIT)" \
	-o packetd .

.PHONY: image push-images
image:
	docker build --build-arg COMMIT="$(COMMIT)" -t "$(IMAGE)" .

push-images: image
	docker push "$(IMAGE)"

FUZZ_TIME ?= 15s
STRESS_TIME ?= 10s
PRESSURE_ROUNDS ?= 1
BENCH_COUNT ?= 10
BENCH_TIME ?= 200ms
.PHONY: test-race test-fuzz test-stability test-replay test-shutdown test-e2e test-observability test-pressure test-collector benchmark benchmark-compare benchmark-observability benchmark-output test-rules verify verify-docs verify-config

test-race:
	$(GO) test -race -count=1 ./...

test-fuzz:
	@set -e; for target in HTTP HTTP2 HTTP2Fragments DNS; do \
		$(GO) test ./tests/quality -run '^$$' -fuzz "^Fuzz$$target$$" -fuzztime=$(FUZZ_TIME) -parallel=2; \
	done

test-stability:
	PACKETD_STRESS=1 STRESS_TIME=$(STRESS_TIME) $(GO) test -count=1 -v -run Stability -timeout 15m ./tests/quality

test-replay: build
	PACKETD_BIN="$(CURDIR)/packetd" $(GO) test -count=1 -v -run TestReplay ./tests/integration

test-shutdown: build
	PACKETD_BIN="$(CURDIR)/packetd" $(GO) test -count=1 -v -timeout=2m -run '^TestShutdown$$' ./tests/integration

test-e2e: build
	PACKETD_BIN="$(CURDIR)/packetd" PACKETD_LIVE=1 $(GO) test -count=1 -v -run TestLive ./tests/integration

test-observability: test-e2e

test-pressure: build
	PACKETD_BIN="$(CURDIR)/packetd" PACKETD_PRESSURE=1 PACKETD_PRESSURE_ROUNDS=$(PRESSURE_ROUNDS) $(GO) test -count=1 -v -timeout=10m -run '^Test(Trace|Output)Pressure$$' ./tests/integration

test-collector: build
	PACKETD_BIN="$(CURDIR)/packetd" PACKETD_COLLECTOR=1 $(GO) test -count=1 -v -timeout=8m -run '^TestCollector' ./tests/integration

benchmark:
	GOMAXPROCS=1 GOGC=100 $(GO) test -pgo=off -run '^$$' -bench '^Benchmark(Decode|RoundTrip)' -benchmem -count=$(BENCH_COUNT) -benchtime=$(BENCH_TIME) ./tests/quality

benchmark-compare:
	BENCH_COUNT="$(BENCH_COUNT)" BENCH_TIME="$(BENCH_TIME)" bash tests/benchmark.sh

benchmark-observability:
	GOMAXPROCS=1 GOGC=100 $(GO) test -pgo=off -run '^$$' -bench '^Benchmark(GRPCMetrics|TracePipeline)$$' -benchmem -count=$(BENCH_COUNT) -benchtime=$(BENCH_TIME) ./processor/roundtripstometrics ./exporter

benchmark-output:
	GOMAXPROCS=1 GOGC=100 $(GO) test -pgo=off -run '^$$' -bench '^Benchmark(RoundTripOutputs|SpanStages)$$' -benchmem -count=$(BENCH_COUNT) -benchtime=$(BENCH_TIME) ./controller

test-rules:
	promtool check rules examples/observability/prometheus/grpc-rules.yaml
	promtool test rules examples/observability/prometheus/grpc-rules-test.yaml
	python3 tests/dashboard.py

verify-config:
	$(GO) test -run TestExamples ./tests/quality

verify-docs: verify-config
	python3 tests/links.py

.PHONY: test-ci
test-ci:
	bash tests/ci-base-test.sh
	bash tests/advisories-test.sh
	python3 -B tests/security_test.py

verify: test test-ci verify-docs test-replay test-shutdown
	$(GO) mod tidy -diff
	$(GO) mod verify
	git diff --check
