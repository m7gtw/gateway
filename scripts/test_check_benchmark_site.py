#!/usr/bin/env python3
"""Tests of the post-build cross-check of the benchmark reproduction page."""
import importlib.util
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent


def load(name, file):
    spec = importlib.util.spec_from_file_location(name, HERE / file)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


site = load("check_benchmark_site", "check-benchmark-site.py")
fixtures = load("test_import_bench_snapshot", "test_import_bench_snapshot.py")
imp = fixtures.imp


def data():
    cell = imp.extract_cell(fixtures.served_cell(False))
    return {"entrants": [{
        "id": "example-gw", "display": "Example", "status": "measured",
        "sources": [{"file": "result_example.json", "sha256": "f" * 64, "measured_at": "2026-10-30T10:00:00Z"}],
        "cells": {"openai>openai": cell},
    }]}


def page(p50, frontier):
    return [
        ("h2", "Added latency"),
        ("table", [["Gateway", "Cell", "Added p50 (µs)", "Added p99 (µs)"], ["Example", "openai → openai", p50, "300"]]),
        ("h2", "Throughput frontier"),
        ("table", [["Gateway", "Cell", "10 ms", "Unbounded"], ["Example", "openai → openai", frontier, "2,500 @ c=8"]]),
    ]


def relevant(errors):
    return [e for e in errors if "/openai>openai/" in e]


class CheckTest(unittest.TestCase):
    def test_matching_page_passes(self):
        errors, checked = site.check(page("150", "2,400 @ c=4"), data(), None)
        self.assertEqual(relevant(errors), [])
        self.assertEqual(checked, 4)

    def test_a_wrong_number_is_caught(self):
        errors, _ = site.check(page("151", "2,400 @ c=4"), data(), None)
        self.assertEqual(len(relevant(errors)), 1)
        self.assertIn("Added p50", relevant(errors)[0])

    def test_a_wrong_frontier_concurrency_is_caught(self):
        errors, _ = site.check(page("150", "2,400 @ c=8"), data(), None)
        self.assertIn("10 ms", relevant(errors)[0])

    def test_rounding_tolerance_follows_the_shown_precision(self):
        errors = []
        self.assertEqual(site.compare("x", "911.5", 911.5419, None, errors), 1)
        self.assertEqual(site.compare("x", "912", 911.5419, None, errors), 1)
        self.assertEqual(site.compare("x", "911.6", 911.5419, None, errors), 0)

    def test_an_absent_value_must_show_its_reason(self):
        errors = []
        self.assertEqual(site.compare("x", "below resolution", None, "below_resolution", errors), 1)
        self.assertEqual(site.compare("x", "0", None, "below_resolution", errors), 0)

    def test_missing_digest_is_reported(self):
        errors, _ = site.check(page("150", "2,400 @ c=4"), data(), None)
        self.assertTrue(any("full sha256" in e for e in errors))


def rerun_data():
    a = imp.extract_cell(fixtures.served_cell(False))
    b = dict(a, added_latency_p50_us=a["added_latency_p50_us"] * 2)
    return {"entrants": [], "rerun": {
        "builds": [{"version": "aaaaaaa"}, {"version": "bbbbbbb"}],
        "sources": [{"file": "result_a.json", "sha256": "a" * 64, "version": "aaaaaaa"},
                    {"file": "result_b.json", "sha256": "b" * 64, "version": "bbbbbbb"}],
        "cells": {"openai>openai": {"aaaaaaa": a, "bbbbbbb": b}}}}


def rerun_page(delta):
    p50 = imp.extract_cell(fixtures.served_cell(False))["added_latency_p50_us"]
    return [
        ("h2", site.RERUN_SECTION),
        ("table", [["Cell", "Added p50 (µs) · aaaaaaa", "Added p50 (µs) · bbbbbbb", "Added p50 (µs) · Δ"],
                   ["openai → openai", f"{p50:,.0f}", f"{2 * p50:,.0f}", delta]]),
        ("pre", f'{"a" * 64}  result_a.json\n{"b" * 64}  result_b.json'),
    ]


class RerunCheckTest(unittest.TestCase):
    def test_matching_rerun_table_passes(self):
        errors, checked = site.check(rerun_page("+100.0%"), rerun_data(), None)
        self.assertEqual(errors, [])
        self.assertEqual(checked, 5)

    def test_a_wrong_change_column_is_caught(self):
        errors, _ = site.check(rerun_page("+99.0%"), rerun_data(), None)
        self.assertEqual(len(errors), 1)
        self.assertIn("Δ", errors[0])

    def test_a_rerun_without_its_tables_is_caught(self):
        errors, _ = site.check([], rerun_data(), None)
        self.assertTrue(any("no per-cell table" in e for e in errors))

    def test_each_campaign_is_checked_under_its_own_section(self):
        older = rerun_data()["rerun"]
        newer = dict(older, id="NEW", section="Our gateway: aaaaaaa vs bbbbbbb")
        data = {"entrants": [], "reruns": [newer, older]}
        page = rerun_page("+100.0%")
        newer_page = [("h2", newer["section"])] + page[1:]
        errors, checked = site.check(newer_page + page, data, None)
        self.assertEqual(errors, [])
        self.assertEqual(checked, 10)
        errors, _ = site.check(page, data, None)
        self.assertTrue(any(e.startswith(newer["section"]) and "no per-cell table" in e for e in errors))

    def test_snapshots_are_found_in_any_given_directory(self):
        with tempfile.TemporaryDirectory() as one, tempfile.TemporaryDirectory() as two:
            Path(two, "x.json").write_text("{}")
            self.assertEqual(site.snapshot_bytes([one, two], "x.json"), b"{}")
            self.assertIsNone(site.snapshot_bytes([one], "x.json"))


if __name__ == "__main__":
    unittest.main(verbosity=1)
