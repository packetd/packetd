#!/usr/bin/env bash
# Pin the Linux/amd64 tool archive as well as the version. Install for this job only.
set -euo pipefail
case "$1" in
  trivy)
    url=https://github.com/aquasecurity/trivy/releases/download/v0.77.0/trivy_0.77.0_Linux-64bit.tar.gz
    sha=c9504e6ff8184b91e8e7266c84ad8538f76347f1e5488e07cb083855883cd9a6
    member=trivy
    ;;
  promtool)
    url=https://github.com/prometheus/prometheus/releases/download/v3.17.0/prometheus-3.17.0.linux-amd64.tar.gz
    sha=9a73a05033c76ccec9dba2285eabdd897d347186908fa79417356f915fdb9427
    member=prometheus-3.17.0.linux-amd64/promtool
    ;;
  *) exit 2 ;;
esac
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl --proto '=https' -fsSL --retry 3 --max-time 180 "$url" -o "$tmp/tool.tar.gz"
echo "$sha  $tmp/tool.tar.gz" | sha256sum -c -
tar xzf "$tmp/tool.tar.gz" -C "$tmp" "$member"
mkdir -p "$RUNNER_TEMP/packetd-tools"
install -m 755 "$tmp/$member" "$RUNNER_TEMP/packetd-tools/$1"
echo "$RUNNER_TEMP/packetd-tools" >> "$GITHUB_PATH"
