# A successful tool invocation with incomplete coverage is not a clean scan.
if .Metadata.ImageID != $id or .Metadata.OS.Family != "debian" or
   (any(.Results[]; .Type == "debian" and any(.Packages[]; .Name == "libpcap0.8")) | not) or
   (any(.Results[]; .Type == "gobinary" and .Target == "usr/local/bin/packetd"
        and (.Packages | length) > 0) | not)
then error("expected the scanned Debian image, libpcap and packetd Go modules") else . end
| [.Results[].Vulnerabilities[]?
   | select(.Severity == "HIGH" or .Severity == "CRITICAL")
   | {VulnerabilityID, PkgName, Severity, InstalledVersion, FixedVersion, Status}] as $serious
| {image: $id,
   blocking: [$serious[] | select((.FixedVersion | length) > 0)],
   no_fix: [$serious[] | select((.FixedVersion | length) == 0)]}
