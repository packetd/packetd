#!/usr/bin/env bash
# Inspect only the packaged files. The matrix runs the smoke tests natively.
set -euo pipefail
dist=${1:-dist}
out="$dist/release-audit"
mkdir -p "$out"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
version=$(cat VERSION)
sha=${GITHUB_SHA:-$(git rev-parse HEAD)}
if [[ "${GITHUB_REF:-}" == refs/tags/* ]]; then test "$GITHUB_REF_NAME" = "$version"; fi
source tests/go-scan.sh
{
  go version
  echo "head=$sha"
  date -u '+scanned=%Y-%m-%dT%H:%M:%SZ'
} > "$out/metadata.txt"
python3 -B tests/release.py "$dist" "$work" "$version" "$sha"
prepare_database
failed=0
for target in linux-amd64 linux-arm64 darwin-amd64 darwin-arm64; do
  scan "$target" binary "$work/$target/packetd"
  if [[ -s "$out/$target.ids" ]]; then
    echo "Symbol findings in $target" >&2
    cat "$out/$target.ids" >&2
    failed=1
  fi
done
cat "$out/metadata.txt" | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
test "$failed" = 0
(cd "$dist" && shasum -a 256 packetd-*.tar.gz packetd-*.cdx.json > SHA256SUMS)
