"""Download one official v1 database snapshot for a batch of govulncheck runs."""
import hashlib
import json
import re
import subprocess
import sys
import time
import zipfile
from datetime import datetime, timezone
from pathlib import Path

URL = "https://vuln.go.dev/"


def timestamp(value):
    instant = datetime.fromisoformat(value.replace("Z", "+00:00"))
    if instant.tzinfo is None:
        raise ValueError("missing database timezone")
    return instant.astimezone(timezone.utc)


def fetch(name, dest):
    subprocess.run(["curl", "--fail", "--silent", "--show-error", "--location",
                    "--proto", "=https", "--max-time", "90", "-o", dest, URL + name], check=True)


def snapshot(dest):
    archive = dest / "vulndb.zip"
    online = dest / "official.json"
    fetch("vulndb.zip", archive)
    fetch("index/db.json", online)
    with zipfile.ZipFile(archive) as db:
        modified = json.loads(db.read("index/db.json"))["modified"]
        if timestamp(modified) != timestamp(json.loads(online.read_bytes())["modified"]):
            raise ValueError("database snapshot differs from the published index")
        modules = json.loads(db.read("index/modules.json"))
        vulns = json.loads(db.read("index/vulns.json"))
        if not modules or not vulns:
            raise ValueError("empty vulnerability index")
        names = {"index/db.json", "index/modules.json", "index/vulns.json"}
        for item in vulns:
            if not re.fullmatch(r"GO-\d{4}-\d+", item["id"]):
                raise ValueError("invalid Go advisory ID")
            names.add("ID/" + item["id"] + ".json")
        # Extract only known members under the task's private temporary directory.
        db.extractall(dest / "db", members=names)
    print(f"database={URL}vulndb.zip")
    print("db_sha256=" + hashlib.sha256(archive.read_bytes()).hexdigest())
    print(f"db_updated={modified}")


if __name__ == "__main__":
    for attempt in range(3):
        try:
            snapshot(Path(sys.argv[1]))
            break
        except (subprocess.CalledProcessError, ValueError, KeyError, zipfile.BadZipFile) as err:
            if attempt == 2:
                raise
            print(f"Retrying Go database download: {err}", file=sys.stderr)
            time.sleep(attempt + 1)
