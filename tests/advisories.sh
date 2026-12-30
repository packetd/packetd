#!/usr/bin/env bash
# Compare reachable findings. A schedule must also detect a changed database
# when the checkout itself has not changed.
set -euo pipefail
export LC_ALL=C
out=${1:-dist/advisories}
mkdir -p "$out"
out=$(cd "$out" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

scan() {
  govulncheck -format=json ./... > "$out/$1.json"
  jq -r 'select(.finding.trace[0].function != null) | .finding.osv' "$out/$1.json" |
    sort -u > "$out/$1.ids"
}
{
  go version
  echo "head=$(git rev-parse HEAD)"
  echo "event=${GITHUB_EVENT_NAME:-local}"
  date -u '+scanned=%Y-%m-%dT%H:%M:%SZ'
} > "$out/metadata.txt"
scan head
if [[ "${GITHUB_EVENT_NAME:-}" == schedule ||
      ( "${GITHUB_EVENT_NAME:-}" == workflow_dispatch && "${GITHUB_REF:-}" == refs/heads/master ) ]]; then
  inventory=.github/govulncheck-baseline.ids
  echo "inventory=$inventory" >> "$out/metadata.txt"
  sort -cu "$inventory"
  cp "$inventory" "$out/base.ids"
else
  base=$(bash tests/ci-base.sh)
  echo "base=$base" >> "$out/metadata.txt"
  git archive "$base" | tar -x -C "$work"
  (cd "$work" && scan base)
fi
comm -13 "$out/base.ids" "$out/head.ids" > "$out/new.ids"
{
  echo '### Reachable Go advisories'
  echo '~~~'
  cat "$out/metadata.txt"
  echo 'All reachable IDs'
  cat "$out/head.ids"
  echo 'New IDs'
  cat "$out/new.ids"
  echo '~~~'
} >> "${GITHUB_STEP_SUMMARY:-/dev/stdout}"
test ! -s "$out/new.ids"
