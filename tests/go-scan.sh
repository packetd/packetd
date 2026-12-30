# Shared by source checks and the final release archives. The caller supplies
# an isolated $work directory, an artifact directory $out and set -euo pipefail.
prepare_database() {
  python3 tests/vulndb.py "$work" >> "$out/metadata.txt"
  db_uri=$(python3 -c 'from pathlib import Path; import sys; print(Path(sys.argv[1]).resolve().as_uri())' "$work/db")
  db_updated=$(jq -er '.modified' "$work/db/index/db.json")
}

scan() {
  local name=$1 mode=$2
  shift 2
  govulncheck -format=json -mode="$mode" -db="$db_uri" "$@" > "$out/$name.json"
  # JSON mode can return success for findings. Require actual inventory and
  # the same database on every invocation, including the base revision.
  jq -es --arg mode "$mode" --arg db "$db_uri" --arg updated "$db_updated" '
    ([.[] | select(has("config")) | .config] | length == 1 and
      .[0].scan_mode == $mode and .[0].scan_level == "symbol" and
      .[0].db == $db and .[0].db_last_modified == $updated and
      (.[0].scanner_version | length) > 0) and
    any(.[]; (.SBOM.modules | length) > 0 and (.SBOM.roots | length) > 0) and
    all(.[] | select(has("finding")); (.finding.osv | test("^GO-[0-9]{4}-[0-9]+$")) and
      (.finding.trace[0].module | length) > 0)
  ' "$out/$name.json" > /dev/null || { echo "invalid $name scan" >&2; return 1; }
  jq -r 'select(.config) | "scan='"$name"' scanner=\(.config.scanner_version) db_updated=\(.config.db_last_modified)"' \
    "$out/$name.json" >> "$out/metadata.txt"
  jq -r 'select(.finding.trace[0].function != null) | .finding.osv' "$out/$name.json" |
    sort -u > "$out/$name.ids"
}
