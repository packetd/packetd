#!/usr/bin/env bash
set -euo pipefail

scripts=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d)
trap 'cd "$scripts" && rm -rf "$tmp"' EXIT
cd "$tmp"
unset BENCH_BASE PR_BASE PUSH_BEFORE GITHUB_REF GITHUB_EVENT_NAME
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
git init --bare -q -b master
git config user.name "CI Test"
git config user.email ci@example.invalid
git config commit.gpgsign false
git config core.hooksPath /dev/null
# Construct only the necessary history. No checkout, worktree hooks or index.
commit() {
  local blob tree message=$1
  shift
  blob=$(git hash-object -w --stdin < file)
  tree=$(printf '100644 blob %s\tfile\n' "$blob" | git mktree)
  git commit-tree "$tree" -m "$message" "$@"
}
base() { bash "$scripts/ci-base.sh" "$@"; }
expect_failure() {
  if base "$@" 2>/dev/null; then
    echo 'unexpected comparison base' >&2
    exit 1
  fi
}
printf 'base\n' > file
first=$(commit base)
git update-ref HEAD "$first"
git update-ref refs/remotes/origin/master "$first"
expect_failure
printf 'bad whitespace  \n' >> file
second=$(commit bad -p "$first")
printf 'last\n' >> file
head=$(commit last -p "$second")
git update-ref HEAD "$head"
git update-ref refs/remotes/origin/master "$head"
export GITHUB_EVENT_NAME=push GITHUB_REF=refs/heads/master PUSH_BEFORE=$first
[[ "$(base)" == "$first" && "$(base benchmark)" == "$first" ]]
if git diff --check "$(base)" HEAD > diff.log; then
  echo 'missed whitespace from the first commit of a multi-commit push' >&2
  exit 1
fi
grep -F 'trailing whitespace' diff.log
PUSH_BEFORE=$head expect_failure
PUSH_BEFORE=0000000000000000000000000000000000000000 expect_failure
PUSH_BEFORE=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee expect_failure
echo rewrite > file
other=$(commit rewrite -p "$first")
PUSH_BEFORE=$other expect_failure
git update-ref refs/remotes/origin/master "$first"
export GITHUB_REF=refs/heads/ci/test PUSH_BEFORE=$second
[[ "$(base)" == "$first" && "$(base benchmark)" == "$second" ]]
[[ "$(PUSH_BEFORE=$other base benchmark)" == "$first" ]]
[[ "$(PUSH_BEFORE=0000000000000000000000000000000000000000 base benchmark)" == "$first" ]]
export GITHUB_EVENT_NAME=pull_request PR_BASE=$second
[[ "$(base)" == "$second" && "$(base benchmark)" == "$second" ]]
PR_BASE=$head expect_failure
PR_BASE= expect_failure
git update-ref refs/remotes/origin/master "$head"
export GITHUB_EVENT_NAME=workflow_dispatch
[[ "$(base)" == "$second" ]]
export GITHUB_EVENT_NAME=schedule
[[ "$(base)" == "$second" ]]
BENCH_BASE=does-not-exist expect_failure
echo 'comparison base checks passed'
