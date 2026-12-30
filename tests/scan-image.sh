#!/usr/bin/env bash
set -euo pipefail
image=${1:-packetd:ci}
out=${2:-dist/image}
mkdir -p "$out"
id=$(docker image inspect --format '{{.Id}}' "$image")
trivy image --image-src docker --scanners vuln --list-all-pkgs --no-progress \
  --format json --output "$out/trivy.json" "$id"
trivy --version > "$out/version.txt"
python3 -B tests/sbom.py "$id" "$out/packetd-image.cdx.json" "${GITHUB_SHA:-$(git rev-parse HEAD)}"
jq -e --arg id "$id" -f tests/image-policy.jq "$out/trivy.json" > "$out/policy.json"
{
  echo '### HIGH / CRITICAL package findings'
  jq -r '"Fix available: \(.blocking|length). No fix: \(.no_fix|length).",
    ((.blocking + .no_fix)[] | "- \(.Severity) \(.VulnerabilityID) \(.PkgName) \(.InstalledVersion) — \(.FixedVersion // .Status)")' "$out/policy.json"
} | tee -a "${GITHUB_STEP_SUMMARY:-/dev/null}"
jq -e '.blocking == []' "$out/policy.json" > /dev/null
