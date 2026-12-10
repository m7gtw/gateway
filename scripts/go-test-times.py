#!/usr/bin/env python3
"""Refresh scripts/go-test-times.json from the logs of a whole race round.

scripts/go-test-shards.py balances the race shards by the recorded seconds
of each package and each gateway group, and its record goes stale as tests
are added and the groups (64 tests each, in name order) shift: on the first
pull request run of the whole round, one shard ran 9.5 minutes and another
17. This script reads the logs of the jobs of one race round that covered
every unit (the daily run on main, or a pull request run that selected every
package) and writes the record:

    go-test-times.py LOG... [--write]

Each log is a job's log as GitHub serves it (each line led by its
timestamp). A gateway group's time is the `ok` line of the gateway package
right after its `Go gateway group N/T` line; a package's is its `ok` line,
scaled by PACKAGE_SCALE (packages run about 2.7 at once). Without --write it
prints the record; with it, writes scripts/go-test-times.json. It refuses
(and writes nothing) when a log has a failed test, a group is missing or
seen twice, the logs disagree on the number of groups, or a package is seen
twice. Standard library only.
"""
import argparse
import json
from pathlib import Path
import re
import sys

ROOT = Path(__file__).resolve().parent.parent
TIMES = ROOT / "scripts/go-test-times.json"
GATEWAY = "github.com/m7gtw/gateway/internal/gateway"
PACKAGE_SCALE = 0.375
SOURCE = ("Seconds each unit adds to a shard, from the race round of a release gate run: a gateway group's own "
          "time (the groups run one after another) and a package's time scaled by 0.375 (packages run about 2.7 at "
          "once). Only the shards' balance depends on them. Written by scripts/go-test-times.py.")
STAMP = re.compile(r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z ")
GROUP = re.compile(r"^Go gateway group (\d+)/(\d+): \d+ runnable functions$")
OK = re.compile(r"^ok\s+(\S+)\s+(\d+(?:\.\d+)?)s$")
FAILED = re.compile(r"^(?:FAIL|--- FAIL)\b")


class TimesError(Exception):
    pass


def read(texts):
    """{"packages": {...}, "gateway_groups": {...}} from the logs' texts."""
    packages, groups, totals = {}, {}, set()
    for number, text in enumerate(texts, 1):
        pending = None
        for raw in text.splitlines():
            line = STAMP.sub("", raw).strip()
            if FAILED.match(line):
                raise TimesError(f"log {number}: a test failed ({line[:80]}): its times prove nothing")
            group = GROUP.match(line)
            if group:
                pending = int(group[1])
                totals.add(int(group[2]))
                continue
            ok = OK.match(line)
            if not ok:
                continue
            package, seconds = ok[1], float(ok[2])
            if package == GATEWAY:
                if pending is None:
                    raise TimesError(f"log {number}: a gateway result with no group before it")
                if str(pending) in groups:
                    raise TimesError(f"gateway group {pending} seen twice")
                groups[str(pending)] = round(seconds, 1)
                pending = None
            else:
                if package in packages:
                    raise TimesError(f"package {package} seen twice")
                packages[package] = round(seconds * PACKAGE_SCALE, 1)
    if len(totals) != 1:
        raise TimesError(f"the logs name {len(totals) or 'no'} different numbers of gateway groups: {sorted(totals)}")
    total = totals.pop()
    missing = [n for n in range(1, total + 1) if str(n) not in groups]
    if missing:
        raise TimesError(f"gateway groups missing from the logs: {missing[:10]}: not a whole race round")
    if not packages:
        raise TimesError("no package result in the logs")
    return {"packages": dict(sorted(packages.items())),
            "gateway_groups": {str(n): groups[str(n)] for n in range(1, total + 1)}}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("logs", nargs="+", type=Path)
    parser.add_argument("--write", action="store_true", help=f"write {TIMES.relative_to(ROOT)}")
    args = parser.parse_args(argv)
    try:
        record = {"source": SOURCE, **read([path.read_text(encoding="utf-8", errors="replace") for path in args.logs])}
    except (TimesError, OSError) as error:
        print(f"go-test-times: {error}", file=sys.stderr)
        return 1
    text = json.dumps(record, indent=2, ensure_ascii=False) + "\n"
    if args.write:
        TIMES.write_text(text, encoding="utf-8")
        print(f"go-test-times: {len(record['packages'])} packages and {len(record['gateway_groups'])} gateway groups "
              f"written to {TIMES.relative_to(ROOT)}")
    else:
        sys.stdout.write(text)
    return 0


if __name__ == "__main__":
    sys.exit(main())
