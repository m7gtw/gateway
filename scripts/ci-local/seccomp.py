#!/usr/bin/env python3
"""The isolated runner's seccomp profile: Docker's default, plus one narrow rule.

The Go tests run inside cmd/denynet, which puts each test command in a new
user and network namespace (the Go tests run without outbound
network). Docker's default profile allows clone() and unshare()
with a namespace flag only to a process holding CAP_SYS_ADMIN, and the
runner holds no capability, so under the default profile every Go round
would stop at "cannot create a user and network namespace". The old ci-local
answered with seccomp=unconfined; this profile is the default with exactly
one addition, for clone() and unshare():

    allowed when the flags ask for no namespace other than a user and a
    network one (CLONE_NEWNS, CLONE_NEWUTS, CLONE_NEWIPC, CLONE_NEWPID and
    CLONE_NEWCGROUP still refused)

Everything else the default refuses stays refused: mount, setns, clone3 with
namespace flags (the C library and Go fall back to clone), bpf, keyctl,
ptrace on other processes, and the rest.

    seccomp.py --check     the committed profile is the default plus the rule
    seccomp.py --write     regenerate it from the default at the pinned
                           version (needs the Go module proxy, verified by
                           the checksum database)

The default is moby's own (github.com/moby/profiles/seccomp, the profile
dockerd compiles in), pinned by version and by the SHA-256 of its
default.json. Standard library only.
"""
import argparse
import copy
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

HERE = Path(__file__).resolve().parent
PROFILE = HERE / "seccomp.json"
MODULE = "github.com/moby/profiles/seccomp"
VERSION = "v0.3.0"
# The module's checksum (go.sum h1:) and the SHA-256 of its default.json,
# canonical JSON (sorted keys, no spaces), so an edit anywhere in the
# default fails --check.
MODULE_SUM = "h1:1vJ94fIWXz206DLWq7ddPD6qLP82N7351JI/9iGy3IY="
DEFAULT_SHA256 = "a894b5730caa168d88da7fffe8ace974ad05fb84547e1766fa879d75d3ac6ba2"
MARK = "m7gtw isolated runner"
# Every namespace flag but CLONE_NEWUSER (0x10000000) and CLONE_NEWNET
# (0x40000000): CLONE_NEWNS, NEWCGROUP, NEWUTS, NEWIPC, NEWPID. A call
# passes when none of them is set.
OTHER_NAMESPACES = 0x2E020000


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"))


def digest(value):
    return hashlib.sha256(canonical(value).encode()).hexdigest()


def added_rules():
    rules = []
    for name in ("clone", "unshare"):
        rules.append({
            "names": [name],
            "action": "SCMP_ACT_ALLOW",
            "args": [{"index": 0, "value": OTHER_NAMESPACES, "valueTwo": 0, "op": "SCMP_CMP_MASKED_EQ"}],
            "comment": f"{MARK}: a user and a network namespace only (cmd/denynet); s390 orders clone's arguments differently",
            "excludes": {"arches": ["s390", "s390x"]},
        })
    return rules


def build(default):
    profile = copy.deepcopy(default)
    profile["syscalls"] = list(profile["syscalls"]) + added_rules()
    return profile


def without_ours(profile):
    """The profile with the rules this file adds taken out: the default."""
    rest = copy.deepcopy(profile)
    rest["syscalls"] = [rule for rule in rest["syscalls"] if not str(rule.get("comment", "")).startswith(MARK)]
    return rest


def problems(profile):
    """What makes the committed profile something other than the pinned
    default plus the narrow rule. Empty when it is exactly that."""
    found = []
    if profile.get("defaultAction") != "SCMP_ACT_ERRNO":
        found.append(f"defaultAction is {profile.get('defaultAction')!r}, not SCMP_ACT_ERRNO: an allow-list profile only")
    ours = [rule for rule in profile.get("syscalls", []) if str(rule.get("comment", "")).startswith(MARK)]
    if canonical(ours) != canonical(added_rules()):
        found.append("the added rules are not exactly the user-and-network-namespace rule of seccomp.py")
    if digest(without_ours(profile)) != DEFAULT_SHA256:
        found.append(f"the rest is not {MODULE}@{VERSION}'s default.json (SHA-256 {DEFAULT_SHA256[:12]}); "
                     "regenerate with scripts/ci-local/seccomp.py --write")
    return found


def fetch_default():
    with tempfile.TemporaryDirectory(prefix="seccomp-default-") as work:
        env = {k: v for k, v in os.environ.items() if k not in ("GOFLAGS", "GONOSUMDB", "GOPRIVATE", "GONOPROXY", "GOINSECURE")}
        env.update(GOENV="off", GOSUMDB="sum.golang.org", GOPROXY="https://proxy.golang.org", GOTOOLCHAIN="local",
                   GOMODCACHE=str(Path(work) / "mod"))
        listed = subprocess.run(["go", "mod", "download", "-json", f"{MODULE}@{VERSION}"], cwd=work, env=env,
                                capture_output=True, text=True, check=True)
        info = json.loads(listed.stdout)
        if info.get("Sum") != MODULE_SUM:
            raise SystemExit(f"{MODULE}@{VERSION}: checksum {info.get('Sum')} is not the pinned {MODULE_SUM}")
        default = json.loads(Path(info["Dir"], "default.json").read_text(encoding="utf-8"))
        subprocess.run(["chmod", "-R", "u+w", work], check=False)
    if digest(default) != DEFAULT_SHA256:
        raise SystemExit(f"{MODULE}@{VERSION} default.json has SHA-256 {digest(default)}, not the pinned {DEFAULT_SHA256}")
    return default


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    action = parser.add_mutually_exclusive_group(required=True)
    action.add_argument("--check", action="store_true")
    action.add_argument("--write", action="store_true")
    args = parser.parse_args(argv)
    if args.write:
        PROFILE.write_text(json.dumps(build(fetch_default()), indent=1) + "\n", encoding="utf-8")
        print(f"seccomp: {PROFILE} written from {MODULE}@{VERSION} plus the namespace rule")
        return 0
    found = problems(json.loads(PROFILE.read_text(encoding="utf-8")))
    for problem in found:
        print(f"seccomp: {problem}", file=sys.stderr)
    return 1 if found else 0


if __name__ == "__main__":
    sys.exit(main())
