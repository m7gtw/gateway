#!/usr/bin/env python3
"""Fail when a dependency is a known malicious package.

A vulnerability scan finds flaws in honest packages. It says nothing about a
package published to do harm: a typosquat, a hijacked release, a dependency
that turned hostile. Those are recorded, with no CVE, in the OpenSSF
malicious-packages repository (MAL-... records in the OSV format). This check
matches every Go module, npm package and Python package the repository locks against them.

  data      the records of one commit of the source repository, pinned in
            scripts/security-inputs.lock.json (snapshots.malicious_packages):
            the commit and the SHA-256 of each database built from it. Only
            the npm, Go and PyPI records are kept, reduced to what matching needs,
            so the same commit always gives the same bytes.
  matcher   the pinned osv-scanner (lock tool osvscanner), offline, reading
            only that database: no advisory other than a malicious package
            can come out of it, and nothing is sent anywhere.
  verdict   every lockfile must be read with at least one package, and a
            planted malicious package of each ecosystem (the lock's canaries)
            must be found on every run, so an unread database or lockfile is
            never a pass. A finding has no exception: remove the dependency,
            or refresh the snapshot when the source withdrew the record.

The gate never downloads. Two commands do, on purpose:

  --install   build the pinned snapshot next to the tools, verifying both
              digests (scripts/install-security-tools.sh runs it); a second
              run with the snapshot in place downloads nothing
  --refresh   move the pin to the source's current commit and install it;
              the lock change is a reviewed commit

With --release the snapshot must also be recent: its commit at most
MAX_AGE_DAYS older than the commit being released, compared by their dates,
never by the clock.

Usage: check-malicious-packages.py [--root DIR] [--tools DIR] [--release]
       check-malicious-packages.py --install | --refresh [--root DIR] [--tools DIR]
"""
import argparse
import hashlib
import http.client
import json
import os
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.request
import zipfile
from datetime import datetime
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
LOCK = "scripts/security-inputs.lock.json"
SOURCE = "https://github.com/ossf/malicious-packages"
ARCHIVE = "https://codeload.github.com/ossf/malicious-packages/tar.gz/{commit}"
HEAD = "https://api.github.com/repos/ossf/malicious-packages/commits/main"
# Directory names in the source repository and the ecosystem names of the
# OSV records and of the scanner's local database.
ECOSYSTEMS = {"npm": "npm", "go": "Go", "pypi": "PyPI"}
# The field prefix of each ecosystem in the lock.
PREFIX = {"npm": "npm", "Go": "go", "PyPI": "pypi"}
SNAPSHOT_DIR = "malicious-packages"
DATABASE_DIR = "osv-scalibr"
SCANNER = "osvscanner"
MAX_AGE_DAYS = 14
# Every lockfile below the root is scanned, apart from installed or generated
# trees. The first two must exist: without them nothing was checked.
SKIP_DIRS = {".git", "node_modules", "dist", "dist-hosted", "test-results", ".venv", "docs-internal"}
REQUIRED = ("go.mod", "web/package-lock.json")
PIN_ORDER = ("source", "commit", "committed", *(f"{prefix}_{field}" for field in ("sha256", "records", "canary")
                                                 for prefix in PREFIX.values()))
PIN_FIELDS = set(PIN_ORDER)
COMMIT = re.compile(r"^[a-f0-9]{40}$")
SHA256 = re.compile(r"^[a-f0-9]{64}$")
CANARY = re.compile(r"^(?P<name>[^@\s][^\s]*)@(?P<version>[0-9][0-9A-Za-z.+-]*)#(?P<id>MAL-[0-9]{4}-[0-9]+)$")
SCANNED = re.compile(r"^Scanned (?P<path>.+) file and found (?P<count>[0-9]+) packages?$", re.M)


class Failure(Exception):
    pass


def read_pin(root):
    try:
        lock = json.loads((root / LOCK).read_text(encoding="utf-8"))
        pin = lock["snapshots"]["malicious_packages"]
    except (OSError, ValueError, KeyError, TypeError) as error:
        raise Failure(f"{LOCK}: no snapshots.malicious_packages pin ({error})") from None
    problems = pin_problems(pin)
    if problems:
        raise Failure(f"{LOCK}: " + "; ".join(problems))
    return pin


def pin_problems(pin):
    """What is wrong with the snapshot pin; scripts/check-security-inputs.py reports the same."""
    if not isinstance(pin, dict) or set(pin) != PIN_FIELDS:
        return ["snapshots.malicious_packages has exactly " + ", ".join(sorted(PIN_FIELDS))]
    problems = []
    if pin["source"] != SOURCE:
        problems.append(f"malicious_packages source must be {SOURCE}")
    if not COMMIT.match(str(pin["commit"])):
        problems.append("malicious_packages commit is not a full commit SHA")
    try:
        datetime.fromisoformat(str(pin["committed"]))
    except ValueError:
        problems.append("malicious_packages committed is not an ISO 8601 time")
    for field in (f"{prefix}_sha256" for prefix in PREFIX.values()):
        if not SHA256.match(str(pin[field])):
            problems.append(f"malicious_packages {field} is not a lowercase hex SHA-256")
    for field in (f"{prefix}_records" for prefix in PREFIX.values()):
        if not isinstance(pin[field], int) or isinstance(pin[field], bool) or pin[field] < 1:
            problems.append(f"malicious_packages {field} must be a positive count")
    for field in (f"{prefix}_canary" for prefix in PREFIX.values()):
        if not CANARY.match(str(pin[field])):
            problems.append(f"malicious_packages {field} is not name@version#MAL-id")
    return problems


def sha256(path):
    digest = hashlib.sha256()
    with open(path, "rb") as handle:
        for block in iter(lambda: handle.read(1 << 20), b""):
            digest.update(block)
    return digest.hexdigest()


def reduce_record(record):
    """One OSV record cut down to what matching needs, per kept ecosystem."""
    if record.get("withdrawn"):
        return {}
    kept = {}
    for affected in record.get("affected") or []:
        package = affected.get("package") or {}
        ecosystem = package.get("ecosystem")
        if ecosystem not in ECOSYSTEMS.values() or not package.get("name"):
            continue
        entry = {"package": {"ecosystem": ecosystem, "name": package["name"]}}
        if affected.get("versions"):
            entry["versions"] = sorted(str(v) for v in affected["versions"])
        if affected.get("ranges"):
            entry["ranges"] = [{"type": r["type"], "events": r["events"]} for r in affected["ranges"]]
        if "versions" not in entry and "ranges" not in entry:
            # A record that names a package without saying which versions is
            # read as every version: never dropped.
            entry["ranges"] = [{"type": "SEMVER", "events": [{"introduced": "0"}]}]
        kept.setdefault(ecosystem, []).append(entry)
    return {ecosystem: {"id": record["id"], "modified": record.get("modified", "1970-01-01T00:00:00Z"),
                        "affected": entries} for ecosystem, entries in kept.items()}


def derive(archive, out):
    """Build the databases from the source archive; returns records and canary per ecosystem.

    Deterministic: records sorted by id, stored uncompressed with a fixed
    timestamp, JSON with sorted keys, so the pinned commit gives the pinned
    bytes on any machine.
    """
    records = {name: {} for name in ECOSYSTEMS.values()}
    with tarfile.open(archive, "r:gz") as tar:
        for member in tar:
            parts = member.name.split("/")
            if not member.isfile() or len(parts) < 5 or parts[1:3] != ["osv", "malicious"] \
                    or parts[3] not in ECOSYSTEMS or not member.name.endswith(".json"):
                continue
            try:
                record = json.load(tar.extractfile(member))
                for ecosystem, reduced in reduce_record(record).items():
                    records[ecosystem][reduced["id"]] = reduced
            except (ValueError, KeyError, TypeError, AttributeError) as error:
                raise Failure(f"{member.name}: not an OSV record ({error})") from None
    result = {}
    for ecosystem, found in records.items():
        if not found:
            raise Failure(f"the source archive has no {ecosystem} record: not the malicious-packages repository")
        path = out / DATABASE_DIR / ecosystem / "all.zip"
        path.parent.mkdir(parents=True, exist_ok=True)
        with zipfile.ZipFile(path, "w", zipfile.ZIP_STORED) as archive_out:
            for identifier in sorted(found):
                archive_out.writestr(zipfile.ZipInfo(identifier + ".json", (1980, 1, 1, 0, 0, 0)),
                                     json.dumps(found[identifier], sort_keys=True, separators=(",", ":")))
        result[ecosystem] = {"records": len(found), "sha256": sha256(path), "canary": canary(found)}
    return result


def canary(records):
    """The first record, by id, that names one package affected from a plain version on."""
    for identifier in sorted(records):
        affected = records[identifier]["affected"]
        if len(affected) != 1 or "versions" in affected[0] or len(affected[0].get("ranges", [])) != 1:
            continue
        events = affected[0]["ranges"][0]["events"]
        name = affected[0]["package"]["name"]
        if len(events) != 1 or "introduced" not in events[0] or not re.match(r"^[a-z0-9][a-z0-9._/-]*$", name):
            continue
        introduced = events[0]["introduced"]
        version = "1.0.0" if introduced == "0" else introduced
        if re.match(r"^[0-9]+\.[0-9]+\.[0-9]+$", version) and (affected[0]["package"]["ecosystem"] != "Go"
                                                              or version.split(".")[0] in ("0", "1")):
            return f"{name}@{version}#{identifier}"
    raise Failure("no record usable as a canary")


def download(url, dest):
    request = urllib.request.Request(url, headers={"User-Agent": "security-gate"})
    with urllib.request.urlopen(request, timeout=300) as response, open(dest, "wb") as out:
        shutil.copyfileobj(response, out)


def installed(tools, pin):
    """The snapshot next to the tools is the pinned one, byte for byte."""
    base = tools / SNAPSHOT_DIR / DATABASE_DIR
    for ecosystem, prefix in PREFIX.items():
        field = f"{prefix}_sha256"
        path = base / ecosystem / "all.zip"
        if not path.is_file():
            return f"{path}: not installed"
        if sha256(path) != pin[field]:
            return f"{path}: differs from the pinned snapshot"
    return None


def fetch(commit, work):
    archive = work / "source.tar.gz"
    download(ARCHIVE.format(commit=commit), archive)
    with tarfile.open(archive, "r:gz") as tar:
        first = tar.next()
    if first is None or first.name.split("/")[0] != "malicious-packages-" + commit:
        raise Failure("the downloaded archive is not the requested commit")
    return derive(archive, work / "snapshot")


def place(work, tools):
    target = tools / SNAPSHOT_DIR
    tools.mkdir(parents=True, exist_ok=True)
    if target.exists():
        shutil.rmtree(target)
    os.replace(work / "snapshot", target)


def install(root, tools):
    pin = read_pin(root)
    if installed(tools, pin) is None:
        print(f"malicious-packages snapshot {pin['commit'][:12]} already installed: nothing downloaded")
        return
    with tempfile.TemporaryDirectory(dir=tools.parent if tools.parent.is_dir() else None) as tmp:
        built = fetch(pin["commit"], Path(tmp))
        for ecosystem, prefix in PREFIX.items():
            if built[ecosystem]["sha256"] != pin[f"{prefix}_sha256"]:
                raise Failure(f"the {ecosystem} database built from {pin['commit']} is not the pinned one")
        place(Path(tmp), tools)
    print(f"malicious-packages snapshot {pin['commit'][:12]} installed: {counts(pin)}")


def refresh(root, tools):
    request = urllib.request.Request(HEAD, headers={"User-Agent": "security-gate", "Accept": "application/vnd.github+json"})
    with urllib.request.urlopen(request, timeout=60) as response:
        head = json.load(response)
    commit, committed = head["sha"], head["commit"]["committer"]["date"]
    if not COMMIT.match(commit):
        raise Failure("the source did not answer with a commit")
    with tempfile.TemporaryDirectory(dir=tools.parent if tools.parent.is_dir() else None) as tmp:
        built = fetch(commit, Path(tmp))
        pin = {"source": SOURCE, "commit": commit, "committed": committed}
        for ecosystem, prefix in PREFIX.items():
            for field in ("sha256", "records", "canary"):
                pin[f"{prefix}_{field}"] = built[ecosystem][field]
        write_pin(root, pin)
        place(Path(tmp), tools)
    print(f"malicious-packages pinned at {commit[:12]} ({committed}): {counts(pin)}; review and commit {LOCK}")


def write_pin(root, pin):
    """Replace only the pin's block, keeping the rest of the lock as written."""
    path = root / LOCK
    text = path.read_text(encoding="utf-8")
    order = PIN_ORDER
    block = '"malicious_packages": {\n' + ",\n".join(
        f"      {json.dumps(key)}: {json.dumps(pin[key])}" for key in order) + "\n    }"
    new, count = re.subn(r'"malicious_packages": \{[^}]*\}', lambda _: block, text)
    if count != 1:
        raise Failure(f"{LOCK}: no snapshots.malicious_packages block to update")
    json.loads(new)
    path.write_text(new, encoding="utf-8")


def counts(pin):
    return ", ".join(f"{pin[prefix + '_records']} {ecosystem}" for ecosystem, prefix in PREFIX.items()) + " records"


def python_lock(name):
    """A pip requirements file by its name: requirements*.txt or *requirements*.lock."""
    return ("requirements" in name and name.endswith(".lock")) or (name.startswith("requirements") and name.endswith(".txt"))


def git_ignored(root):
    """The paths Git ignores under root (ignored directories end with a slash), or none outside a repository.

    Ignored folders can hold other projects' trees copied for local research:
    they are never built, installed or exported, so their manifests are not this repository's dependencies."""
    try:
        out = subprocess.run(["git", "-C", str(root), "ls-files", "--others", "--ignored", "--exclude-standard",
                              "--directory", "-z"], capture_output=True, check=True).stdout
    except (OSError, subprocess.CalledProcessError):
        return set()
    return {entry.decode().rstrip("/") for entry in out.split(b"\0") if entry}


def lockfiles(root):
    """Every go.mod, package-lock.json and pip requirements lock, and each package.json that has no lockfile."""
    found, bare = [], []
    ignored = git_ignored(root)
    for dirpath, dirnames, filenames in os.walk(root):
        rel = Path(dirpath).relative_to(root)
        dirnames[:] = sorted(d for d in dirnames if d not in SKIP_DIRS and (rel / d).as_posix() not in ignored)
        for name in sorted(filenames):
            if (rel / name).as_posix() in ignored:
                continue
            path = Path(dirpath) / name
            if name in ("go.mod", "package-lock.json") or python_lock(name):
                found.append(path)
            elif name == "package.json" and "package-lock.json" not in filenames:
                bare.append(path)
    for rel in REQUIRED:
        if root / rel not in found:
            raise Failure(f"{rel}: missing; nothing to check is never a pass")
    return found, bare


def synthetic_lock(manifest, dest):
    """A lockfile for a package.json that has none: its dependencies at their exact versions.

    Returns False when it declares no dependency. A range or tag is refused:
    without a lockfile only an exact version says what would be installed.
    """
    try:
        data = json.loads(manifest.read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        raise Failure(f"{manifest}: unreadable ({error})") from None
    packages = {"": {"name": "manifest", "version": "0.0.0"}}
    for section in ("dependencies", "devDependencies", "optionalDependencies", "peerDependencies"):
        for name, version in (data.get(section) or {}).items():
            if not re.match(r"^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$", str(version)):
                raise Failure(f"{manifest}: {name} {version!r} is not an exact version and there is no lockfile")
            packages["node_modules/" + name] = {"version": version}
    if len(packages) == 1:
        return False
    dest.parent.mkdir(parents=True)
    dest.write_text(json.dumps({"name": "manifest", "version": "0.0.0", "lockfileVersion": 3,
                                "requires": True, "packages": packages}), encoding="utf-8")
    return True


def plant(work, pin):
    """The canaries: one lockfile per ecosystem naming a package the snapshot lists."""
    npm, go = CANARY.match(pin["npm_canary"]), CANARY.match(pin["go_canary"])
    (work / "canary-npm").mkdir()
    (work / "canary-go").mkdir()
    npm_lock, go_mod = work / "canary-npm/package-lock.json", work / "canary-go/go.mod"
    npm_lock.write_text(json.dumps({"name": "canary", "version": "0.0.0", "lockfileVersion": 3, "requires": True,
                                    "packages": {"": {"name": "canary", "version": "0.0.0"},
                                                 "node_modules/" + npm["name"]: {"version": npm["version"]}}}),
                        encoding="utf-8")
    go_mod.write_text(f"module canary\n\ngo 1.24\n\nrequire {go['name']} v{go['version']}\n", encoding="utf-8")
    pypi = CANARY.match(pin["pypi_canary"])
    (work / "canary-pypi").mkdir()
    requirements = work / "canary-pypi/requirements.txt"
    requirements.write_text(f"{pypi['name']}=={pypi['version']}\n", encoding="utf-8")
    return {npm_lock: npm["id"], go_mod: go["id"], requirements: pypi["id"]}


def scan(tools, files, work):
    """Run the pinned scanner offline; returns {lockfile: [(package, version, ids)]}.

    Exit 0 is clean and 1 is findings; anything else is no verdict. Every
    file must be reported as read with at least one package. An empty
    --config stops an osv-scanner.toml beside a lockfile from ignoring a
    finding.
    """
    config = work / "empty-config.toml"
    config.write_text("", encoding="utf-8")
    home = work / "home"
    home.mkdir(exist_ok=True)
    command = [str(tools / SCANNER), "scan", "source", "--offline", "--offline-vulnerabilities",
               "--local-db-path", str(tools / SNAPSHOT_DIR), "--config", str(config),
               "--no-call-analysis=all", "--format", "json"]
    for path in files:
        command += ["--lockfile", str(path)]
    env = {"PATH": "/usr/bin:/bin", "HOME": str(home), "TMPDIR": str(work), "NO_COLOR": "1"}
    try:
        result = subprocess.run(command, capture_output=True, text=True, timeout=600, env=env, cwd=work)
    except (OSError, subprocess.SubprocessError) as error:
        raise Failure(f"the scanner did not run ({error})") from None
    if result.returncode not in (0, 1):
        raise Failure(f"the scanner gave no verdict (exit {result.returncode}): {result.stderr.strip()[-600:]}")
    read = {match["path"]: int(match["count"]) for match in SCANNED.finditer(result.stderr)}
    for path in files:
        if read.get(str(path), 0) < 1:
            raise Failure(f"{path}: the scanner read no package from it")
    for ecosystem in ECOSYSTEMS.values():
        if f"Loaded {ecosystem} local db from {tools / SNAPSHOT_DIR / DATABASE_DIR / ecosystem / 'all.zip'}" not in result.stderr:
            raise Failure(f"the scanner did not load the pinned {ecosystem} database")
    try:
        report = json.loads(result.stdout)
        findings = {}
        for entry in report["results"]:
            for package in entry["packages"]:
                ids = sorted(v["id"] for v in package.get("vulnerabilities", []))
                if ids:
                    findings.setdefault(entry["source"]["path"], []).append(
                        (package["package"]["name"], package["package"]["version"], ids))
    except (ValueError, KeyError, TypeError) as error:
        raise Failure(f"the scanner's report is malformed ({error})") from None
    if bool(findings) != (result.returncode == 1):
        raise Failure("the scanner's exit status disagrees with its report")
    return findings


def release_age(root, pin):
    try:
        head = subprocess.run(["git", "-C", str(root), "log", "-1", "--format=%cI"], capture_output=True,
                              text=True, timeout=60, check=True).stdout.strip()
        age = datetime.fromisoformat(head) - datetime.fromisoformat(pin["committed"])
    except (OSError, subprocess.SubprocessError, ValueError) as error:
        raise Failure(f"could not date the commit being released ({error})") from None
    if age.total_seconds() > MAX_AGE_DAYS * 86400:
        raise Failure(f"the malicious-packages snapshot is {age.days} days older than this commit "
                      f"(limit {MAX_AGE_DAYS}); run scripts/check-malicious-packages.py --refresh and commit the lock")


def check(root, tools, release=False):
    pin = read_pin(root)
    if release:
        release_age(root, pin)
    if not (tools / SCANNER).is_file():
        raise Failure(f"{tools / SCANNER}: not installed; run scripts/install-security-tools.sh")
    problem = installed(tools, pin)
    if problem:
        raise Failure(problem + "; run scripts/install-security-tools.sh")
    found, bare = lockfiles(root)
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp).resolve()
        origin = {}
        for index, path in enumerate(found):
            if python_lock(path.name) and path.name != "requirements.txt":
                # The scanner knows a requirements file by its name.
                copy = work / f"python-{index}" / "requirements.txt"
                copy.parent.mkdir()
                shutil.copyfile(path, copy)
                origin[copy] = path
            else:
                origin[path] = path
        for index, manifest in enumerate(bare):
            lock = work / f"manifest-{index}" / "package-lock.json"
            if synthetic_lock(manifest, lock):
                origin[lock] = manifest
        canaries = plant(work, pin)
        findings = scan(tools, [*origin, *canaries], work)
    for path, identifier in canaries.items():
        if identifier not in {i for _, _, ids in findings.pop(str(path), []) for i in ids}:
            raise Failure(f"the planted malicious package {identifier} was not found: the check is not working")
    names = {str(path): str(source.relative_to(root)) for path, source in origin.items()}
    lines = [f"{names.get(path, path)}: {name} {version} is a known malicious package ({', '.join(ids)}; "
             f"https://osv.dev/vulnerability/{ids[0]})"
             for path, packages in sorted(findings.items()) for name, version, ids in packages]
    if lines:
        raise Failure("\n".join(lines) + f"\n{len(lines)} malicious package(s): remove the dependency")
    print(f"no known malicious package in {len(origin)} lockfile(s) "
          f"(snapshot {pin['commit'][:12]}, {counts(pin)}, canaries found)")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--root", type=Path, default=ROOT)
    parser.add_argument("--tools", type=Path,
                        default=Path(os.environ.get("SECURITY_TOOLS") or Path.home() / ".cache/m7gtw-tooling/bin"))
    parser.add_argument("--release", action="store_true", help="also require a recent snapshot")
    action = parser.add_mutually_exclusive_group()
    action.add_argument("--install", action="store_true", help="build the pinned snapshot (network)")
    action.add_argument("--refresh", action="store_true", help="pin and install the source's current commit (network)")
    args = parser.parse_args(argv)
    root, tools = args.root.resolve(), args.tools.resolve()
    try:
        if args.install:
            install(root, tools)
        elif args.refresh:
            refresh(root, tools)
        else:
            check(root, tools, args.release)
    except Failure as failure:
        print(failure, file=sys.stderr)
        return 1
    except (OSError, http.client.HTTPException, tarfile.TarError, zipfile.BadZipFile) as error:
        # A failed download or a damaged archive: never a pass, never a trace.
        print(f"malicious-packages: {type(error).__name__}: {error}", file=sys.stderr)
        return 1
    return 0


def _self_test():
    import io
    import json
    import os
    from pathlib import Path
    import stat
    import sys
    import tarfile
    import tempfile
    import unittest
    from contextlib import redirect_stderr, redirect_stdout

    TOOLS = Path(os.environ.get("SECURITY_TOOLS") or Path.home() / ".cache/m7gtw-tooling/bin")

    check = sys.modules[__name__]

    COMMIT = "0123456789abcdef0123456789abcdef01234567"

    def record(identifier, ecosystem, name, *, introduced="0", fixed=None, versions=None, withdrawn=False):
        events = [{"introduced": introduced}] + ([{"fixed": fixed}] if fixed else [])
        affected = {"package": {"ecosystem": ecosystem, "name": name}}
        if versions:
            affected["versions"] = versions
        else:
            affected["ranges"] = [{"type": "SEMVER", "events": events}]
        out = {"id": identifier, "modified": "2026-01-01T00:00:00Z", "summary": "planted", "affected": [affected],
               "details": "x" * 200}
        if withdrawn:
            out["withdrawn"] = "2026-02-01T00:00:00Z"
        return out

    RECORDS = (
        ("npm", record("MAL-2020-1", "npm", "aaa-canary")),
        ("npm", record("MAL-2020-2", "npm", "left-padz")),
        ("npm", record("MAL-2020-3", "npm", "hijacked", introduced="2.0.0", fixed="2.0.2")),
        ("npm", record("MAL-2020-4", "npm", "listed", versions=["3.1.4"])),
        ("npm", record("MAL-2020-5", "npm", "forgiven", withdrawn=True)),
        ("go", record("MAL-2020-6", "Go", "example.test/evil")),
        ("pypi", record("MAL-2020-7", "PyPI", "requestz")),
        ("nuget", record("MAL-2020-10", "NuGet", "left-padz")),
    )

    def source_archive(path, records=RECORDS, commit=COMMIT):
        with tarfile.open(path, "w:gz") as tar:
            for directory, rec in records:
                data = json.dumps(rec).encode()
                name = rec["affected"][0]["package"]["name"]
                info = tarfile.TarInfo(f"malicious-packages-{commit}/osv/malicious/{directory}/{name}/{rec.get('id', 'MAL-0')}.json")
                info.size = len(data)
                tar.addfile(info, io.BytesIO(data))
            # Outside osv/malicious: never read.
            data = json.dumps(record("MAL-2020-8", "npm", "elsewhere")).encode()
            info = tarfile.TarInfo(f"malicious-packages-{commit}/osv/withdrawn/npm/elsewhere/MAL-2020-8.json")
            info.size = len(data)
            tar.addfile(info, io.BytesIO(data))

    def npm_lock(packages):
        return json.dumps({"name": "app", "version": "1.0.0", "lockfileVersion": 3, "requires": True,
                           "packages": {"": {"name": "app", "version": "1.0.0"},
                                        **{"node_modules/" + n: {"version": v} for n, v in packages.items()}}})

    class Scan(unittest.TestCase):

        """The real pinned scanner against a small snapshot in a scratch tree."""

        def setUp(self):
            if not (TOOLS / check.SCANNER).is_file():
                self.fail(f"{TOOLS / check.SCANNER}: not installed; run scripts/install-security-tools.sh")
            self.tmp = tempfile.TemporaryDirectory()
            self.dir = Path(self.tmp.name).resolve()
            self.root, self.tools = self.dir / "root", self.dir / "tools"
            self.tools.mkdir()
            os.symlink(TOOLS / check.SCANNER, self.tools / check.SCANNER)
            source_archive(self.dir / "source.tar.gz")
            built = check.derive(self.dir / "source.tar.gz", self.tools / check.SNAPSHOT_DIR)
            self.pin = {"source": check.SOURCE, "commit": COMMIT, "committed": "2026-01-10T00:00:00+00:00"}
            for ecosystem, prefix in check.PREFIX.items():
                for field in ("sha256", "records", "canary"):
                    self.pin[f"{prefix}_{field}"] = built[ecosystem][field]
            self.write("scripts/security-inputs.lock.json", json.dumps({"snapshots": {"malicious_packages": self.pin}}))
            self.write("go.mod", "module app\n\ngo 1.24\n\nrequire example.test/good v1.2.3\n")
            self.write("web/package-lock.json", npm_lock({"left-pad": "1.3.0", "hijacked": "1.9.9", "listed": "3.1.3", "forgiven": "1.0.0"}))

        def tearDown(self):
            self.tmp.cleanup()

        def write(self, rel, text):
            path = self.root / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text)

        def run_check(self, *args):
            out, err = io.StringIO(), io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                status = check.main(["--root", str(self.root), "--tools", str(self.tools), *args])
            return status, out.getvalue() + err.getvalue()

        def assert_fails(self, message, *args):
            status, text = self.run_check(*args)
            self.assertEqual(status, 1, text)
            self.assertIn(message, text)
            return text

        def test_clean_tree_passes_and_says_what_it_read(self):
            status, text = self.run_check()
            self.assertEqual(status, 0, text)
            self.assertIn("no known malicious package in 2 lockfile(s)", text)
            self.assertIn("canaries found", text)

        def test_planted_npm_package_fails_with_its_record_and_lockfile(self):
            self.write("docs-site/package-lock.json", npm_lock({"left-padz": "0.0.7", "left-pad": "1.3.0"}))
            text = self.assert_fails("docs-site/package-lock.json: left-padz 0.0.7 is a known malicious package (MAL-2020-2")
            self.assertIn("1 malicious package(s)", text)
            self.assertNotIn("left-pad 1.3.0", text)

        def test_planted_python_package_fails_in_a_requirements_lock(self):
            self.write("scripts/sdk-requirements.lock", "# pinned\nrequests==2.32.0 \\\n    --hash=sha256:" + "a" * 64 + "\nrequestz==0.9.1 \\\n    --hash=sha256:" + "b" * 64 + "\n")
            text = self.assert_fails("scripts/sdk-requirements.lock: requestz 0.9.1 is a known malicious package (MAL-2020-7")
            self.assertNotIn("requests 2.32.0", text)
            self.write("scripts/sdk-requirements.lock", "requests==2.32.0\n")
            self.write("tools/requirements.txt", "requestz==3.0.0\n")
            self.assert_fails("tools/requirements.txt: requestz 3.0.0 is a known malicious package")
            (self.root / "tools/requirements.txt").unlink()
            status, text = self.run_check()
            self.assertEqual(status, 0, text)
            self.assertIn("3 lockfile(s)", text)

        def test_planted_go_module_fails(self):
            self.write("clients/go/go.mod", "module client\n\ngo 1.24\n\nrequire example.test/evil v0.4.0 // indirect\n")
            self.assert_fails("clients/go/go.mod: example.test/evil 0.4.0 is a known malicious package (MAL-2020-6")

        def test_hijacked_release_fails_only_in_its_versions(self):
            for version, malicious in (("1.9.9", False), ("2.0.0", True), ("2.0.1", True), ("2.0.2", False)):
                self.write("web/package-lock.json", npm_lock({"hijacked": version}))
                status, text = self.run_check()
                self.assertEqual(status, 1 if malicious else 0, version + text)
            self.write("web/package-lock.json", npm_lock({"listed": "3.1.4"}))
            self.assert_fails("listed 3.1.4 is a known malicious package (MAL-2020-4")

        def test_missing_required_lockfile_or_unread_lockfile_is_never_a_pass(self):
            self.write("site/landing/package-lock.json", npm_lock({}))
            self.assert_fails("site/landing/package-lock.json: the scanner read no package from it")
            (self.root / "site/landing/package-lock.json").unlink()
            (self.root / "web/package-lock.json").unlink()
            self.assert_fails("web/package-lock.json: missing; nothing to check is never a pass")

        def test_damaged_missing_or_other_snapshot_and_missing_scanner_fail(self):
            database = self.tools / check.SNAPSHOT_DIR / check.DATABASE_DIR / "npm/all.zip"
            data = database.read_bytes()
            database.write_bytes(data.replace(b"left-padz", b"left-pady"))
            self.assert_fails("differs from the pinned snapshot; run scripts/install-security-tools.sh")
            database.unlink()
            self.assert_fails("not installed; run scripts/install-security-tools.sh")
            database.write_bytes(data)
            self.assertEqual(self.run_check()[0], 0)
            (self.tools / check.SCANNER).unlink()
            self.assert_fails("osvscanner: not installed")

        def fake_scanner(self, body):
            scanner = self.tools / check.SCANNER
            scanner.unlink()
            scanner.write_text("#!/bin/sh\n" + body)
            scanner.chmod(scanner.stat().st_mode | stat.S_IXUSR)

        def test_scanner_that_finds_nothing_at_all_or_gives_no_verdict_fails(self):
            # Reads every file, loads both databases, reports no finding: only the
            # canaries tell this from a clean tree.
            self.fake_scanner('db=; while [ $# -gt 0 ]; do case "$1" in --local-db-path) db=$2; shift ;; '
                              '--lockfile) echo "Scanned $2 file and found 3 packages" >&2; shift ;; esac; shift; done\n'
                              'echo "Loaded npm local db from $db/osv-scalibr/npm/all.zip" >&2\n'
                              'echo "Loaded Go local db from $db/osv-scalibr/Go/all.zip" >&2\n'
                              'echo "Loaded PyPI local db from $db/osv-scalibr/PyPI/all.zip" >&2\n'
                              'echo \'{"results": []}\'\n')
            self.assert_fails("the planted malicious package MAL-2020-1 was not found: the check is not working")
            self.fake_scanner('echo \'{"results": []}\'\n')
            self.assert_fails("the scanner read no package from it")
            self.fake_scanner("echo boom >&2; exit 127\n")
            self.assert_fails("the scanner gave no verdict (exit 127): boom")
            self.fake_scanner("echo not-json; exit 1\n")
            self.assert_fails("the scanner read no package")

    suite = unittest.TestSuite([
        Scan('test_clean_tree_passes_and_says_what_it_read'),
        Scan('test_damaged_missing_or_other_snapshot_and_missing_scanner_fail'),
        Scan('test_hijacked_release_fails_only_in_its_versions'),
        Scan('test_missing_required_lockfile_or_unread_lockfile_is_never_a_pass'),
        Scan('test_planted_go_module_fails'),
        Scan('test_planted_npm_package_fails_with_its_record_and_lockfile'),
        Scan('test_planted_python_package_fails_in_a_requirements_lock'),
        Scan('test_scanner_that_finds_nothing_at_all_or_gives_no_verdict_fails'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
