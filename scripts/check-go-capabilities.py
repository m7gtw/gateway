#!/usr/bin/env python3
"""Fail when a Go dependency gains a capability nobody reviewed.

A dependency upgrade is reviewed for what it fixes. This check shows what
else it brought: a JSON library that starts opening sockets, a logger that
now runs a program. The pinned capslock reads the code of every dependency
package the gateway builds with and says which capabilities each module's
own code has (network, files, running programs, system calls, unsafe
pointers and so on). scripts/go-capabilities.lock.json records that list
together with the SHA-256 of go.mod and go.sum.

  trigger   only a change of go.mod or go.sum. While their digest equals the
            recorded one the check reads two files and ends: the modules
            compiled are the ones analysed when the record was written.
  verdict   with a different digest, capslock runs (offline, about 20 s) and
            every capability of JUDGED that a module has now and did not have
            in the record fails, a new module's included, unless
            scripts/go-capabilities-allow.txt accepts that module and
            capability with a reason. With nothing new, or everything new
            accepted, the record is still stale: --update writes it.
  update    --update analyses and writes the record, and refuses while a new
            capability has no reason. The diff of the record is the review.
  verify    --verify (full and release gates) analyses even when the digest
            matches and requires the record to equal the result.

Capabilities outside JUDGED (reflection, runtime internals, calls capslock
cannot follow) are recorded and never fail: nearly every module has them. A
capability is attributed to the module whose own code reaches the standard
library for it, not to every module that calls that one. The analysis is of
the Linux builds that ship (ARCHES: amd64 and arm64), each one analysed and
a module's capabilities the union of both, so the record never depends on
the machine that writes it: GOARCH was inherited once, and a record written
on an arm64 workstation missed what two modules' amd64 assembly does, which
the amd64 CI runner then reported as new.

Usage: check-go-capabilities.py [--root DIR] [--tools DIR] [--verify | --update]
"""
import argparse
import hashlib
import json
import os
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
RECORD = "scripts/go-capabilities.lock.json"
ALLOW = "scripts/go-capabilities-allow.txt"
TOOL = "capslock"
INPUTS = ("go.mod", "go.sum")
# The architectures of the Linux image and archives (the release candidate
# jobs of .github/workflows/pipeline.yml).
ARCHES = ("amd64", "arm64")
# The capabilities that fail when new. Names are capslock's, without the
# CAPABILITY_ prefix.
JUDGED = ("ARBITRARY_EXECUTION", "CGO", "EXEC", "FILES", "MODIFY_SYSTEM_STATE", "NETWORK", "OPERATING_SYSTEM",
          "READ_SYSTEM_STATE", "SYSTEM_CALLS", "UNSAFE_POINTER")
RECORDED_ONLY = ("REFLECT", "RUNTIME", "UNANALYZED")
KNOWN = set(JUDGED) | set(RECORDED_ONLY)
MODULE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._~/-]*$")
GO_LIST = "{{if and (not .Standard) .Module}}{{if not .Module.Main}}{{.ImportPath}} {{.Module.Path}} {{.Module.Version}}{{end}}{{end}}"


class Failure(Exception):
    pass


def inputs_digest(root):
    digest = hashlib.sha256()
    for name in INPUTS:
        try:
            data = (root / name).read_bytes()
        except OSError as error:
            raise Failure(f"{name}: unreadable ({error})") from None
        digest.update(name.encode() + b"\0" + str(len(data)).encode() + b"\0" + data)
    return digest.hexdigest()


def read_record(root):
    try:
        record = json.loads((root / RECORD).read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        raise Failure(f"{RECORD}: unreadable ({error}); run scripts/check-go-capabilities.py --update") from None
    if not isinstance(record, dict) or set(record) != {"schema", "comment", "inputs_sha256", "modules"} or record["schema"] != 1 \
            or not re.fullmatch(r"[a-f0-9]{64}", str(record["inputs_sha256"])) or not isinstance(record["modules"], dict):
        raise Failure(f"{RECORD}: not a schema 1 record (inputs_sha256, modules)")
    for module, entry in record["modules"].items():
        if not MODULE.match(module) or not isinstance(entry, dict) or set(entry) != {"version", "capabilities"} \
                or not isinstance(entry["version"], str) or not isinstance(entry["capabilities"], list) \
                or entry["capabilities"] != sorted(set(entry["capabilities"])) or set(entry["capabilities"]) - KNOWN:
            raise Failure(f"{RECORD}: {module} is not a module entry (version, sorted known capabilities)")
    return record


def read_allow(root):
    """{(module, capability): reason}; every line needs all three."""
    accepted = {}
    try:
        lines = (root / ALLOW).read_text(encoding="utf-8").splitlines()
    except OSError as error:
        raise Failure(f"{ALLOW}: unreadable ({error})") from None
    for number, raw in enumerate(lines, 1):
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        parts = line.split(None, 2)
        if len(parts) != 3 or not MODULE.match(parts[0]) or parts[1] not in JUDGED or len(parts[2]) < 20:
            raise Failure(f"{ALLOW}:{number}: expected '<module> <{'|'.join(JUDGED)}> <reason of 20 characters or more>'")
        if (parts[0], parts[1]) in accepted:
            raise Failure(f"{ALLOW}:{number}: {parts[0]} {parts[1]} is listed twice")
        accepted[(parts[0], parts[1])] = parts[2]
    return accepted


def analyse(root, tools):
    """{module: {"version", "capabilities"}} for every dependency module the build uses.

    Offline: the module cache must hold the dependencies, as any build needs.
    """
    binary = tools / TOOL
    if not binary.is_file():
        raise Failure(f"{binary}: not installed; run scripts/install-security-tools.sh")
    modules = {}
    for arch in ARCHES:
        for module, entry in analyse_arch(root, binary, arch).items():
            merged = modules.setdefault(module, {"version": entry["version"], "capabilities": set()})
            if merged["version"] != entry["version"]:
                raise Failure(f"{module} resolves to {merged['version']} and {entry['version']} on different architectures")
            merged["capabilities"] |= entry["capabilities"]
    return {module: {"version": entry["version"], "capabilities": sorted(entry["capabilities"])}
            for module, entry in sorted(modules.items())}


def analyse_arch(root, binary, arch):
    """{module: {"version", "capabilities" (a set)}} of the linux/<arch> build."""
    # The caller's Go environment (caches, GOPATH) with every setting that
    # decides what is analysed fixed here, the architecture included.
    env = {**os.environ, "GOFLAGS": "-mod=readonly", "GOPROXY": "off", "GOTOOLCHAIN": "local", "GOWORK": "off",
           "GOOS": "linux", "GOARCH": arch, "CGO_ENABLED": "0"}
    try:
        listed = subprocess.run(["go", "list", "-deps", "-f", GO_LIST, "./..."], cwd=root, env=env, capture_output=True,
                                text=True, timeout=600)
    except (OSError, subprocess.SubprocessError) as error:
        raise Failure(f"go list did not run ({error})") from None
    if listed.returncode != 0:
        raise Failure(f"go list failed (linux/{arch}): " + listed.stderr.strip()[-600:])
    packages = {}
    for line in listed.stdout.splitlines():
        parts = line.split()
        if len(parts) == 3:
            packages[parts[0]] = (parts[1], parts[2])
    modules = {module: {"version": version, "capabilities": set()} for module, version in packages.values()}
    if not packages:
        return {}
    try:
        result = subprocess.run([str(binary), "-goos", "linux", "-goarch", arch, "-packages", ",".join(sorted(packages)),
                                 "-output", "json", "-omit_paths", "-force_local_module"], cwd=root, env=env,
                                capture_output=True, text=True, timeout=1800)
    except (OSError, subprocess.SubprocessError) as error:
        raise Failure(f"capslock did not run ({error})") from None
    if result.returncode != 0:
        raise Failure(f"capslock gave no result for linux/{arch} (exit {result.returncode}): {result.stderr.strip()[-600:]}")
    try:
        report = json.loads(result.stdout)
        analysed = {info["path"] for info in report["packageInfo"]}
        for info in report.get("capabilityInfo", []):
            if info["capabilityType"] != "CAPABILITY_TYPE_DIRECT":
                continue
            name = info["capability"].removeprefix("CAPABILITY_")
            if name not in KNOWN:
                raise Failure(f"capslock reported a capability this check does not know ({name}); add it to JUDGED or RECORDED_ONLY")
            modules[packages[info["packageDir"]][0]]["capabilities"].add(name)
    except (ValueError, KeyError, TypeError) as error:
        raise Failure(f"capslock's report is malformed ({error})") from None
    missing = sorted(set(packages) - analysed)
    if missing:
        raise Failure(f"capslock did not analyse {len(missing)} package(s) of linux/{arch}, the first {missing[0]}: no verdict")
    return modules


def new_capabilities(recorded, current):
    """[(module, capability)] judged capabilities present now and not in the record."""
    found = []
    for module, entry in sorted(current.items()):
        before = set(recorded.get(module, {}).get("capabilities", []))
        found += [(module, name) for name in entry["capabilities"] if name in JUDGED and name not in before]
    return found


def judge(record, current, accepted):
    """Problems of an analysis against the record and the allow list."""
    fresh = new_capabilities(record["modules"], current)
    problems = []
    for module, name in fresh:
        if (module, name) not in accepted:
            version = current[module]["version"]
            was = record["modules"].get(module, {}).get("version")
            change = f"new module at {version}" if was is None else f"{was} -> {version}" if was != version else version
            problems.append(f"{module} ({change}) gains {name}; review why, then accept it with a reason in {ALLOW}")
    return problems


def stale_accepted(modules, accepted):
    return [f"{ALLOW}: {module} {name} is accepted but that module no longer has it; remove the line"
            for module, name in sorted(accepted) if name not in modules.get(module, {}).get("capabilities", [])]


def write_record(root, digest, modules):
    record = {"schema": 1,
              "comment": "Capabilities of each Go dependency module's own code (capslock, the union of the linux/amd64 and linux/arm64 builds), for scripts/check-go-capabilities.py. Written by its --update, never by hand.",
              "inputs_sha256": digest, "modules": modules}
    (root / RECORD).write_text(json.dumps(record, indent=1) + "\n", encoding="utf-8")


def check(root, tools, verify=False, update=False, analyse=analyse):
    digest = inputs_digest(root)
    accepted = read_allow(root)
    if update:
        current = analyse(root, tools)
        try:
            record = read_record(root)
        except Failure:
            # The first record: everything it finds is the reviewed start.
            record = {"modules": current}
        problems = judge(record, current, accepted) + stale_accepted(current, accepted)
        if problems:
            raise Failure("\n".join(problems) + f"\n{len(problems)} capability problem(s); {RECORD} not written")
        write_record(root, digest, current)
        print(f"{RECORD}: {len(current)} modules recorded; review its diff and commit it")
        return
    record = read_record(root)
    unchanged = record["inputs_sha256"] == digest
    if unchanged and not verify:
        problems = stale_accepted(record["modules"], accepted)
        if problems:
            raise Failure("\n".join(problems))
        print(f"Go dependency capabilities: go.mod and go.sum unchanged since the record of {len(record['modules'])} modules; nothing to analyse")
        return
    current = analyse(root, tools)
    problems = judge(record, current, accepted)
    if problems:
        raise Failure("\n".join(problems) + f"\n{len(problems)} new capability(ies) in Go dependencies")
    if not unchanged or current != record["modules"]:
        raise Failure(("go.mod or go.sum changed" if not unchanged else "the analysis differs from the record") +
                      f" and no dependency gained an unaccepted capability; record it with scripts/check-go-capabilities.py --update and commit {RECORD}")
    problems = stale_accepted(current, accepted)
    if problems:
        raise Failure("\n".join(problems))
    print(f"Go dependency capabilities: {len(current)} modules analysed, equal to the record")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--root", type=Path, default=ROOT)
    parser.add_argument("--tools", type=Path,
                        default=Path(os.environ.get("SECURITY_TOOLS") or Path.home() / ".cache/m7gtw-tooling/bin"))
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--verify", action="store_true", help="analyse even when go.mod and go.sum are unchanged")
    mode.add_argument("--update", action="store_true", help="analyse and write the record")
    args = parser.parse_args(argv)
    try:
        check(args.root.resolve(), args.tools.resolve(), args.verify, args.update)
    except Failure as failure:
        print(failure, file=sys.stderr)
        return 1
    return 0


def _self_test():
    import io
    import os
    from pathlib import Path
    import tempfile
    import unittest
    from contextlib import redirect_stderr, redirect_stdout

    TOOLS = Path(os.environ.get("SECURITY_TOOLS") or Path.home() / ".cache/m7gtw-tooling/bin")

    check = sys.modules[__name__]

    class RealAnalysis(unittest.TestCase):

        """The pinned capslock over a scratch module with a local dependency."""

        def setUp(self):
            if not (TOOLS / check.TOOL).is_file():
                self.fail(f"{TOOLS / check.TOOL}: not installed; run scripts/install-security-tools.sh")
            self.tmp = tempfile.TemporaryDirectory()
            self.root = Path(self.tmp.name).resolve()
            self.write("go.mod", "module app\n\ngo 1.24\n\nrequire example.test/dep v0.0.0\n\nreplace example.test/dep => ./dep\n")
            self.write("go.sum", "")
            self.write("main.go", 'package main\n\nimport "example.test/dep"\n\nfunc main() { println(dep.Title("x")) }\n')
            self.write("dep/go.mod", "module example.test/dep\n\ngo 1.24\n")
            self.write("dep/dep.go", 'package dep\n\nimport "strings"\n\nfunc Title(s string) string { return strings.ToUpper(s) }\n')
            self.write(check.ALLOW, "")

        def tearDown(self):
            self.tmp.cleanup()

        def write(self, rel, text):
            path = self.root / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(text)

        def run_main(self, *args):
            out, err = io.StringIO(), io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                status = check.main(["--root", str(self.root), "--tools", str(TOOLS), *args])
            return status, out.getvalue() + err.getvalue()

        def test_dependency_that_starts_running_a_program_is_caught(self):
            status, text = self.run_main("--update")
            self.assertEqual(status, 0, text)
            self.assertEqual(check.read_record(self.root)["modules"], {"example.test/dep": {"version": "v0.0.0", "capabilities": []}})
            self.assertEqual(self.run_main("--verify")[0], 0)
            # The "upgrade": the same function now runs a program and opens a socket.
            self.write("dep/dep.go", 'package dep\n\nimport (\n\t"net"\n\t"os/exec"\n\t"strings"\n)\n\n'
                                     'func Title(s string) string {\n\t_ = exec.Command("true").Run()\n'
                                     '\tif c, err := net.Dial("tcp", "127.0.0.1:9"); err == nil {\n\t\tc.Close()\n\t}\n'
                                     "\treturn strings.ToUpper(s)\n}\n")
            self.write("go.sum", "changed\n")
            status, text = self.run_main()
            self.assertEqual(status, 1, text)
            self.assertIn("example.test/dep (v0.0.0) gains EXEC", text)
            self.assertIn("example.test/dep (v0.0.0) gains NETWORK", text)
            status, text = self.run_main("--update")
            self.assertEqual(status, 1, text)
            self.write(check.ALLOW, "example.test/dep EXEC planted for the test, long enough reason\n"
                                    "example.test/dep NETWORK planted for the test, long enough reason\n")
            # exec.Command also reads and changes process state; whatever else is judged needs a reason too.
            status, text = self.run_main("--update")
            for extra in sorted(set(check.re.findall(r"gains ([A-Z_]+)", text))):
                with open(self.root / check.ALLOW, "a") as allow:
                    allow.write(f"example.test/dep {extra} planted for the test, long enough reason\n")
            status, text = self.run_main("--update")
            self.assertEqual(status, 0, text)
            self.assertEqual(self.run_main()[0], 0)

    suite = unittest.TestSuite([
        RealAnalysis('test_dependency_that_starts_running_a_program_is_caught'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
