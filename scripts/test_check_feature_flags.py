#!/usr/bin/env python3
"""scripts/check-feature-flags.py fails on a flag without its entry or control.

A scratch tree (scripts/parameter_gate_fixture.py) of 102 documented,
runtime-mutable flags passes; a new undocumented flag, a flag explained only
in a YAML example or on an unpublished page, and a flag made boot-only are
each reported; a broken API projection or console list takes the control
from every flag; exceptions accept exact gaps and fail when stale; the real
repository is read fast. Offline.
"""
import contextlib
import importlib.util
import io
from pathlib import Path
import sys
import time
import unittest

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "scripts"))
import parameter_gate_fixture as fx  # noqa: E402

spec = importlib.util.spec_from_file_location("check_feature_flags", ROOT / "scripts/check-feature-flags.py")
flags = importlib.util.module_from_spec(spec)
spec.loader.exec_module(flags)

CONFIG = "internal/config/config.go"
NEW_FLAG = fx.replace('\t{"ui", "Console", "Boot: the console"},\n', '\t{"ui", "Console", "Boot: the console"},\n\t{"batch_api", "APIs", "Batches"},\n')
BOOT_UI = fx.replace("\treturn KnownFeature(name)\n", '\treturn KnownFeature(name) && name != "ui"\n')


class CheckFeatureFlags(unittest.TestCase):
    def gaps(self, changes=None, exceptions=()):
        gaps, stale, _ = flags.check(fx.tree(self, changes), list(exceptions))
        return sorted(gaps), stale

    def test_documented_runtime_flags_pass(self):
        self.assertEqual(self.gaps(), ([], []))

    def test_grouped_rows_keep_the_runtime_toggle(self):
        console = "web/src/pages.tsx"

        def grouped(text):
            return text.replace(
                "return (\n    <div>",
                "const inGroup = features.filter((f) => flagMenuGroup(f) === name);\n  return (\n    <div>",
            ).replace("features.map", "inGroup.map").replace(
                "changeFeature(feature.id, !feature.enabled)",
                "changeFeature(\n              feature.id,\n              !feature.enabled,\n            )",
            )

        self.assertEqual(self.gaps({console: grouped}), ([], []))
        gaps, _ = self.gaps({console: lambda text: grouped(text).replace("feature.runtime_mutable &&", "true &&")})
        self.assertEqual(len(gaps), 102)
        self.assertTrue(all(surface == "console" for surface, _ in gaps))

    def test_an_undocumented_flag_is_reported(self):
        self.assertEqual(self.gaps({CONFIG: NEW_FLAG}), ([("docs", "batch_api")], []))

    def test_an_entry_must_explain_the_flag_on_a_published_page(self):
        cases = {
            "only in a YAML example": {"docs/configuration.md": fx.append("```yaml\nfeatures:\n  batch_api: true\n```\n")},
            "on an unpublished page": {"docs/records.md": fx.append("`batch_api` turns on the batch API for every team.\n")},
        }
        for label, changes in cases.items():
            with self.subTest(label):
                self.assertEqual(self.gaps({CONFIG: NEW_FLAG, **changes}), ([("docs", "batch_api")], []))
        explained = {"docs/configuration.md": fx.append("`features.batch_api` turns on the batch API for every team.\n")}
        self.assertEqual(self.gaps({CONFIG: NEW_FLAG, **explained}), ([], []))

    def test_a_boot_only_flag_has_no_console_control(self):
        gaps, _ = self.gaps({CONFIG: BOOT_UI})
        self.assertEqual(gaps, [("console", "ui")])

    def test_a_broken_projection_or_console_list_takes_every_control(self):
        cases = {
            "projection without runtime_mutable": {"internal/gateway/admin.go": fx.replace(', "runtime_mutable": config.RuntimeMutableFeature(f.ID)', "")},
            "projection gone": {"internal/gateway/admin.go": lambda _: None},
            "console toggle not guarded by runtime_mutable": {"web/src/pages.tsx": fx.replace("{feature.runtime_mutable && (", "{true && (")},
            "console list no longer from feature_catalog": {"web/src/pages.tsx": fx.replace("config?.feature_catalog || []", "config?.features_list || []")},
            "console toggle no longer calls the flag route": {"web/src/pages.tsx": fx.replace("`/features/${encodeURIComponent(id)}`", "`/flags/${id}`")},
        }
        for label, changes in cases.items():
            with self.subTest(label):
                gaps, _ = self.gaps(changes)
                self.assertEqual(len(gaps), 102)
                self.assertTrue(all(surface == "console" for surface, _ in gaps))

    def test_exceptions_accept_exact_gaps_and_fail_when_stale(self):
        accepted = [("console", ["ui"], "read once at startup: a rollout changes it")]
        self.assertEqual(self.gaps({CONFIG: BOOT_UI}, accepted), ([], []))
        _, stale = self.gaps({}, accepted)
        self.assertEqual(len(stale), 1)
        _, stale = self.gaps({CONFIG: BOOT_UI}, [("docs", ["ui"], "documented flags are not gaps")])
        self.assertEqual(len(stale), 1)

    def test_a_changed_catalog_format_stops_the_check(self):
        # A row the reader cannot parse would silently drop a flag.
        broken = fx.replace('\t{"ui", "Console", "Boot: the console"},\n', '\t{"ui", "Console", "Boot: the console", true},\n')
        with self.assertRaises(SystemExit):
            flags.check(fx.tree(self, {CONFIG: broken}), [])

    def test_report_mode_never_fails_and_the_gate_does(self):
        root = fx.tree(self, {CONFIG: NEW_FLAG})
        original = flags.check
        flags.check = lambda: original(root, [])
        self.addCleanup(setattr, flags, "check", original)
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            self.assertEqual(flags.main(["--report"]), 0)
            self.assertEqual(flags.main([]), 1)
        self.assertIn("batch_api", out.getvalue())
        self.assertIn("[docs] 1 gap(s) of 103 checked", err.getvalue())

    def test_a_source_that_reads_little_stops_the_gate(self):
        # The gate itself checks, on the real repository, that every source
        # still reads about what it held; less means a format change.
        low = {surface: 0 for surface in flags.FLOORS}
        with self.assertRaises(SystemExit):
            flags.ps.require_floors("test", low, flags.FLOORS)
        flags.ps.require_floors("test", dict(flags.FLOORS), flags.FLOORS)


if __name__ == "__main__":
    unittest.main()
