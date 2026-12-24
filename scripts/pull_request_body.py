#!/usr/bin/env python3
"""What a pull request's description must state before it is opened.

A reader decides from the description whether to open the diff, so it says
what was checked and what was not (AGENTS.md rules 3 and 12). The
integration pipeline (scripts/integration-pipeline.py), the only way a pull
request is opened, refuses a description without this section:

    ## Verification

    - Ran: the commands or checks that ran, and their result
    - Real or stand-in: what ran against the real service, binary or
      provider, and what against a stand-in (a mock, a fixture, a stub)
    - Not verified: nothing
      (or: what was not verified, because of what, and who must lift it)

Each item is required, in any order, under a heading named Verification. An
item left as a placeholder is refused. `Not verified` is `nothing`, or it
says why with a `because`.

A change to a sensitive path (scripts/sensitive-paths.txt: the money path,
authentication and sessions, migrations, the workflows, the release) also
carries the record of the review AGENTS.md rule 2 asks for, by someone who
did not write it:

    ## Review record

    - Reviewer: who read it and did not write it (a person, or a second
      agent that did not write the change)
    - Read: what they read, naming each sensitive area the change touches
    - Result: the verdict, and what was found and settled

The pipeline refuses to open the pull request without it, and the CI's
review job (.github/workflows/pipeline.yml) checks the pull request's
description as it is now:

    pull_request_body.py --base BASE --head HEAD --body-file FILE
    pull_request_body.py --paths     checks the list against the tracked files

Exit status: 0 passed, 1 the record is missing or incomplete, 2 no verdict
(the list is malformed or stale, Git cannot read the range). Standard
library only.
"""
import argparse
import fnmatch
from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent

VERIFICATION = "Verification"
VERIFICATION_ITEMS = ("Ran", "Real or stand-in", "Not verified")
VERIFICATION_TEMPLATE = """## Verification

- Ran: <the commands or checks that ran, and their result>
- Real or stand-in: <what ran against the real thing, what against a stand-in>
- Not verified: <nothing, or what and because of what>
"""
SENSITIVE = "scripts/sensitive-paths.txt"
AREAS = ("money", "authentication", "migrations", "workflows", "release")
# What the list can never drop: the workflows that run the check, the check
# and the list, so that taking a path off the list needs a recorded review.
GUARDS = (".github/workflows/**", "scripts/pull_request_body.py", "scripts/sensitive-paths.txt")
REVIEW = "Review record"
REVIEW_ITEMS = ("Reviewer", "Read", "Result")
REVIEW_TEMPLATE = """## Review record

- Reviewer: <who read it and did not write it; a second agent that did not write the change counts>
- Read: <what they read, naming each area: {areas}>
- Result: <the verdict, and what was found and settled>
"""
PLACEHOLDER = re.compile(r"^<[^>\n]*>$|\b(?:TODO|TBD|FIXME)\b|^\W*$|^(?:n/?a|\?+|\.+|-+)$", re.I)
NOTHING = re.compile(r"^(?:nothing|none)\W*$", re.I)


def section(body, title):
    """The text under the heading `title`, up to the next heading; None when
    the description has no such heading. A line of a fenced code block is
    never a heading (a shell comment starts with `#` too)."""
    lines, fenced = body.splitlines(), False
    for number, line in enumerate(lines):
        if line.strip().startswith(("```", "~~~")):
            fenced = not fenced
        elif not fenced and re.fullmatch(rf"#{{1,6}}\s+{re.escape(title)}\s*:?\s*", line.strip(), re.I):
            rest = []
            for following in lines[number + 1:]:
                if following.strip().startswith(("```", "~~~")):
                    fenced = not fenced
                elif not fenced and re.match(r"#{1,6}\s", following.strip()):
                    break
                rest.append(following)
            return "\n".join(rest)
    return None


def items(text, labels):
    """{label: its text} for each `- Label: text` item of a section; an
    item's text runs to the next item."""
    pattern = re.compile(r"(?mi)^\s*[-*]\s*(?:\*\*)?(" + "|".join(re.escape(label) for label in labels)
                         + r")(?:\*\*)?\s*:(?:\*\*)?")
    found, marks = {}, list(pattern.finditer(text))
    for index, mark in enumerate(marks):
        end = marks[index + 1].start() if index + 1 < len(marks) else len(text)
        label = next(label for label in labels if label.lower() == mark.group(1).lower())
        found.setdefault(label, " ".join(text[mark.end():end].split()))
    return found


def item_problems(found, labels, heading):
    problems = []
    for label in labels:
        if label not in found:
            problems.append(f"{heading}: no `- {label}:` item")
        elif PLACEHOLDER.search(found[label]):
            problems.append(f"{heading}: `{label}` is empty or a placeholder")
    return problems


def verification_problems(body):
    """Why the description's verification section is not acceptable; an
    empty list when it is."""
    text = section(body, VERIFICATION)
    if text is None:
        return [f"no `## {VERIFICATION}` section"]
    found = items(text, VERIFICATION_ITEMS)
    problems = item_problems(found, VERIFICATION_ITEMS, VERIFICATION)
    if problems:
        return problems
    if len(found["Ran"].split()) < 3:
        problems.append(f"{VERIFICATION}: `Ran` names what ran and its result, in at least three words")
    if len(found["Real or stand-in"].split()) < 2:
        problems.append(f"{VERIFICATION}: `Real or stand-in` says which of the two each check used")
    if not NOTHING.match(found["Not verified"]) and not re.search(r"\bbecause\b", found["Not verified"], re.I):
        problems.append(f"{VERIFICATION}: `Not verified` is `nothing`, or says what was not verified and why "
                        "(`... because ...`)")
    return problems


class NoVerdict(Exception):
    pass


def sensitive_patterns(text):
    """[(area, pattern)] of scripts/sensitive-paths.txt."""
    found = []
    for number, line in enumerate(text.splitlines(), 1):
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        fields = [field.strip() for field in line.split("|")]
        if len(fields) != 2 or fields[0] not in AREAS or not fields[1]:
            raise NoVerdict(f"{SENSITIVE}:{number}: want `area | pattern`, the area one of {', '.join(AREAS)}")
        stem = fields[1].removesuffix("/**")
        if "*" in stem.rpartition("/")[0] or (fields[1].endswith("/**") and "*" in stem):
            raise NoVerdict(f"{SENSITIVE}:{number}: `*` is for the last name of a pattern, or `dir/**`")
        found.append((fields[0], fields[1]))
    missing = [pattern for pattern in GUARDS if ("workflows", pattern) not in found]
    if missing:
        raise NoVerdict(f"{SENSITIVE}: the list must keep `workflows | {missing[0]}`: what guards main, this list "
                        "and its check among it, is sensitive itself")
    return found


def matches(path, pattern):
    if pattern.endswith("/**"):
        return path.startswith(pattern[:-2])
    folder, _, name = pattern.rpartition("/")
    path_folder, _, path_name = path.rpartition("/")
    return folder == path_folder and fnmatch.fnmatchcase(path_name, name)


def touched(changed, patterns):
    """{area: the changed paths it holds}, for the areas a change touches."""
    found = {}
    for path in changed:
        for area, pattern in patterns:
            if matches(path, pattern) and path not in found.setdefault(area, []):
                found[area].append(path)
    return {area: found[area] for area in AREAS if area in found}


def stale_patterns(patterns, tracked):
    return [pattern for _area, pattern in patterns if not any(matches(path, pattern) for path in tracked)]


def review_problems(body, areas):
    """Why the description lacks the review record for the
    sensitive areas the change touches; an empty list when it has it."""
    if not areas:
        return []
    text = section(body, REVIEW)
    if text is None:
        return [f"no `## {REVIEW}` section"]
    found = items(text, REVIEW_ITEMS)
    problems = item_problems(found, REVIEW_ITEMS, REVIEW)
    if problems:
        return problems
    unread = [area for area in areas if not re.search(rf"\b{area}\b", found["Read"], re.I)]
    if unread:
        problems.append(f"{REVIEW}: `Read` does not name the area{'s' if len(unread) > 1 else ''} {', '.join(unread)}")
    if len(found["Result"].split()) < 3:
        problems.append(f"{REVIEW}: `Result` gives the verdict and what was found, in at least three words")
    return problems


def review_template(areas):
    return REVIEW_TEMPLATE.format(areas=", ".join(areas))


def git_lines(root, *args):
    done = subprocess.run(["git", *args], cwd=root, capture_output=True)
    if done.returncode:
        raise NoVerdict(f"git {' '.join(args)} failed: {done.stderr.decode('utf-8', 'replace').strip()[-300:]}")
    return [name for name in done.stdout.decode("utf-8", "surrogateescape").split("\0") if name]


def changed_paths(root, base, head):
    """Every path the range adds, changes, removes or renames (both names),
    from where the head left the base."""
    return git_lines(root, "diff", "--name-only", "--no-renames", "-z", "--end-of-options", f"{base}...{head}", "--")


def read_patterns(root):
    try:
        return sensitive_patterns((Path(root) / SENSITIVE).read_text(encoding="utf-8"))
    except OSError:
        raise NoVerdict(f"{SENSITIVE} is missing") from None


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--root", type=Path, default=ROOT)
    parser.add_argument("--paths", action="store_true", help="check the list against the tracked files")
    parser.add_argument("--base", help="the pull request's base commit")
    parser.add_argument("--head", help="the pull request's head commit")
    parser.add_argument("--body-file", type=Path, help="the pull request's description")
    args = parser.parse_args(argv)
    try:
        patterns = read_patterns(args.root)
        stale = stale_patterns(patterns, git_lines(args.root, "ls-files", "-z"))
        if stale:
            raise NoVerdict(f"{SENSITIVE}: no tracked file matches {', '.join(stale)}; follow the rename or remove the line")
        if args.paths:
            print(f"sensitive paths: {len(patterns)} patterns, each matching a tracked file")
            return 0
        if not (args.base and args.head and args.body_file):
            raise NoVerdict("want --paths, or --base, --head and --body-file")
        areas = touched(changed_paths(args.root, args.base, args.head), patterns)
        try:
            body = args.body_file.read_text(encoding="utf-8")
        except (OSError, UnicodeDecodeError) as error:
            raise NoVerdict(f"{args.body_file} cannot be read: {error}") from None
    except NoVerdict as error:
        print(f"review record: no verdict: {error}", file=sys.stderr)
        return 2
    if not areas:
        print("review record: the change touches no sensitive path; none is needed")
        return 0
    for area, paths in areas.items():
        more = f" and {len(paths) - 3} more" if len(paths) > 3 else ""
        print(f"review record: the change touches {area}: {', '.join(paths[:3])}{more}")
    problems = review_problems(body, list(areas))
    if problems:
        for problem in problems:
            print(problem, file=sys.stderr)
        print("review record: a change to a sensitive path carries the record of the review by someone who "
              "did not write it (AGENTS.md rule 2). Add to the pull request's description:\n\n"
              + review_template(list(areas)), file=sys.stderr)
        return 1
    print(f"review record: present for {', '.join(areas)}")
    return 0


def _self_test():
    import contextlib
    import io
    from pathlib import Path
    import subprocess
    import tempfile
    import unittest

    ROOT = Path(__file__).resolve().parent.parent

    body = sys.modules[__name__]

    GOOD = """What the change does.

## Verification

- Ran: go test ./internal/gateway in the runner, 212 tests passed
- Real or stand-in: a real PostgreSQL in the runner; the provider is a stand-in
- Not verified: the Windows executable, because no Windows runner exists; a maintainer starts it at the next tag
"""

    def edited(old, new):
        assert old in GOOD
        return GOOD.replace(old, new)

    class Verification(unittest.TestCase):

        def test_a_complete_section_is_accepted(self):
            self.assertEqual(body.verification_problems(GOOD), [])
            for text in (edited("- Not verified: the Windows executable, because no Windows runner exists; a maintainer starts it at the next tag",
                                "- Not verified: nothing"),
                         edited("- Not verified: the Windows", "- Not verified: None.\n\n## Notes\n\nthe Windows"),
                         edited("## Verification", "### verification:"),
                         edited("- Ran:", "* **Ran**:"), edited("- Ran:", "- **Ran:**"),
                         # An item may run over several lines, and the order is free.
                         edited("in the runner, 212", "in the runner,\n  212"),
                         "## Verification\n- Not verified: nothing\n- Real or stand-in: all real\n- Ran: the site build",
                         # A command block with a shell comment does not end the section.
                         edited("- Real or stand-in:", "\n  ```sh\n  # in the runner\n  go test ./internal/gateway\n  ```\n- Real or stand-in:"),
                         # Angle brackets in a measurement are not a placeholder.
                         edited("212 tests passed", "212 tests passed, p95 < 5 ms and rps > 100")):
                with self.subTest(text=text):
                    self.assertEqual(body.verification_problems(text), [])

        def test_a_missing_section_or_item_is_refused(self):
            self.assertEqual(body.verification_problems(""), ["no `## Verification` section"])
            self.assertEqual(body.verification_problems("Tested by hand.\n\nVerification: all good\n"),
                             ["no `## Verification` section"])
            self.assertEqual(body.verification_problems("## Verification\n\nEverything passed.\n"),
                             [f"Verification: no `- {label}:` item" for label in body.VERIFICATION_ITEMS])
            self.assertEqual(body.verification_problems(edited("- Real or stand-in: a real PostgreSQL in the runner; the provider is a stand-in\n", "")),
                             ["Verification: no `- Real or stand-in:` item"])
            # An item under another heading is not the section's.
            self.assertEqual(body.verification_problems(edited("- Not verified:", "## Other\n\n- Not verified:")),
                             ["Verification: no `- Not verified:` item"])

    REVIEWED = GOOD + """
## Review record

- Reviewer: a second agent session that did not write the change
- Read: the diff of the workflows and migrations paths, and the store guide
- Result: no confirmed correctness problem; one candidate refuted by the lock test
"""

    class Command(unittest.TestCase):

        """A scratch repository with the real list: a base commit and a branch."""

        def setUp(self):
            self.tmp = tempfile.TemporaryDirectory()
            self.addCleanup(self.tmp.cleanup)
            self.root = Path(self.tmp.name)
            tracked = body.git_lines(ROOT, "ls-files", "-z")
            # One tracked file per pattern, so the list is not stale here.
            for _area, pattern in body.read_patterns(ROOT):
                self.write(next(path for path in tracked if body.matches(path, pattern)), "x\n")
            self.write("internal/store/migration_runner.go", "x\n")
            self.write("scripts/sensitive-paths.txt", (ROOT / body.SENSITIVE).read_text(encoding="utf-8"))
            self.write("docs\x2fpage.md", "a page\n")
            self.git("init", "-q", "-b", "main")
            self.base = self.commit("base")

        def write(self, name, text):
            (self.root / name).parent.mkdir(parents=True, exist_ok=True)
            (self.root / name).write_text(text, encoding="utf-8")

        def git(self, *args):
            return subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", *args],
                                  cwd=self.root, check=True, capture_output=True, text=True).stdout.strip()

        def commit(self, message):
            self.git("add", "-A")
            self.git("commit", "-qm", message)
            return self.git("rev-parse", "HEAD")

        def run_check(self, text, head, *extra):
            self.write("body.md", text)
            out, errors = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(errors):
                status = body.main(["--root", str(self.root), "--base", self.base, "--head", head,
                                    "--body-file", str(self.root / "body.md"), *extra])
            return status, out.getvalue() + errors.getvalue()

        def test_a_change_to_a_sensitive_path_needs_the_record(self):
            self.write(".github/workflows/pipeline.yml", "changed\n")
            self.write("internal/store/migration_runner.go", "changed\n")
            head = self.commit("workflow and migration")
            status, output = self.run_check(GOOD, head)
            self.assertEqual(status, 1)
            self.assertIn("the change touches migrations: internal/store/migration_runner.go", output)
            self.assertIn("the change touches workflows: .github/workflows/pipeline.yml", output)
            self.assertIn("no `## Review record` section", output)
            self.assertIn("naming each area: migrations, workflows", output)
            status, output = self.run_check(REVIEWED, head)
            self.assertEqual(status, 0, output)
            self.assertIn("review record: present for migrations, workflows", output)

        def test_a_change_elsewhere_passes_without_one(self):
            self.write("docs\x2fpage.md", "another page\n")
            status, output = self.run_check("", self.commit("docs"))
            self.assertEqual(status, 0, output)
            self.assertIn("touches no sensitive path", output)

    suite = unittest.TestSuite([
        Verification('test_a_complete_section_is_accepted'),
        Verification('test_a_missing_section_or_item_is_refused'),
        Command('test_a_change_elsewhere_passes_without_one'),
        Command('test_a_change_to_a_sensitive_path_needs_the_record'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
