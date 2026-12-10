#!/usr/bin/env python3
"""Fuzz every Go fuzz target of the repository for a fixed time each.

The full and release gates run it. Every `func FuzzX(f *testing.F)` in a
`_test.go` file is a target; the inventory read from the sources must equal
what `go test -list` reports for each package, so a target hidden by a build
constraint or a misspelled signature fails here instead of never running.
Each target runs alone for --fuzztime (`go test -run ^X$ -fuzz ^X$`): its
seed corpus (the f.Add values and the files under testdata/fuzz/X) first,
then generated inputs. Each package's fuzz-instrumented test binary is
compiled once before its targets (`go test -c -fuzz`), under its own bound,
so a target's deadline measures fuzzing and never the compile: on a clean
checkout the first target used to spend its whole deadline compiling the
instrumented gateway package and its dependencies (about 250 s on a 4-vCPU
CI runner) and was stopped with 0 executions. A failing input is written by Go to
<package>/testdata/fuzz/X/<hash>; the step fails, names the file and keeps
going with the other targets. Once the defect is fixed the file is committed
as it is: every Go round then replays it as a regression input. There is no
retry, and an empty inventory is an error.

--plan narrows the run to the packages a selection plan names
(scripts/gate_select.py --plan, its go_unit list; "all" keeps every one):
a pull request fuzzes the packages its change affects, and the daily run on
main fuzzes all of them. --shard K/N runs every N-th target from the K-th, in
the inventory's order, so N jobs together run each selected target once. A
plan or shard that leaves nothing to run is an error, never a pass.
"""

import argparse
import contextlib
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import time

ROOT = Path(__file__).resolve().parent.parent
MODULE = "github.com/m7gtw/gateway"
SKIP_DIRS = {".git", "node_modules", "testdata", "vendor", "dist", ".playwright-browsers"}
FUZZ_FUNC = re.compile(r"^func (Fuzz[A-Za-z0-9_]*)\(\w+ \*testing\.F\)", re.M)
EXECS = re.compile(r"execs: ([0-9]+)")


class FuzzError(Exception):
    pass


def build_seconds(value):
    if not re.fullmatch(r"[1-9][0-9]{0,4}", value):
        raise argparse.ArgumentTypeError("the build bound must be whole seconds from 1 to 99999")
    return int(value)


def fuzz_time(value):
    if not re.fullmatch(r"[1-9][0-9]{0,3}s", value):
        raise argparse.ArgumentTypeError("fuzz time must be whole seconds from 1s to 9999s, such as 20s")
    return value


def shard_spec(value):
    match = re.fullmatch(r"([1-9][0-9]?)/([1-9][0-9]?)", value)
    if not match or int(match[1]) > int(match[2]):
        raise argparse.ArgumentTypeError("a shard is K/N with 1 <= K <= N, such as 2/3")
    return int(match[1]), int(match[2])


def selected_packages(path):
    """The package directories a selection plan names, or None for every
    package ("all")."""
    try:
        selection = json.loads(Path(path).read_text(encoding="utf-8"))["go_unit"]
    except (OSError, ValueError, KeyError, TypeError) as error:
        raise FuzzError(f"unreadable selection plan {path}: {error}") from None
    if selection == "all":
        return None
    if not isinstance(selection, list) or not all(isinstance(p, str) for p in selection):
        raise FuzzError(f"invalid go_unit list in {path}")
    prefix = MODULE + "/"
    return {p.removeprefix(prefix) for p in selection if p.startswith(prefix)}


def narrowed(targets, packages=None, shard=None):
    """The targets a plan's packages and a shard leave, in order."""
    if packages is not None:
        targets = [(package, name) for package, name in targets if package in packages]
    if shard is not None:
        index, count = shard
        targets = targets[index - 1::count]
    return targets


# Bound of a compile step (the instrumented build, and `go test -list`, which
# compiles on a cold cache): a cold instrumented build took 175 s at 1 CPU.
BUILD_TIMEOUT = 1200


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
        # In its own process group like the build: on a cold cache `go test
        # -list` compiles too, and an interrupt must not orphan the compiler.
        result = run_in_group([go, "test", "-list", "^Fuzz", "./" + package], cwd=root, timeout=BUILD_TIMEOUT)
        if result.returncode:
            raise FuzzError(f"{package}: go test -list failed:\n{result.stdout}{result.stderr}")
        listed = sorted(line for line in result.stdout.splitlines() if line.startswith("Fuzz"))
        if listed != names:
            raise FuzzError(f"{package}: the sources declare {names}, go test lists {listed}")
    return inventory


def corpus_files(root, package, name):
    folder = root / package / "testdata" / "fuzz" / name
    return set(folder.iterdir()) if folder.is_dir() else set()


def kill_group(process):
    with contextlib.suppress(ProcessLookupError):
        os.killpg(process.pid, signal.SIGKILL)


def run_in_group(command, cwd, timeout):
    """subprocess.run in a process group of its own, killed whole at the
    timeout and when the step itself is stopped. subprocess.run kills only
    the process it started: `go` died and the compiler and linker it had
    started kept running, orphaned, after the step had reported the build
    stopped. A new session also keeps the terminal's Ctrl-C from reaching
    the group, so an interrupted step must stop it too."""
    with subprocess.Popen(command, cwd=cwd, text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                          start_new_session=True) as process:
        try:
            stdout, stderr = process.communicate(timeout=timeout)
        except subprocess.TimeoutExpired:
            kill_group(process)
            # Every writer of the pipes was in the group: they close now.
            stdout, stderr = process.communicate()
            raise subprocess.TimeoutExpired(command, timeout, output=stdout, stderr=stderr) from None
        except BaseException:
            # KeyboardInterrupt, or SystemExit from SIGTERM (exit_on_sigterm).
            kill_group(process)
            process.wait()
            raise
    return subprocess.CompletedProcess(command, process.returncode, stdout, stderr)


def exit_on_sigterm():
    """A job cancelled or timed out sends SIGTERM, which by default ends
    Python without unwinding: run_in_group's cleanup never ran and the
    build or fuzzer it started went on. As SystemExit it unwinds."""
    signal.signal(signal.SIGTERM, lambda signum, frame: sys.exit(128 + signum))


def build_package(root, go, package, seconds):
    """Compile the package's fuzz-instrumented test binary once, so its
    targets' `go test -fuzz` runs find every instrumented package in the
    build cache and only link; returns (built, elapsed seconds, output)."""
    # -fuzz instruments the package and its dependencies for coverage
    # guidance, a build of its own that no ordinary test build shares.
    command = [go, "test", "-c", "-fuzz=^Fuzz", "-o", os.devnull, "./" + package]
    started = time.monotonic()
    try:
        result = run_in_group(command, cwd=root, timeout=seconds)
        output, status = result.stdout + result.stderr, result.returncode
    except subprocess.TimeoutExpired as expired:
        text = [v.decode(errors="replace") if isinstance(v, bytes) else v or "" for v in (expired.stdout, expired.stderr)]
        output, status = "".join(text) + f"\nthe fuzz build was stopped after {seconds} s", 1
    return status == 0, time.monotonic() - started, output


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
        # The fuzzer's workers are processes of their own: stopped with it.
        result = run_in_group(command, cwd=root, timeout=deadline + 60)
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
    # A cold build of the gateway package took about 250 s on a 4-vCPU CI
    # runner; the bound leaves room for a 2-vCPU one and still ends a hung
    # compiler long before the job's own timeout.
    parser.add_argument("--build-timeout", type=build_seconds, default=BUILD_TIMEOUT, metavar="SECONDS",
                        help="bound of each package's fuzz build (default 1200)")
    parser.add_argument("--plan", type=Path, help="fuzz only the packages of this selection plan (JSON)")
    parser.add_argument("--shard", type=shard_spec, metavar="K/N", help="run only the K-th of N parts of the targets (CI)")
    parser.add_argument("--root", type=Path, default=ROOT, help=argparse.SUPPRESS)
    parser.add_argument("--go", default="go", help=argparse.SUPPRESS)
    args = parser.parse_args(argv)
    try:
        packages = selected_packages(args.plan) if args.plan else None
        inventory = checked_inventory(args.root, args.go)
        targets = [(package, name) for package in sorted(inventory) for name in inventory[package]]
        targets = narrowed(targets, packages, args.shard)
        if not targets:
            raise FuzzError("the plan and shard leave no target to run")
    except (FuzzError, OSError, UnicodeDecodeError) as error:
        print(f"fuzzing: {error}", file=sys.stderr)
        return 1
    print(f"fuzzing {len(targets)} targets for {args.fuzztime} each, {args.parallel} workers", flush=True)
    failed = []
    builds = {}
    for package, name in targets:
        if package not in builds:
            built, elapsed, output = build_package(args.root, args.go, package, args.build_timeout)
            builds[package] = built
            print(f"{'built' if built else 'FAIL '} {package} fuzz binary in {elapsed:.0f} s", flush=True)
            if not built:
                print(output.rstrip(), file=sys.stderr)
        if not builds[package]:
            print(f"FAIL {package} {name}: not run, the package's fuzz build failed", flush=True)
            failed.append(name)
            continue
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
    exit_on_sigterm()
    sys.exit(main())
