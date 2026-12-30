#!/usr/bin/env bash
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
count=${BENCH_COUNT:-10}
duration=${BENCH_TIME:-200ms}
out=${BENCH_OUT:-dist/benchmark}
ref=${BENCH_BASE:-origin/master}
if [[ ! "$count" =~ ^[1-9][0-9]*$ ]]; then
  echo 'BENCH_COUNT must be a positive integer' >&2
  exit 1
fi
if [[ -n "${PUSH_BEFORE:-}" ]] && git merge-base --is-ancestor "$PUSH_BEFORE" HEAD 2>/dev/null; then
  ref=$PUSH_BEFORE
fi
base=$(git merge-base HEAD "$ref")
head=$(git rev-parse HEAD)
if [[ "$head" == "$base" ]]; then
  base=$(git rev-parse HEAD^)
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/base/tests/quality" "$out"
git archive "$base" | tar -xf - -C "$tmp/base"
# Select files explicitly so a removed benchmark on the baseline cannot leak into the comparison.
harness=(tests/quality/quality_test.go tests/quality/*_benchmark_test.go)
cp "${harness[@]}" "$tmp/base/tests/quality/"
build_benchmarks() {
  go test -mod=readonly -pgo=off -c -o "$tmp/$1" "${harness[@]}"
}
(cd "$tmp/base" && build_benchmarks before)
build_benchmarks after

if ! command -v benchstat >/dev/null; then
  GOBIN="$tmp" go install golang.org/x/perf/cmd/benchstat@v0.0.0-20250515181355-8f5f3abfb71a
  export PATH="$tmp:$PATH"
fi
{
  go version
  echo "baseline=$base"
  echo "candidate=$head"
  echo "samples=$count benchtime=$duration GOMAXPROCS=1 GOGC=100 PGO=off"
} | tee "$out/metadata.txt"

: >"$out/before.txt"
: >"$out/after.txt"
measure() {
  GOMAXPROCS=1 GOGC=100 "$tmp/$1" -test.run '^$' -test.bench '^Benchmark(Decode|RoundTrip)' \
    -test.benchmem -test.benchtime="$duration" >>"$out/$1.txt" || {
      tail -40 "$out/$1.txt" >&2
      return 1
    }
}
for ((i=1; i<=count; i++)); do
  echo "Round $i/$count"
  if ((i % 2)); then
    measure before
    measure after
  else
    measure after
    measure before
  fi
done

(cd "$out" && benchstat before.txt after.txt) | tee "$out/benchstat.txt"
go run -mod=readonly ./tests/benchcheck -count "$count" "$out/before.txt" "$out/after.txt" 2>&1 | tee "$out/allocations.txt"
