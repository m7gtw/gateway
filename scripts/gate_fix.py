#!/usr/bin/env python3
"""Apply every fix the machine can apply, in the isolated runner.

A gate failure with a deterministic fix is not worth a person's or an
agent's turn: the formatter, the generator or the codemod already knows the
answer. This runs all of them, in an order where one's output is another's
input (generators, then formatters), and says what changed. What is left after it is what only a person can fix.

    gate_fix.py                          every fixer
    gate_fix.py --only NAME [...]        some of them
    gate_fix.py --list                   the fixers, with the checks they answer
    gate_fix.py --hint SECTION           the fix commands of one gate section

Every fixer names the gate section and the check command it answers; when
that section fails, the gate prints its fix commands (--hint). On the
development machine it runs only as one command in the isolated runner,
which copies back the files it may write:
python3 -I -S "$(sed -n 1p ~/.config/m7gtw-sandbox/harness)/scripts/sandbox.py" run --writes GLOB -- python3 scripts/gate_fix.py
The built-in self-test holds the list complete: a check of the gate with a
write mode has a fixer here, or a stated reason why no tool can fix it.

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

# (name, gate section, the check it answers, the fix command, what it does).
# A command is an argument list run from the repository root.
FIXERS = [
    ("parameter snapshot", "Go static checks", "go run ./cmd/parameters -check",
     ["go", "run", "./cmd/parameters", "-write"],
     "regenerates the console's parameter catalog from the registry"),
    ("timeout codemod", "timeout policy", "go run ./cmd/timeoutcheck",
     ["go", "run", "./cmd/timeoutcheck", "-codemod", "-apply"],
     "rewrites a fixed admin-step timeout to the configured helper where the rewrite is safe"),
    ("timeout baseline", "timeout policy", "go run ./cmd/timeoutcheck",
     ["go", "run", "./cmd/timeoutcheck", "-write-baseline"],
     "drops baseline entries no longer found (refused while a finding is new)"),
    ("sleep budget", "Go static checks", "go run ./cmd/testhygiene",
     ["go", "run", "./cmd/testhygiene", "-lower"],
     "lowers the time.Sleep budget to the current counts (refused when one grew)"),
    ("design tokens", "documentation checks", "python3 scripts/design-tokens.py check",
     ["python3", "scripts/design-tokens.py", "write"],
     "regenerates the token CSS and the design-system pages from design-tokens/tokens.json"),
    ("performance page", "documentation checks", "python3 scripts/render-performance.py --check",
     ["python3", "scripts/render-performance.py"],
     "regenerates the performance pages from their JSON"),
    ("guardrail latency page", "documentation checks", "python3 scripts/render-guardrail-latency.py --check",
     ["python3", "scripts/render-guardrail-latency.py"],
     "regenerates the table of docs/performance/guardrail-latency.md from its JSON"),
    ("feature flag reference", "documentation checks", "python3 scripts/render-feature-flags.py --check",
     ["python3", "scripts/render-feature-flags.py"],
     "regenerates docs/variables.md from the flag catalog"),
    ("analytics store benchmark page", "documentation checks",
     "python3 scripts/bench-analytics-store.py render docs/benchmarks/analytics-store.json --page docs/benchmarks/analytics-store.md --check",
     ["python3", "scripts/bench-analytics-store.py", "render", "docs/benchmarks/analytics-store.json",
      "--page", "docs/benchmarks/analytics-store.md"],
     "regenerates the benchmark page's analytics-store tables from their JSON"),
    ("gateway store benchmark page", "documentation checks",
     "python3 scripts/bench-gateway-store.py render docs/benchmarks/gateway-store.json --page docs/benchmarks/analytics-store.md --check",
     ["python3", "scripts/bench-gateway-store.py", "render", "docs/benchmarks/gateway-store.json",
      "--page", "docs/benchmarks/analytics-store.md"],
     "regenerates the benchmark page's gateway-store tables from their JSON"),
    ("docs site copies", "release content", "python3 scripts/check-release-content.py --release-gate",
     ["npm", "--prefix", "docs-site", "run", "sync"],
     "copies the published pages of docs/ into the documentation site"),
    ("changelog twins", "release content", "python3 scripts/check-release-content.py --release-gate",
     ["python3", "scripts/check-release-content.py", "--fix"],
     "drops an unreleased changelog entry's twin that a merge left without its links"),
    ("gofmt", "Go static checks", "gofmt -l cmd internal api web scripts",
     ["gofmt", "-w", "cmd", "internal", "api", "web", "scripts"],
     "formats the Go files"),
    ("prettier", "console format", "npm --prefix web run format:check",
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

# Checks of the gate that fail on a file's content and have no fixer, each
# with the reason a tool cannot apply the fix.
NOT_FIXABLE = {
    "python3 scripts/verify-docs.py": "a missing title, a broken link or a change log section out of shape needs a person to write it",
    "python3 scripts/gate_select.py --check": "a new path needs a person to say which sections it can break",
    "go run ./cmd/loggingcheck": "a silent failure needs its owner or a reviewed rationale",
    "python3 scripts/check-security-inputs.py": "a changed security policy is re-pinned only after review (--write-policy-digests)",
    "python3 scripts/render-quota-development.py --check": "it renders and verifies; it writes no file",
    "python3 scripts/run-quickstart.py check": "the Quickstart's run markers are written with the page",
    "python3 scripts/check-config-parity.py": "its baseline only shrinks by closing a parity gap",
    "npm --prefix docs-site run check": "a broken link is fixed in the page that holds it",
    "python3 scripts/design-tokens.py check": "also checks contrast, which a person fixes; its stale files have the design tokens fixer",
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


def hint(section):
    """The fix commands of one gate section, for the gate's failure message."""
    lines = [f"  {command_text(command)}    ({what})" for _name, where, _check, command, what in FIXERS if where == section]
    if not lines:
        return ""
    return ("gate: a deterministic fix may apply to this section (scripts/gate_fix.py, in the isolated runner):\n"
            + "\n".join(lines))


def run(root, only=None):
    root = Path(root)
    known = [name for name, *_ in FIXERS]
    for name in only or ():
        if name not in known:
            raise FixError(f"no fixer named {name!r}; the fixers are: {', '.join(known)}")
    before = dirty(root)
    failed = []
    for name, section, _check, command, what in FIXERS:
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
            print(f"fix: {name} FAILED (exit {status}); gate section {section!r}; its command: {command_text(command)}", file=sys.stderr)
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
    parser.add_argument("--hint", metavar="SECTION", help="print the fix commands of a gate section")
    parser.add_argument("--root", type=Path, default=ROOT, help=argparse.SUPPRESS)
    args = parser.parse_args(argv)
    if args.list:
        for name, section, check, command, what in FIXERS:
            print(f"{name}\n  section: {section}\n  check:   {check}\n  fix:     {command_text(command)}\n  {what}")
        return 0
    if args.hint is not None:
        text = hint(args.hint)
        if text:
            print(text)
        return 0
    try:
        return run(args.root, args.only)
    except FixError as error:
        print(f"fix: {error}", file=sys.stderr)
        return 2


def _self_test():
    from pathlib import Path
    import re
    import sys
    import unittest

    ROOT = Path(__file__).resolve().parent.parent

    fix = sys.modules[__name__]

    import gate_records  # noqa: E402

    CHECKS = (ROOT / "scripts/quality-gate-checks.sh").read_text(encoding="utf-8")

    VERIFIES = re.compile(r"(?:\s--check\b|\s-check\b|\scheck$|format:check|^gofmt -l\b|cmd/timeoutcheck$|cmd/testhygiene$|"
                          r"cmd/loggingcheck$|verify-docs\.py$|check-security-inputs\.py$|check-config-parity\.py$|"
                          r"check-release-content\.py)")

    FUNCTION = re.compile(r"^(gate_[a-z_]+)\(\) \{\n(.*?)^\}", re.M | re.S)

    def section_commands(source):
        """{section: [command lines]} of the gate's checks script."""
        out = {}
        functions = dict(FUNCTION.findall(source))
        for name, _areas, body in gate_records.sections(source):
            lines = []
            expanded = []
            for line in body.splitlines():
                expanded += functions.get(line.strip(), line).splitlines()
            for line in expanded:
                line = line.strip()
                line = re.sub(r"^unformatted=\$\((.*)\)$", r"\1", line)
                if re.search(r"\s--self-test(?:-[a-z-]+)?(?:\s|$)", line):
                    continue
                if line.startswith(("python3 ", "go run ", "npm ", "gofmt ", "node ")):
                    lines.append(line)
            out.setdefault(name, []).extend(lines)
        return out

    class Registry(unittest.TestCase):

        def test_every_verifying_check_has_a_fixer_or_a_reason(self):
            fixed = {check for _name, _section, check, _command, _what in fix.FIXERS}
            sections = section_commands(CHECKS)
            missing = []
            for section, commands in sections.items():
                for command in commands:
                    if VERIFIES.search(command) and command not in fixed and command not in fix.NOT_FIXABLE:
                        missing.append(f"{section}: {command}")
            self.assertEqual(missing, [], "a check with a write mode needs a fixer in scripts/gate_fix.py (FIXERS), or its reason in NOT_FIXABLE")
            # A reason for a check the gate no longer runs is stale.
            every = {command for commands in sections.values() for command in commands}
            self.assertEqual(sorted(set(fix.NOT_FIXABLE) - every), [])

        def test_a_planted_check_without_a_fixer_is_caught(self):
            check = "python3 scripts/" + "render-planted.py --check"
            self_test = "python3 scripts/check-release-content.py --self-test"
            line = "go run ./cmd/loggingcheck\n"
            planted = CHECKS.replace(line, f"{line}{check}\n{self_test}\n", 1)
            self.assertNotEqual(planted, CHECKS)
            commands = [c for cs in section_commands(planted).values() for c in cs]
            self.assertIn(check, commands)
            self.assertTrue(VERIFIES.search(check))
            self.assertNotIn(check, fix.NOT_FIXABLE)
            self.assertNotIn(self_test, commands)

    suite = unittest.TestSuite([
        Registry('test_a_planted_check_without_a_fixer_is_caught'),
        Registry('test_every_verifying_check_has_a_fixer_or_a_reason'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    # Nothing of m7gtw runs on the development machine itself (AGENTS.md
    # rule 15): called directly on macOS, this refuses; scripts/sandbox.py run
    # runs it in the isolated runner.
    import platform
    if platform.system() == "Darwin":
        sys.exit("gate_fix.py: refused on this machine (AGENTS.md rule 15); run it in the isolated runner: scripts/sandbox.py run --writes GLOB -- python3 scripts/gate_fix.py")
    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
