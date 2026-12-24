#!/usr/bin/env python3
"""scripts/pull_request_body.py: the description of a pull request states
what was verified, and a change to a sensitive path carries the record of
its review by a second reader; each way of not stating them is refused.

The list of sensitive paths is the real one, checked against the tracked
files; the command runs on a scratch repository whose branch touches a
workflow, a migration or nothing sensitive. Offline.
"""
import contextlib
import importlib.util
import io
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("pull_request_body", ROOT / "scripts/pull_request_body.py")
body = importlib.util.module_from_spec(spec)
spec.loader.exec_module(body)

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

    def test_a_placeholder_is_refused(self):
        self.assertEqual(body.verification_problems(body.VERIFICATION_TEMPLATE),
                         [f"Verification: `{label}` is empty or a placeholder" for label in body.VERIFICATION_ITEMS])
        for value in ("", "TODO", "tbd later", "n/a", "...", "?"):
            with self.subTest(value=value):
                self.assertEqual(body.verification_problems(edited("go test ./internal/gateway in the runner, 212 tests passed", value)),
                                 ["Verification: `Ran` is empty or a placeholder"])

    def test_each_item_says_what_it_must(self):
        self.assertIn("at least three words", body.verification_problems(
            edited("go test ./internal/gateway in the runner, 212 tests passed", "tests passed"))[0])
        self.assertIn("which of the two", body.verification_problems(
            edited("a real PostgreSQL in the runner; the provider is a stand-in", "yes"))[0])
        # What was not verified comes with its reason.
        self.assertIn("because", body.verification_problems(
            edited(", because no Windows runner exists; a maintainer starts it at the next tag", ""))[0])


REVIEWED = GOOD + """
## Review record

- Reviewer: a second agent session that did not write the change
- Read: the diff of the workflows and migrations paths, and the store guide
- Result: no confirmed correctness problem; one candidate refuted by the lock test
"""


class SensitivePaths(unittest.TestCase):
    PATTERNS = body.read_patterns(ROOT)

    def areas(self, *paths):
        return list(body.touched(paths, self.PATTERNS))

    def test_the_list_names_the_five_areas_and_follows_the_tree(self):
        self.assertEqual({area for area, _pattern in self.PATTERNS}, set(body.AREAS))
        tracked = body.git_lines(ROOT, "ls-files", "-z")
        self.assertEqual(body.stale_patterns(self.PATTERNS, tracked), [])
        self.assertEqual(body.stale_patterns(self.PATTERNS + [("money", "internal/gone/**"), ("release", "scripts/no-*.sh")],
                                             tracked), ["internal/gone/**", "scripts/no-*.sh"])

    def test_each_area_s_paths(self):
        for path, area in (("internal/store/quota_ledger.go", "money"), ("internal/usagerepo/valuation.go", "money"),
                           ("internal/gateway/stream_usage_inject.go", "money"), ("internal/gateway/pricing.go", "money"),
                           ("internal/gateway/organization_budgets.go", "money"), ("internal/store/customer_multibudget.go", "money"),
                           ("internal/store/oidc_providers.go", "authentication"), ("internal/store/native_mfa.go", "authentication"),
                           ("internal/cloudauth/token.go", "authentication"), ("ee/secretmanager/sources.go", "authentication"),
                           ("cmd/gateway/migrate.go", "migrations"),
                           ("deploy/helm/gateway/templates/migrations.yaml", "migrations"),
                           ("internal/gateway/jwt_verify.go", "authentication"), ("ee/sso/federated_jit.go", "authentication"),
                           ("internal/consolesession/session.go", "authentication"),
                           ("internal/store/migration_runner.go", "migrations"), ("internal/store/skills_schema.go", "migrations"),
                           (".github/workflows/pipeline.yml", "workflows"), (".github/workflows/new.yml", "workflows"),
                           ("scripts/sensitive-paths.txt", "workflows"), (".github/ruleset.json", "workflows"),
                           ("scripts/publish-release-image.sh", "release"), ("scripts/release-evidence.py", "release"),
                           ("Dockerfile", "release")):
            with self.subTest(path=path):
                self.assertEqual(self.areas(path), [area])
        # A file in two areas counts in both; the areas come in the list's order.
        self.assertEqual(self.areas("internal/store/quota_schema.go"), ["money", "migrations"])
        self.assertEqual(self.areas("Dockerfile", "docs/ci.md", "internal/gateway/auth.go"), ["authentication", "release"])
        for path in ("docs/ci.md", "internal/gateway/server.go", "web/src/App.tsx", "internal/store/agents.go",
                     "scripts/check-task-ids.py", "deploy/Dockerfile", "internal/gateway/sub/auth.go",
                     "x/.github/workflows/pipeline.yml", "release/next-version"):
            with self.subTest(path=path):
                self.assertEqual(self.areas(path), [])

    def test_a_malformed_list_is_no_verdict(self):
        guards = "".join(f"workflows | {pattern}\n" for pattern in body.GUARDS)
        self.assertEqual(len(body.sensitive_patterns("# a comment\n\n" + guards + "money | internal/x/**\n")), 4)
        for text in (guards + "money internal/x/**\n", guards + "payments | internal/x/**\n", guards + "money |\n",
                     guards + "money | internal/*/x.go\n", guards + "money | internal/x*/**\n", ""):
            with self.subTest(text=text), self.assertRaises(body.NoVerdict):
                body.sensitive_patterns(text)

    def test_the_list_cannot_drop_what_guards_it(self):
        text = (ROOT / body.SENSITIVE).read_text(encoding="utf-8")
        for pattern in body.GUARDS:
            line = f"workflows | {pattern}\n"
            self.assertIn(line, text)
            with self.subTest(pattern=pattern), self.assertRaisesRegex(body.NoVerdict, "must keep"):
                body.sensitive_patterns(text.replace(line, ""))


class Review(unittest.TestCase):
    def test_a_change_outside_the_sensitive_paths_needs_no_record(self):
        self.assertEqual(body.review_problems("", []), [])

    def test_a_complete_record_is_accepted(self):
        self.assertEqual(body.review_problems(REVIEWED, ["migrations", "workflows"]), [])
        self.assertEqual(body.review_problems(REVIEWED.replace("- Reviewer:", "* **Reviewer:**"), ["workflows"]), [])

    def test_a_missing_or_empty_record_is_refused(self):
        self.assertEqual(body.review_problems(GOOD, ["money"]), ["no `## Review record` section"])
        self.assertEqual(body.review_problems(GOOD + "\nReviewed by a colleague.\n", ["money"]),
                         ["no `## Review record` section"])
        self.assertEqual(body.review_problems(REVIEWED.replace("- Reviewer: a second agent session that did not write the change\n", ""),
                                              ["workflows"]), ["Review record: no `- Reviewer:` item"])
        self.assertEqual(body.review_problems(GOOD + "\n" + body.review_template(["money"]), ["money"]),
                         [f"Review record: `{label}` is empty or a placeholder" for label in body.REVIEW_ITEMS])
        self.assertIn("naming each area: money, release", body.review_template(["money", "release"]))

    def test_the_record_names_each_area_it_covers_and_its_result(self):
        self.assertEqual(body.review_problems(REVIEWED, ["money", "workflows", "release"]),
                         ["Review record: `Read` does not name the areas money, release"])
        self.assertEqual(body.review_problems(REVIEWED.replace("no confirmed correctness problem; one candidate refuted by the lock test", "fine"),
                                              ["workflows"]),
                         ["Review record: `Result` gives the verdict and what was found, in at least three words"])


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
        self.write("docs/page.md", "a page\n")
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
        self.write("docs/page.md", "another page\n")
        status, output = self.run_check("", self.commit("docs"))
        self.assertEqual(status, 0, output)
        self.assertIn("touches no sensitive path", output)

    def test_a_file_moved_out_of_or_removed_from_a_sensitive_path_counts(self):
        self.git("mv", "internal/store/migration_runner.go", "internal/store/runner.go")
        moved = self.commit("moved")
        self.assertEqual(body.changed_paths(self.root, self.base, moved),
                         ["internal/store/migration_runner.go", "internal/store/runner.go"])
        status, output = self.run_check(GOOD, moved)
        self.assertEqual(status, 1)
        self.assertIn("the change touches migrations: internal/store/migration_runner.go", output)

    def test_a_pattern_whose_last_file_is_gone_is_no_verdict(self):
        self.git("rm", "-q", "Dockerfile")
        status, output = self.run_check(REVIEWED, self.commit("no Dockerfile"))
        self.assertEqual(status, 2)
        self.assertIn("no tracked file matches Dockerfile", output)

    def test_only_what_the_branch_changed_counts(self):
        """The base moved on after the branch was cut: its changes are not
        the pull request's."""
        self.git("checkout", "-q", "-b", "change")
        self.write("docs/page.md", "another page\n")
        head = self.commit("docs")
        self.git("checkout", "-q", "main")
        self.write("Dockerfile", "changed on main\n")
        self.base = self.commit("main moved")
        self.assertEqual(self.run_check("", head)[0], 0)

    def test_no_verdict(self):
        head = self.git("rev-parse", "HEAD")
        self.assertEqual(self.run_check(REVIEWED, "no-such-commit")[0], 2)
        with contextlib.redirect_stderr(io.StringIO()) as errors:
            self.assertEqual(body.main(["--root", str(self.root), "--base", self.base, "--head", head]), 2)
            self.assertEqual(body.main(["--root", str(self.root), "--base", self.base, "--head", head,
                                        "--body-file", str(self.root / "absent.md")]), 2)
        self.assertIn("cannot be read", errors.getvalue())
        (self.root / "scripts/sensitive-paths.txt").unlink()
        self.assertEqual(self.run_check(REVIEWED, head)[0], 2)

    def test_the_real_list_matches_the_real_tree(self):
        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(body.main(["--paths"]), 0)
        self.assertIn("each matching a tracked file", out.getvalue())


class Workflow(unittest.TestCase):
    def test_the_review_job_checks_the_description_as_it_is_now(self):
        ci = (ROOT / ".github/workflows/pipeline.yml").read_text(encoding="utf-8")
        review = ci.split("\n  review:\n", 1)[1].split("\n  dependency-review:\n", 1)[0]
        self.assertIn("    if: github.event_name == 'pull_request'", review)
        read = review.split("      - name: The pull request's description, as it is now\n", 1)[1].split("\n      - ", 1)[0]
        step = review.split("      - name: Sensitive paths carry their review record\n", 1)[1].split("\n      - ", 1)[0]
        self.assertIn('run: gh api "repos/$REPOSITORY/pulls/$NUMBER" --jq \'.body // ""\' > "$RUNNER_TEMP/pull-request-body.md"', read)
        self.assertIn('python3 scripts/pull_request_body.py --base "$BASE" --head "$HEAD" '
                      '--body-file "$RUNNER_TEMP/pull-request-body.md"', step)
        # The step that runs the pull request's code holds no token.
        self.assertIn("GH_TOKEN", read)
        self.assertNotIn("GH_TOKEN", step)
        self.assertNotIn("github.token", step)
        # The description is read live, never from the event payload.
        self.assertNotIn("github.event.pull_request.body", ci)
        self.assertIn("      pull-requests: read", review.split("    steps:\n", 1)[0])


if __name__ == "__main__":
    unittest.main()
