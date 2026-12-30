"""Fail on incomplete analysis or high/critical CodeQL security findings."""
import json
import sys
from pathlib import Path


def findings(data):
    if data["version"] != "2.1.0" or not data["runs"]:
        raise ValueError("missing CodeQL SARIF runs")
    high = set()
    total = 0
    for run in data["runs"]:
        driver = run["tool"]["driver"]
        if driver["name"] != "CodeQL" or not isinstance(run["results"], list):
            raise ValueError("expected CodeQL results")
        if any(not inv["executionSuccessful"] for inv in run.get("invocations", [])):
            raise ValueError("CodeQL invocation failed")
        # Rules from separate query packs can live in tool.extensions.
        rules = {rule["id"]: rule for tool in [driver, *run["tool"].get("extensions", [])]
                 for rule in tool.get("rules", [])}
        for result in run["results"]:
            total += 1
            rule = rules[result["ruleId"]]
            properties = rule.get("properties", {})
            if "security-severity" not in properties:
                if "security" in properties.get("tags", []):
                    raise ValueError(f"missing security severity for {rule['id']}")
                continue
            score = float(properties["security-severity"])
            if not 0 <= score <= 10:
                raise ValueError("invalid security severity")
            if score >= 7:
                high.add(rule["id"])
    return total, high


if __name__ == "__main__":
    files = sorted(Path(sys.argv[1]).rglob("*.sarif"))
    if not files:
        sys.exit("missing SARIF output")
    failed = False
    for file in files:
        count, blocking = findings(json.loads(file.read_bytes()))
        print(f"{file.name}: {count} CodeQL results, {len(blocking)} high/critical rules")
        for name in sorted(blocking):
            print(name)
        failed |= bool(blocking)
    sys.exit(int(failed))
