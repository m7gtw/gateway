#!/usr/bin/env python3
"""Validate a per-cell harness snapshot and record it in the performance data.

The cross-gateway reproduction page (docs/benchmarks/reproduction.md) is
generated from docs/benchmarks/reproduction.json.
This script is the only way an entrant gets into that block: it audits the
raw harness snapshot first and refuses it, naming every failed check, before
anything is written. Then run scripts/render-performance.py and rebuild the
documentation site.

    python3 scripts/import-bench-snapshot.py SNAPSHOT.json [SNAPSHOT.json ...]
        [--definition DEFINITION.json]   the entrant's declared matrix on the board
        [--calibrate BOARD_SNAPSHOT.json] compare with the board's own snapshot
        [--teardown AUDIT.txt [--box ID]] teardown audit of the box that ran it
        [--calibration-note TEXT]        known cause of a poor calibration
        [--note TEXT ...]                a fact about the run, shown in the disclosure
        [--id ID] [--display NAME] [--ours] [--scope-note TEXT]
        [--data PATH] [--dry-run]

    python3 scripts/import-bench-snapshot.py --rerun CAMPAIGN.json SNAPSHOT.json[.gz] ...
        --teardown AUDIT.txt
        records a rerun campaign instead: two builds of this gateway measured on the same
        boxes (the maintainers' benchmark kit). Every snapshot passes the same checks; each
        cell must be measured exactly once per build; the audit must show nothing left.
        Campaigns live in the "reruns" list, newest first; a campaign with the same "id"
        is replaced, a new one is put first.

Several snapshots of one entrant (sibling definitions run on the same box)
are merged; a cell may come from only one of them.

What is checked comes from the "instrument" field of the data file (engine
commit, mock digest), so a new campaign changes the data, not this script.
"""
import argparse
import gzip
import hashlib
import json
import math
import re
import sys
from datetime import datetime, timedelta, timezone
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DATA = ROOT / "docs" / "benchmarks" / "reproduction.json"

# The harness's six dialects, in its own order: matrix rows are the ingress
# (what the client speaks), columns the egress (what the upstream speaks).
DIALECTS = ["openai", "openai-responses", "anthropic", "gemini", "cohere", "bedrock"]
BOUNDS = [(1000, "1ms"), (5000, "5ms"), (10000, "10ms"), (50000, "50ms"), (100000, "100ms"), (None, "none")]
HEADLINE = "openai>openai"

PERF_FIELDS = ["added_latency_p50_us", "added_latency_p99_us", "gateway_c1_p99_us", "direct_c1_p99_us",
               "cpu_us_per_request", "cost_core_utilisation", "cost_window_rps"]
STREAM_FIELDS = ["added_ttft_p50_us", "added_ttft_p99_us", "added_gap_p50_us", "added_gap_p99_us",
                 "streams_sustained", "streams_sustained_fps", "streams_sustained_headroom"]
MEMORY_FIELDS = ["idle_rss_mib", "steady_state_rss_mib", "peak_rss_mib", "peak_rss_hwm_mib", "recovered_rss_mib",
                 "growth_rate_mib_per_min", "plateaued"]
# Memory phases that every measured cell must have: a run without one of
# them did not complete the protocol (idle, load, recovery).
MEMORY_PHASES = ["idle_rss_mib", "steady_state_rss_mib", "peak_rss_mib", "recovered_rss_mib"]
# Fields that may legitimately be negative: a slope can go down.
SIGNED = {"growth_rate_mib_per_min"}
# Compared with the board's snapshot when --calibrate is given.
CALIBRATED = ["added_latency_p50_us", "added_latency_p99_us", "cpu_us_per_request"] + \
    [f"frontier_{name}_rps" for _, name in BOUNDS] + \
    ["added_ttft_p50_us", "added_ttft_p99_us", "streams_sustained", "streams_sustained_fps",
     "idle_rss_mib", "steady_state_rss_mib", "peak_rss_mib", "recovered_rss_mib"]
CALIBRATION_BAND_PCT = 12.0


class Refused(Exception):
    pass


def now_stamp():
    return (datetime.now(timezone.utc) - timedelta(hours=3)).strftime("%Y-%m-%dT%H:%M:%S-03:00")


def read_bytes(path):
    """A snapshot's bytes; a .json.gz is read uncompressed, so its digest is the JSON's."""
    raw = Path(path).read_bytes()
    return gzip.decompress(raw) if str(path).endswith(".gz") else raw


def sha256(path):
    return hashlib.sha256(read_bytes(path)).hexdigest()


def cells(snapshot):
    """(ingress>egress, cell) for every cell the snapshot recorded."""
    for egress, upstream in ((snapshot.get("matrix") or {}).get("upstreams") or {}).items():
        for ingress, cell in ((upstream or {}).get("cells") or {}).items():
            yield f"{ingress}>{egress}", cell


def absence(cell, key):
    return ((cell.get("absences") or {}).get(key) or {}).get("reason")


def is_number(value):
    return isinstance(value, (int, float)) and not isinstance(value, bool)


def cell_order(key):
    ingress, egress = key.split(">")
    return DIALECTS.index(ingress), DIALECTS.index(egress)


def frontier_by_name(cell):
    readings = {r.get("p99_bound_us"): r for r in ((cell.get("perf") or {}).get("frontier") or [])}
    return {name: readings.get(bound) for bound, name in BOUNDS}


def validate(snapshot, instrument):
    """Every reason this snapshot cannot be published; empty when it passes."""
    errors = []
    name = snapshot.get("gateway") or "?"
    if not snapshot.get("gateway"):
        errors.append("the snapshot names no gateway")
    if not snapshot.get("build"):
        errors.append("the entrant version (build) is missing")
    elif snapshot.get("build") in instrument.get("excluded_builds", {}):
        errors.append(f"build {snapshot['build']} is excluded: {instrument['excluded_builds'][snapshot['build']]}")
    try:
        datetime.fromisoformat(str(snapshot.get("measured_at")).replace("Z", "+00:00"))
    except ValueError:
        errors.append(f"the run timestamp is missing or invalid: {snapshot.get('measured_at')!r}")
    rig = snapshot.get("rig") or {}
    health = rig.get("box_qualify") or {}
    if health.get("outcome") != "pass":
        errors.append(f"box health outcome is {health.get('outcome')!r}, not 'pass'")
    if not is_number(health.get("observed_rps")) or not is_number(health.get("baseline_rps")):
        errors.append("box health has no observed or baseline rate")
    engine = rig.get("engine") or {}
    if not str(engine.get("commit") or "").startswith(instrument["engine_commit"]):
        errors.append(f"engine commit {engine.get('commit')!r} is not the pinned {instrument['engine_commit']}")
    if engine.get("dirty") is not False:
        errors.append(f"engine tree dirty flag is {engine.get('dirty')!r}, not false")
    mock = rig.get("mock") or {}
    if mock.get("sha256") != instrument["mock_sha256"]:
        errors.append(f"mock sha256 {mock.get('sha256')!r} is not the expected {instrument['mock_sha256']}")
    if mock.get("origin") != instrument["mock_origin"]:
        errors.append(f"mock origin {mock.get('origin')!r} is not {instrument['mock_origin']!r}")
    seen = 0
    served = 0
    for key, cell in cells(snapshot):
        seen += 1
        state = cell.get("served")
        if state is not True:
            if not str(cell.get("reason") or cell.get("verdict_note") or "").strip():
                errors.append(f"{key}: not served ({state!r}) without an explicit reason")
            continue
        served += 1
        errors.extend(f"{key}: {e}" for e in validate_cell(key, cell))
    if seen != len(DIALECTS) ** 2:
        errors.append(f"the matrix has {seen} cells, not {len(DIALECTS) ** 2}")
    if served == 0:
        errors.append("no cell was served")
    return [f"{name}: {e}" for e in errors]


def validate_cell(key, cell):
    errors = []
    ingress, egress = key.split(">")
    perf, stream, memory = cell.get("perf") or {}, cell.get("stream") or {}, cell.get("memory") or {}
    if ingress != egress and perf.get("egress_reverified") is not True:
        errors.append(f"translation cell without egress_reverified=yes ({perf.get('egress_reverified')!r})")
    groups = [("perf", perf, PERF_FIELDS), ("memory", memory, MEMORY_FIELDS)]
    if stream.get("stream_served") is True:
        groups.append(("stream", stream, STREAM_FIELDS))
    elif not str(stream.get("stream_served") or "").strip():
        errors.append("streaming has no verdict")
    for group, values, fields in groups:
        for field in fields:
            value = values.get(field)
            if value is None:
                if not absence(cell, f"{group}.{field}"):
                    errors.append(f"{group}.{field} is null without a published absence reason")
                continue
            if field == "plateaued":
                if not isinstance(value, bool):
                    errors.append(f"memory.plateaued is {value!r}, not a boolean")
                continue
            if not is_number(value) or not math.isfinite(value):
                errors.append(f"{group}.{field} is not a finite number: {value!r}")
            elif value < 0 and field not in SIGNED:
                errors.append(f"{group}.{field} is negative: {value}")
    for phase in MEMORY_PHASES:
        if memory.get(phase) is None:
            errors.append(f"memory phase {phase} is missing")
    if not memory.get("rss_series") or not memory.get("idle_rss_series"):
        errors.append("memory samples (idle or load series) are missing")
    errors.extend(validate_frontier(cell))
    return errors


def validate_frontier(cell):
    """Each bound's reading must be the best clean window under that bound."""
    errors = []
    windows = (cell.get("perf") or {}).get("sweep_max_proxy") or []
    if not windows:
        return ["the throughput ladder has no windows"]
    for window in windows:
        for field in ("conc", "ok", "rps", "p99_us", "fail"):
            if not is_number(window.get(field)) and not (field == "p99_us" and window.get(field) is None):
                errors.append(f"ladder window has an invalid {field}: {window.get(field)!r}")
                return errors
    for bound, name in BOUNDS:
        reading = frontier_by_name(cell)[name]
        if reading is None:
            errors.append(f"frontier {name}: no reading")
            continue
        clean = [w for w in windows if w["ok"] > 0 and w["fail"] == 0 and w["p99_us"] is not None and (bound is None or w["p99_us"] < bound)]
        if reading.get("rps") is None:
            if clean:
                errors.append(f"frontier {name}: absent, but {len(clean)} clean window(s) qualify under the bound")
            if not absence(cell, f"perf.frontier.{name}.rps"):
                errors.append(f"frontier {name}: absent without a published reason")
            continue
        if bound is not None and not reading.get("p99_us", math.inf) < bound:
            errors.append(f"frontier {name}: reading p99 {reading.get('p99_us')} us is not under the bound")
        match = [w for w in windows if w["conc"] == reading.get("concurrency") and w["rps"] == reading.get("rps") and w["p99_us"] == reading.get("p99_us")]
        if not match:
            errors.append(f"frontier {name}: no ladder window has {reading.get('rps')} rps at c={reading.get('concurrency')}")
        elif all(w["fail"] != 0 for w in match):
            errors.append(f"frontier {name}: the window behind {reading.get('rps')} rps had failures")
        best = max(w["rps"] for w in clean) if clean else None
        if best != reading.get("rps"):
            errors.append(f"frontier {name}: reading {reading.get('rps')} rps is not the best clean window ({best})")
    return errors


def extract_cell(cell):
    """The published metrics of one served cell; absent values keep their reason."""
    perf, stream, memory = cell.get("perf") or {}, cell.get("stream") or {}, cell.get("memory") or {}
    out = {"absent": {}}

    def take(group, values, field, key):
        value = values.get(field)
        out[key] = value
        if value is None:
            out["absent"][key] = absence(cell, f"{group}.{field}") or "not_measured"

    for field in PERF_FIELDS:
        take("perf", perf, field, field)
    out["egress_reverified"] = perf.get("egress_reverified")
    out["frontier"] = {}
    for name, reading in frontier_by_name(cell).items():
        if reading and reading.get("rps") is not None:
            out["frontier"][name] = {"rps": reading["rps"], "concurrency": reading["concurrency"],
                                     "p99_us": reading["p99_us"], "lower_bound": bool(reading.get("lower_bound"))}
        else:
            out["frontier"][name] = {"absent": absence(cell, f"perf.frontier.{name}.rps") or "not_measured"}
    state = stream.get("stream_served")
    out["stream_state"] = "measured" if state is True else str(state)
    for field in STREAM_FIELDS:
        if state is True:
            take("stream", stream, field, field)
        else:
            out[field] = None
            out["absent"][field] = str(state)
    for field in MEMORY_FIELDS:
        take("memory", memory, field, field)
    if not out["absent"]:
        del out["absent"]
    return out


def matrix_of(snapshot):
    out = {}
    for key, cell in cells(snapshot):
        state = cell.get("served")
        if state is True:
            out[key] = {"state": "served"}
        elif state == "not_configurable":
            out[key] = {"state": "not_declared"}
        elif state == "untestable":
            out[key] = {"state": "untestable", "reason": cell.get("reason") or ""}
        else:
            out[key] = {"state": "not_served", "reason": f"{state}: {cell.get('reason') or ''}".strip()}
    return out


def declared_on_board(definition):
    if not definition:
        return None
    bits = definition.get("matrix") or []
    return {"cells": sum(row.count("1") for row in bits), "untestable": len(definition.get("untestable") or [])}


def flat_for_calibration(cell):
    d = extract_cell(cell)
    flat = {k: d.get(k) for k in CALIBRATED if not k.startswith("frontier_")}
    for _, name in BOUNDS:
        flat[f"frontier_{name}_rps"] = d["frontier"][name].get("rps")
    return flat


def calibration(snapshot_cells, board):
    board_cells = dict(cells(board))
    compared, outliers, worst = 0, [], 0.0
    for key, cell in snapshot_cells:
        if key not in board_cells or board_cells[key].get("served") is not True:
            continue
        ours, theirs = flat_for_calibration(cell), flat_for_calibration(board_cells[key])
        for metric in CALIBRATED:
            a, b = ours.get(metric), theirs.get(metric)
            if not is_number(a) or not is_number(b) or not b:
                continue
            compared += 1
            pct = (a - b) / b * 100
            worst = max(worst, abs(pct))
            if abs(pct) > CALIBRATION_BAND_PCT:
                outliers.append({"cell": key, "metric": metric, "board": b, "ours": a, "delta_pct": round(pct, 1)})
    return {
        "board_snapshot": None,
        "board_measured_at": board.get("measured_at"),
        "band_pct": CALIBRATION_BAND_PCT,
        "compared": compared,
        "within_band": compared - len(outliers),
        "outliers": outliers,
    }


AUDIT_BLOCK = re.compile(r"^\$ (?P<cmd>.+?)\n(?P<out>.*?)(?=^\$ |^# |\Z)", re.M | re.S)


def teardown(path, measured_at, box=None):
    """Read a teardown audit and refuse one that shows the box left running.

    Without `box`, the whole account must be empty. With it (an audit taken
    while a later box of the campaign runs), the entrant's own instance must
    be gone, and every volume left must be attached to a running instance:
    a detached volume is an orphan."""
    text = Path(path).read_text(encoding="utf-8")
    blocks = [(m.group("cmd"), m.group("out").strip()) for m in AUDIT_BLOCK.finditer(text)]
    if not blocks:
        raise Refused(f"teardown audit {path}: no command output found")

    def output(pattern):
        for cmd, out in blocks:
            if re.search(pattern, cmd):
                return out
        return None

    alive = output(r"describe-instances --filters Name=instance-state-name,Values=pending,running")
    volumes = output(r"describe-volumes --query")
    if alive is None or volumes is None:
        raise Refused(f"teardown audit {path}: lacks the account-wide instance and volume listings")
    running = [] if alive == "<empty>" else [line.split()[0] for line in alive.splitlines() if line.strip()]
    if box is None and running:
        raise Refused(f"teardown audit {path}: instances still alive: {alive}")
    if box is not None and box in running:
        raise Refused(f"teardown audit {path}: the box {box} is still alive")
    stray = [line for line in volumes.splitlines() if line.strip() and line != "<empty>" and (not running or "in-use" not in line.split())]
    if stray:
        raise Refused(f"teardown audit {path}: volumes left without a running instance: {stray}")
    audited = datetime.fromtimestamp(Path(path).stat().st_mtime, timezone.utc)
    started = datetime.fromisoformat(measured_at.replace("Z", "+00:00"))
    if audited <= started:
        raise Refused(f"teardown audit {path}: written at {audited.isoformat()}, before the run started")
    return {
        "file": Path(path).name,
        "sha256": sha256(path),
        "audited_at": audited.strftime("%Y-%m-%dT%H:%M:%SZ"),
        "result": "no instance or volume left in the account" if not running
        else f"box {box} gone; {len(running)} later campaign box(es) still running at audit time",
    }


def version_of(snapshot):
    """An image tag after ":"; a native build named "<gateway>-<commit>"; or, for a definition
    split into slices named "<build>-<slice>", the commit at the end of the build."""
    build, gateway = snapshot["build"], snapshot["gateway"]
    if ":" in build:
        return build.rsplit(":", 1)[-1]
    if gateway.startswith(build + "-"):
        return build.rsplit("-", 1)[-1]
    return build.removeprefix(gateway + "-")


def build_entrant(paths, args, instrument):
    snapshots = []
    errors = []
    for path in paths:
        snapshot = json.loads(Path(path).read_text(encoding="utf-8"))
        errors.extend(validate(snapshot, instrument))
        snapshots.append((path, snapshot))
    if errors:
        raise Refused("\n".join(errors))
    first = snapshots[0][1]
    builds = {s.get("build") for _, s in snapshots}
    if len(builds) != 1:
        raise Refused(f"the snapshots are of different builds: {sorted(builds)}")
    definition = json.loads(Path(args.definition).read_text(encoding="utf-8")) if args.definition else None
    matrix, measured, sources = {}, {}, []
    for path, snapshot in snapshots:
        for key, state in matrix_of(snapshot).items():
            if state["state"] == "served" and matrix.get(key, {}).get("state") == "served":
                raise Refused(f"{key} is served in more than one snapshot")
            if key not in matrix or state["state"] == "served":
                matrix[key] = state
        for key, cell in cells(snapshot):
            if cell.get("served") is True:
                measured[key] = extract_cell(cell)
        rig = snapshot["rig"]
        health = rig["box_qualify"]
        sources.append({
            "file": Path(path).name,
            "sha256": sha256(path),
            "measured_at": snapshot["measured_at"],
            "box_health": {"outcome": health["outcome"], "observed_rps": health["observed_rps"],
                           "baseline_rps": health["baseline_rps"], "drift_pct": health.get("drift_pct")},
        })
    run_declared = sum(1 for s in matrix.values() if s["state"] != "not_declared")
    board = declared_on_board(definition)
    entrant = {
        "id": args.id or first["gateway"],
        "display": args.display or (definition or {}).get("display") or first["gateway"],
        "language": (definition or {}).get("lang"),
        "version": version_of(first),
        "build": first["build"],
        "status": "measured",
        "ours": bool(args.ours),
        "measured_at": min(s["measured_at"] for s in sources),
        "declared": {"board_cells": board["cells"] if board else None,
                     "board_untestable": board["untestable"] if board else None,
                     "run_cells": run_declared},
        "sources": sources,
        "matrix": dict(sorted(matrix.items(), key=lambda kv: cell_order(kv[0]))),
        "cells": dict(sorted(measured.items(), key=lambda kv: cell_order(kv[0]))),
        "calibration": None,
        "teardown": None,
    }
    if args.scope_note:
        entrant["scope_note"] = args.scope_note
    if args.note:
        entrant["notes"] = args.note
    if args.calibrate:
        board_snapshot = json.loads(Path(args.calibrate).read_text(encoding="utf-8"))
        if board_snapshot.get("build") != first["build"]:
            raise Refused(f"calibration snapshot is of {board_snapshot.get('build')!r}, not {first['build']!r}")
        if not str(((board_snapshot.get("rig") or {}).get("engine") or {}).get("commit") or "").startswith(instrument["engine_commit"]):
            raise Refused("calibration snapshot was not measured by the pinned engine commit")
        merged = [kv for _, s in snapshots for kv in cells(s) if kv[1].get("served") is True]
        result = calibration(merged, board_snapshot)
        result["board_snapshot"] = Path(args.calibrate).name
        if args.calibration_note:
            result["note"] = args.calibration_note
        entrant["calibration"] = result
    if args.teardown:
        entrant["teardown"] = teardown(args.teardown, entrant["measured_at"], args.box)
    return entrant


def build_rerun(paths, campaign_path, teardown_path, instrument):
    """The "rerun" block: two builds of this gateway, every cell once per build, same boxes."""
    campaign = json.loads(Path(campaign_path).read_text(encoding="utf-8"))
    versions = [b["version"] for b in campaign["builds"]]
    if len(versions) != 2 or len(set(versions)) != 2:
        raise Refused("the campaign must name exactly two different builds")
    boxes = {d: box for box in campaign["boxes"] for d in box["definitions"]}
    errors, sources, cells_by_key = [], [], {}
    for path in paths:
        snapshot = json.loads(read_bytes(path))
        errors.extend(validate(snapshot, instrument))
        gateway, build = snapshot.get("gateway"), str(snapshot.get("build") or "")
        version = build.rsplit("-", 1)[-1]
        if version not in versions:
            errors.append(f"{path}: build {build!r} is neither of the campaign's builds {versions}")
            continue
        box = boxes.get(gateway)
        if box is None:
            errors.append(f"{path}: definition {gateway!r} is on no box of the campaign")
            continue
        for key, cell in cells(snapshot):
            if cell.get("served") is not True:
                continue
            if key not in box["cells"]:
                errors.append(f"{path}: {key} is served but not one of box {box['name']}'s cells")
            pair = cells_by_key.setdefault(key, {})
            if version in pair:
                errors.append(f"{key} of build {version} is measured more than once")
            pair[version] = extract_cell(cell)
        health = snapshot["rig"]["box_qualify"]
        sources.append({"file": Path(path).name.removesuffix(".gz"), "sha256": sha256(path), "definition": gateway,
                        "version": version, "box": box["name"], "measured_at": snapshot["measured_at"],
                        "box_health": {"outcome": health["outcome"], "observed_rps": health["observed_rps"],
                                       "baseline_rps": health["baseline_rps"], "drift_pct": health.get("drift_pct")}})
    for box in campaign["boxes"]:
        for key in box["cells"]:
            missing = [v for v in versions if v not in cells_by_key.get(key, {})]
            if missing:
                errors.append(f"box {box['name']}: {key} was not measured for {', '.join(missing)}")
        got = [s["version"] for s in sorted((s for s in sources if s["box"] == box["name"]), key=lambda s: s["measured_at"])]
        if got != box["order"]:
            errors.append(f"box {box['name']}: builds ran in the order {got}, not the declared {box['order']}")
    if errors:
        raise Refused("\n".join(errors))
    started = min(s["measured_at"] for s in sources)
    rerun = dict(campaign)
    rerun["sources"] = sorted(sources, key=lambda s: (s["box"], s["measured_at"]))
    rerun["cells"] = dict(sorted(cells_by_key.items(), key=lambda kv: cell_order(kv[0])))
    rerun["teardown"] = teardown(teardown_path, started)
    return rerun


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("snapshots", nargs="+")
    parser.add_argument("--definition")
    parser.add_argument("--calibrate")
    parser.add_argument("--teardown")
    parser.add_argument("--box", help="the entrant's instance id, for an audit taken while a later box runs")
    parser.add_argument("--calibration-note", help="the known cause of a poor calibration, shown on the page")
    parser.add_argument("--note", action="append", help="a fact about this entrant's run, shown in the disclosure (repeatable)")
    parser.add_argument("--id")
    parser.add_argument("--display")
    parser.add_argument("--ours", action="store_true")
    parser.add_argument("--scope-note", help="why fewer cells than declared were measured")
    parser.add_argument("--data", default=str(DATA))
    parser.add_argument("--dry-run", action="store_true", help="validate only; write nothing")
    parser.add_argument("--rerun", metavar="CAMPAIGN", help="record the rerun block from this campaign description")
    args = parser.parse_args(argv)
    if args.calibration_note and not args.calibrate:
        parser.error("--calibration-note needs --calibrate")
    data_path = Path(args.data)
    data = json.loads(data_path.read_text(encoding="utf-8"))
    block = data
    if "instrument" not in block or "entrants" not in block:
        print(f"{data_path}: not a reproduction data file", file=sys.stderr)
        return 2
    if args.rerun:
        if not args.teardown:
            parser.error("--rerun needs --teardown")
        try:
            rerun = build_rerun(args.snapshots, args.rerun, args.teardown, block["instrument"])
        except Refused as refused:
            print("REFUSED, nothing written:\n" + str(refused), file=sys.stderr)
            return 1
        if args.dry_run:
            print(f"OK rerun: {len(rerun['cells'])} cell(s) x 2 builds pass every check (dry run, nothing written)")
            return 0
        reruns = block.pop("reruns", None)
        if reruns is None:
            reruns = [block["rerun"]] if block.get("rerun") else []
        block.pop("rerun", None)
        same = [i for i, r in enumerate(reruns) if r.get("id") == rerun.get("id")]
        if same:
            reruns[same[0]] = rerun
        else:
            reruns.insert(0, rerun)
        block["reruns"] = reruns
        block["updated_at"] = now_stamp()
        data_path.write_text(json.dumps(data, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
        print(f"recorded rerun: {len(rerun['cells'])} cell(s) x 2 builds from {len(rerun['sources'])} snapshot(s)")
        return 0
    try:
        entrant = build_entrant(args.snapshots, args, block["instrument"])
    except Refused as refused:
        print("REFUSED, nothing written:\n" + str(refused), file=sys.stderr)
        return 1
    entrants = block["entrants"]
    previous = next((i for i, e in enumerate(entrants) if e["id"] == entrant["id"]), None)
    if previous is not None:
        entrant["ours"] = entrant["ours"] or entrants[previous].get("ours", False)
        if entrant["teardown"] is None and entrants[previous].get("sources") == entrant["sources"]:
            entrant["teardown"] = entrants[previous].get("teardown")
        entrants[previous] = entrant
    else:
        entrants.append(entrant)
    served = sum(1 for s in entrant["matrix"].values() if s["state"] == "served")
    if args.dry_run:
        print(f"OK {entrant['id']} {entrant['build']}: {served} served cell(s) pass every check (dry run, nothing written)")
        return 0
    block["updated_at"] = now_stamp()
    data_path.write_text(json.dumps(data, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    print(f"recorded {entrant['id']} {entrant['build']}: {served} served cell(s) -> {data_path.relative_to(ROOT) if data_path.is_relative_to(ROOT) else data_path}")
    print("next: python3 scripts/render-performance.py && npm --prefix docs-site run build")
    return 0


def _self_test():
    import sys
    import unittest

    imp = sys.modules[__name__]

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

    suite = unittest.TestSuite([
        ValidateTest('test_box_health_must_pass'),
        ValidateTest('test_good_snapshot_passes'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    raise SystemExit(main())
