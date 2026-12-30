"""Validate checksums and build metadata before inspecting the release binaries."""
import hashlib
import shutil
import subprocess
import sys
import tarfile
from pathlib import Path

from sbom import binary_sbom

TARGETS = ("linux-amd64", "linux-arm64", "darwin-amd64", "darwin-arm64")


def unpack(archive, destination):
    digest = hashlib.sha256(archive.read_bytes()).hexdigest()
    if Path(str(archive) + ".sha256").read_text().strip() != f"{digest}  {archive.name}":
        raise ValueError(f"incorrect checksum or filename for {archive.name}")
    with tarfile.open(archive, "r:gz") as f:
        entries = f.getmembers()
        if (len(entries) != 1 or entries[0].name != "packetd" or not entries[0].isfile()
                or not entries[0].mode & 0o111):
            raise ValueError(f"unexpected archive contents in {archive.name}")
        destination.parent.mkdir()
        with destination.open("xb") as out:
            shutil.copyfileobj(f.extractfile(entries[0]), out)
        destination.chmod(0o700)


def check_build(info, target, go_version, commit, version):
    os_name, arch = target.split("-")
    fields = [line.strip().split("\t", 1) for line in info.splitlines()[1:]]
    build = {value for key, value in fields if key == "build"}
    required = {f"GOOS={os_name}", f"GOARCH={arch}", f"vcs.revision={commit}", "CGO_ENABLED=1"}
    if info.splitlines()[0].split()[-1] != "go" + go_version or not required <= build:
        raise ValueError(f"unexpected toolchain, platform or commit for {target}")
    flags = next((value for value in build if value.startswith("-ldflags=")), "")
    for attr, value in (("buildHash", commit), ("buildVersion", version)):
        if f"github.com/packetd/packetd/common.{attr}={value}" not in flags.replace('"', '').split():
            raise ValueError(f"missing {attr} in {target}")


def verify(dist, work, version, commit):
    expected = {f"packetd-{version}-{target}.tar.gz" for target in TARGETS}
    if {p.name for p in dist.glob("*.tar.gz")} != expected:
        raise ValueError("expected exactly four platform archives")
    go_version = Path(".github/go-version").read_text().strip()
    for target in TARGETS:
        binary = work / target / "packetd"
        unpack(dist / f"packetd-{version}-{target}.tar.gz", binary)
        info = subprocess.check_output(["go", "version", "-m", binary], text=True)
        (dist / "release-audit" / f"{target}.build").write_text(info)
        check_build(info, target, go_version, commit, version)
        binary_sbom(binary, dist / f"packetd-{version}-{target}.cdx.json", info, target, commit, version)
        print(f"{target}: verified archive, Go {go_version}, {commit}")


if __name__ == "__main__":
    verify(Path(sys.argv[1]), Path(sys.argv[2]), *sys.argv[3:])
