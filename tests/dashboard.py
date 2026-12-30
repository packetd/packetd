"""Ensure every dashboard query selects a recording rule shipped with it."""
import json
import re
from pathlib import Path

base = Path("examples/observability")
dashboard = json.loads((base / "grafana/packetd-grpc.json").read_text())
rules = (base / "prometheus/grpc-rules.yaml").read_text()
records = set(re.findall(r"^\s*- record: (\S+)$", rules, re.M))
panels = dashboard["panels"]
if not records or len({p["id"] for p in panels}) != len(panels) or not panels:
    raise ValueError("missing recording rules, panels or duplicate panel IDs")
variables = {v["name"] for v in dashboard["templating"]["list"]}
for panel in panels:
    source = panel["datasource"]["uid"]
    if source != "${source}" or not {"source", "job"} <= variables or not panel["targets"]:
        raise ValueError(f"missing dashboard variable or target in {panel['title']}")
    for target in panel["targets"]:
        record, _, selector = target["expr"].partition("{")
        if record not in records or selector != 'job=~"${job:regex}"}':
            raise ValueError(f"invalid query in {panel['title']}")
print(f"checked {len(panels)} panels against {len(records)} recording rules")
