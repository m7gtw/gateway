#!/usr/bin/env python3
"""License policy over the source SBOM.

What ships (Go modules in the binary and the console bundled into it) may
only carry permissive licenses or MPL-2.0, whose obligations stay at file
level. Build tools of the documentation site and of the m7gtw.com landing
page never ship (the image carries only the documentation's generated pages;
the landing's are published on their own), so LGPL is also accepted there:
sharp's libvips optimizes their images at build time. Anything else, or
a third-party component without a declared license, fails. A report of every
component and its license is written next to the SBOM.
"""
import json
import re
import sys
from pathlib import Path

SHIPPED_OK = {
    # MIT-0 (MIT No Attribution) is MIT without the notice requirement.
    "MIT", "MIT-0", "Apache-2.0", "BSD-2-Clause", "BSD-3-Clause", "ISC", "0BSD",
    "MPL-2.0", "BlueOak-1.0.0", "CC0-1.0", "OFL-1.1", "Python-2.0",
}
BUILD_ONLY_OK = SHIPPED_OK | {"LGPL-3.0-or-later", "LGPL-3.0-only"}
# This project's own modules and packages: the gateway, the console, the
# site, the Go prompt client and the benchmark kit's stream probe.
OWN = {"github.com/m7gtw/gateway", "m7gtw", "gateway-console", "m7gtw-docs"}
# The later own Go modules and npm packages by their exact purl without
# version, so a dependency of another ecosystem with the same name is never
# skipped; the last is the private package of the MCP SDK interop tests'
# fixture.
OWN_PURLS = ("pkg:golang/github.com/m7gtw/gateway/clients/go", "pkg:golang/streamprobe", "pkg:npm/m7gtw-landing",
             "pkg:npm/mcp-apps-sdk-interop")
# Lock files of static sites whose build tools never ship (see above).
BUILD_ONLY_ROOTS = ("/docs-site/", "/site/landing/")
# Licenses checked by hand where syft reports none, by exact purl: a new
# version is not covered and fails until it is checked again.
VERIFIED = {
    # BSD-3-Clause (its LICENSE file); a test-only dependency of go.yaml.in/yaml/v3.
    "pkg:golang/github.com/rogpeppe/go-internal@v1.16.0": ["BSD-3-Clause"],
    # GitHub Actions of .github/workflows, which run in CI and never ship;
    # syft takes the version from the "# vX.Y.Z" comment beside the pinned
    # SHA. MIT: the LICENSE file (and package.json "license") at that SHA in
    # github.com/actions/<name>, read 2026-12-05.
    "pkg:github/actions/attest-build-provenance@v4.2.2": ["MIT"],  # 4d101475d8b20a2381f78447822ac1eab6504dd8
    "pkg:github/actions/cache@v6.1.0#restore": ["MIT"],  # 55cc8345863c7cc4c66a329aec7e433d2d1c52a9
    "pkg:github/actions/cache@v6.1.0#save": ["MIT"],  # 55cc8345863c7cc4c66a329aec7e433d2d1c52a9
    "pkg:github/actions/checkout@v7.0.1": ["MIT"],  # 3d3c42e5aac5ba805825da76410c181273ba90b1
    "pkg:github/actions/download-artifact@v8.0.2": ["MIT"],  # 9000827ccba6bdab643e8b6fd33ac0654aef8333
    "pkg:github/actions/setup-go@v7.1.0": ["MIT"],  # d8cbb8045d7f43706b9177cceb36c1f91a6644d5, read 2026-12-07
    "pkg:github/actions/setup-node@v7.1.0": ["MIT"],  # 949feb2413d6458794dcd2491c4babbbce0c15c1
    "pkg:github/actions/setup-python@v7.1.0": ["MIT"],  # 6d4fd22b20465ccc0f7354476588e8df7c9ca0e0
    "pkg:github/actions/upload-artifact@v7.0.2": ["MIT"],  # cf430e030ddbb5b0abf93d22962f4752f3646cd9
    # The public repository's own workflows (code scanning, Scorecard,
    # dependency review); the LICENSE file at that SHA, read 2026-12-05.
    "pkg:github/actions/dependency-review-action@v5.0.1": ["MIT"],  # bbc44d14a204704ccc493733616cd1e93a0321ec
    "pkg:github/github/codeql-action@v4.39.5#init": ["MIT"],  # 915412ff23e8b7659517e607487dbeae018f2934
    "pkg:github/github/codeql-action@v4.39.5#analyze": ["MIT"],  # 915412ff23e8b7659517e607487dbeae018f2934
    "pkg:github/github/codeql-action@v4.39.5#upload-sarif": ["MIT"],  # 915412ff23e8b7659517e607487dbeae018f2934
    "pkg:github/ossf/scorecard-action@v2.6.0": ["Apache-2.0"],  # 23f22cd43608bae7a1f1fa2603d7314dee9538a5
}


def licenses(component):
    found = []
    for entry in component.get("licenses", []):
        if "expression" in entry:
            found += [part.strip("() ") for part in entry["expression"].replace(" OR ", " AND ").split(" AND ")]
            continue
        value = entry.get("license", {}).get("id") or entry.get("license", {}).get("name") or ""
        # syft also lists the hash of a license file; the SPDX id beside it decides.
        if value and not value.startswith("sha256:"):
            found.append(value)
    return found


def origin(component):
    for prop in component.get("properties", []):
        if prop.get("name", "").startswith("syft:location:") and prop.get("name", "").endswith(":path"):
            return prop.get("value", "")
    return ""


# A workflow step reused through a YAML anchor reaches syft without its
# "# vX.Y.Z" comment, so its purl carries the pinned SHA instead of the tag.
# The tag is read back from the workflows' own pins (the same source the pin
# check reads), so VERIFIED stays keyed by tag and a SHA no workflow pins
# still fails.
PIN = re.compile(r"uses:\s*([\w.-]+)/([\w.-]+)((?:/[\w.-]+)*)@([0-9a-f]{40})\s*#\s*(v\S+)")


def pinned_tags(root=Path(".")):
    tags = {}
    for workflow in sorted((root / ".github" / "workflows").glob("*.y*ml")):
        for match in PIN.finditer(workflow.read_text(encoding="utf-8")):
            owner, repo, sub, sha, tag = match.groups()
            tags[(owner, repo, sub.strip("/"), sha)] = tag
    return tags


def by_tag(purl, tags):
    match = re.fullmatch(r"pkg:github/([\w.-]+)/([\w.-]+)@([0-9a-f]{40})(?:#(.+))?", purl)
    if not match:
        return purl
    owner, repo, sha, sub = match.groups()
    tag = tags.get((owner, repo, sub or "", sha))
    return f"pkg:github/{owner}/{repo}@{tag}" + (f"#{sub}" if sub else "") if tag else purl


def main(path):
    sbom = json.loads(Path(path).read_text())
    tags = pinned_tags()
    rows, failures = [], []
    for component in sbom.get("components", []):
        name = component.get("name", "")
        purl = component.get("purl", "")
        if name in OWN or not purl or purl.split("?")[0].split("@")[0] in OWN_PURLS:
            continue
        where = origin(component)
        build_only = where.startswith(BUILD_ONLY_ROOTS)
        allowed = BUILD_ONLY_OK if build_only else SHIPPED_OK
        found = licenses(component) or VERIFIED.get(by_tag(component["purl"], tags), [])
        scope = "build" if build_only else "shipped"
        rows.append(f"{scope}\t{component['purl']}\t{' AND '.join(found) or '-'}")
        if not found:
            failures.append(f"{component['purl']}: no declared license")
        for license_id in found:
            if license_id not in allowed:
                failures.append(f"{component['purl']}: {license_id} is not allowed for {scope} components")
    Path(path).with_name("licenses.tsv").write_text("scope\tpurl\tlicense\n" + "\n".join(sorted(rows)) + "\n")
    for failure in failures:
        print(failure, file=sys.stderr)
    print(f"licenses: {len(rows)} components checked, {len(failures)} violations")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1] if len(sys.argv) > 1 else "test-results/security/sbom-source.cdx.json"))
