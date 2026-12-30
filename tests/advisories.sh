#!/usr/bin/env bash
# Enforce zero symbol findings, including advisories also present on the base.
set -euo pipefail
export LC_ALL=C
out=${1:-dist/advisories}
mkdir -p "$out"
out=$(cd "$out" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

source tests/go-scan.sh
{
  go version
  echo "head=$(git rev-parse HEAD)"
  echo "event=${GITHUB_EVENT_NAME:-local}"
  date -u '+scanned=%Y-%m-%dT%H:%M:%SZ'
} > "$out/metadata.txt"
prepare_database
scan head source ./...
go build -mod=readonly -ldflags='-s -w' -o "$work/packetd" .
scan binary binary "$work/packetd"
if [[ "${GITHUB_EVENT_NAME:-}" == schedule ||
      ( "${GITHUB_EVENT_NAME:-}" == workflow_dispatch && "${GITHUB_REF:-}" == refs/heads/master ) ]]; then
  echo "base=zero" >> "$out/metadata.txt"
  : > "$out/base.ids"
else
  base=$(bash tests/ci-base.sh)
  echo "base=$base" >> "$out/metadata.txt"
  mkdir "$work/base"
  git archive "$base" | tar -x -C "$work/base"
  (cd "$work/base" && scan base source ./...)
fi
comm -13 "$out/base.ids" "$out/head.ids" > "$out/new.ids"
{
  echo '### Go advisories (zero symbol findings required)'
  echo '~~~'
  cat "$out/metadata.txt"
  echo 'Reachable in source'
  cat "$out/head.ids"
  echo 'New in source compared with base'
  cat "$out/new.ids"
  echo 'Matched symbols in the binary'
  cat "$out/binary.ids"
  echo '~~~'
} >> "${GITHUB_STEP_SUMMARY:-/dev/stdout}"
[[ ! -s "$out/head.ids" && ! -s "$out/binary.ids" ]]
