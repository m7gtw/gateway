#!/usr/bin/env python3
"""Fuzz every Go fuzz target of the repository for a fixed time each.

The full and release gates run it. Every `func FuzzX(f *testing.F)` in a
`_test.go` file is a target; the inventory read from the sources must equal
what `go test -list` reports for each package, so a target hidden by a build
constraint or a misspelled signature fails here instead of never running.
Each target runs alone for --fuzztime (`go test -run ^X$ -fuzz ^X$`): its
seed corpus (the f.Add values and the files under testdata/fuzz/X) first,
then generated inputs. A failing input is written by Go to
<package>/testdata/fuzz/X/<hash>; the step fails, names the file and keeps
going with the other targets. Once the defect is fixed the file is committed
as it is: every Go round then replays it as a regression input. There is no
retry, and an empty inventory is an error.
"""

import argparse
from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent
SKIP_DIRS = {".git", "node_modules", "testdata", "vendor", "dist", ".playwright-browsers"}
FUZZ_FUNC = re.compile(r"^func (Fuzz[A-Za-z0-9_]*)\(\w+ \*testing\.F\)", re.M)
EXECS = re.compile(r"execs: ([0-9]+)")


class FuzzError(Exception):
    pass


def fuzz_time(value):
    if not re.fullmatch(r"[1-9][0-9]{0,3}s", value):
        raise argparse.ArgumentTypeError("fuzz time must be whole seconds from 1s to 9999s, such as 20s")
    return value


def source_inventory(root):
    """Fuzz targets by package directory, read from the test sources."""
    found = {}
    for path in sorted(root.rglob("*_test.go")):
        if SKIP_DIRS.intersection(path.relative_to(root).parts[:-1]):
            continue
        names = FUZZ_FUNC.findall(path.read_text(encoding="utf-8"))
        if names:
            found.setdefault(path.parent.relative_to(root).as_posix(), []).extend(names)
    return {package: sorted(names) for package, names in found.items()}


def checked_inventory(root, go):
    """The source inventory, confirmed by go test -list for each package."""
    inventory = source_inventory(root)
    if not inventory:
        raise FuzzError("no fuzz target found in the test sources")
    for package, names in inventory.items():
        if len(set(names)) != len(names):
            raise FuzzError(f"{package}: a fuzz target is declared twice")
        result = subprocess.run([go, "test", "-list", "^Fuzz", "./" + package], cwd=root, text=True, capture_output=True)
        if result.returncode:
            raise FuzzError(f"{package}: go test -list failed:\n{result.stdout}{result.stderr}")
        listed = sorted(line for line in result.stdout.splitlines() if line.startswith("Fuzz"))
        if listed != names:
            raise FuzzError(f"{package}: the sources declare {names}, go test lists {listed}")
    return inventory


def corpus_files(root, package, name):
    folder = root / package / "testdata" / "fuzz" / name
    return set(folder.iterdir()) if folder.is_dir() else set()


def run_target(root, go, package, name, seconds, parallel):
    """Fuzz one target; returns (passed, executions, new failing inputs, output)."""
    before = corpus_files(root, package, name)
    deadline = int(seconds[:-1]) + 120
    # Go minimizes every new interesting input for up to 60 s by default,
    # counting no execution meanwhile: in a 20 s budget a target found two
    # inputs and ran 14 executions. Five seconds still shrinks a crasher.
    command = [go, "test", "-count=1", f"-run=^{name}$", f"-fuzz=^{name}$", f"-fuzztime={seconds}",
               "-fuzzminimizetime=5s", f"-parallel={parallel}", f"-timeout={deadline}s", "./" + package]
    try:
        result = subprocess.run(command, cwd=root, text=True, capture_output=True, timeout=deadline + 60)
        output, status = result.stdout + result.stderr, result.returncode
    except subprocess.TimeoutExpired as expired:
        # The captured output may come back as bytes even in text mode.
        text = [v.decode(errors="replace") if isinstance(v, bytes) else v or "" for v in (expired.stdout, expired.stderr)]
        output, status = "".join(text) + f"\nstopped after {deadline + 60} s", 1
    added = sorted(str(p.relative_to(root)) for p in corpus_files(root, package, name) - before)
    executions = EXECS.findall(output)
    return status == 0 and not added, int(executions[-1]) if executions else 0, added, output


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter, allow_abbrev=False)
    parser.add_argument("--fuzztime", type=fuzz_time, default="20s", help="time per target (default 20s)")
    parser.add_argument("--parallel", type=int, choices=range(1, 65), default=4, metavar="N",
                        help="fuzzing workers per target (default 4)")
    parser.add_argument("--root", type=Path, default=ROOT, help=argparse.SUPPRESS)
    parser.add_argument("--go", default="go", help=argparse.SUPPRESS)
    args = parser.parse_args(argv)
    try:
        inventory = checked_inventory(args.root, args.go)
    except (FuzzError, OSError, UnicodeDecodeError) as error:
        print(f"fuzzing: {error}", file=sys.stderr)
        return 1
    targets = [(package, name) for package in sorted(inventory) for name in inventory[package]]
    print(f"fuzzing {len(targets)} targets for {args.fuzztime} each, {args.parallel} workers", flush=True)
    failed = []
    for package, name in targets:
        passed, executions, added, output = run_target(args.root, args.go, package, name, args.fuzztime, args.parallel)
        print(f"{'ok  ' if passed else 'FAIL'} {package} {name}: {executions} executions", flush=True)
        if not passed:
            failed.append(name)
            print(output.rstrip(), file=sys.stderr)
            for path in added:
                print(f"failing input kept at {path}: fix the defect, then commit the file as a regression input", file=sys.stderr)
                # A CI runner's tree is thrown away: the log carries the input.
                text = (args.root / path).read_bytes()[:4096].decode(errors="replace")
                print(f"--- {path}\n{text.rstrip()}\n---", file=sys.stderr)
    if failed:
        print(f"fuzzing: {len(failed)} of {len(targets)} targets failed: {', '.join(failed)}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
