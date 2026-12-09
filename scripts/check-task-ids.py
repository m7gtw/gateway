#!/usr/bin/env python3
"""No task ID in a commit message, a branch name or a pull request's title.

The public history describes the code, never the tracker that prompted a
change: a commit message, a branch name or a pull request title that carries
a task ID fails. The pattern is the public tree rules' own (task-id in
scripts/check-public-tree.py): a T or t and three digits, optionally followed
by three more after a dot, a hyphen or an underscore, also inside a
camelCase name, and a finding ID (F-, the task ID, a hyphen);
scripts/test_check_task_ids.py holds an example of each. A pull request is squash-merged, so its title becomes the
commit message on main.

  check-task-ids.py [--root DIR] [--commits RANGE] [--branch NAME]... [--title TEXT]...

--commits RANGE   every commit `git log RANGE` lists, its whole message
                  (a pull request: BASE..HEAD)
--branch NAME     a branch name (a pull request: its head branch)
--title TEXT      a pull request's title

At least one of them is required. Exit status: 0 nothing found, 1 a task ID
found (each commit and line, the branch or the title is named with the ID),
2 no verdict (no input, an empty branch name or title, a range Git cannot
read).
"""
import argparse
import importlib.util
from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent


def public_tree_pattern():
    """TASK_ID of scripts/check-public-tree.py, beside this file: one pattern
    for the files and the history."""
    spec = importlib.util.spec_from_file_location("check_public_tree", Path(__file__).resolve().parent / "check-public-tree.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module.TASK_ID


TASK_ID = public_tree_pattern()


class NoVerdict(Exception):
    pass


def ids(text):
    return [m.group(0) for m in TASK_ID.finditer(text)]


def commit_findings(root, rev_range):
    """(sha, line number, ID) for every task ID in the messages of RANGE."""
    if not rev_range.strip():
        raise NoVerdict("an empty commit range")
    done = subprocess.run(["git", "log", "--format=%H%x1f%B%x1e", "--end-of-options", rev_range, "--"],
                          cwd=root, capture_output=True, text=True, errors="replace")
    if done.returncode != 0:
        raise NoVerdict(f"git log {rev_range} failed: {done.stderr.strip()[-300:]}")
    found, count = [], 0
    for record in done.stdout.split("\x1e"):
        record = record.strip("\n")
        if not record:
            continue
        count += 1
        sha, message = record.split("\x1f", 1)
        for number, line in enumerate(message.splitlines(), 1):
            for task in ids(line):
                found.append((sha, number, task))
    return found, count


def branch_findings(name):
    if not name.strip():
        raise NoVerdict("an empty branch name")
    return ids(name)


def title_findings(title):
    if not title.strip():
        raise NoVerdict("an empty pull request title")
    return ids(title)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--root", type=Path, default=ROOT, help="the Git checkout the range is read from")
    parser.add_argument("--commits", metavar="RANGE", help="check the messages of the commits of RANGE")
    parser.add_argument("--branch", metavar="NAME", action="append", default=[], help="check a branch name")
    parser.add_argument("--title", metavar="TEXT", action="append", default=[], help="check a pull request's title")
    args = parser.parse_args(argv)
    root = args.root.resolve()
    if args.commits is None and not args.branch and not args.title:
        print("task IDs: nothing to check; give --commits RANGE, --branch NAME or --title TEXT", file=sys.stderr)
        return 2
    findings, counted = [], []
    try:
        if args.commits is not None:
            found, count = commit_findings(root, args.commits)
            findings += [f"commit {sha[:12]}: message line {number}: {task}" for sha, number, task in found]
            counted.append(f"{count} commit(s)")
        for name in args.branch:
            findings += [f"branch {name}: {task}" for task in branch_findings(name)]
        if args.branch:
            counted.append(f"{len(args.branch)} branch name(s)")
        for title in args.title:
            findings += [f"title {title!r}: {task}" for task in title_findings(title)]
        if args.title:
            counted.append(f"{len(args.title)} title(s)")
    except NoVerdict as error:
        print(f"task IDs: no verdict: {error}", file=sys.stderr)
        return 2
    if findings:
        print("\n".join(findings), file=sys.stderr)
        print(f"task IDs: {len(findings)} finding(s); a commit message, branch name or title describes the change, "
              "never a tracker entry (reword the commit or the title, rename the branch)", file=sys.stderr)
        return 1
    print(f"task IDs OK ({', '.join(counted)})")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
