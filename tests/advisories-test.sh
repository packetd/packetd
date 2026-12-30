#!/usr/bin/env bash
# Exercise the policy and scanner failure paths without a network connection.
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cat > "$tmp/curl" <<'FETCH'
#!/usr/bin/env bash
set -eu
while [[ "$1" != -o ]]; do shift; done
python3 - "$2" <<'FIXTURE'
import sys, zipfile
from pathlib import Path
target = Path(sys.argv[1])
meta = '{"modified":"2026-01-01T00:00:00Z"}'
if target.suffix == ".zip":
    with zipfile.ZipFile(target, "w") as z:
        z.writestr("index/db.json", meta)
        z.writestr("index/vulns.json", '[{"id":"GO-2000-0000"}]')
        z.writestr("index/modules.json", '[{"path":"example.org"}]')
        z.writestr("ID/GO-2000-0000.json", '{}')
else:
    target.write_text(meta)
FIXTURE
FETCH
cat > "$tmp/go" <<'GO'
#!/usr/bin/env bash
case "$1" in
  version) echo 'test toolchain' ;;
  build) touch "$5" ;;
  *) exit 1 ;;
esac
GO
cat > "$tmp/govulncheck" <<'SCANNER'
#!/usr/bin/env bash
set -eu
mode=${2#-mode=}
case "$SCENARIO" in
  empty) exit 0 ;;
  malformed) echo '{'; exit 0 ;;
esac
updated=2026-01-01T00:00:00Z
[[ "$SCENARIO" == stale && "$mode" == binary ]] && updated=2025-02-01T00:00:00Z
[[ "$SCENARIO" == missing ]] && updated=''
[[ "$SCENARIO" == wrongmode ]] && mode=other
printf '{"config":{"scan_mode":"%s","scan_level":"symbol","db":"%s","db_last_modified":"%s","scanner_version":"fixture"}}\n' "$mode" "${3#-db=}" "$updated"
if [[ "$SCENARIO" != incomplete ]]; then
  echo '{"SBOM":{"modules":[{"path":"example.org"}],"roots":["example.org"]}}'
fi
echo '{"finding":{"osv":"GO-2000-0000","trace":[{"module":"example.org"}]}}'
if [[ "$SCENARIO" == "$mode" ]]; then
  echo '{"finding":{"osv":"GO-2000-0001","trace":[{"module":"example.org","function":"Example"}]}}'
fi
if [[ "$SCENARIO" == failed && "$mode" == binary ]]; then exit 1; fi
SCANNER
chmod +x "$tmp/curl" "$tmp/go" "$tmp/govulncheck"
export PATH="$tmp:$PATH" GITHUB_EVENT_NAME=schedule GITHUB_STEP_SUMMARY="$tmp/summary"
SCENARIO=clean bash tests/advisories.sh "$tmp/clean"
for name in head binary base new; do test ! -s "$tmp/clean/$name.ids"; done
expect_failure() {
  if SCENARIO="$1" bash tests/advisories.sh "$tmp/$2" 2>"$tmp/$2.stderr"; then
    echo "unexpected success for $2" >&2
    exit 1
  fi
}
for scenario in source binary empty malformed incomplete failed stale missing wrongmode; do
  expect_failure "$scenario" "$scenario"
done
grep -Fx GO-2000-0001 "$tmp/source/new.ids"
grep -Fx GO-2000-0001 "$tmp/binary/binary.ids"
test ! -s "$tmp/binary/head.ids"

# A database update may affect both revisions, even on a shallow CI checkout.
export GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/ci/test
export GIT_DIR="$tmp/history"
unset GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
git init -q --bare -b master "$GIT_DIR"
git config user.name 'CI Test'
git config user.email ci@example.invalid
git config commit.gpgsign false
git config core.hooksPath /dev/null
tree=$(git mktree </dev/null)
base=$(git commit-tree "$tree" -m base)
git update-ref HEAD "$(git commit-tree "$tree" -m head -p "$base")"
git update-ref refs/remotes/origin/master "$base"
export BENCH_BASE=origin/master
expect_failure source unchanged
grep -Fx GO-2000-0001 "$tmp/unchanged/head.ids"
cmp "$tmp/unchanged/base.ids" "$tmp/unchanged/head.ids"
test ! -s "$tmp/unchanged/new.ids"
echo 'source, binary and scanner failure checks passed'
