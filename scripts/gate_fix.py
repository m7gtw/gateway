#!/usr/bin/env python3
"""Apply every fix the machine can apply, in the isolated runner.

A gate failure with a deterministic fix is not worth a person's or an
agent's turn: the formatter, the generator or the codemod already knows the
answer. This runs all of them, in an order where one's output is another's
input (generators, then formatters), and says what changed. What is left after it is what only a person can fix.

    gate_fix.py                          every fixer
    gate_fix.py --only NAME [...]        some of them
    gate_fix.py --list                   the fixers, with the checks they answer

Every fixer names the check of the static job it answers (scripts/ci/static.sh).
On the development machine it runs only as one command in the isolated runner,
which copies back the files it may write:
python3 -I -S "$(sed -n 1p ~/.config/m7gtw-sandbox/harness)/scripts/sandbox.py" run --writes GLOB -- python3 scripts/gate_fix.py
scripts/test_gate_fix.py holds every fixer to a check the static job runs.

A fixer never loosens a rule: the baselines only shrink (a new fixed timeout
or a new time.Sleep is refused by the tools themselves), and nothing here
re-pins a security policy or accepts a finding.
"""
import argparse
import hashlib
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent

# (name, the check of scripts/ci/static.sh it answers, the fix command, what
# it does).
# A command is an argument list run from the repository root.
FIXERS = [
    ("parameter snapshot", "go run ./cmd/parameters -check",
     ["go", "run", "./cmd/parameters", "-write"],
     "regenerates the console's parameter catalog from the registry"),
    ("timeout codemod", "go run ./cmd/timeoutcheck",
     ["go", "run", "./cmd/timeoutcheck", "-codemod", "-apply"],
     "rewrites a fixed admin-step timeout to the configured helper where the rewrite is safe"),
    ("timeout baseline", "go run ./cmd/timeoutcheck",
     ["go", "run", "./cmd/timeoutcheck", "-write-baseline"],
     "drops baseline entries no longer found (refused while a finding is new)"),
    ("sleep budget", "go run ./cmd/testhygiene",
     ["go", "run", "./cmd/testhygiene", "-lower"],
     "lowers the time.Sleep budget to the current counts (refused when one grew)"),
    ("design tokens", "python3 scripts/design-tokens.py check",
     ["python3", "scripts/design-tokens.py", "write"],
     "regenerates the token CSS and the design-system pages from design-tokens/tokens.json"),
    ("performance page", "python3 scripts/render-performance.py --check",
     ["python3", "scripts/render-performance.py"],
     "regenerates the performance pages from their JSON"),
    ("performance tables", "go run ./scripts/render-performance-table --check guardrail-latency judge-guardrails trajectory-routing trace-explorer query-language topics prompt-traffic sessions-and-users otlp-ingest span-store-engines",
     ["go", "run", "./scripts/render-performance-table", "guardrail-latency", "judge-guardrails", "trajectory-routing",
      "trace-explorer", "query-language", "topics", "prompt-traffic", "sessions-and-users", "otlp-ingest", "span-store-engines"],
     "regenerates the latency, judge and routing tables from their recorded JSON"),
    ("feature flag reference", "go run ./scripts/render-feature-flags --check",
     ["go", "run", "./scripts/render-feature-flags"],
     "regenerates docs/variables.md from the flag catalog"),
    ("analytics store benchmark page", "python3 scripts/bench-analytics-store.py render docs/benchmarks/analytics-store.json --page docs/benchmarks/analytics-store.md --check",
     ["python3", "scripts/bench-analytics-store.py", "render", "docs/benchmarks/analytics-store.json",
      "--page", "docs/benchmarks/analytics-store.md"],
     "regenerates the benchmark page's analytics-store tables from their JSON"),
    ("gateway store benchmark page", "python3 scripts/bench-gateway-store.py render docs/benchmarks/gateway-store.json --page docs/benchmarks/analytics-store.md --check",
     ["python3", "scripts/bench-gateway-store.py", "render", "docs/benchmarks/gateway-store.json",
      "--page", "docs/benchmarks/analytics-store.md"],
     "regenerates the benchmark page's gateway-store tables from their JSON"),
    ("docs site copies", "go run ./scripts/check-release-content --release-gate",
     ["npm", "--prefix", "docs-site", "run", "sync"],
     "copies the published pages of docs/ into the documentation site"),
    ("changelog twins", "go run ./scripts/check-release-content --release-gate",
     ["go", "run", "./scripts/check-release-content", "--fix"],
     "drops an unreleased changelog entry's twin that a merge left without its links"),
    ("gofmt", "gofmt -l cmd internal api web scripts",
     ["gofmt", "-w", "cmd", "internal", "api", "web", "scripts"],
     "formats the Go files"),
    ("prettier", "npm --prefix web run format:check",
     ["npm", "--prefix", "web", "run", "format"],
     "formats the console's sources and tests"),
]

# What a fixer needs installed first, as the gate installs it: the folder
# that proves it, and the command that provides it.
NEEDS = {
    "prettier": ("web/node_modules", ["npm", "--prefix", "web", "ci", "--no-audit", "--no-fund"]),
    # The timeout check type-checks the gateway, which embeds the console's
    # build: on a fresh checkout (the isolated runner's) it fails without it.
    "timeout codemod": ("web/dist", ["npm", "--prefix", "web", "run", "build"]),
    "timeout baseline": ("web/dist", ["npm", "--prefix", "web", "run", "build"]),
    "docs site copies": ("docs-site/node_modules", ["npm", "--prefix", "docs-site", "ci", "--offline", "--no-audit", "--no-fund"]),
}

class FixError(Exception):
    pass


def git(*args, root):
    result = subprocess.run(["git", *args], cwd=root, capture_output=True, text=True)
    if result.returncode:
        raise FixError(f"git {' '.join(args)} failed: {result.stderr.strip()[-200:]}")
    return result.stdout


def dirty(root):
    """{path: content hash} of every file that differs from HEAD or is new."""
    names = set(git("diff", "--name-only", "HEAD", root=root).splitlines())
    names |= set(git("ls-files", "--others", "--exclude-standard", root=root).splitlines())
    out = {}
    for name in names:
        path = Path(root) / name
        out[name] = hashlib.sha256(path.read_bytes()).hexdigest() if path.is_file() else "deleted"
    return out


def command_text(command):
    return " ".join(command)


def run(root, only=None):
    root = Path(root)
    known = [name for name, *_ in FIXERS]
    for name in only or ():
        if name not in known:
            raise FixError(f"no fixer named {name!r}; the fixers are: {', '.join(known)}")
    before = dirty(root)
    failed = []
    for name, _check, command, what in FIXERS:
        if only and name not in only:
            continue
        print(f"fix: {name} ({what})", flush=True)
        try:
            folder, install = NEEDS.get(name, (None, None))
            status = 0
            if folder and not (root / folder).is_dir():
                print(f"  {folder} is missing: {' '.join(install)}", flush=True)
                status = subprocess.run(install, cwd=root).returncode
            if status == 0:
                status = subprocess.run(command, cwd=root).returncode
        except (FixError, OSError) as error:
            print(f"  {error}", file=sys.stderr)
            status = 1
        if status:
            # The other fixers still run: one refusal (a new fixed timeout,
            # a file that does not parse) is for a person, the rest is not.
            failed.append(name)
            print(f"fix: {name} FAILED (exit {status}); its command: {command_text(command)}", file=sys.stderr)
    after = dirty(root)
    changed = sorted(name for name in set(before) | set(after) if before.get(name) != after.get(name))
    print(f"fix: {len(changed)} file(s) changed by the fixers" + ("" if changed else "; nothing needed fixing"))
    for line in changed[:40]:
        print("  " + line)
    if len(changed) > 40:
        print(f"  ... and {len(changed) - 40} more (git status)")
    if failed:
        print(f"fix: {len(failed)} fixer(s) could not finish: {', '.join(failed)}. What they report above is for a person.", file=sys.stderr)
        return 1
    print("fix: done; the pull request's CI judges what is left")
    return 0


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter,
                                     allow_abbrev=False)
    parser.add_argument("--only", action="append", metavar="NAME", help="run only this fixer (repeatable)")
    parser.add_argument("--list", action="store_true", help="list the fixers")
    parser.add_argument("--root", type=Path, default=ROOT, help=argparse.SUPPRESS)
    args = parser.parse_args(argv)
    if args.list:
        for name, check, command, what in FIXERS:
            print(f"{name}\n  check:   {check}\n  fix:     {command_text(command)}\n  {what}")
        return 0
    try:
        return run(args.root, args.only)
    except FixError as error:
        print(f"fix: {error}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    # Nothing of m7gtw runs on the development machine itself (AGENTS.md
    # rule 15): called directly on macOS, this refuses; scripts/sandbox.py run
    # runs it in the isolated runner.
    import platform
    if platform.system() == "Darwin":
        sys.exit("gate_fix.py: refused on this machine (AGENTS.md rule 15); run it in the isolated runner: scripts/sandbox.py run --writes GLOB -- python3 scripts/gate_fix.py")
    sys.exit(main())
