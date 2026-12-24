#!/usr/bin/env python3
"""Install the pinned tools of the GitHub Actions workflows.

Go tools: the module checksum reported by the Go proxy must equal the lock's
h1: value before `go install` builds it, with the checksum database on, the
user's go env ignored and a fresh private module cache (the same rules as
scripts/install-security-tools.sh). Release files: the downloaded file's
SHA-256 must equal the lock's digest for this platform; a checksum file
published next to it is never trusted. gitleaks, Trivy and Syft use the
release gate's pins from scripts/security-inputs.lock.json.

Usage: install-ci-tools.py --dir DIR TOOL [TOOL ...]
Standard library only.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import platform
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.request

ROOT = Path(__file__).resolve().parent.parent
CI_LOCK = ROOT / "scripts/ci-tools.lock.json"
SECURITY_LOCK = ROOT / "scripts/security-inputs.lock.json"
MAX_DOWNLOAD = 512 * 1024 * 1024


class InstallError(Exception):
    pass


def pins():
    tools = dict(json.loads(CI_LOCK.read_text(encoding="utf-8"))["tools"])
    security = json.loads(SECURITY_LOCK.read_text(encoding="utf-8"))["tools"]
    tools["gitleaks"] = security["gitleaks"]
    for name in ("trivy", "syft"):
        pin = security[name]
        tools[name] = {**pin, "files": {platform: {**archive, "member": name}
                                       for platform, archive in pin["archives"].items()}}
    return tools


def host_platform():
    system = platform.system().lower()
    machine = {"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}.get(platform.machine().lower())
    if system not in ("linux", "darwin") or not machine:
        raise InstallError("unsupported platform")
    return f"{system}/{machine}"


def go_environment(work):
    env = {k: v for k, v in os.environ.items()
           if k not in ("GONOSUMDB", "GONOSUMCHECK", "GOINSECURE", "GOPRIVATE", "GOFLAGS", "GONOPROXY")}
    env.update({"GOENV": "off", "GOSUMDB": "sum.golang.org", "GOPROXY": "https://proxy.golang.org",
                "GOTOOLCHAIN": "local", "GOMODCACHE": str(work / "mod")})
    return env


def install_go(name, pin, directory, work):
    env = go_environment(work)
    module = pin["module"] + "@" + pin["version"]
    listing = subprocess.run(["go", "mod", "download", "-json", module], cwd=work, env=env,
                             capture_output=True, text=True, timeout=900)
    if listing.returncode:
        raise InstallError(f"{name}: module download failed")
    if json.loads(listing.stdout).get("Sum") != pin["sum"]:
        raise InstallError(f"{name}: module checksum differs from the lock")
    built = subprocess.run(["go", "install", pin["package"] + "@" + pin["version"]], cwd=work,
                           env=env | {"GOBIN": str(directory)}, timeout=1800)
    if built.returncode:
        raise InstallError(f"{name}: go install failed")
    # go install names the binary after the last path element that is not a
    # major-version suffix (github.com/zricethezav/gitleaks/v8 -> gitleaks).
    parts = pin["package"].split("/")
    last = parts[-2] if len(parts) > 1 and parts[-1][:1] == "v" and parts[-1][1:].isdigit() else parts[-1]
    produced = directory / last
    if produced.name != name:
        produced.replace(directory / name)


def install_release(name, pin, directory, work):
    entry = pin["files"].get(host_platform())
    if not entry:
        raise InstallError(f"{name}: no pinned file for {host_platform()}")
    # A pinned file may sit under a platform directory of its release.
    target = work / Path(entry["file"]).name
    digest = hashlib.sha256()
    with urllib.request.urlopen(pin["url"] + "/" + entry["file"], timeout=120) as response, target.open("wb") as out:  # nosec B310 -- fixed https URL from the lock
        size = 0
        while chunk := response.read(1 << 20):
            size += len(chunk)
            if size > MAX_DOWNLOAD:
                raise InstallError(f"{name}: download larger than expected")
            digest.update(chunk)
            out.write(chunk)
    if digest.hexdigest() != entry["sha256"]:
        raise InstallError(f"{name}: SHA-256 differs from the lock")
    if entry.get("member"):
        # A verified archive: extract exactly the one named regular file.
        with tarfile.open(target) as archive:
            member = archive.getmember(entry["member"])
            if not member.isfile():
                raise InstallError(f"{name}: archive member is not a regular file")
            extracted = work / (name + ".bin")
            with archive.extractfile(member) as source, extracted.open("wb") as out:
                shutil.copyfileobj(source, out)
        target = extracted
    target.chmod(0o755)
    shutil.move(str(target), directory / name)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--dir", type=Path, required=True)
    parser.add_argument("tools", nargs="+")
    args = parser.parse_args(argv)
    try:
        locked = pins()
        unknown = [t for t in args.tools if t not in locked]
        if unknown:
            raise InstallError("not in the lock: " + ", ".join(unknown))
        directory = args.dir.resolve()
        directory.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(prefix="ci-tools-") as temporary:
            work = Path(temporary)
            try:
                for name in args.tools:
                    pin = locked[name]
                    (install_go if pin["kind"] == "go" else install_release)(name, pin, directory, work)
                    print(f"installed {name} {pin['version']}")
            finally:
                # The module cache is read-only; make it removable.
                for path in work.rglob("*"):
                    if not path.is_symlink():
                        path.chmod(path.stat().st_mode | 0o200)
    except (InstallError, OSError, ValueError, KeyError, subprocess.TimeoutExpired) as error:
        print(f"install-ci-tools: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
