#!/usr/bin/env python3
"""The pull request's race and fuzzing jobs, sized from what the change affects.

The public CI runs the release gate on every pull request (.github/workflows/
ci.yml). Two of its groups are narrowed there to the Go packages the change
can break: the race round (go-test-shards.py --race --plan) and the fuzzing
(fuzz-targets.py --plan). The whole of both runs once a day on main
(.github/workflows/daily.yml). This script reads the selection plan
(scripts/gate_select.py --plan: go_unit, "all" or a list of import paths)
and prints the jobs as a GitHub Actions matrix:

    release-plan.py --plan PLAN.json [--github-output FILE]
    release-plan.py --all [--github-output FILE]

  go-race  N shards, N = the recorded race time of the selected units
           (scripts/go-test-times.json: each package and, when the gateway
           package is selected, each of its groups) over TARGET_SECONDS,
           at least one, at most MAX_RACE_SHARDS and never more than there
           are units, so no shard is empty (go-test-shards.py refuses one)
  fuzz     FUZZ_SHARDS shards (fewer when there are fewer targets) when a
           selected package has fuzz targets; none otherwise

A plan that selects no Go package gives no job of either group, and the
aggregate job then passes on the plan alone. The output is the matrix JSON on
stdout and, with --github-output, `matrix=` and `jobs=` lines for the job's
outputs. Standard library only.
"""
import argparse
import importlib.util
import json
import math
from pathlib import Path
import sys

ROOT = Path(__file__).resolve().parent.parent
MODULE = "github.com/m7gtw/gateway"
GATEWAY = MODULE + "/internal/gateway"
# About seven minutes of race tests per job: with the job's setup and the
# race build it ends within about eleven. The cap keeps the run's jobs within
# the account's 20 at once beside the other pull request jobs.
TARGET_SECONDS = 420
MAX_RACE_SHARDS = 8
# The fuzz targets run 20 s each; two jobs halve the group's time.
FUZZ_SHARDS = 2


class PlanError(Exception):
    pass


def load(name, filename):
    spec = importlib.util.spec_from_file_location(name, ROOT / "scripts" / filename)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def selection(path):
    """None for every package, else the set of import paths."""
    try:
        value = json.loads(Path(path).read_text(encoding="utf-8"))["go_unit"]
    except (OSError, ValueError, KeyError, TypeError) as error:
        raise PlanError(f"unreadable selection plan {path}: {error}") from None
    if value == "all":
        return None
    if not isinstance(value, list) or not all(isinstance(p, str) and p.startswith(MODULE) for p in value):
        raise PlanError(f"invalid go_unit list in {path}")
    return set(value)


def race_shards(selected, weights):
    """How many race jobs the selection needs (0: none)."""
    packages, groups = weights["packages"], weights["gateway_groups"]

    def median(table):
        known = sorted(float(v) for v in table.values())
        return known[len(known) // 2] if known else 1.0

    if selected is None:
        units = [float(v) for v in packages.values()] + [float(v) for v in groups.values()]
    else:
        units = [float(packages.get(p, median(packages))) for p in sorted(selected) if p != GATEWAY]
        if GATEWAY in selected:
            units += [float(v) for v in groups.values()] or [median(groups)]
    if not units:
        return 0
    wanted = max(1, math.ceil(sum(units) / TARGET_SECONDS))
    return min(wanted, MAX_RACE_SHARDS, len(units))


def fuzz_shards(selected, inventory):
    """How many fuzzing jobs the selection needs (0: none)."""
    targets = [name for package, names in inventory.items()
               if selected is None or f"{MODULE}/{package}" in selected for name in names]
    return min(FUZZ_SHARDS, len(targets))


def matrix(selected, weights, inventory):
    jobs = []
    for group, count in (("go-race", race_shards(selected, weights)), ("fuzz", fuzz_shards(selected, inventory))):
        jobs += [{"group": group, "shard": f"{k}/{count}"} for k in range(1, count + 1)]
    return {"include": jobs}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    which = parser.add_mutually_exclusive_group(required=True)
    which.add_argument("--plan", type=Path, help="the selection plan (scripts/gate_select.py --plan)")
    which.add_argument("--all", action="store_true", help="every package (a manual run)")
    parser.add_argument("--github-output", type=Path, help="append matrix= and jobs= to this file")
    args = parser.parse_args(argv)
    try:
        selected = None if args.all else selection(args.plan)
        weights = load("go_test_shards", "go-test-shards.py").load_weights()
        if weights is None:
            raise PlanError("scripts/go-test-times.json is missing")
        fuzz = load("fuzz_targets", "fuzz-targets.py")
        result = matrix(selected, weights, fuzz.source_inventory(ROOT))
    except PlanError as error:
        print(f"release plan: {error}", file=sys.stderr)
        return 1
    text = json.dumps(result, separators=(",", ":"))
    print(text)
    jobs = result["include"]
    counts = {g: sum(1 for j in jobs if j["group"] == g) for g in ("go-race", "fuzz")}
    print(f"release plan: {counts['go-race']} race and {counts['fuzz']} fuzzing jobs for "
          f"{'every package' if selected is None else f'{len(selected)} selected packages'}", file=sys.stderr)
    if args.github_output:
        with args.github_output.open("a", encoding="utf-8") as out:
            out.write(f"matrix={text}\njobs={len(jobs)}\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
