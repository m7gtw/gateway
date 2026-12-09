#!/usr/bin/env python3
"""The changed gate's selection (scripts/gate_select.py).

Planted diffs against the real tree and a synthetic import graph give the
expected areas and Go packages; planted gaps (an unclassified path, an area
no section selects, an unknown area, an undeclared root reader, Go source
outside the Go areas) fail the map check; and the checks script, run with
logging stubs, runs exactly the sections the selected areas name, while the
fast, full and release modes ignore any selection. Offline: the real `go
list` and git read this checkout, nothing else runs.
"""
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest
import unittest.mock

ROOT = Path(__file__).resolve().parent.parent


def load(name, file):
    spec = importlib.util.spec_from_file_location(name, ROOT / "scripts" / file)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


select = load("gate_select", "gate_select.py")
shards = load("go_test_shards", "go-test-shards.py")
postgres = load("gateway_postgres_tests", "gateway-postgres-tests.py")
M = select.MODULE
GATEWAY = M + "/internal/gateway"
# EXPORT is None in the public tree, where the private-only lines are gone.
PRIVATE = select.EXPORT is not None and (ROOT / select.EXPORT).is_file()


class Classification(unittest.TestCase):
    def test_paths_map_to_their_areas_and_shared_inputs_to_everything(self):
        cases = {
            "docs/otlp-ingest.md": ("docs",),
            "docs-site/astro.config.mjs": ("docs-site",),
            "web/src/main.ts": ("console",),
            "web/ui.go": ("go",),
            "internal/store/migrations.go": ("go",),
            "internal/gateway/AGENTS.md": ("guides", "docs"),
            "deploy/helm/gateway/values.yaml": ("deploy",),
            "scripts/check-product-name.py": ("tooling",),
            "CHANGELOG.md": ("release",),
            ".zizmor-exceptions.yaml": ("security", "workflows"),
            "media/marketing/x.png": (),
            "go.mod": select.ALL,
            "go.sum": select.ALL,
            "web/package-lock.json": select.ALL,
            "scripts/quality-gate-checks.sh": select.ALL,
            ".github/workflows/ci.yml": select.ALL,
            ".github/readme/request-path-dark.svg": ("guides", "docs"),
        }
        for path, areas in cases.items():
            with self.subTest(path=path):
                self.assertEqual(select.classify(path), areas)
        self.assertIsNone(select.classify("brand-new-top-level/file.txt"))
        # The layout audit, the m7 engine and the browser launch check are
        # inputs of the console and of the site alike.
        for path in ("web/tests/browser/layout-probe.mjs", "web/tests/browser/audited.mjs",
                     "web/src/m7/index.ts", "web/scripts/check-browser.mjs"):
            with self.subTest(path=path):
                self.assertEqual(select.classify(path), ("console", "site"))
        if PRIVATE:
            # The site's browser specs and its build select the site, not
            # the console's suite.
            self.assertEqual(select.classify("web/tests/docs-site/blog.spec.mjs"), ("site",))
            self.assertEqual(select.classify("web/playwright.docs.config.mjs"), ("site",))
            self.assertIn("site", select.classify("scripts/build-site.sh"))
            self.assertIn("site", select.classify("scripts/build-hosted-docs.sh"))
        # The export's own rules and tool select the export check; the
        # public tree has neither.
        if PRIVATE:
            self.assertIn("export", select.classify("scripts/public-export/manifest.txt"))
            self.assertIn("export", select.classify("scripts/export-public.py"))


class RealTreeSelection(unittest.TestCase):
    """Typical changes against this checkout's real import graph."""

    @classmethod
    def setUpClass(cls):
        cls.packages = select.go_packages()

    def plan(self, *paths):
        return select.plan(list(paths), self.packages)

    def test_docs_only_runs_no_go_and_no_database(self):
        result = self.plan("docs/benchmarks/analytics-store.json")
        self.assertEqual(result["areas"], ["always", "docs"])
        self.assertEqual(result["go_unit"], [])
        self.assertEqual(result["go_postgres"], [])

    @unittest.skipUnless(PRIVATE, "the tests that read the documentation stay private")
    def test_docs_a_go_test_reads_select_that_package_only(self):
        # internal/config's feature-integrity test and internal/timeoutcheck's
        # documented-timeout-key test read docs/*.md: those packages' unit
        # tests only, no Go static check, no database.
        result = self.plan("docs/budgets-and-tpm.md")
        self.assertEqual(result["areas"], ["always", "docs", "go-unit"])
        self.assertEqual(result["go_unit"], [M + "/internal/config", M + "/internal/timeoutcheck"])
        self.assertEqual(result["go_postgres"], [])
        # internal/gateway/otlp_ingest_docs_test.go opens this page.
        result = self.plan("docs/otlp-ingest.md")
        self.assertEqual(result["go_unit"], [M + "/internal/config", GATEWAY, M + "/internal/timeoutcheck"])
        self.assertEqual(result["go_postgres"], [])

    def test_a_record_selects_only_the_always_run_checks_and_its_readers(self):
        """A docs-only change to a page the site does not publish (the
        gate's own page) builds no site
        and runs no browser spec: the checks that read every Markdown file
        always run, and the Go tests that read docs/*.md still do."""
        for path in ("docs/ci.md",):
            with self.subTest(path=path):
                self.assertEqual(select.classify(path), ())
                result = self.plan(path)
                self.assertEqual(result["areas"], ["always", "go-unit"])
                self.assertEqual(result["go_unit"], [M + "/internal/config", M + "/internal/timeoutcheck"])
                self.assertEqual(result["go_postgres"], [])
        # A published page, a page's data and an image keep the docs area.
        for path in ("docs/quickstart.md", "docs/budgets-and-tpm.md", "docs/performance/overview.md",
                     "docs/benchmarks/analytics-store.json", "docs/images/brand/logo.svg"):
            with self.subTest(path=path):
                self.assertIn("docs", select.classify(path))
        # Every published page is a file: a renamed page cannot leave a stale
        # name that would hide it from the docs sections.
        published = select.published_pages()
        self.assertGreater(len(published), 100)
        self.assertIn("docs/quickstart.md", published)
        self.assertNotIn("docs/ci.md", published)

    def test_the_page_list_is_read_from_the_navigation(self):
        """Fail closed: where the site's page list cannot be read or is
        empty, no page is taken for a record."""
        scratch = Path(tempfile.mkdtemp(prefix="gate-select-nav-"))
        self.addCleanup(shutil.rmtree, scratch, ignore_errors=True)
        self.assertIsNone(select.published_pages(scratch))
        for name, text, expected in (
                ("empty", "export const navigation = [];\n", None),
                ("listed", 'export const navigation = [{ items: ["a", "b/c"] }];\n// items: ["no"]\nexport function pages() { return ["x"]; }\n',
                 frozenset({"docs/a.md", "docs/b/c.md"}))):
            root = scratch / name
            (root / "docs-site").mkdir(parents=True)
            (root / "docs-site/navigation.mjs").write_text(text)
            self.assertEqual(select.published_pages(root), expected, name)

    def test_without_a_page_list_every_page_counts_as_published(self):
        with unittest.mock.patch.object(select, "NAVIGATION", None):
            select.published_pages.cache_clear()
            select.classify.cache_clear()
            try:
                self.assertIsNone(select.published_pages())
                self.assertEqual(select.classify("docs/quality.md"), ("docs",))
            finally:
                select.published_pages.cache_clear()
                select.classify.cache_clear()

    def test_the_selection_script_selects_its_own_tests_not_the_whole_gate(self):
        """Editing the selection cannot break the gateway: the map check
        (always run) and the selection's tests prove it."""
        for path in ("scripts/gate_select.py", "scripts/test_gate_select.py"):
            with self.subTest(path=path):
                result = self.plan(path)
                self.assertIn("selection", result["areas"])
                self.assertNotIn("all", result["areas"])
                self.assertNotIn("go", result["areas"])
                self.assertNotEqual(result["go_unit"], "all")
                self.assertEqual(result["go_postgres"], [])
        sections = select.section_areas((ROOT / select.CHECKS).read_text(encoding="utf-8"))
        chosen = [name for name, areas in sections.items() if "selection" in areas]
        self.assertEqual(chosen, ["gate selection, records and fixers"])
        # The rest of the gate's own machinery still selects everything.
        for path in ("scripts/gate_records.py", "scripts/quality-gate-checks.sh", "scripts/with-test-services.py"):
            self.assertEqual(self.plan(path)["areas"], ["all"], path)

    def test_one_go_package_selects_it_and_its_importers(self):
        result = self.plan("cmd/edition/main.go")
        self.assertIn("go", result["areas"])
        self.assertIn(M + "/cmd/edition", result["go_unit"])
        self.assertNotIn(GATEWAY, result["go_unit"])
        self.assertEqual(result["go_postgres"], [])
        self.assertNotIn("go-postgres", result["areas"])

    def test_a_store_change_runs_every_postgres_package(self):
        result = self.plan("internal/store/migration_base.go")
        self.assertEqual(result["go_postgres"], "all")
        self.assertIn(GATEWAY, result["go_unit"])
        self.assertIn("go-postgres", result["areas"])

    def test_any_go_change_reruns_the_whole_tree_go_scans(self):
        # realcall's paid-call guard and lazyregexp's eager-regexp scan read
        # every Go file of the module.
        result = self.plan("internal/composecheck/check_test.go")
        self.assertIn(M + "/internal/realcall", result["go_unit"])
        self.assertIn(M + "/internal/lazyregexp", result["go_unit"])

    def test_a_console_change_runs_the_console_and_package_web_only(self):
        result = self.plan("web/src/main.ts")
        self.assertIn("console", result["areas"])
        self.assertNotIn("go", result["areas"])
        self.assertIn(M + "/web", result["go_unit"])
        self.assertNotIn(GATEWAY, result["go_unit"])
        self.assertEqual(result["go_postgres"], [])

    def test_a_change_log_change_runs_the_release_check_and_its_readers(self):
        result = self.plan("CHANGELOG.md")
        self.assertIn("release", result["areas"])
        self.assertNotIn("go", result["areas"])
        self.assertEqual(result["go_postgres"], [])

    def test_shared_inputs_and_unknown_paths_select_everything(self):
        for path in (".github/workflows/ci.yml", "go.mod", "scripts/gate_records.py", "internal/testservices/services.go", "new-top-level/x"):
            with self.subTest(path=path):
                result = self.plan(path)
                self.assertEqual(result["areas"], ["all"])
                self.assertEqual(result["go_unit"], "all")
                self.assertEqual(result["go_postgres"], "all")
        self.assertEqual(self.plan("new-top-level/x")["unknown"], ["new-top-level/x"])

    @unittest.skipUnless(PRIVATE, "the export exists only in the private repository")
    def test_an_exported_path_selects_the_export_and_a_private_one_does_not(self):
        self.assertIn("export", self.plan("internal/config/config.go")["areas"])
        self.assertNotIn("export", self.plan("docs/quality.md")["areas"])


def package(path, deps=(), test_imports=(), root="/r"):
    return {"ImportPath": M + "/" + path, "Dir": root + "/" + path, "Deps": [M + "/" + d for d in deps],
            "TestImports": [M + "/" + t for t in test_imports], "GoFiles": [], "TestGoFiles": []}


class SyntheticGraph(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp(prefix="gate-select-"))
        self.addCleanup(shutil.rmtree, self.root, ignore_errors=True)
        (self.root / "scripts").mkdir()
        shutil.copy(ROOT / select.POSTGRES, self.root / select.POSTGRES)
        for name in ("internal/leaf", "internal/mid", "internal/top", "internal/reader", "internal/gateway"):
            (self.root / name).mkdir(parents=True)
        (self.root / "internal/reader/reader_test.go").write_text(
            'package reader\n\nvar page = "../../docs/page.md"\n', encoding="utf-8")
        root = str(self.root)
        self.packages = [
            package("internal/leaf", root=root),
            package("internal/mid", deps=["internal/leaf"], root=root),
            package("internal/top", test_imports=["internal/mid"], root=root),
            dict(package("internal/reader", root=root), TestGoFiles=["reader_test.go"]),
            package("internal/gateway", deps=["internal/mid", "internal/leaf"], root=root),
        ]

    def plan(self, *paths):
        return select.plan(list(paths), self.packages, root=self.root, support=set())

    def test_dependencies_and_test_imports_propagate_a_change(self):
        result = self.plan("internal/leaf/leaf.go")
        self.assertEqual(result["go_unit"], sorted(M + "/" + p for p in
                                                   ("internal/leaf", "internal/mid", "internal/top", "internal/gateway")))
        self.assertEqual(result["go_postgres"], [GATEWAY])

    def test_testdata_belongs_to_its_package(self):
        self.assertEqual(self.plan("internal/top/testdata/case.json")["go_unit"], [M + "/internal/top"])

    def test_a_literal_path_selects_the_reading_package_only(self):
        result = self.plan("docs/page.md")
        self.assertEqual(result["go_unit"], [M + "/internal/reader"])
        self.assertEqual(result["go_postgres"], [])
        self.assertEqual(self.plan("docs/other.md")["go_unit"], [])

    def test_a_go_path_outside_every_package_selects_every_package(self):
        result = self.plan("internal/removed/gone.go")
        self.assertEqual(result["go_unit"], "all")

    def test_reads_resolves_literals_joins_and_globs(self):
        source = '\n'.join([
            'a := "../../docs/x.md"',
            'b := filepath.Join("..", "..", "deploy", "helm", name)',
            'c := filepath.Join("..", "..", "docs", "*.md")',
            'd := "../.."',
            'e := "../../../outside"',
            'f := "./local"',
        ])
        self.assertEqual(select.reads(source, "internal/p"), {"docs/x.md", "deploy/helm", "docs/*.md", ""})
        # Walking up to go.mod reads the repository root (internal/realcall).
        self.assertEqual(select.reads('os.Stat(filepath.Join(dir, "go.mod"))', "internal/q"), {""})
        self.assertTrue(select.read_hits("docs/*.md", "docs/quality.md"))
        self.assertFalse(select.read_hits("docs/*.md", "docs/benchmarks/x.json"))
        self.assertTrue(select.read_hits("deploy/helm", "deploy/helm/gateway/values.yaml"))
        self.assertFalse(select.read_hits("deploy/helm", "deploy/helmfile.yaml"))


class MapCheck(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.packages = select.go_packages()
        cls.tracked = select.git("ls-files").splitlines()
        cls.script = (ROOT / select.CHECKS).read_text(encoding="utf-8")

    def check(self, tracked=None, script=None, packages=None):
        return select.check(packages=self.packages if packages is None else packages,
                            tracked=self.tracked if tracked is None else tracked,
                            script_text=self.script if script is None else script)

    def test_the_real_map_is_complete(self):
        self.assertEqual(self.check(), [])

    def test_an_unclassified_tracked_path_fails(self):
        problems = self.check(tracked=self.tracked + ["planted-dir/file.txt"])
        self.assertTrue(any("planted-dir/file.txt" in p for p in problems), problems)
        # The message is the fix: a line to paste, and the areas to choose from.
        problem = next(p for p in problems if "planted-dir/file.txt" in p)
        self.assertIn('Fix: add a line to RULES in scripts/gate_select.py', problem)
        self.assertIn('("planted-dir/**", ("tooling",)),', problem)
        root = next(p for p in self.check(tracked=self.tracked + [".planted"]) if ".planted" in p)
        self.assertIn('(".planted", ("tooling",)),', root)

    def test_an_area_no_section_selects_fails(self):
        script = re.sub(r"(section '[^']+'[a-z -]*?) clients\b", r"\1", self.script)
        problems = self.check(script=script)
        self.assertTrue(any("'clients' selects no section" in p for p in problems), problems)

    def test_a_section_naming_an_unknown_area_fails(self):
        script = self.script.replace("section 'clients' clients", "section 'clients' planted clients", 1)
        self.assertNotEqual(script, self.script)
        problems = self.check(script=script)
        self.assertTrue(any("unknown area 'planted'" in p for p in problems), problems)

    @unittest.skipUnless(PRIVATE, "the export exists only in the private repository")
    def test_the_private_only_areas_match_the_exported_script(self):
        original = select.PRIVATE_ONLY_AREAS
        try:
            select.PRIVATE_ONLY_AREAS = original | {"release"}
            problems = self.check()
        finally:
            select.PRIVATE_ONLY_AREAS = original
        self.assertTrue(any("PRIVATE_ONLY_AREAS must be" in p for p in problems), problems)

    def test_an_undeclared_root_reader_fails(self):
        scratch = Path(tempfile.mkdtemp(prefix="gate-select-root-"))
        self.addCleanup(shutil.rmtree, scratch, ignore_errors=True)
        directory = ROOT / "internal" / scratch.name
        # A package directory the check resolves under the real root.
        planted = dict(package("internal/" + scratch.name, root=str(ROOT)), Dir=str(directory),
                       TestGoFiles=["walk_test.go"])
        directory.mkdir()
        self.addCleanup(shutil.rmtree, directory, ignore_errors=True)
        (directory / "walk_test.go").write_text('package x\n\nvar root = "../.."\n', encoding="utf-8")
        problems = self.check(packages=self.packages + [planted])
        self.assertTrue(any("reads the repository root" in p and scratch.name in p for p in problems), problems)
        self.assertTrue(any("Fix: add to ROOT_READERS" in p and scratch.name in p for p in problems), problems)

    def test_go_source_outside_the_go_areas_fails(self):
        directory = Path(tempfile.mkdtemp(prefix="gate-select-kit-", dir=ROOT / "docs"))
        self.addCleanup(shutil.rmtree, directory, ignore_errors=True)
        (directory / "main.go").write_text("package main\n", encoding="utf-8")
        name = "docs/" + directory.name
        planted = dict(package(name, root=str(ROOT)), GoFiles=["main.go"])
        problems = self.check(packages=self.packages + [planted])
        self.assertTrue(any(name + "/main.go" in p and "selects no Go section" in p for p in problems), problems)


class RunnersTakeThePlan(unittest.TestCase):
    def write(self, plan):
        handle = tempfile.NamedTemporaryFile("w", suffix=".json", delete=False)
        json.dump(plan, handle)
        handle.close()
        self.addCleanup(os.unlink, handle.name)
        return handle.name

    def test_go_round_reads_go_unit(self):
        self.assertIsNone(shards.selected_packages(self.write({"go_unit": "all"})))
        self.assertEqual(shards.selected_packages(self.write({"go_unit": [GATEWAY]})), {GATEWAY})
        for bad in ({"go_unit": [1]}, {"go_unit": ["a b"]}, {}):
            with self.subTest(plan=bad), self.assertRaises(shards.InventoryError):
                shards.selected_packages(self.write(bad))

    def test_go_round_without_the_gateway_lists_no_gateway_tests(self):
        calls = []

        def output(command):
            calls.append(command)
            return "\n".join([GATEWAY, M + "/internal/config", M + "/cmd/edition"]) + "\n"
        original = shards.checked_output
        shards.checked_output = output
        try:
            inventory = shards.plan([], {M + "/cmd/edition"})
            with self.assertRaises(shards.InventoryError):
                shards.plan([], {M + "/cmd/unknown"})
            with self.assertRaises(shards.InventoryError):
                shards.plan([], set())
        finally:
            shards.checked_output = original
        self.assertEqual(inventory["other_packages"], [M + "/cmd/edition"])
        self.assertEqual(inventory["groups"], [])
        self.assertEqual(len([c for c in calls if "-list" in c]), 0)

    def test_postgres_step_reads_go_postgres(self):
        self.assertEqual(postgres.selected_packages(self.write({"go_postgres": "all"})), postgres.STEP_PACKAGES)
        self.assertEqual(postgres.selected_packages(self.write({"go_postgres": [GATEWAY, M + "/ee/sso"]})),
                         ["./internal/gateway", "./ee/sso"])
        for bad in ({"go_postgres": [M + "/cmd/edition"]}, {"go_postgres": "some"}, {}):
            with self.subTest(plan=bad), self.assertRaises(postgres.StepError):
                postgres.selected_packages(self.write(bad))


class ChecksScriptSelection(unittest.TestCase):
    """The checks script with logging stubs; the gate_select stub answers
    with the planted areas."""

    def run_gate(self, mode, areas, reusable=""):
        tmp = Path(tempfile.mkdtemp(prefix="gate-select-stub-"))
        try:
            for path in ("scripts", "bin", "clients/go", "web/node_modules", "docs-site/node_modules",
                         "site/landing/node_modules"):
                (tmp / path).mkdir(parents=True, exist_ok=True)
            text = (ROOT / select.CHECKS).read_text(encoding="utf-8")
            # The runner's view: the gate names uname and its harness by
            # absolute path, which this copy points at a Linux uname and a
            # marker.
            (tmp / "stub-uname").write_text("#!/bin/sh\necho Linux\n")
            (tmp / "stub-uname").chmod(0o755)
            (tmp / "harness-runner.sh").touch()
            (tmp / "scripts/quality-gate-checks.sh").write_text(
                text.replace("/usr/bin/uname", str(tmp / "stub-uname")).replace("/harness/runner.sh", str(tmp / "harness-runner.sh")),
                encoding="utf-8")
            log = tmp / "calls.log"
            stub = '#!/bin/sh\nprintf "%s\\n" "$(basename "$0") $*" >> "{}"\n'.format(log)
            for name in set(re.findall(r"scripts/([A-Za-z0-9_.-]+\.sh)", text)) - {"quality-gate-checks.sh"}:
                (tmp / "scripts" / name).write_text(stub.replace('$(basename "$0")', "scripts/" + name))
                (tmp / "scripts" / name).chmod(0o755)
            for name in ("node", "npm", "go", "gofmt", "kubectl", "git", "date", "openapi-python"):
                (tmp / "bin" / name).write_text(stub)
                (tmp / "bin" / name).chmod(0o755)
            python = stub + ('case "$*" in *gate_select.py*--areas*) printf "%s\\n" "$GATE_AREAS" ;;\n'
                             '  *gate_records.py\\ prepare*) printf "%s" "$GATE_REUSABLE" > "$4/reusable" ;; esac\n')
            (tmp / "bin/python3").write_text(python)
            (tmp / "bin/python3").chmod(0o755)
            env = {"PATH": f"{tmp / 'bin'}:/usr/bin:/bin", "HOME": str(tmp), "GATEWAY_GATE_RUNNER": mode,
                   "GATE_AREAS": areas, "GATE_REUSABLE": reusable, "OPENAPI_PYTHON": str(tmp / "bin/openapi-python"),
                   "GATEWAY_TEST_DATABASE_URL": "postgres://stub", "GATEWAY_TEST_REDIS_URL": "redis://stub",
                   "GATEWAY_TEST_MEMCACHED_ADDRESS": "stub:11211", "SECURITY_PUBLICATION": "stub",
                   # The isolated runner's marks (the gate refuses a host run).
                   "CI_SANDBOX": "1"}
            result = subprocess.run(["sh", str(tmp / "scripts/quality-gate-checks.sh"), mode], env=env,
                                    capture_output=True, text=True, timeout=60)
            self.assertEqual(result.returncode, 0, result.stderr[-500:])
            calls = [line for line in log.read_text().splitlines() if line != "date +%s" and "scripts/gate_records.py" not in line]
            return calls, result.stdout
        finally:
            shutil.rmtree(tmp, ignore_errors=True)

    def ran(self, calls, fragment):
        return any(fragment in call for call in calls)

    def test_docs_only_runs_the_static_and_docs_sections(self):
        calls, out = self.run_gate("changed", "always docs")
        self.assertTrue(self.ran(calls, "gate_select.py --check"))
        self.assertTrue(self.ran(calls, "check-private-data.py") or not PRIVATE)
        self.assertFalse(self.ran(calls, "go-test-shards.py"))
        self.assertFalse(self.ran(calls, "gateway-postgres-tests.py"))
        self.assertFalse(self.ran(calls, "export-public.py"))
        self.assertFalse(self.ran(calls, "clients/python/tests"))
        self.assertFalse(self.ran(calls, "dead-code.sh"))
        if PRIVATE:
            self.assertTrue(self.ran(calls, "verify-docs.py"))
            self.assertTrue(self.ran(calls, "npm --prefix docs-site run build"))
        self.assertIn("not affected by the change or reused, skipped:", out)
        self.assertIn("gate areas: always docs", out)
        self.assertIn("gate summary:", out)

    def test_a_go_change_passes_the_plan_to_both_go_steps(self):
        calls, _ = self.run_gate("changed", "always go go-unit go-postgres")
        rounds = [c for c in calls if "go-test-shards.py" in c]
        self.assertEqual(len(rounds), 1)
        self.assertIn("--plan", rounds[0])
        self.assertTrue(any("gateway-postgres-tests.py" in c and "--plan" in c for c in calls))
        self.assertTrue(self.ran(calls, "npm --prefix web run build"))
        self.assertFalse(self.ran(calls, "npm --prefix docs-site run build"))
        self.assertFalse(self.ran(calls, "clients/python/tests"))
        self.assertTrue(self.ran(calls, "dead-code.sh"))

    def test_an_empty_answer_selects_everything(self):
        calls, _ = self.run_gate("changed", "")
        self.assertTrue(self.ran(calls, "go-test-shards.py"))
        self.assertTrue(self.ran(calls, "gateway-postgres-tests.py"))

    def test_a_section_with_a_pass_on_identical_inputs_is_reused(self):
        # scripts/gate_records.py prepare lists it (test_gate_records.py
        # proves when); the gate skips it, says whose evidence, runs the rest.
        evidence = "run 20261205T070000-abc at 2026-12-05T10:00:00Z, commit 0123456789ab"
        calls, out = self.run_gate("full", "", "browser suite\t" + evidence + "\n")
        self.assertFalse(self.ran(calls, "test:browser"))
        # The console suite's launch check; the site's names its browsers.
        self.assertNotIn("node web/scripts/check-browser.mjs", calls)
        self.assertIn("browser suite reused, inputs unchanged since " + evidence, out)
        self.assertTrue(self.ran(calls, "go-test-shards.py"))
        calls, out = self.run_gate("full", "")
        self.assertTrue(self.ran(calls, "test:browser"))

    def test_a_site_change_runs_the_site_browser_specs_and_plain_fast_never_does(self):
        calls, _ = self.run_gate("changed", "always site")
        # The site is part of the tree, so its specs run outside the public
        # CI's profile wherever the tree is.
        self.assertTrue(self.ran(calls, "check-browser.mjs chromium webkit"))
        self.assertTrue(self.ran(calls, "build-site.sh --offline"))
        self.assertTrue(self.ran(calls, "npm --prefix web run test:docs-hosted"))
        self.assertFalse(self.ran(calls, "test:browser"))
        self.assertFalse(self.ran(calls, "go-test-shards.py"))
        calls, _ = self.run_gate("changed", "always go go-unit")
        self.assertFalse(self.ran(calls, "test:docs-hosted"))
        self.assertFalse(self.ran(calls, "build-site.sh"))
        # Full and release run them whatever the diff; plain fast never does
        # (its budget, rule 4), even with every area selected.
        for mode, runs in (("fast", False), ("full", True), ("release", True)):
            with self.subTest(mode=mode):
                calls, _ = self.run_gate(mode, "")
                self.assertEqual(self.ran(calls, "npm --prefix web run test:docs-hosted"), runs)
                self.assertEqual(self.ran(calls, "build-site.sh --offline"), runs)
        calls, _ = self.run_gate("changed", "")
        self.assertEqual(self.ran(calls, "npm --prefix web run test:docs-hosted"), True)

    def test_a_change_log_entry_runs_the_release_content_check(self):
        calls, _ = self.run_gate("changed", "always release")
        if PRIVATE:
            self.assertTrue(self.ran(calls, "check-release-content.py"))
            self.assertTrue(self.ran(calls, "test_check_release_content.py"))
        self.assertFalse(self.ran(calls, "check-workflows.py"))
        self.assertFalse(self.ran(calls, "go-test-shards.py"))

    def test_a_workflow_lint_input_runs_the_workflow_lint(self):
        calls, _ = self.run_gate("changed", "always security workflows")
        self.assertTrue(self.ran(calls, "check-workflows.py"))
        self.assertTrue(self.ran(calls, "--only zizmor"))
        self.assertFalse(self.ran(calls, "check-release-content.py"))

    def test_fast_full_and_release_ignore_any_selection(self):
        for mode in ("fast", "full", "release"):
            with self.subTest(mode=mode):
                calls, out = self.run_gate(mode, "always docs")
                self.assertFalse(self.ran(calls, "gate_select.py --plan"))
                self.assertTrue(self.ran(calls, "go-test-shards.py"))
                self.assertNotIn("--plan", " ".join(c for c in calls if "go-test-shards.py" in c))
                self.assertNotIn("skipped:", out)


if __name__ == "__main__":
    unittest.main()
