#!/usr/bin/env python3
"""Compare every number on the built reproduction page with its source.

Reads docs-site/dist/benchmarks/reproduction/index.html (build the
site first) and checks each table cell against the data, by its own path
lookups, not by reusing the renderer: a defect in the importer, the renderer
or the site build shows up as a mismatch here.

    python3 scripts/check-benchmark-site.py [--snapshots DIR ...] [--html PATH]

Without --snapshots, the page is compared with docs/benchmarks/reproduction.json.
With it, each entrant's raw harness snapshot is read from DIR (the option may be
given more than once; every directory is searched), its sha256 must match the
one recorded on the page, and every number is compared with the raw snapshot
itself. The gate runs the first form; run the second after importing a snapshot.

Each rerun section (two builds of this gateway on the same boxes, one section per
campaign) is checked the same way, column by column, including every change
column. An entrant or a rerun build whose snapshots (.json or .json.gz) are in
none of the directories is compared with reproduction.json instead, and the
summary line says how many; one whose snapshots are only partly there is an error.
"""
import argparse
import gzip
import hashlib
import html.parser
import json
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
HTML = ROOT / "docs-site" / "dist" / "benchmarks" / "reproduction" / "index.html"
DATA = ROOT / "docs" / "benchmarks" / "reproduction.json"
BOUND_COLUMNS = {"1 ms": "1ms", "5 ms": "5ms", "10 ms": "10ms", "50 ms": "50ms", "100 ms": "100ms", "Unbounded": "none"}
BOUND_US = {"1ms": 1000, "5ms": 5000, "10ms": 10000, "50ms": 50000, "100ms": 100000, "none": None}
# Header -> where the number lives in a raw snapshot cell.
COLUMNS = {
    "Added p50 (µs)": "perf.added_latency_p50_us",
    "Added p99 (µs)": "perf.added_latency_p99_us",
    "Gateway p99 at c=1 (µs)": "perf.gateway_c1_p99_us",
    "Direct p99 at c=1 (µs)": "perf.direct_c1_p99_us",
    "CPU per request (µs)": "perf.cpu_us_per_request",
    "Core utilisation": "perf.cost_core_utilisation",
    "Window rate (req/s)": "perf.cost_window_rps",
    "Added TTFT p50 (µs)": "stream.added_ttft_p50_us",
    "Added TTFT p99 (µs)": "stream.added_ttft_p99_us",
    "Added gap p50 (µs)": "stream.added_gap_p50_us",
    "Added gap p99 (µs)": "stream.added_gap_p99_us",
    "Streams sustained": "stream.streams_sustained",
    "Frames/s": "stream.streams_sustained_fps",
    "Headroom": "stream.streams_sustained_headroom",
    "Idle (MiB)": "memory.idle_rss_mib",
    "Steady (MiB)": "memory.steady_state_rss_mib",
    "Peak (MiB)": "memory.peak_rss_mib",
    "Post-load (MiB)": "memory.recovered_rss_mib",
    "Growth (MiB/min)": "memory.growth_rate_mib_per_min",
    "Plateaued": "memory.plateaued",
}
SUMMARY_SECTIONS = {"Added latency", "CPU cost per request", "Throughput frontier", "Streaming", "Memory"}
# The first campaign's section title; later campaigns name their own ("section" in the rerun block).
DEFAULT_RERUN_SECTION = RERUN_SECTION = "Our gateway: October build vs current build"


class Page(html.parser.HTMLParser):
    """Headings, tables and code blocks of the article, in document order."""

    def __init__(self):
        super().__init__()
        self.items, self.text, self.capture, self.row, self.table, self.in_pre = [], None, None, None, None, False

    def handle_starttag(self, tag, attrs):
        if tag in ("h2", "h3"):
            self.capture, self.text = tag, ""
        elif tag == "table":
            self.table = []
        elif tag == "tr" and self.table is not None:
            self.row = []
        elif tag in ("td", "th") and self.row is not None:
            self.text = ""
        elif tag == "pre":
            self.in_pre, self.text = True, ""

    def handle_endtag(self, tag):
        if tag == self.capture:
            self.items.append((tag, self.text.strip()))
            self.capture, self.text = None, None
        elif tag in ("td", "th") and self.row is not None:
            self.row.append(re.sub(r"\s+", " ", self.text).strip())
            self.text = None
        elif tag == "tr" and self.row is not None:
            self.table.append(self.row)
            self.row = None
        elif tag == "table" and self.table is not None:
            self.items.append(("table", self.table))
            self.table = None
        elif tag == "pre" and self.in_pre:
            self.items.append(("pre", self.text))
            self.in_pre, self.text = False, None

    def handle_data(self, data):
        if self.text is not None:
            self.text += data


def snapshot_bytes(directories, name):
    """The raw snapshot NAME from the first of DIRECTORIES (one path or a list) that holds it,
    plain or gzipped; None when none does."""
    for directory in [directories] if isinstance(directories, (str, Path)) else directories:
        plain, packed = Path(directory) / name, Path(directory) / (name + ".gz")
        if plain.exists():
            return plain.read_bytes()
        if packed.exists():
            return gzip.decompress(packed.read_bytes())
    return None


def reruns_of(block):
    """The rerun campaigns, newest first (an older data file has one "rerun" block)."""
    if block.get("reruns") is not None:
        return list(block["reruns"])
    return [block["rerun"]] if block.get("rerun") else []


class Source:
    """One entrant's numbers: from the raw snapshots, or from results.json."""

    def __init__(self, entrant, snapshots_dir, errors, required=True):
        self.entrant, self.raw = entrant, None
        if snapshots_dir is None:
            return
        if not required and all(snapshot_bytes(snapshots_dir, s["file"]) is None for s in entrant.get("sources", [])):
            return
        self.raw = {}
        for source in entrant.get("sources", []):
            raw = snapshot_bytes(snapshots_dir, source["file"])
            if raw is None:
                errors.append(f'{entrant["id"]}: raw snapshot {source["file"]} not found in {snapshots_dir}')
                continue
            digest = hashlib.sha256(raw).hexdigest()
            if digest != source["sha256"]:
                errors.append(f'{entrant["id"]}: {source["file"]} sha256 {digest} does not match the recorded {source["sha256"]}')
            snapshot = json.loads(raw)
            for egress, upstream in snapshot["matrix"]["upstreams"].items():
                for ingress, cell in upstream["cells"].items():
                    if cell.get("served") is True:
                        self.raw[f"{ingress}>{egress}"] = cell
            self.raw.setdefault("__meta__", []).append(snapshot)

    def cells(self):
        return set(k for k in self.raw if k != "__meta__") if self.raw is not None else set(self.entrant["cells"])

    def value(self, key, path):
        """(value, absence reason) of one metric of one cell."""
        group, field = path.split(".", 1)
        if self.raw is not None:
            cell = self.raw[key]
            if group == "stream" and cell["stream"].get("stream_served") is not True:
                return None, str(cell["stream"].get("stream_served"))
            value = (cell.get(group) or {}).get(field)
            reason = ((cell.get("absences") or {}).get(f"{group}.{field}") or {}).get("reason")
            return value, reason
        cell = self.entrant["cells"][key]
        return cell.get(field), (cell.get("absent") or {}).get(field)

    def frontier(self, key, name):
        if self.raw is not None:
            cell = self.raw[key]
            reading = next(r for r in cell["perf"]["frontier"] if r["p99_bound_us"] == BOUND_US[name])
            reason = ((cell.get("absences") or {}).get(f"perf.frontier.{name}.rps") or {}).get("reason")
            return reading, reason
        reading = self.entrant["cells"][key]["frontier"][name]
        return reading, reading.get("absent")


def number(text):
    m = re.fullmatch(r"([+-]?)([\d,]+)(?:\.(\d+))?", text)
    if not m:
        return None, None
    whole = float(m.group(2).replace(",", "") + ("." + m.group(3) if m.group(3) else ""))
    return (-whole if m.group(1) == "-" else whole), len(m.group(3) or "")


def words(reason):
    return str(reason or "not_measured").replace("_", " ")


def compare(where, text, value, reason, errors, kind="number"):
    if value is None:
        if text != words(reason):
            errors.append(f"{where}: page shows {text!r}, the data has no value ({reason})")
            return 0
        return 1
    if kind == "bool":
        if text != ("yes" if value else "no"):
            errors.append(f"{where}: page shows {text!r}, the data has {value}")
            return 0
        return 1
    shown, decimals = number(text)
    if shown is None:
        errors.append(f"{where}: page shows {text!r}, the data has {value}")
        return 0
    if abs(shown - value) > 0.5 * 10 ** -decimals + 1e-9:
        errors.append(f"{where}: page shows {text}, the data has {value}")
        return 0
    return 1


def compare_frontier(where, text, reading, reason, errors):
    if reading.get("rps") is None:
        return compare(where, text, None, reason, errors)
    m = re.fullmatch(r"([\d,]+) @ c=(\d+)( \(lower bound\))?", text)
    if not m or float(m.group(1).replace(",", "")) != reading["rps"] or int(m.group(2)) != reading["concurrency"] or bool(m.group(3)) != bool(reading.get("lower_bound")):
        errors.append(f"{where}: page shows {text!r}, the data has {reading['rps']} req/s at c={reading['concurrency']}")
        return 0
    return 1


def cell_key(label):
    return label.replace(" → ", ">")


def expected_delta(a, b, kind):
    """The change column the page must show (the renderer's rule, restated here)."""
    if not isinstance(a, (int, float)) or not isinstance(b, (int, float)) or isinstance(a, bool) or isinstance(b, bool):
        return "—"
    if kind == "abs":
        return f"{b - a:+.2f}"
    if a == 0:
        return "—"
    text = f"{(b - a) / a * 100:+.1f}%"
    return "0.0%" if text in ("+0.0%", "-0.0%") else text


def check_rerun(page_items, rerun, snapshots_dir, errors):
    """Every per-cell table of one rerun section against its rerun block or its raw snapshots."""
    checked = 0
    RERUN_SECTION = rerun.get("section") or DEFAULT_RERUN_SECTION
    versions = [b["version"] for b in rerun["builds"]]
    sources = {}
    for version in versions:
        entrant = {"id": f"rerun {rerun.get('id', '')} {version}", "sources": [s for s in rerun["sources"] if s["version"] == version],
                   "cells": {k: v[version] for k, v in rerun["cells"].items()}}
        sources[version] = Source(entrant, snapshots_dir, errors, required=False)
    h2, in_section, tables = None, False, 0
    for kind, payload in page_items:
        if kind == "h2":
            in_section = payload == RERUN_SECTION
            continue
        if kind != "table" or not in_section:
            continue
        header, rows = payload[0], payload[1:]
        if header[0] != "Cell":
            continue
        tables += 1
        for row in rows:
            cells = dict(zip(header, row))
            key = cell_key(cells["Cell"])
            for version in versions:
                if key not in sources[version].cells():
                    errors.append(f"{RERUN_SECTION}: cell {key} is not measured for {version}")
            for column, text in cells.items():
                if " · " not in column:
                    continue
                metric, which = column.rsplit(" · ", 1)
                where = f"{RERUN_SECTION}/{key}/{column}"
                if which in versions:
                    source = sources[which]
                    if metric in COLUMNS:
                        value, reason = source.value(key, COLUMNS[metric])
                        checked += compare(where, text, value, reason, errors, "bool" if metric == "Plateaued" else "number")
                    elif metric in BOUND_COLUMNS:
                        reading, reason = source.frontier(key, BOUND_COLUMNS[metric])
                        checked += compare_frontier(where, text, reading, reason, errors)
                    else:
                        errors.append(f"{where}: unknown metric column")
                elif which == "Δ":
                    if metric in BOUND_COLUMNS:
                        a, b = (sources[v].frontier(key, BOUND_COLUMNS[metric])[0].get("rps") for v in versions)
                        kind_ = "pct"
                    elif metric in COLUMNS:
                        a, b = (sources[v].value(key, COLUMNS[metric])[0] for v in versions)
                        kind_ = "abs" if metric == "Growth (MiB/min)" else "pct"
                    else:
                        errors.append(f"{where}: unknown metric column")
                        continue
                    want = expected_delta(a, b, kind_)
                    if text != want:
                        errors.append(f"{where}: page shows {text!r}, the data gives {want!r}")
                    else:
                        checked += 1
                else:
                    errors.append(f"{where}: column names no build of the rerun")
    if tables == 0:
        errors.append(f"{RERUN_SECTION}: the data has a rerun block but the page shows no per-cell table")
    digests = {}
    for kind, payload in page_items:
        if kind == "pre":
            digests.update({f: d for d, f in re.findall(r"([0-9a-f]{64})\s+(\S+?\.json)", payload)})
    for s in rerun["sources"]:
        if digests.get(s["file"]) != s["sha256"]:
            errors.append(f"{RERUN_SECTION}: the full sha256 of {s['file']} is missing or differs")
        else:
            checked += 1
    return checked


def check(page_items, data, snapshots_dir):
    errors, checked = [], 0
    block = data
    entrants = {e["display"]: e for e in block["entrants"]}
    sources = {e["id"]: Source(e, snapshots_dir, errors, required=not reruns_of(block))
               for e in block["entrants"] if e.get("status") == "measured"}
    seen = {name: set() for name in SUMMARY_SECTIONS}
    h2 = h3 = None
    digests = None
    for kind, payload in page_items:
        if kind == "h2":
            h2, h3 = payload, None
            continue
        if kind == "h3":
            h3 = payload
            continue
        if kind == "pre" and h2 == "Audit trail":
            # The site's code frame renders each line as its own element, so
            # the lines arrive joined: read the "<sha256>  <file>" pairs.
            digests = {file: digest for digest, file in re.findall(r"([0-9a-f]{64})\s+(\S+?\.json)", payload)}
            continue
        if kind != "table":
            continue
        header, rows = payload[0], payload[1:]
        for row in rows:
            cells = dict(zip(header, row))
            if h2 in SUMMARY_SECTIONS | {"Entrants", "Served cells", "Audit trail"}:
                name = re.sub(r" \(this product\)$", "", cells["Gateway"])
                entrant = entrants.get(name)
            elif h2 == "Full results per gateway":
                entrant = next((e for d, e in entrants.items() if h3 and h3.startswith(d + " ")), None)
            else:
                continue
            if entrant is None:
                errors.append(f"{h2}/{h3}: row for an unknown gateway: {row}")
                continue
            if entrant.get("status") != "measured":
                if any(v not in ("pending", "—") for k, v in cells.items() if k not in ("Gateway", "Cells declared on the board")):
                    errors.append(f"{h2}: {name} is pending but its row shows numbers: {row}")
                continue
            source = sources[entrant["id"]]
            if h2 in SUMMARY_SECTIONS:
                seen[h2].add(entrant["id"])
            if h2 == "Entrants":
                checked += compare(f"Entrants/{name}/cells measured", cells["Cells measured"], len(source.cells()), None, errors)
                run = min(s["measured_at"] for s in entrant["sources"])
                if source.raw is not None:
                    run = min(s["measured_at"] for s in source.raw.get("__meta__", []))
                if cells["Run (UTC)"] != run.replace("T", " ").replace("Z", " UTC"):
                    errors.append(f"Entrants/{name}: run shown {cells['Run (UTC)']!r}, the data has {run}")
                checked += 1
                metas = source.raw.get("__meta__", []) if source.raw is not None else None
                healths = [m["rig"]["box_qualify"] for m in metas] if metas is not None else [s["box_health"] for s in entrant["sources"]]
                shown = re.findall(r"([\d,]+) req/s \(([+-][\d.]+)%\)", cells["Box health"])
                if len(shown) != len(healths):
                    errors.append(f"Entrants/{name}: box health shows {cells['Box health']!r}")
                for (rps, drift), health in zip(shown, healths):
                    checked += compare(f"Entrants/{name}/box rps", rps, health["observed_rps"], None, errors)
                    checked += compare(f"Entrants/{name}/box drift", drift, health["drift_pct"], None, errors)
                    if health.get("outcome") != "pass":
                        errors.append(f"Entrants/{name}: box health outcome {health.get('outcome')}")
                continue
            if h2 == "Served cells":
                listed = cells["Served cells"].split(": ", 1)[1].split(", ")
                if {cell_key(c) for c in listed} != source.cells():
                    errors.append(f"Served cells/{name}: the page lists {sorted(cell_key(c) for c in listed)}, the data serves {sorted(source.cells())}")
                checked += 1
                continue
            if h2 == "Audit trail":
                recorded = {s["file"]: s for s in entrant["sources"]}
                file = cells["Snapshot"]
                if file not in recorded or not recorded[file]["sha256"].startswith(cells["sha256"]):
                    errors.append(f"Audit trail/{name}: {file} {cells['sha256']} is not a recorded snapshot of this entrant")
                checked += 1
                continue
            key = cell_key(cells["Cell"])
            if key not in source.cells():
                errors.append(f"{h2}/{h3 or name}: cell {key} is not served in the data")
                continue
            for column, text in cells.items():
                where = f"{h2}/{h3 or name}/{key}/{column}"
                if column in COLUMNS:
                    value, reason = source.value(key, COLUMNS[column])
                    checked += compare(where, text, value, reason, errors, "bool" if column == "Plateaued" else "number")
                elif column == "Translation verified":
                    value, _ = source.value(key, "perf.egress_reverified")
                    expected = "yes" if value is True else "same dialect"
                    if text != expected or (expected == "same dialect" and key.split(">")[0] != key.split(">")[1]):
                        errors.append(f"{where}: page shows {text!r}, the data has egress_reverified={value}")
                    checked += 1
                elif column in BOUND_COLUMNS:
                    reading, reason = source.frontier(key, BOUND_COLUMNS[column])
                    checked += compare_frontier(where, text, reading, reason, errors)
    for rerun in reruns_of(block):
        checked += check_rerun(page_items, rerun, snapshots_dir, errors)
    measured = {e["id"] for e in block["entrants"] if e.get("status") == "measured"}
    for section, ids in seen.items():
        if ids != measured:
            errors.append(f"{section}: the table has rows for {sorted(ids)}, the data has {sorted(measured)}")
    for e in block["entrants"]:
        for s in e.get("sources", []):
            if digests is None or digests.get(s["file"]) != s["sha256"]:
                errors.append(f"Audit trail: the full sha256 of {s['file']} is missing or differs")
            else:
                checked += 1
    return errors, checked


def fallbacks(data, snapshots_dir):
    """Entrants and rerun builds compared with reproduction.json because no DIR holds their snapshots."""
    if snapshots_dir is None or not reruns_of(data):
        return 0
    groups = [e.get("sources", []) for e in data["entrants"] if e.get("status") == "measured"]
    groups += [[s for s in r["sources"] if s["version"] == b["version"]] for r in reruns_of(data) for b in r["builds"]]
    return sum(1 for g in groups if g and all(snapshot_bytes(snapshots_dir, s["file"]) is None for s in g))


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--snapshots", action="append", help="directory with raw harness snapshots (repeatable)")
    parser.add_argument("--html", default=str(HTML))
    parser.add_argument("--data", default=str(DATA))
    args = parser.parse_args(argv)
    data = json.loads(Path(args.data).read_text(encoding="utf-8"))
    html_path = Path(args.html)
    if not html_path.exists():
        print(f"{html_path} not found: build the documentation site first", file=sys.stderr)
        return 1
    page = Page()
    page.feed(html_path.read_text(encoding="utf-8"))
    errors, checked = check(page.items, data, args.snapshots)
    fallback = fallbacks(data, args.snapshots)
    if errors:
        print("\n".join(errors), file=sys.stderr)
        print(f"reproduction page: {len(errors)} mismatch(es)", file=sys.stderr)
        return 1
    against = f"the raw snapshots in {', '.join(args.snapshots)}" if args.snapshots else "reproduction.json"
    note = (f" ({fallback} entrant(s) or rerun build(s) whose snapshots are in none of those directories compared with reproduction.json)"
            if fallback else "")
    print(f"reproduction page: {checked} values match {against}{note}")
    return 0


def _self_test():
    import unittest

    def data():
        cell = {
            "added_latency_p50_us": 150,
            "added_latency_p99_us": 300,
            "frontier": {
                "10ms": {"rps": 2400, "concurrency": 4},
                "none": {"rps": 2500, "concurrency": 8},
            },
        }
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
            errors, checked = check(page("150", "2,400 @ c=4"), data(), None)
            self.assertEqual(relevant(errors), [])
            self.assertEqual(checked, 4)

        def test_a_wrong_number_is_caught(self):
            errors, _ = check(page("151", "2,400 @ c=4"), data(), None)
            self.assertEqual(len(relevant(errors)), 1)
            self.assertIn("Added p50", relevant(errors)[0])

    suite = unittest.TestSuite([
        CheckTest('test_a_wrong_number_is_caught'),
        CheckTest('test_matching_page_passes'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    raise SystemExit(main())
