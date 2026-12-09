"""The rerun sections of docs/benchmarks/reproduction.md: two builds of this gateway measured
on the same boxes, one section per campaign (the first: the October build against 06a6477; the
second: 06a6477 against a later build).

The data is the "reruns" list of docs/benchmarks/reproduction.json, newest first, written only by
`scripts/import-bench-snapshot.py --rerun`, which audits every raw snapshot first. A campaign
names its own section title ("section"); the first campaign's block has none and keeps SECTION. The column
headers here are a contract with scripts/check-benchmark-site.py: "<metric> · <version>" holds a
build's value and "<metric> · Δ" the change from the first build to the second.
"""
import statistics

from benchmark_reproduction import BOUNDS, cell_label, fmt, frontier, table, utc

SECTION = "Our gateway: October build vs current build"
DELTA = "Δ"


def reruns_of(block):
    """The rerun campaigns of the data file, newest first (an older file has one "rerun")."""
    if block.get("reruns") is not None:
        return list(block["reruns"])
    return [block["rerun"]] if block.get("rerun") else []


def section_of(rerun):
    return rerun.get("section") or SECTION

# (column label, field, format, delta kind). Delta kinds: "pct" relative change, "abs" absolute
# difference (a slope that can cross zero), None no delta (a yes/no).
LATENCY = [("Added p50 (µs)", "added_latency_p50_us", "int", "pct"),
           ("Added p99 (µs)", "added_latency_p99_us", "int", "pct"),
           ("Gateway p99 at c=1 (µs)", "gateway_c1_p99_us", "int", "pct"),
           ("Direct p99 at c=1 (µs)", "direct_c1_p99_us", "int", "pct")]
COST = [("CPU per request (µs)", "cpu_us_per_request", "cpu", "pct"),
        ("Core utilisation", "cost_core_utilisation", "ratio", "pct"),
        ("Window rate (req/s)", "cost_window_rps", "int", "pct")]
STREAM = [("Added TTFT p50 (µs)", "added_ttft_p50_us", "int", "pct"),
          ("Added TTFT p99 (µs)", "added_ttft_p99_us", "int", "pct"),
          ("Streams sustained", "streams_sustained", "int", "pct")]
STREAM_RATE = [("Frames/s", "streams_sustained_fps", "int", "pct"),
               ("Headroom", "streams_sustained_headroom", "ratio", "pct"),
               ("Added gap p50 (µs)", "added_gap_p50_us", "int", "pct"),
               ("Added gap p99 (µs)", "added_gap_p99_us", "int", "pct")]
MEMORY = [("Idle (MiB)", "idle_rss_mib", "mib", "pct"),
          ("Steady (MiB)", "steady_state_rss_mib", "mib", "pct"),
          ("Peak (MiB)", "peak_rss_mib", "mib", "pct")]
MEMORY_AFTER = [("Post-load (MiB)", "recovered_rss_mib", "mib", "pct"),
                ("Growth (MiB/min)", "growth_rate_mib_per_min", "signed", "abs"),
                ("Plateaued", "plateaued", "bool", None)]
# Lower is better for everything here except the throughput and streaming capacity metrics.
HIGHER_IS_BETTER = {"cost_window_rps", "streams_sustained", "streams_sustained_fps", "streams_sustained_headroom"}


def delta(a, b, kind):
    """The change from a to b as the page shows it, and the number behind it (None if not computable)."""
    if kind is None:
        return None, None
    if not isinstance(a, (int, float)) or not isinstance(b, (int, float)) or isinstance(a, bool) or isinstance(b, bool):
        return "—", None
    if kind == "abs":
        return f"{b - a:+.2f}", b - a
    if a == 0:
        return "—", None
    pct = (b - a) / a * 100
    text = f"{pct:+.1f}%"
    return ("0.0%" if text in ("+0.0%", "-0.0%") else text), pct


def frontier_rps(cell, name):
    return ((cell.get("frontier") or {}).get(name) or {}).get("rps")


def paired(rerun, metrics, keys):
    a, b = rerun["builds"][0]["version"], rerun["builds"][1]["version"]
    columns = ["Cell"]
    for label, _, _, kind in metrics:
        columns += [f"{label} · {a}", f"{label} · {b}"] + ([f"{label} · {DELTA}"] if kind else [])
    rows = []
    for key in keys:
        ca, cb = rerun["cells"][key][a], rerun["cells"][key][b]
        row = [cell_label(key)]
        for _, field, form, kind in metrics:
            row += [fmt(ca, field, form), fmt(cb, field, form)]
            if kind:
                row.append(delta(ca.get(field), cb.get(field), kind)[0])
        rows.append(row)
    return table(columns, rows)


def paired_frontier(rerun, names, keys):
    a, b = rerun["builds"][0]["version"], rerun["builds"][1]["version"]
    labels = dict(BOUNDS)
    columns = ["Cell"]
    for name in names:
        columns += [f"{labels[name]} · {a}", f"{labels[name]} · {b}", f"{labels[name]} · {DELTA}"]
    rows = []
    for key in keys:
        ca, cb = rerun["cells"][key][a], rerun["cells"][key][b]
        row = [cell_label(key)]
        for name in names:
            row += [frontier(ca, name), frontier(cb, name), delta(frontier_rps(ca, name), frontier_rps(cb, name), "pct")[0]]
        rows.append(row)
    return table(columns, rows)


def headline_rows(rerun):
    """Per metric: how many cells changed which way, the median change, the best and worst cell."""
    a, b = rerun["builds"][0]["version"], rerun["builds"][1]["version"]
    metrics = [(label, field, kind) for label, field, _, kind in LATENCY[:2] + COST[:1] + STREAM[:3] + MEMORY[:2] if kind == "pct"]
    metrics += [(f"Frontier {dict(BOUNDS)[n]} (req/s)", f"frontier:{n}", "pct") for n in ("1ms", "none")]
    rows = []
    for label, field, kind in metrics:
        changes = []
        for key, pair in rerun["cells"].items():
            if field.startswith("frontier:"):
                va, vb = frontier_rps(pair[a], field[9:]), frontier_rps(pair[b], field[9:])
            else:
                va, vb = pair[a].get(field), pair[b].get(field)
            _, pct = delta(va, vb, kind)
            if pct is not None:
                changes.append((pct, key))
        if not changes:
            continue
        better = (lambda p: p > 0) if (field in HIGHER_IS_BETTER or field.startswith("frontier:")) else (lambda p: p < 0)
        ordered = sorted(changes, key=lambda c: c[0], reverse=field in HIGHER_IS_BETTER or field.startswith("frontier:"))
        best, worst = ordered[0], ordered[-1]
        rows.append([label, str(len(changes)), str(sum(1 for p, _ in changes if better(p) and abs(p) >= 5)),
                     str(sum(1 for p, _ in changes if abs(p) < 5)), str(sum(1 for p, _ in changes if not better(p) and abs(p) >= 5)),
                     f"{statistics.median(p for p, _ in changes):+.1f}%",
                     f"{cell_label(best[1])} ({best[0]:+.1f}%)", f"{cell_label(worst[1])} ({worst[0]:+.1f}%)"])
    return rows


def render_section(rerun):
    if not rerun:
        return []
    a, b = rerun["builds"][0], rerun["builds"][1]
    keys = list(rerun["cells"])
    streamed = [k for k in keys if any(rerun["cells"][k][v["version"]].get("stream_state") == "measured" for v in (a, b))]
    out = [f"## {section_of(rerun)}", ""]
    out += [p for para in rerun["summary"] for p in (para, "")]
    out += ["### Builds", ""]
    out += table(["Build", "Commit", "linux/arm64 binary sha256", "What it is"],
                 [[f'`{x["version"]}`', f'`{x["commit"]}`', f'`{x["sha256"]}`', x["description"]] for x in (a, b)])
    out += ["### Method", ""] + [p for para in rerun["method"] for p in (para, "")]
    out += ["### Boxes", ""]
    rows = []
    for box in rerun["boxes"]:
        healths = []
        for version in box["order"]:
            src = next(s for s in rerun["sources"] if s["box"] == box["name"] and s["version"] == version)
            h = src["box_health"]
            healths.append(f'{version}: {h["observed_rps"]:,.0f} req/s ({h["drift_pct"]:+.1f}%)')
        rows.append([box["name"], f'`{box["instance"]}`', box["zone"], ", ".join(cell_label(c) for c in box["cells"]),
                     " then ".join(f"`{v}`" for v in box["order"]), "; ".join(healths)])
    out += table(["Box", "Instance", "Zone", "Cells", "Order", "Box health before each build"], rows)
    # A later campaign may leave a subsection out (an empty list) when an earlier section already
    # explains it; its method text then says where.
    if rerun.get("postgres"):
        out += ["### PostgreSQL", ""] + [p for para in rerun["postgres"] for p in (para, "")]
    if rerun.get("streams_cap"):
        out += ["### The 1,024 sustained-streams ceiling", ""] + [p for para in rerun["streams_cap"] for p in (para, "")]
    out += ["### Headline", "",
            f'Per metric, across the cells that measured it in both builds: how many moved by 5% or more in the better or '
            f'worse direction, the median change from `{a["version"]}` to `{b["version"]}`, and the best and worst cell. '
            f'Every value is in the per-cell tables below.', ""]
    out += table(["Metric", "Cells", "Better (≥5%)", "Within 5%", "Worse (≥5%)", "Median change", "Best cell", "Worst cell"],
                 headline_rows(rerun))
    out += ["### Added latency, per cell", ""] + paired(rerun, LATENCY, keys)
    out += ["### CPU cost per request, per cell", ""] + paired(rerun, COST, keys)
    out += ["### Throughput frontier, per cell", ""]
    out += paired_frontier(rerun, ["1ms", "5ms", "10ms"], keys) + paired_frontier(rerun, ["50ms", "100ms", "none"], keys)
    out += ["### Streaming, per cell", "",
            "Only the cells the mock can stream (OpenAI and Anthropic upstreams, OpenAI and Anthropic clients).", ""]
    out += paired(rerun, STREAM, streamed) + paired(rerun, STREAM_RATE, streamed)
    out += ["### Memory, per cell", ""] + paired(rerun, MEMORY, keys) + paired(rerun, MEMORY_AFTER, keys)
    out += ["### Cost and teardown", ""] + [p for para in rerun["cost"] for p in (para, "")]
    t = rerun.get("teardown")
    if t:
        out += [f'Teardown audited {utc(t["audited_at"])}: {t["result"]} (`{t["file"]}`, sha256 `{t["sha256"]}`).', ""]
    out += ["### Snapshots of this run", "",
            "Raw harness snapshots, versioned gzipped in the maintainers' benchmark kit with the definitions, the harness "
            "patch and the Terraform that ran them. The digest is of the uncompressed JSON.", ""]
    rows = [[s["box"], f'`{s["version"]}`', f'`{s["file"]}`', f'`{s["sha256"][:12]}`', utc(s["measured_at"])] for s in rerun["sources"]]
    out += table(["Box", "Build", "Snapshot", "sha256", "Run (UTC)"], rows)
    out += ["Full digests, in `sha256sum -c` format:", "", "```text"] + [f'{s["sha256"]}  {s["file"]}' for s in rerun["sources"]] + ["```", ""]
    return out


def render_sections(block):
    return [line for rerun in reruns_of(block) for line in render_section(rerun)]
