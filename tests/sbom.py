"""Produce CycloneDX inventories from the release binary or the exact local image."""
import hashlib
import json
import subprocess
import sys
from pathlib import Path


def inventory(report):
    if report["bomFormat"] != "CycloneDX" or not report["specVersion"]:
        raise ValueError("expected a CycloneDX document")
    packages = {(item["name"], item.get("version")) for item in report["components"]}
    required = {"github.com/packetd/packetd", "github.com/gopacket/gopacket", "stdlib"}
    if not required <= {name for name, _ in packages}:
        raise ValueError("missing packetd Go inventory")
    return packages


def check_modules(info, packages):
    # Compare the actual compiled dependencies, not the entire go.mod graph.
    expected = {("stdlib", "v" + info.splitlines()[0].split()[-1].removeprefix("go"))}
    for line in info.splitlines()[1:]:
        parts = line.split()
        if parts and parts[0] in ("mod", "dep"):
            expected.add((parts[1], parts[2]))
    missing = expected - packages
    if missing:
        raise ValueError(f"SBOM missing embedded Go dependencies: {sorted(missing)}")


def generate(kind, *args, cwd=None):
    data = subprocess.check_output(["trivy", kind, "--format", "cyclonedx", "--offline-scan",
                                    "--no-progress", *args], cwd=cwd)
    return json.loads(data)


def save(report, filename, **properties):
    root = report["metadata"]["component"]
    root.setdefault("properties", []).extend(
        {"name": "packetd:" + key, "value": value} for key, value in properties.items())
    filename.write_text(json.dumps(report, indent=2) + "\n")
    print(f"{filename.name}: {len(report['components'])} components")


def binary_sbom(binary, filename, info, target, commit, version):
    # Trivy's fs mode is for source trees. Use a single executable in a
    # private rootfs so no checkout files or other targets enter this SBOM.
    report = generate("rootfs", ".", cwd=binary.parent)
    check_modules(info, inventory(report))
    root = report["metadata"]["component"]
    root.update(name="packetd", version=version, type="application",
                hashes=[{"alg": "SHA-256", "content": hashlib.sha256(binary.read_bytes()).hexdigest()}])
    save(report, filename, target=target, commit=commit)


def image_sbom(image, filename, commit):
    report = generate("image", "--image-src", "docker", image)
    names = {name for name, _ in inventory(report)}
    if not {"debian", "libpcap0.8"} <= names or report["metadata"]["component"]["name"] != image:
        raise ValueError("incorrect container image or missing OS inventory")
    save(report, filename, image=image, commit=commit)


if __name__ == "__main__":
    image_sbom(sys.argv[1], Path(sys.argv[2]), sys.argv[3])
