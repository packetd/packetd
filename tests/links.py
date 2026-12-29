"""Validate repository-relative links without requesting external URLs."""
from pathlib import Path
import re
import sys
from urllib.parse import unquote, urlsplit

broken = []
for path in [Path("README.md"), *Path("docs").rglob("*.md")]:
    text = re.sub(r"```.*?```", "", path.read_text(), flags=re.S)
    for link in re.findall(r"\]\(([^ )]+)\)", text):
        url = urlsplit(link)
        if url.scheme or url.netloc or not url.path:
            continue
        base = Path.cwd() if url.path.startswith("/") else path.parent
        if not (base / unquote(url.path.lstrip("/"))).exists():
            broken.append(f"{path}: {link}")
if broken:
    sys.exit("\n".join(broken))
