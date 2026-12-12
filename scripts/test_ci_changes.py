#!/usr/bin/env python3
"""scripts/ci-changes.py: what a pull request's changed paths select."""
import importlib.util
import re
import subprocess
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
spec = importlib.util.spec_from_file_location("ci_changes", ROOT / "scripts/ci-changes.py")
ci_changes = importlib.util.module_from_spec(spec)
spec.loader.exec_module(ci_changes)

ALL_PARTS = [f"{k}/{ci_changes.RACE_PARTS}" for k in range(1, ci_changes.RACE_PARTS + 1)]


def select(*paths):
    outputs, unknown = ci_changes.select(paths, is_dir=lambda directory: True)
    return outputs, unknown


class Selection(unittest.TestCase):
    def test_docs_run_the_go_consumers_and_build_the_site(self):
        outputs, unknown = select("docs/quickstart.md", "CHANGELOG.md")
        self.assertEqual(unknown, [])
        self.assertEqual(outputs, {"go": True, "console": False, "site": True, "build": False,
                                   "race": [], "race_packages": [], "fuzz": False})

    def test_a_guide_change_selects_nothing(self):
        outputs, _ = select("AGENTS.md", "internal/gateway/AGENTS.md", "skills/release/SKILL.md")
        self.assertFalse(any(outputs[area] for area in ci_changes.AREAS))
        self.assertEqual(outputs["race"], [])

    def test_a_gateway_change_runs_the_whole_race_round_and_the_fuzzing(self):
        outputs, _ = select("internal/gateway/chat.go")
        self.assertTrue(outputs["go"] and outputs["build"] and outputs["fuzz"])
        self.assertFalse(outputs["console"] or outputs["site"])
        self.assertEqual(outputs["race"], ALL_PARTS)

    def test_a_small_package_runs_under_the_race_detector_alone(self):
        outputs, _ = select("internal/config/config.go", "internal/config/testdata/x/sample.yaml")
        self.assertEqual(outputs["race"], ["changed"])
        self.assertEqual(outputs["race_packages"], ["github.com/m7gtw/gateway/internal/config"])
        self.assertFalse(outputs["fuzz"])

    def test_many_packages_or_a_go_file_outside_the_module_s_roots_run_the_whole_round(self):
        many = [f"internal/p{n}/x.go" for n in range(ci_changes.RACE_PACKAGE_LIMIT + 1)]
        self.assertEqual(select(*many)[0]["race"], ALL_PARTS)
        self.assertEqual(select("web/ui.go")[0]["race"], ALL_PARTS)
        self.assertEqual(select("extensions/sample/main.go")[0]["race"], ALL_PARTS)

    def test_a_removed_package_runs_the_whole_round(self):
        outputs, _ = ci_changes.select(["internal/gone/x.go"], is_dir=lambda directory: False)
        self.assertEqual(outputs["race"], ALL_PARTS)

    def test_a_console_change_runs_its_browser_suite_and_the_build_but_no_go_test(self):
        outputs, _ = select("web/src/pages/Keys.tsx")
        self.assertEqual((outputs["go"], outputs["console"], outputs["site"], outputs["build"]),
                         (False, True, False, True))
        self.assertEqual(outputs["race"], [])

    def test_a_shared_input_or_an_unknown_path_selects_everything(self):
        for path in ("go.mod", "web/package-lock.json", ".github/workflows/ci.yml", "scripts/go-test-shards.py",
                     "scripts/ci/go.sh"):
            outputs, unknown = select(path)
            self.assertEqual(outputs, ci_changes.everything(), path)
            self.assertEqual(unknown, [], path)
        outputs, unknown = select("a-new-top-level-file")
        self.assertEqual(outputs, ci_changes.everything())
        self.assertEqual(unknown, ["a-new-top-level-file"])

    def test_a_script_s_own_test_selects_nothing(self):
        self.assertFalse(any(select("scripts/test_ci_changes.py")[0][area] for area in ci_changes.AREAS))

    def test_the_release_declaration_runs_the_release_build(self):
        self.assertTrue(select("release/next-version")[0]["build"])
        self.assertFalse(select("release/notes/v0.1.5.md")[0]["build"])

    def test_candidate_and_editorial_boundaries(self):
        self.assertEqual(select("release/next-version")[0], ci_changes.everything())
        article = "site/landing/src/content/blog/en/a-post.md"
        self.assertTrue(ci_changes.editorial_only([article]))
        for paths in ([], [article, "scripts/build-site.sh"], [article + "x"], ["docs/hosted-platforms.md"]):
            self.assertFalse(ci_changes.editorial_only(paths))
        for path in ("README.md", "RELEASED.md", ".do/deploy.template.yaml", "kustomization.yaml"):
            self.assertTrue(select(path)[0]["go"], path)

    def test_embedded_inputs_select_runtime_concurrency_coverage(self):
        for path in ("internal/config/feature_integrity_audit.json", "config/gateway.yaml", "api/openapi.yaml"):
            with self.subTest(path=path):
                plan = select(path)[0]
                self.assertEqual(plan["race"], ALL_PARTS)
                self.assertTrue(plan["fuzz"])

    def test_race_includes_transitive_and_test_importers(self):
        graph = ["a", "b a", "c b", "d x"]
        self.assertEqual(ci_changes.race_dependents(graph, ["a"]), ["a", "b", "c"])
        with self.assertRaises(ValueError):
            ci_changes.race_dependents(graph, ["removed"])

    def test_a_star_stays_inside_one_directory(self):
        self.assertTrue(ci_changes.matches("web/*.go", "web/ui.go"))
        self.assertFalse(ci_changes.matches("web/*.go", "web/src/x.go"))
        self.assertTrue(ci_changes.matches("**/AGENTS.md", "internal/store/AGENTS.md"))


class DeliveryPolicy(unittest.TestCase):
    def test_contracts_run_for_shared_tokens_and_tooling(self):
        for name, required in [
            ("design-tokens/tokens.json", True), ("scripts/ci-changes.py", True),
            ("api/openapi.yaml", True), ("docs-site/src/content/docs/start/gateway.md", False),
        ]:
            plan, _ = select(name)
            self.assertEqual(ci_changes.delivery_plan(plan, [name], False)["contracts"], required, name)

    def test_surface_boundaries_and_mixed_changes(self):
        cases = [
            (["docs-site/src/content/docs/start/gateway.md"], True, [], []),
            (["docs/hosted-platforms.md"], True, ["checks"], []),
            (["web/src/pages/Keys.tsx"], False, ["checks"], ["console"]),
            (["internal/gateway/chat.go"], False, ["checks", "go", "deprecated"], ["scripts"]),
            (["docs/AGENTS.md"], False, ["checks"], ["scripts"]),
            (["internal/gateway/chat.go", "web/src/pages/Keys.tsx"], False, ["checks", "go", "deprecated"], ["scripts", "console"]),
            (["docs/quickstart.md", "go.mod"], False, ["checks", "go", "deprecated"], ["scripts", "web"]),
        ]
        for paths, prose, static, unit in cases:
            with self.subTest(paths=paths):
                plan, _ = select(*paths)
                policy = ci_changes.delivery_plan(plan, paths, False)
                self.assertEqual((policy["prose"], policy["static_parts"], policy["unit_parts"]), (prose, static, unit))
                self.assertFalse(plan["fuzz"])
        for extended, expected in [(False, ["critical"]), (True, ALL_PARTS)]:
            plan = ci_changes.everything()
            policy = ci_changes.delivery_plan(plan, [], extended)
            self.assertEqual(plan["race"], expected)
            self.assertEqual(plan["fuzz"], extended)
            self.assertEqual(policy["browser_count"], 12 if extended else 3)


class DeployPaths(unittest.TestCase):
    def test_every_path_that_deploys_the_site_builds_it_on_the_pull_request(self):
        """deploy-site.yml starts on these paths after the merge; the pull
        request must have built the site for each of them."""
        text = (ROOT / ".github/workflows/deploy-site.yml").read_text(encoding="utf-8")
        block = re.search(r"^on:\n  push:\n    branches: \[main\]\n    paths:\n((?:      - .*\n)+)", text, re.M)
        self.assertIsNotNone(block, "deploy-site.yml: no on.push.paths list")
        paths = [line.strip()[2:].strip().strip('"\'') for line in block[1].splitlines()]
        self.assertGreater(len(paths), 5)
        for glob in paths:
            sample = glob.replace("**", "x/y.md")
            self.assertTrue(select(sample)[0]["site"], f"{glob} deploys the site but does not select the site job")


class Output(unittest.TestCase):
    def test_the_lines_the_workflow_reads(self):
        outputs, _ = select("internal/config/config.go")
        self.assertEqual(ci_changes.render(outputs),
                         "go=true\nconsole=false\nsite=false\nbuild=true\nrace=[\"changed\"]\n"
                         "race_packages=github.com/m7gtw/gateway/internal/config\nfuzz=false\n")

    def test_all_selects_everything_and_needs_no_git(self):
        result = subprocess.run([sys.executable, "-I", str(ROOT / "scripts/ci-changes.py"), "--all"],
                                capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, ci_changes.render(ci_changes.everything()) + "editorial=false\ncandidate=false\n")

    def test_one_of_all_or_base_is_required(self):
        for arguments in ([], ["--all", "--base", "HEAD"]):
            result = subprocess.run([sys.executable, "-I", str(ROOT / "scripts/ci-changes.py"), *arguments],
                                    capture_output=True, text=True)
            self.assertEqual(result.returncode, 2)

    def test_a_pull_request_s_diff_is_read_from_git(self):
        head = subprocess.run(["git", "rev-parse", "HEAD"], cwd=ROOT, capture_output=True, text=True).stdout.strip()
        if not head:
            self.skipTest("no git history here")
        result = subprocess.run([sys.executable, "-I", str(ROOT / "scripts/ci-changes.py"), "--base", head, "--head", head],
                                capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("go=false\n", result.stdout)
        self.assertIn("race=[]\n", result.stdout)


if __name__ == "__main__":
    unittest.main()
