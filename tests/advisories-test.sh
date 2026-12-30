#!/usr/bin/env bash
# Simulate a new reachable ID on an unchanged commit without network access.
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cat > "$tmp/govulncheck" <<'SCANNER'
#!/usr/bin/env bash
echo '{"finding":{"osv":"GO-2000-0000","trace":[{"module":"example.org"}]}}'
if [[ "$ADD_FINDING" == 1 ]]; then
  echo '{"finding":{"osv":"GO-2000-0001","trace":[{"function":"Example"}]}}'
fi
SCANNER
chmod +x "$tmp/govulncheck"
export PATH="$tmp:$PATH" GITHUB_EVENT_NAME=schedule GITHUB_STEP_SUMMARY="$tmp/summary"
ADD_FINDING=0 bash tests/advisories.sh "$tmp/clean"
test ! -s "$tmp/clean/head.ids"
if ADD_FINDING=1 bash tests/advisories.sh "$tmp/changed"; then
  echo 'scheduled scan missed a new finding' >&2
  exit 1
fi
grep -Fx GO-2000-0001 "$tmp/changed/new.ids"
cmp "$tmp/clean/base.ids" "$tmp/changed/base.ids"
echo 'scheduled advisory comparison passed'
