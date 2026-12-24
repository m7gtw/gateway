#!/usr/bin/env python3
"""Keep personal and private data out of the files that leave this repository.

Two kinds of patterns:

* generic shapes, versioned here: a macOS or Linux home path, a temporary
  directory of one machine, a link to a private claude.ai page, a ticket of
  the operator's own lab, a personal e-mail address, an AWS account number
  outside AWS's documented examples;
* private literals, never versioned: the maintainers' names and usernames, cloud
  project and account ids, host names. They come from the file named by
  PRIVATE_DATA_FILE or from the PRIVATE_DATA_VALUES environment variable (a
  CI secret). One regular expression per line, case-insensitive; "#" starts
  a comment.

Every file is read whatever its size; text that is not UTF-8 is read as
Latin-1 rather than skipped, a binary file is searched in its printable runs
(line numbers then count runs), and every file name is checked.

A finding prints the path, the line number and the pattern's name, never the
matched text, so a CI log of the public repository cannot repeat a private
value. Without the private list the check fails under CI (CI or
GITHUB_ACTIONS set, or --require-list): a missing secret is a configuration
error, never a pass. On a workstation without the list it runs the generic
shapes and says that the literals were not checked.

scripts/private-data-allowed.txt lists the exceptions, one per line:
    <glob>                 the whole file may hold private data (records)
    <glob> <regex>         a line of a matching file that matches <regex>
Every entry carries its reason in a comment above it.

--commits RANGE also checks the commits of RANGE: author and committer
names and addresses must be the project's neutral identity (m7gtw
<noreply@m7gtw.com>) or a GitHub bot's (its name and its noreply address;
as committer also GitHub's web-flow identity), and names and messages pass
the same patterns.
"""
import argparse
import fnmatch
import os
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
# The default list file, a path of the development repository only.
PRIVATE_LIST = None
ALLOWED = Path("scripts/private-data-allowed.txt")
# AWS's documented example accounts, used across the docs and tests.
AWS_EXAMPLES = {"111122223333", "123456789012", "000000000000", "210987654321", "444455556666", "999999999999"}
# Identities a public commit may carry: the project's neutral identity and
# GitHub's bots (Dependabot) as authors; as committer also GitHub's web-flow
# identity, which commits what Dependabot and the web interface write.
NEUTRAL = ("m7gtw", "noreply@m7gtw.com")
BOT_EMAIL = re.compile(r"^\d+\+([A-Za-z0-9-]+\[bot\])@users\.noreply\.github\.com$")
WEB_FLOW_COMMITTER = ("GitHub", "noreply@github.com")


def neutral_identity(name, mail, committer):
    """The project's identity, a GitHub bot under its own name, or (as
    committer only) GitHub's web-flow identity."""
    if (name, mail) == NEUTRAL or (committer and (name, mail) == WEB_FLOW_COMMITTER):
        return True
    bot = BOT_EMAIL.match(mail)
    return bool(bot) and name == bot.group(1)

GENERIC = [
    ("home-path-macos", re.compile(r"/Users/(?!Shared/|runner/|you/|<)[A-Za-z0-9._-]+/")),
    ("home-path-linux", re.compile(r"/home/(?!node/|runner/|gw/|nonroot/|user/|ubuntu/|you/|<)[a-z][a-z0-9_-]{1,31}/")),
    ("machine-temp-dir", re.compile(r"/private/(?:tmp|var/folders)/|/var/folders/[a-z0-9_]{2}/")),
    ("private-claude-link", re.compile(r"claude\.ai/(?:artifact|chat|project|code|design|share|public)\b", re.I)),
    ("lab-ticket", re.compile(r"\bHOME-\d{2,}\b")),
    ("private-lab", re.compile(r"\bhome-?lab\b", re.I)),
    ("personal-mail", re.compile(r"[A-Za-z0-9._%+-]+@(?:hotmail|gmail|outlook|icloud|yahoo|live|proton(?:mail)?)\.(?:com|me|com\.br)\b", re.I)),
    ("aws-account", re.compile(r"arn:aws[a-z-]*:[a-z0-9-]+:[a-z0-9-]*:(\d{12}):|\b(?:account[_ -]?id|aws[_ -]?account)\b[\"'\s:=]+(\d{12})\b", re.I)),
]


def file_text(data):
    """The text to search in a file's bytes. Text that is not UTF-8 is read
    as Latin-1, never skipped. A binary file (a NUL byte in its first 8 KiB)
    is searched in its printable runs of eight characters or more, as
    strings(1) shows them: a path or a name embedded in it is found, and
    compressed bytes make no chance match."""
    if b"\0" in data[:8192]:
        return "\n".join(run.decode("ascii") for run in re.findall(rb"[\x20-\x7e]{8,}", data))
    try:
        return data.decode("utf-8")
    except UnicodeDecodeError:
        return data.decode("latin-1")


def in_ci():
    return bool(os.environ.get("CI") or os.environ.get("GITHUB_ACTIONS"))


def load_private(root):
    """The private literal patterns and where they came from, or (None, reason)."""
    text, source = None, None
    named = os.environ.get("PRIVATE_DATA_FILE")
    if named:
        if not Path(named).is_file():
            return None, f"PRIVATE_DATA_FILE={named} does not exist"
        text, source = Path(named).read_text(encoding="utf-8"), "PRIVATE_DATA_FILE"
    elif os.environ.get("PRIVATE_DATA_VALUES"):
        text, source = os.environ["PRIVATE_DATA_VALUES"], "PRIVATE_DATA_VALUES"
    else:
        # Only the scanned tree's own list: a tree elsewhere (a test's, an
        # export's) names its list, so this repository's never stands in.
        for base in (root,) if PRIVATE_LIST else ():
            if (base / PRIVATE_LIST).is_file():
                text, source = (base / PRIVATE_LIST).read_text(encoding="utf-8"), str(PRIVATE_LIST)
                break
    if text is None:
        return None, "no private list (PRIVATE_DATA_FILE or PRIVATE_DATA_VALUES)"
    patterns = []
    for number, raw in enumerate(text.splitlines(), 1):
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        try:
            patterns.append((f"private value #{len(patterns) + 1}", re.compile(line, re.I)))
        except re.error as err:
            raise SystemExit(f"private list from {source}, entry {number}: invalid regex ({err})")
    if not patterns:
        return None, f"the private list from {source} is empty"
    return patterns, source


def load_allowed(root):
    path = root / ALLOWED
    if not path.is_file():
        path = ROOT / ALLOWED
    whole, lines = [], []
    if not path.is_file():
        return whole, lines
    for raw in path.read_text(encoding="utf-8").splitlines():
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        glob, _, regex = line.partition(" ")
        if regex.strip():
            lines.append((glob, re.compile(regex.strip())))
        else:
            whole.append(glob)
    return whole, lines


def list_files(root):
    if (root / ".git").exists():
        out = subprocess.run(["git", "ls-files", "-co", "--exclude-standard"], cwd=root,
                             capture_output=True, text=True, check=True).stdout
        return sorted(p for p in out.splitlines() if (root / p).is_file())
    return sorted(str(p.relative_to(root)) for p in root.rglob("*")
                  if p.is_file() and ".git" not in p.relative_to(root).parts)


def aws_hit(match):
    account = match.group(1) or match.group(2)
    return account not in AWS_EXAMPLES


def scan_text(text, patterns):
    """Yield (line number, pattern name) for every finding in text."""
    for number, line in enumerate(text.splitlines(), 1):
        for name, rx in patterns:
            for m in rx.finditer(line):
                if name == "aws-account" and not aws_hit(m):
                    continue
                yield number, name, line
                break


def scan_files(root, patterns):
    whole, allowed_lines = load_allowed(root)
    findings, scanned = [], 0
    for rel in list_files(root):
        if any(fnmatch.fnmatch(rel, g) for g in whole):
            continue
        text = file_text((root / rel).read_bytes())
        scanned += 1
        for number, name, line in scan_text(rel + "\n" + text, patterns):
            if number == 1:
                findings.append(f"{rel}: file name: {name}")
                continue
            if any(fnmatch.fnmatch(rel, g) and rx.search(line) for g, rx in allowed_lines):
                continue
            findings.append(f"{rel}:{number - 1}: {name}")
    return findings, scanned


def scan_commits(root, rev_range, patterns):
    fmt = "%H%x1f%an%x1f%ae%x1f%cn%x1f%ce%x1f%B%x1e"
    out = subprocess.run(["git", "log", f"--format={fmt}", rev_range], cwd=root,
                         capture_output=True, text=True, check=True).stdout
    findings = []
    for record in out.split("\x1e"):
        record = record.strip("\n")
        if not record:
            continue
        sha, aname, author, cname, committer, message = record.split("\x1f", 5)
        for role, name, mail in (("author", aname, author), ("committer", cname, committer)):
            if not neutral_identity(name, mail, role == "committer"):
                findings.append(f"commit {sha[:12]}: {role} name and address are not the project's neutral identity")
            for _, pattern, _ in scan_text(name + " " + mail, patterns):
                findings.append(f"commit {sha[:12]}: {role} identity: {pattern}")
        for number, name, _ in scan_text(message, patterns):
            findings.append(f"commit {sha[:12]}: message line {number}: {name}")
    return findings


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--root", type=Path, default=ROOT, help="tree to scan (a Git checkout or a plain directory)")
    parser.add_argument("--require-list", action="store_true", help="fail without the private list (implied under CI)")
    parser.add_argument("--commits", metavar="RANGE", help="also check the commits of RANGE")
    args = parser.parse_args(argv)
    root = args.root.resolve()
    patterns = list(GENERIC)
    private, source = load_private(root)
    if private is None:
        if args.require_list or in_ci():
            print(f"private data: {source}; under CI the list is required (secret PRIVATE_DATA_VALUES)", file=sys.stderr)
            return 2
        print(f"private data: {source}; only the generic shapes were checked")
    else:
        patterns += private
    findings, scanned = scan_files(root, patterns)
    if args.commits:
        findings += scan_commits(root, args.commits, patterns)
    if findings:
        print("\n".join(findings), file=sys.stderr)
        print(f"private data: {len(findings)} finding(s)", file=sys.stderr)
        return 1
    literals = f", {len(private)} private values from {source}" if private else ""
    print(f"private data OK ({scanned} files, {len(GENERIC)} generic shapes{literals})")
    return 0


def _self_test():
    import os
    import subprocess
    import sys
    import tempfile
    import unittest
    from pathlib import Path

    ROOT = Path(__file__).resolve().parent.parent

    SCRIPT = ROOT / "scripts/check-private-data.py"

    check = sys.modules[__name__]

    HOME = "/" + "Users/alice/projects/x"

    LITERAL = "zz-private-" + "project-42"

    class Tree:
        def __init__(self, files):
            self.dir = Path(tempfile.mkdtemp(prefix="private-data-"))
            for rel, text in files.items():
                path = self.dir / rel
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(text, encoding="utf-8")
            self.values = self.dir.parent / (self.dir.name + "-values.txt")
            self.values.write_text("# synthetic\n" + LITERAL + "\n", encoding="utf-8")

        def run(self, *args, env=None, values=True):
            base = {k: v for k, v in os.environ.items() if k not in ("CI", "GITHUB_ACTIONS", "PRIVATE_DATA_FILE", "PRIVATE_DATA_VALUES")}
            if values:
                base["PRIVATE_DATA_FILE"] = str(self.values)
            base.update(env or {})
            return subprocess.run([sys.executable, str(SCRIPT), "--root", str(self.dir), *args],
                                  capture_output=True, text=True, env=base, timeout=60)

    class GenericShapes(unittest.TestCase):

        def finds(self, text):
            return [name for _, name, _ in check.scan_text(text, check.GENERIC)]

        def test_each_shape_is_found(self):
            cases = {
                "home-path-macos": f"cd {HOME}/repo",
                "home-path-linux": "/" + "home/alice/.env",
                "machine-temp-dir": "/" + "private/tmp/run",
                "private-claude-link": "https://claude" + ".ai/artifact/abc",
                "lab-ticket": "see HOME" + "-900",
                "private-lab": "the home" + "lab tunnel",
                "personal-mail": "alice" + "@gmail.com",
                "aws-account": "arn:aws:iam::" + "987654321098" + ":role/x",
            }
            for name, text in cases.items():
                with self.subTest(name=name):
                    self.assertIn(name, self.finds(text))
            self.assertIn("machine-temp-dir", self.finds("/" + "private/var/folders/x/T/run"))

        def test_documented_examples_pass(self):
            for text in ("arn:aws:iam::123456789012:role/x", "account_id: 111122223333", "/home/node/app",
                         "/home/runner/work", "/Users/Shared/data", "contact@m7gtw.com", "export TMPDIR=$TMPDIR",
                         # A system socket is no temporary directory of this machine.
                         "/" + "private/var/run/mDNSResponder"):
                with self.subTest(text=text):
                    self.assertEqual(self.finds(text), [])

    class Files(unittest.TestCase):

        def test_fails_closed_under_ci_without_the_list(self):
            tree = Tree({"a.go": "package a\n"})
            for env in ({"CI": "true"}, {"GITHUB_ACTIONS": "true"}):
                with self.subTest(env=env):
                    result = tree.run(env=env, values=False)
                    self.assertEqual(result.returncode, 2, result.stdout)
                    self.assertIn("required", result.stderr)
            self.assertEqual(tree.run("--require-list", values=False).returncode, 2)

    suite = unittest.TestSuite([
        GenericShapes('test_documented_examples_pass'),
        GenericShapes('test_each_shape_is_found'),
        Files('test_fails_closed_under_ci_without_the_list'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    raise SystemExit(main())
