#!/usr/bin/env python3
"""Reject newly introduced npm and Go versions younger than seven days."""

import argparse
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timedelta, timezone
from http.client import HTTPException
import json
from pathlib import Path
import re
import subprocess
import sys
from tempfile import TemporaryDirectory
from urllib.parse import quote, urlsplit
from urllib.request import urlopen

ROOT = Path(__file__).resolve().parents[2]
MANIFESTS = {"package-lock.json", "go.mod", "go.sum"}


def git(*args):
    return subprocess.check_output(["git", *args], cwd=ROOT, text=True)


def versions(path, content, scratch):
    name = Path(path).name
    if name == "package-lock.json":
        result = set()
        for location, package in json.loads(content)["packages"].items():
            if not location or package.get("link") or "node_modules/" not in location:
                continue
            resolved = urlsplit(package.get("resolved", ""))
            registry = resolved.scheme == "https" and resolved.netloc == "registry.npmjs.org"
            # The lock's name field identifies the real package for npm aliases.
            dependency = package.get("name") or location.rsplit("node_modules/", 1)[1]
            result.add(("npm" if registry else "npm non-registry", dependency, package["version"]))
        return result
    if name == "go.sum":
        return {
            ("go", module, version.removesuffix("/go.mod"))
            for module, version, _ in map(str.split, content.splitlines())
        }

    manifest = scratch / "go.mod"
    manifest.write_text(content)
    info = json.loads(subprocess.check_output(
        ["go", "mod", "edit", "-json", str(manifest)], cwd=scratch, text=True
    ))
    replacements = {
        (entry["Old"]["Path"], entry["Old"].get("Version")): entry["New"]
        for entry in info.get("Replace") or []
    }
    result = set()
    for entry in info.get("Require") or []:
        module, version = entry["Path"], entry["Version"]
        entry = replacements.get((module, version), replacements.get((module, None), entry))
        if entry.get("Version"):
            result.add(("go", entry["Path"], entry["Version"]))
    return result


def escape_go(value):
    # The Go proxy encodes each ASCII uppercase character as !lowercase.
    escaped = re.sub(r"[A-Z]", lambda match: "!" + match[0].lower(), value)
    return quote(escaped, safe="/!")


def publication(dependency):
    ecosystem, name, version = dependency
    if ecosystem == "npm non-registry":
        raise ValueError("lockfile does not resolve the package through registry.npmjs.org")
    if ecosystem == "npm":
        endpoint = "https://registry.npmjs.org/" + quote(name, safe="")
    else:
        endpoint = (
            f"https://proxy.golang.org/{escape_go(name)}/@v/{escape_go(version)}.info"
        )
    with urlopen(endpoint, timeout=8) as response:
        record = json.load(response)
    timestamp = record["time"][version] if ecosystem == "npm" else record["Time"]
    return datetime.fromisoformat(timestamp.replace("Z", "+00:00"))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", default="origin/main")
    args = parser.parse_args()
    try:
        base = git("rev-parse", "--verify", args.base + "^{commit}").strip()
        # NUL delimiters keep even unusual tracked paths intact.
        before = set(git("ls-tree", "-rz", "--name-only", base).split("\0"))
        current = set(git("ls-files", "-z").split("\0"))
        if not {"go.mod", "web/package-lock.json"} <= current:
            raise ValueError("required dependency manifests are missing")
        introduced = set()
        with TemporaryDirectory() as directory:
            scratch = Path(directory)
            for path in sorted(current):
                if Path(path).name not in MANIFESTS:
                    continue
                after_versions = versions(path, (ROOT / path).read_text(), scratch)
                before_versions = (
                    versions(path, git("show", f"{base}:{path}"), scratch)
                    if path in before else set()
                )
                introduced.update(after_versions - before_versions)
    except (OSError, ValueError, TypeError, KeyError, subprocess.CalledProcessError) as error:
        print(f"Dependency age check failed: {error}", file=sys.stderr)
        return 1

    cutoff = datetime.now(timezone.utc) - timedelta(days=7)

    def check(dependency):
        label = "{} {}@{}".format(*dependency)
        try:
            published = publication(dependency)
            if published > cutoff:
                return f"{label}: published {published.isoformat()}, less than 7 days ago"
        except (OSError, HTTPException, ValueError, KeyError, TypeError, AttributeError) as error:
            return f"{label}: could not verify publication time ({error})"
        return None

    with ThreadPoolExecutor(max_workers=8) as pool:
        failures = [error for error in pool.map(check, sorted(introduced)) if error]
    for error in failures:
        print(error, file=sys.stderr)
    print(f"Dependency age: {len(introduced)} versions checked, {len(failures)} rejected")
    return int(bool(failures))


if __name__ == "__main__":
    sys.exit(main())
