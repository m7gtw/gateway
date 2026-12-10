#!/usr/bin/env python3
"""Run every Go package, splitting the large gateway suite into bounded groups."""

import argparse
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import tempfile

import deny_network

ROOT = Path(__file__).resolve().parent.parent
GATEWAY = "github.com/m7gtw/gateway/internal/gateway"
# Recorded durations that balance the CI shards (select_shard): seconds per
# package and per gateway group, from a release gate's race round. Only the
# balance depends on them, never what runs; refresh them when a shard runs
# much longer than the others.
TIMES = ROOT / "scripts/go-test-times.json"
GROUP_SIZE = 64
RUNNABLE = "^(Test|Example|Fuzz)"
# Opt-in coverage profiles: the CI push workflow sets it; the gate
# itself never does, so a local run is unchanged.
COVERAGE_ENV = "GATEWAY_GO_COVERAGE_DIR"
PACKAGE = re.compile(r"[A-Za-z0-9][A-Za-z0-9._~/-]*")


class InventoryError(Exception):
    pass


def checked_output(command):
    result = subprocess.run(command, cwd=ROOT, text=True, capture_output=True)
    if result.returncode:
        raise InventoryError("Go inventory command failed")
    return result.stdout


def plan(flags, only=None):
    """The whole plan, or with only (a set of import paths, from the
    changed gate's selection) the part of it those packages make."""
    packages = checked_output(["go", "list", *[f for f in flags if f == "-race"], "./..."]).splitlines()
    if (not packages or len(set(packages)) != len(packages)
            or any(not PACKAGE.fullmatch(p) or any(part in {"", ".", ".."} for part in p.split("/"))
                   for p in packages) or GATEWAY not in packages):
        raise InventoryError("invalid, duplicate or incomplete Go package inventory")
    if only is not None:
        unknown = sorted(set(only) - set(packages))
        if unknown:
            raise InventoryError("the selection names packages outside the inventory: " + ", ".join(unknown))
        if not only:
            raise InventoryError("the selection names no package")
        if GATEWAY not in only:
            return {"gateway_package": GATEWAY, "other_packages": sorted(only), "groups": []}
        packages = [p for p in packages if p in only]
    lines = checked_output(["go", "test", *flags, "-list", RUNNABLE, GATEWAY]).splitlines()
    footer = re.compile(r"ok\s+" + re.escape(GATEWAY) + r"\s+(?:[0-9]+(?:\.[0-9]+)?s|\(cached\))")
    if not lines or not footer.fullmatch(lines[-1]):
        raise InventoryError("Go test inventory has no successful package summary")
    names = lines[:-1]
    if (not names or len(set(names)) != len(names)
            or any(not name.isidentifier() or not name.startswith(("Test", "Example", "Fuzz")) for name in names)):
        raise InventoryError("empty, duplicate or invalid runnable test inventory")
    names.sort()
    return {
        "gateway_package": GATEWAY,
        "other_packages": sorted(p for p in packages if p != GATEWAY),
        "groups": [names[i:i + GROUP_SIZE] for i in range(0, len(names), GROUP_SIZE)],
    }


def selected_packages(path):
    """The Go round's packages from scripts/gate_select.py's plan: None
    for every package, else the set it names."""
    try:
        selection = json.loads(Path(path).read_text(encoding="utf-8"))["go_unit"]
    except (OSError, ValueError, KeyError, TypeError) as error:
        raise InventoryError(f"unreadable selection plan {path}: {error}") from None
    if selection == "all":
        return None
    if not isinstance(selection, list) or not all(isinstance(p, str) and PACKAGE.fullmatch(p) for p in selection):
        raise InventoryError(f"invalid go_unit list in {path}")
    return set(selection)


def timeout_minutes(value):
    if not re.fullmatch(r"[1-9][0-9]{0,2}m", value):
        raise argparse.ArgumentTypeError("timeout must be whole minutes from 1m to 999m, such as 60m")
    return value


def coverage_directory(value):
    """The optional profile directory (CI): absolute, and empty so no
    stale profile from an earlier run is merged into this one."""
    if not value:
        return None
    path = Path(value)
    if not path.is_absolute() or path.is_symlink():
        raise InventoryError(COVERAGE_ENV + " must be an absolute directory path")
    path.mkdir(parents=True, exist_ok=True)
    if any(path.iterdir()):
        raise InventoryError(COVERAGE_ENV + " must be empty")
    return path


def shard_spec(value):
    """K/N: the K-th of N parallel CI jobs, 1 <= K <= N <= 64."""
    match = re.fullmatch(r"([1-9][0-9]?)/([1-9][0-9]?)", value)
    if not match or int(match.group(1)) > int(match.group(2)) or int(match.group(2)) > 64:
        raise argparse.ArgumentTypeError("shard must be K/N with 1 <= K <= N <= 64, such as 2/4")
    return int(match.group(1)), int(match.group(2))


def load_weights(path=TIMES):
    """The recorded durations (scripts/go-test-times.json), or None when
    there is no record: the shards then balance by count. A record that
    is not numbers is an error, never ignored."""
    try:
        data = json.loads(Path(path).read_text(encoding="utf-8"))
    except FileNotFoundError:
        return None
    except (OSError, ValueError) as error:
        raise InventoryError(f"unreadable test times {path}: {error}") from None
    weights = {}
    for kind in ("packages", "gateway_groups"):
        table = data.get(kind) if isinstance(data, dict) else None
        if not isinstance(table, dict) or not all(
                isinstance(k, str) and isinstance(v, (int, float)) and not isinstance(v, bool) and v >= 0
                for k, v in table.items()):
            raise InventoryError(f"{path}: {kind} must map names to seconds")
        weights[kind] = table
    return weights


def select_shard(inventory, shard, weights=None):
    """The part of the plan one CI job runs. The units are each package
    other than the gateway and each gateway group; with recorded durations
    (load_weights) the longest unit goes first to the shard with the least
    time so far, so the shards end close together; without, every unit
    weighs the same. A unit the record does not name weighs the median of
    its kind's recorded ones. The shards together are exactly the plan, each
    unit once (scripts/test_go_test_shards.py proves it), and a shard with
    nothing to run is an error, never a silent pass."""
    index, count = shard
    groups = inventory["groups"]
    numbers = list(range(1, len(groups) + 1))
    whole = {**inventory, "group_numbers": numbers, "group_total": len(groups)}
    if count == 1:
        return whole
    tables = weights or {"packages": {}, "gateway_groups": {}}

    def weigh(table, key):
        if key in table:
            return float(table[key])
        known = sorted(float(v) for v in table.values())
        return known[len(known) // 2] if known else 1.0

    units = [(weigh(tables["packages"], p), 0, i, ("package", p)) for i, p in enumerate(inventory["other_packages"])]
    units += [(weigh(tables["gateway_groups"], str(n)), 1, n, ("group", n)) for n in numbers]
    # Longest first, then packages before groups, then the plan's order:
    # the same plan and record always give the same shards.
    units.sort(key=lambda unit: (-unit[0], unit[1], unit[2]))
    loads = [0.0] * count
    chosen = [[] for _ in range(count)]
    for weight, _kind, _order, unit in units:
        target = min(range(count), key=lambda k: (loads[k], k))
        loads[target] += weight
        chosen[target].append(unit)
    mine = chosen[index - 1]
    packages = [p for p in inventory["other_packages"] if ("package", p) in mine]
    picked = sorted(n for kind, n in mine if kind == "group")
    part = {**whole, "other_packages": packages, "groups": [groups[n - 1] for n in picked], "group_numbers": picked}
    if not part["other_packages"] and not part["groups"]:
        raise InventoryError(f"shard {index}/{count} has nothing to run")
    return part


def run_groups(inventory, flags, coverage=None, wrapper=None):
    # Each invocation writes its own profile; scripts/go-coverage.py merges
    # the gateway groups back into one package (a group's profile only
    # covers that group's tests).
    def profile(name):
        return [f"-coverprofile={coverage / name}.out"] if coverage else []
    # With a wrapper the whole go command runs without outbound network
    # (scripts/deny_network.py), so the test result cache still works.
    go, env = (deny_network.go_command(wrapper, flags), deny_network.environment(os.environ)) if wrapper else (["go", "test", *flags], None)
    if inventory["other_packages"]:
        result = subprocess.run([*go, *profile("packages"), *inventory["other_packages"]], cwd=ROOT, env=env)
        if result.returncode:
            return result.returncode
    groups = inventory["groups"]
    # A shard keeps the groups' numbers in the whole plan, so its log lines
    # and coverage profiles name the same group as an unsharded run.
    numbers = inventory.get("group_numbers", list(range(1, len(groups) + 1)))
    total = inventory.get("group_total", len(groups))
    for index, names in zip(numbers, groups):
        print(f"Go gateway group {index}/{total}: {len(names)} runnable functions", flush=True)
        pattern = "^(" + "|".join(re.escape(name) for name in names) + ")$"
        result = subprocess.run([*go, *profile(f"gateway-{index:03}"), "-run", pattern, GATEWAY], cwd=ROOT, env=env)
        if result.returncode:
            return result.returncode
    return 0


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("--race", action="store_true")
    parser.add_argument("--count", choices=("1",))
    # go test stops a test binary after 10 minutes unless told otherwise; the
    # gate names its own bound per invocation (on a 2-vCPU runner the
    # store package's PostgreSQL tests outlive the default).
    parser.add_argument("--timeout", type=timeout_minutes,
                        help="per go test invocation, in whole minutes, for example 60m")
    parser.add_argument("--shard", type=shard_spec, metavar="K/N",
                        help="run only the K-th of N parts of the plan (CI)")
    parser.add_argument("--list", action="store_true", help="print the complete plan without executing tests")
    # A selection plan (scripts/gate_select.py): only the packages it names
    # (scripts/gate_select.py); Go's test cache still applies within them.
    parser.add_argument("--plan", help="run only the go_unit packages of this selection plan (JSON)")
    # The hermetic gate passes it: every go test runs inside cmd/denynet,
    # proven first on this host (scripts/deny_network.py).
    parser.add_argument("--deny-network", action="store_true",
                        help="run every go test with outbound network denied, loopback excepted")
    args = parser.parse_args(argv)
    try:
        # Inherited test selectors could turn a complete group into a no-op.
        # Build flags remain available; the gate owns test selection/count.
        for flag in shlex.split(os.environ.get("GOFLAGS", "")):
            name = flag.lstrip("-").split("=", 1)[0].removeprefix("test.")
            if name in {"run", "skip", "list", "fuzz", "bench", "count", "timeout", "shuffle", "short", "args"}:
                raise InventoryError("GOFLAGS must not override gate test selection or execution")
        flags = (["-race"] if args.race else []) + (["-count=1"] if args.count else [])
        # A selection plan and a shard combine: the pull request's race jobs
        # split the part of the plan the change affects
        # (scripts/release-plan.py sizes N so that no shard is empty).
        only = selected_packages(args.plan) if args.plan else None
        inventory = plan(flags) if only is None else plan(flags, only)
        if only is not None:
            print(f"Go round: {len(inventory['other_packages'])} selected packages"
                  f"{' and the gateway package' if inventory['groups'] else ''}", flush=True)
        if args.shard:
            inventory = select_shard(inventory, args.shard, load_weights())
        if args.list:
            print(json.dumps(inventory, ensure_ascii=False, sort_keys=True))
            return 0
        run_flags = flags + ([f"-timeout={args.timeout}"] if args.timeout else [])
        coverage = coverage_directory(os.environ.get(COVERAGE_ENV, ""))
        with tempfile.TemporaryDirectory(prefix="denynet-") as scratch:
            wrapper = deny_network.prepare(scratch) if args.deny_network else None
            status = run_groups(inventory, run_flags, coverage, wrapper)
        return 128 - status if status < 0 else status
    except deny_network.DenialError as error:
        print(f"Go test grouping failed: {error}", file=sys.stderr)
        return 1
    except (InventoryError, OSError, ValueError) as error:
        print(f"Go test grouping failed: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
