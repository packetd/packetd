#!/usr/bin/env bash
# Resolve the comparison revision once. Never return HEAD or silently skip a diff.
set -euo pipefail

die() { echo "comparison base: $*" >&2; exit 1; }
head=$(git rev-parse --verify HEAD)
event=${GITHUB_EVENT_NAME:-local}
before=${PUSH_BEFORE:-}
ref=${BENCH_BASE:-origin/master}

is_ancestor() {
  [[ "$1" =~ ^[0-9a-f]{40}$ && "$1" != "$head" ]] &&
    git merge-base --is-ancestor "$1" "$head" 2>/dev/null
}

if [[ "$event" == pull_request ]]; then
  base=${PR_BASE:-}
  is_ancestor "$base" || die "expected the pull request base SHA in the merge checkout"
elif [[ "$event" == push && "${GITHUB_REF:-}" == refs/heads/master ]]; then
  # If history was rewritten or the original revision is missing, silently
  # falling back to HEAD^ could omit earlier commits from this push.
  is_ancestor "$before" || die "master push requires a distinct ancestor in github.event.before"
  base=$before
elif [[ "${1:-}" == benchmark && -n "$before" ]] && is_ancestor "$before"; then
  base=$before
else
  target=$(git rev-parse --verify --end-of-options "$ref^{commit}") || die "missing $ref"
  base=$(git merge-base "$head" "$target") || die "no common history with $ref"
  if [[ "$base" == "$head" ]]; then
    base=$(git rev-parse --verify HEAD^) || die "no previous revision for $head"
  fi
fi

[[ -n "$base" && "$base" != "$head" ]] || die "refusing to compare $head with itself"
echo "$base"
