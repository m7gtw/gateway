#!/usr/bin/env python3
"""Tests of the snapshot validator behind the benchmark reproduction page.

A good synthetic snapshot must pass; each tampered copy must be refused with
a message naming the failed check, and a refused import must write nothing.
"""
import copy
import importlib.util
import io
import json
import math
import os
import sys
import tempfile
import time
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("import_bench_snapshot", HERE / "import-bench-snapshot.py")
imp = importlib.util.module_from_spec(spec)
spec.loader.exec_module(imp)

ENGINE = "f3adbb1315b26129f5e317af5279decefb1cea8f"
MOCK = "a" * 64
INSTRUMENT = {"engine_commit": "f3adbb1", "mock_sha256": MOCK, "mock_origin": "local-override",
              "excluded_builds": {"example/old:1": "obsolete"}}


def served_cell(translation):
    windows = [
        {"conc": 1, "ok": 6000, "rps": 1000.0, "p99_us": 800, "fail": 0},
        {"conc": 2, "ok": 10800, "rps": 1800.0, "p99_us": 2500, "fail": 0},
        {"conc": 4, "ok": 14400, "rps": 2400.0, "p99_us": 7000, "fail": 0},
        {"conc": 8, "ok": 15000, "rps": 2500.0, "p99_us": 60000, "fail": 0},
        {"conc": 16, "ok": 15600, "rps": 2600.0, "p99_us": 90000, "fail": 3},
    ]
    frontier = [
        {"p99_bound_us": 1000, "rps": 1000.0, "concurrency": 1, "p99_us": 800, "first_disqualified_conc": 2, "lower_bound": False},
        {"p99_bound_us": 5000, "rps": 1800.0, "concurrency": 2, "p99_us": 2500, "first_disqualified_conc": 4, "lower_bound": False},
        {"p99_bound_us": 10000, "rps": 2400.0, "concurrency": 4, "p99_us": 7000, "first_disqualified_conc": 8, "lower_bound": False},
        {"p99_bound_us": 50000, "rps": 2400.0, "concurrency": 4, "p99_us": 7000, "first_disqualified_conc": 8, "lower_bound": False},
        {"p99_bound_us": 100000, "rps": 2500.0, "concurrency": 8, "p99_us": 60000, "first_disqualified_conc": 16, "lower_bound": False},
        {"p99_bound_us": None, "rps": 2500.0, "concurrency": 8, "p99_us": 60000, "first_disqualified_conc": None, "lower_bound": False},
    ]
    return {
        "served": True, "reason": None,
        "perf": {"added_latency_p50_us": 150, "added_latency_p99_us": 300, "gateway_c1_p99_us": 330, "direct_c1_p99_us": 30,
                 "cpu_us_per_request": 200.5, "cost_core_utilisation": 0.9, "cost_window_rps": 2300.0,
                 "egress_reverified": True if translation else None, "frontier": frontier, "sweep_max_proxy": windows},
        "stream": {"stream_served": True, "added_ttft_p50_us": 200, "added_ttft_p99_us": 400, "added_gap_p50_us": 2,
                   "added_gap_p99_us": 5, "streams_sustained": 1024, "streams_sustained_fps": 24000.0,
                   "streams_sustained_headroom": 0.47},
        "memory": {"idle_rss_mib": 20.0, "steady_state_rss_mib": 30.0, "peak_rss_mib": 32.0, "peak_rss_hwm_mib": 33.0,
                   "recovered_rss_mib": 29.0, "growth_rate_mib_per_min": -0.02, "plateaued": False,
                   "time_to_plateau_s": None, "rss_series": [1, 2], "idle_rss_series": [1]},
        "absences": {"memory.time_to_plateau_s": {"reason": "not_measured"}},
    }


def snapshot(build="example/gw:1.0"):
    dialects = imp.DIALECTS
    upstreams = {}
    for egress in dialects:
        cells = {}
        for ingress in dialects:
            if (ingress, egress) in (("openai", "openai"), ("openai", "anthropic")):
                cells[ingress] = served_cell(ingress != egress)
            else:
                cells[ingress] = {"served": "not_configurable", "reason": "not declared by the entrant"}
        upstreams[egress] = {"cells": cells}
    return {
        "gateway": "example-gw", "build": build, "measured_at": "2026-10-30T10:00:00Z",
        "rig": {"engine": {"commit": ENGINE, "dirty": False}, "mock": {"origin": "local-override", "sha256": MOCK},
                "box_qualify": {"outcome": "pass", "observed_rps": 450000.0, "baseline_rps": 499000.0, "drift_pct": -9.8}},
        "matrix": {"upstreams": upstreams},
    }


def cell(s, key):
    ingress, egress = key.split(">")
    return s["matrix"]["upstreams"][egress]["cells"][ingress]


class ValidateTest(unittest.TestCase):
    def refused(self, mutate, expected):
        s = snapshot()
        mutate(s)
        errors = imp.validate(s, INSTRUMENT)
        self.assertTrue(any(expected in e for e in errors), f"expected {expected!r} in {errors}")

    def test_good_snapshot_passes(self):
        self.assertEqual(imp.validate(snapshot(), INSTRUMENT), [])

    def test_box_health_must_pass(self):
        self.refused(lambda s: s["rig"]["box_qualify"].update(outcome="fail"), "box health outcome")

    def test_engine_commit_and_clean_tree(self):
        self.refused(lambda s: s["rig"]["engine"].update(commit="0123456"), "engine commit")
        self.refused(lambda s: s["rig"]["engine"].update(dirty=True), "dirty")

    def test_mock_digest_and_origin(self):
        self.refused(lambda s: s["rig"]["mock"].update(sha256="b" * 64), "mock sha256")
        self.refused(lambda s: s["rig"]["mock"].update(origin="release"), "mock origin")

    def test_run_timestamp_and_version(self):
        self.refused(lambda s: s.pop("measured_at"), "run timestamp")
        self.refused(lambda s: s.update(build=""), "version")
        self.refused(lambda s: s.update(build="example/old:1"), "excluded")

    def test_not_served_cell_needs_a_reason(self):
        self.refused(lambda s: cell(s, "gemini>gemini").update(served="probe_failed", reason=""), "without an explicit reason")

    def test_translation_cell_must_be_reverified(self):
        self.refused(lambda s: cell(s, "openai>anthropic")["perf"].update(egress_reverified=None), "egress_reverified")

    def test_impossible_values(self):
        self.refused(lambda s: cell(s, "openai>openai")["perf"].update(cpu_us_per_request=-1.0), "negative")
        self.refused(lambda s: cell(s, "openai>openai")["perf"].update(added_latency_p99_us=math.nan), "finite")
        self.refused(lambda s: cell(s, "openai>openai")["stream"].update(streams_sustained=None), "without a published absence reason")

    def test_null_with_published_reason_is_accepted(self):
        s = snapshot()
        c = cell(s, "openai>openai")
        c["perf"]["cpu_us_per_request"] = None
        c["absences"]["perf.cpu_us_per_request"] = {"reason": "not_measured"}
        self.assertEqual(imp.validate(s, INSTRUMENT), [])

    def test_signed_growth_is_allowed(self):
        s = snapshot()
        cell(s, "openai>openai")["memory"]["growth_rate_mib_per_min"] = -3.0
        self.assertEqual(imp.validate(s, INSTRUMENT), [])

    def test_memory_phases_present(self):
        self.refused(lambda s: cell(s, "openai>openai")["memory"].pop("recovered_rss_mib"), "recovered_rss_mib")
        self.refused(lambda s: cell(s, "openai>openai")["memory"].update(rss_series=[]), "memory samples")

    def test_frontier_reading_must_come_from_a_clean_window(self):
        def failing_window(s):
            c = cell(s, "openai>openai")
            c["perf"]["sweep_max_proxy"][2]["fail"] = 1
        self.refused(failing_window, "had failures")

    def test_frontier_reading_must_respect_its_bound(self):
        self.refused(lambda s: cell(s, "openai>openai")["perf"]["frontier"][0].update(rps=1800.0, concurrency=2, p99_us=2500), "not under the bound")

    def test_frontier_reading_must_be_the_best_clean_window(self):
        self.refused(lambda s: cell(s, "openai>openai")["perf"]["frontier"][2].update(rps=1800.0, concurrency=2, p99_us=2500), "not the best clean window")

    def test_frontier_absent_while_a_window_qualifies(self):
        def drop(s):
            c = cell(s, "openai>openai")
            c["perf"]["frontier"][1].update(rps=None, concurrency=None, p99_us=None)
            c["absences"]["perf.frontier.5ms.rps"] = {"reason": "below_resolution"}
        self.refused(drop, "clean window(s) qualify")


class TeardownTest(unittest.TestCase):
    AUDIT = (
        "$ aws ec2 describe-instances --filters Name=instance-state-name,Values=pending,running,stopping,stopped,shutting-down --output text\n"
        "{instances}\n\n"
        "$ aws ec2 describe-volumes --query Volumes[].[VolumeId,State,Size] --output text\n<empty>\n"
    )

    def write(self, instances):
        handle = tempfile.NamedTemporaryFile("w", suffix=".txt", delete=False)
        handle.write(self.AUDIT.format(instances=instances))
        handle.close()
        self.addCleanup(os.unlink, handle.name)
        return handle.name

    def test_empty_account_passes(self):
        result = imp.teardown(self.write("<empty>"), "2026-10-30T10:00:00Z")
        self.assertEqual(result["result"], "no instance or volume left in the account")

    def test_running_instance_is_refused(self):
        with self.assertRaisesRegex(imp.Refused, "instances still alive"):
            imp.teardown(self.write("i-0123\trunning"), "2026-10-30T10:00:00Z")

    def test_per_box_audit_accepts_a_later_box(self):
        result = imp.teardown(self.write("i-later\trunning"), "2026-10-30T10:00:00Z", box="i-mine")
        self.assertIn("box i-mine gone; 1 later", result["result"])

    def test_per_box_audit_refuses_the_box_itself(self):
        with self.assertRaisesRegex(imp.Refused, "the box i-mine is still alive"):
            imp.teardown(self.write("i-mine\trunning"), "2026-10-30T10:00:00Z", box="i-mine")

    def test_detached_volume_is_refused(self):
        path = self.write("i-later\trunning")
        Path(path).write_text(Path(path).read_text().replace("Size] --output text\n<empty>", "Size] --output text\nvol-1\tavailable\t60"))
        with self.assertRaisesRegex(imp.Refused, "volumes left without a running instance"):
            imp.teardown(path, "2026-10-30T10:00:00Z", box="i-mine")

    def test_audit_older_than_the_run_is_refused(self):
        path = self.write("<empty>")
        os.utime(path, (time.time(), 0))
        with self.assertRaisesRegex(imp.Refused, "before the run started"):
            imp.teardown(path, "2026-10-30T10:00:00Z")


class ImportTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.data = Path(self.dir.name) / "results.json"
        self.data.write_text(json.dumps({"updated_at": "x", "instrument": INSTRUMENT, "headline_cell": "openai>openai",
                                         "entrants": [{"id": "example-gw", "display": "example", "status": "pending", "ours": True}]}))

    def snap(self, s, name="result_example.json"):
        path = Path(self.dir.name) / name
        path.write_text(json.dumps(s))
        return str(path)

    def run_main(self, *argv):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            code = imp.main([*argv, "--data", str(self.data)])
        return code, out.getvalue() + err.getvalue()

    def test_refused_import_writes_nothing(self):
        before = self.data.read_bytes()
        bad = snapshot()
        bad["rig"]["box_qualify"]["outcome"] = "fail"
        code, output = self.run_main(self.snap(bad))
        self.assertEqual(code, 1)
        self.assertIn("REFUSED", output)
        self.assertEqual(self.data.read_bytes(), before)

    def test_import_replaces_the_pending_entrant_and_keeps_ours(self):
        code, output = self.run_main(self.snap(snapshot()))
        self.assertEqual(code, 0, output)
        entrants = json.loads(self.data.read_text())["entrants"]
        self.assertEqual(len(entrants), 1)
        e = entrants[0]
        self.assertEqual((e["status"], e["ours"], e["version"]), ("measured", True, "1.0"))
        self.assertEqual(sorted(e["cells"]), ["openai>anthropic", "openai>openai"])
        self.assertEqual(e["cells"]["openai>openai"]["frontier"]["10ms"], {"rps": 2400.0, "concurrency": 4, "p99_us": 7000, "lower_bound": False})
        self.assertEqual(len(e["sources"][0]["sha256"]), 64)
        self.assertEqual(e["declared"]["run_cells"], 2)

    def test_calibration_needs_the_same_build(self):
        board = snapshot(build="example/gw:0.9")
        code, output = self.run_main(self.snap(snapshot()), "--calibrate", self.snap(board, "board.json"))
        self.assertEqual(code, 1)
        self.assertIn("calibration snapshot", output)

    def test_calibration_lists_metrics_outside_the_band(self):
        board = snapshot()
        cell(board, "openai>openai")["perf"]["added_latency_p99_us"] = 200
        code, output = self.run_main(self.snap(snapshot()), "--calibrate", self.snap(board, "board.json"))
        self.assertEqual(code, 0, output)
        calibration = json.loads(self.data.read_text())["entrants"][0]["calibration"]
        self.assertEqual([(o["cell"], o["metric"], o["delta_pct"]) for o in calibration["outliers"]], [("openai>openai", "added_latency_p99_us", 50.0)])
        self.assertEqual(calibration["within_band"], calibration["compared"] - 1)

    def test_calibration_note_is_recorded(self):
        board = snapshot()
        code, output = self.run_main(self.snap(snapshot()), "--calibrate", self.snap(board, "board.json"), "--calibration-note", "known cause")
        self.assertEqual(code, 0, output)
        self.assertEqual(json.loads(self.data.read_text())["entrants"][0]["calibration"]["note"], "known cause")

    def test_the_version_of_a_sliced_native_build_is_its_commit(self):
        self.assertEqual(imp.version_of({"gateway": "m7gtw-3a4981c-s1", "build": "m7gtw-3a4981c"}), "3a4981c")
        self.assertEqual(imp.version_of({"gateway": "gw", "build": "gw-abc1234"}), "abc1234")
        self.assertEqual(imp.version_of({"gateway": "gw", "build": "example/gw:1.0"}), "1.0")

    def test_notes_are_recorded_in_order(self):
        code, output = self.run_main(self.snap(snapshot()), "--note", "first", "--note", "second")
        self.assertEqual(code, 0, output)
        self.assertEqual(json.loads(self.data.read_text())["entrants"][0]["notes"], ["first", "second"])

    def test_two_snapshots_may_not_serve_the_same_cell(self):
        code, output = self.run_main(self.snap(snapshot()), self.snap(copy.deepcopy(snapshot()), "second.json"))
        self.assertEqual(code, 1)
        self.assertIn("more than one snapshot", output)


class RerunImportTest(unittest.TestCase):
    """--rerun: two builds of one gateway on the same box, each cell once per build."""

    setUp, snap, run_main = ImportTest.setUp, ImportTest.snap, ImportTest.run_main

    def campaign(self, order=("aaaaaaa", "bbbbbbb")):
        path = Path(self.dir.name) / "campaign.json"
        path.write_text(json.dumps({
            "builds": [{"version": "aaaaaaa"}, {"version": "bbbbbbb"}],
            "boxes": [{"name": "s1", "definitions": ["gw-aaaaaaa-s1", "gw-bbbbbbb-s1"],
                       "cells": ["openai>openai", "openai>anthropic"], "order": list(order)}]}))
        return str(path)

    def build_snap(self, version, at):
        s = snapshot(f"gw-{version}")
        s["gateway"], s["measured_at"] = f"gw-{version}-s1", at
        return self.snap(s, f"result_gw-{version}-s1.json")

    def audit(self):
        path = Path(self.dir.name) / "audit.txt"
        path.write_text("$ aws ec2 describe-instances --filters Name=instance-state-name,Values=pending,running,stopping,stopped,shutting-down\n<empty>\n\n"
                        "$ aws ec2 describe-volumes --query x\n<empty>\n\n")
        return str(path)

    def test_both_builds_are_recorded_side_by_side(self):
        code, output = self.run_main("--rerun", self.campaign(), self.build_snap("aaaaaaa", "2026-10-30T10:00:00Z"),
                                     self.build_snap("bbbbbbb", "2026-10-30T11:00:00Z"), "--teardown", self.audit())
        self.assertEqual(code, 0, output)
        rerun = json.loads(self.data.read_text())["reruns"][0]
        self.assertEqual(sorted(rerun["cells"]["openai>openai"]), ["aaaaaaa", "bbbbbbb"])
        self.assertEqual([s["version"] for s in rerun["sources"]], ["aaaaaaa", "bbbbbbb"])

    def test_a_new_campaign_goes_first_and_the_same_one_is_replaced(self):
        args = (self.build_snap("aaaaaaa", "2026-10-30T10:00:00Z"), self.build_snap("bbbbbbb", "2026-10-30T11:00:00Z"),
                "--teardown", self.audit())
        data = json.loads(self.data.read_text())
        data["rerun"] = {"id": "OLD", "builds": []}
        self.data.write_text(json.dumps(data))
        campaign = Path(self.campaign())
        described = json.loads(campaign.read_text())
        described["id"] = "NEW"
        campaign.write_text(json.dumps(described))
        for _ in range(2):
            code, output = self.run_main("--rerun", str(campaign), *args)
            self.assertEqual(code, 0, output)
        data = json.loads(self.data.read_text())
        self.assertNotIn("rerun", data)
        self.assertEqual([r["id"] for r in data["reruns"]], ["NEW", "OLD"])

    def test_a_cell_measured_for_one_build_only_is_refused(self):
        code, output = self.run_main("--rerun", self.campaign(), self.build_snap("aaaaaaa", "2026-10-30T10:00:00Z"),
                                     "--teardown", self.audit())
        self.assertEqual(code, 1)
        self.assertIn("was not measured for bbbbbbb", output)

    def test_the_declared_order_must_be_the_order_run(self):
        code, output = self.run_main("--rerun", self.campaign(("bbbbbbb", "aaaaaaa")), self.build_snap("aaaaaaa", "2026-10-30T10:00:00Z"),
                                     self.build_snap("bbbbbbb", "2026-10-30T11:00:00Z"), "--teardown", self.audit())
        self.assertEqual(code, 1)
        self.assertIn("not the declared", output)


if __name__ == "__main__":
    unittest.main(verbosity=1)
