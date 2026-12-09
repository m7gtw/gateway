"""Render docs/benchmarks/reproduction.md from docs/benchmarks/reproduction.json.

Imported by scripts/render-performance.py. The page is plain Markdown so it
reads the same on GitHub, in llms-full.txt and on the site; each chart is a
placeholder (<div data-bench-chart="...">) that the documentation site fills
from the same JSON at build time (docs-site/src/bench-charts.mjs). Every
chart has the table right under it, so no number lives only in a chart.

The column headers here are a contract with scripts/check-benchmark-site.py,
which reads the built HTML and compares each number with the raw snapshots.
"""
import re


DIALECTS = ["openai", "openai-responses", "anthropic", "gemini", "cohere", "bedrock"]
BOUNDS = [("1ms", "1 ms"), ("5ms", "5 ms"), ("10ms", "10 ms"), ("50ms", "50 ms"), ("100ms", "100 ms"), ("none", "Unbounded")]
ABSENT = {
    "below_resolution": "below resolution",
    "not_measured": "not measured",
    "untestable": "untestable",
    "harness_error": "harness error",
    "search_exhausted": "search exhausted",
    "pending": "pending",
}


def absent(reason):
    return ABSENT.get(reason, str(reason).replace("_", " "))


def cell_label(key):
    ingress, egress = key.split(">")
    return f"{ingress} → {egress}"


def measured(entrants):
    return [e for e in entrants if e.get("status") == "measured"]


def headline(entrant, preferred):
    """The cell the summary charts read: the board's rule (openai>openai, else
    the served diagonal with the lowest added p99)."""
    cells = entrant.get("cells") or {}
    if preferred in cells:
        return preferred
    diagonals = [k for k in cells if k.split(">")[0] == k.split(">")[1]]
    pool = diagonals or list(cells)
    if not pool:
        return None
    return min(pool, key=lambda k: (cells[k].get("added_latency_p99_us") is None, cells[k].get("added_latency_p99_us") or 0))


def fmt(cell, key, kind):
    """One metric as the page shows it; an absent value shows its reason."""
    value = cell.get(key)
    if value is None:
        return absent((cell.get("absent") or {}).get(key, "not_measured"))
    if kind == "int":
        return f"{value:,.0f}"
    if kind == "cpu":
        return f"{value:,.1f}" if value < 1000 else f"{value:,.0f}"
    if kind == "mib":
        return f"{value:,.1f}"
    if kind == "ratio":
        return f"{value:.2f}"
    if kind == "signed":
        return f"{value:+.2f}"
    if kind == "bool":
        return "yes" if value else "no"
    raise ValueError(kind)


def frontier(cell, name):
    reading = (cell.get("frontier") or {}).get(name) or {"absent": "not_measured"}
    if "absent" in reading:
        return absent(reading["absent"])
    text = f'{reading["rps"]:,.0f} @ c={reading["concurrency"]}'
    return text + " (lower bound)" if reading.get("lower_bound") else text


def table(columns, rows):
    out = ["| " + " | ".join(columns) + " |", "|" + "---|" * len(columns)]
    out += ["| " + " | ".join(str(v) for v in row) + " |" for row in rows]
    return out + [""]


def name_of(entrant):
    return f'**{entrant["display"]}** (this product)' if entrant.get("ours") else entrant["display"]


def utc(stamp):
    return stamp.replace("T", " ").replace("Z", " UTC") if stamp else "pending"


def chart(kind):
    return [f'<div data-bench-chart="{kind}"></div>', ""]


def headline_rows(block, columns):
    """Rows of a summary table: one per entrant, at its headline cell."""
    rows = []
    for entrant in block["entrants"]:
        key = headline(entrant, block["headline_cell"])
        if entrant.get("status") != "measured" or key is None:
            rows.append([name_of(entrant), "—"] + ["pending"] * len(columns))
            continue
        cell = entrant["cells"][key]
        rows.append([name_of(entrant), cell_label(key)] + [render(cell) for render in columns.values()])
    return rows


def declared_text(entrant):
    board = (entrant.get("declared") or {}).get("board_cells")
    untestable = (entrant.get("declared") or {}).get("board_untestable") or 0
    if board is None:
        return "—"
    return f"{board} (+{untestable} untestable)" if untestable else str(board)


def served_count(entrant, state="served"):
    return sum(1 for s in (entrant.get("matrix") or {}).values() if s["state"] == state)


def drift_range(entrants):
    drifts = [s["box_health"]["drift_pct"] for e in measured(entrants) for s in e["sources"]]
    return min(drifts), max(drifts)


def anchor(heading):
    """The id the site gives a heading (github-slugger: lowercase, punctuation dropped, spaces to hyphens)."""
    return re.sub(r"[^\w\- ]", "", heading.lower()).replace(" ", "-")


def paragraphs(text):
    """A recorded note as page blocks: blank lines in the note separate its paragraphs or lists."""
    return [p.strip() for p in text.split("\n\n") if p.strip()]


def disclosure(block):
    """The run's caveats, first as one warning, then as tables and short lists, so a phone reads them."""
    inst, method = block["instrument"], block["method"]
    entrants = measured(block["entrants"])
    low, high = drift_range(entrants) if entrants else (0, 0)
    lines = [
        ":::caution[Read this first]",
        f'This is a **private reproduction** of the [{method["name"]}]({method["url"]}), run by us. '
        "It is **not** their published board, and they did not review it.",
        ":::",
        "",
        "## How this run was made",
        "",
    ]
    rows = [
        ["Date", method["date"]],
        ["Hardware", f'{inst["instance"]}, in {inst["zone"]}, one fresh box per gateway'],
        ["Cores", "; ".join(f"{role} on cores {cpus}" for role, cpus in inst["cores"].items())],
        ["Cost", f'about US${block["campaign"]["cost_usd"]:.2f} for about {block["campaign"]["box_hours"]:g} box-hours'],
        ["Measuring engine", f'pinned at `{inst["engine_commit"]}`, the same commit the board uses'],
        ["Mock upstream", "built locally from that same source with a different toolchain, so its digest "
                          f'(sha256 `{inst["mock_sha256"][:8]}…`) is not the board\'s (`{inst["board_mock_sha256_prefix"][:8]}…`)'],
        ["Box image", inst["environment"]],
    ]
    lines += table(["Fact", "This run"], rows)
    lines += [
        f"**Box health.** Before each run, the harness measures the mock directly. Our boxes read {-high:.1f}–{-low:.1f}% "
        f'below the board\'s baseline, so absolute numbers near the rig\'s limit (over ~{inst["rig_limit_rps"] // 1000}k req/s) '
        "read about 10% low. Comparisons inside this run share one instrument.",
        "",
    ]
    calibrated = [e for e in entrants if e.get("calibration")]
    if calibrated:
        lines += ["### Calibration", "",
                  "Each entrant was compared with the board's own snapshot of the same version. Every metric outside the band "
                  "is listed under [Calibration against the board](#calibration-against-the-board), with the known cause where "
                  "one is recorded.", ""]
        rows = []
        for e in calibrated:
            c = e["calibration"]
            cause = f'[recorded](#{anchor(e["display"])})' if c.get("note") else "—"
            rows.append([e["display"], f'{c["within_band"]} of {c["compared"]} within ±{c["band_pct"]:g}%', cause])
        lines += table(["Gateway", "Per-cell metrics", "Known cause"], rows)
    noted = [e for e in entrants if e.get("notes")]
    if noted:
        lines += ["### About this gateway's rows", ""]
        for e in noted:
            lines += [f'**{e["display"]}**', ""] + [f"- {note}" for note in e["notes"]] + [""]
    rows = []
    for e in block["entrants"]:
        board, run = (e.get("declared") or {}).get("board_cells"), (e.get("declared") or {}).get("run_cells")
        if e.get("status") != "measured":
            rows.append([e["display"], f"{run} cells, measurement pending"])
        elif board is None:
            rows.append([e["display"], f"every cell it serves, {served_count(e)} cells"])
        elif run is not None and run < board + ((e.get("declared") or {}).get("board_untestable") or 0):
            note = f' ({e["scope_note"]})' if e.get("scope_note") else ""
            rows.append([e["display"], f"{served_count(e)} of {board} declared cells{note}"])
        else:
            rows.append([e["display"], f"its full declared matrix, {declared_text(e)} cells"])
    lines += ["### Scope", "", "Each entrant is measured on the cells it declares; undeclared cells are never probed.", ""]
    lines += table(["Gateway", "Cells measured"], rows)
    return lines


def entrants_table(block):
    rows = []
    for e in block["entrants"]:
        if e.get("status") != "measured":
            rows.append([name_of(e), "—", declared_text(e), "pending", "pending", "pending"])
            continue
        health = "; ".join(f'{s["box_health"]["observed_rps"]:,.0f} req/s ({s["box_health"]["drift_pct"]:+.1f}%)' for s in e["sources"])
        rows.append([name_of(e), f'`{e["version"]}`', declared_text(e), served_count(e), utc(e["measured_at"]), health])
    return table(["Gateway", "Version", "Cells declared on the board", "Cells measured", "Run (UTC)", "Box health"], rows)


def matrix_table(block):
    rows = []
    for e in block["entrants"]:
        if e.get("status") != "measured":
            rows.append([name_of(e), "pending", "pending", "pending"])
            continue
        served = [cell_label(k) for k, s in e["matrix"].items() if s["state"] == "served"]
        untestable = [cell_label(k) for k, s in e["matrix"].items() if s["state"] == "untestable"]
        rows.append([name_of(e), f"{len(served)}: " + ", ".join(served), ", ".join(untestable) or "—", served_count(e, "not_declared")])
    return table(["Gateway", "Served cells", "Untestable", "Not declared"], rows)


LATENCY = {
    "Added p50 (µs)": lambda c: fmt(c, "added_latency_p50_us", "int"),
    "Added p99 (µs)": lambda c: fmt(c, "added_latency_p99_us", "int"),
    "Gateway p99 at c=1 (µs)": lambda c: fmt(c, "gateway_c1_p99_us", "int"),
    "Direct p99 at c=1 (µs)": lambda c: fmt(c, "direct_c1_p99_us", "int"),
}
COST = {
    "CPU per request (µs)": lambda c: fmt(c, "cpu_us_per_request", "cpu"),
    "Core utilisation": lambda c: fmt(c, "cost_core_utilisation", "ratio"),
    "Window rate (req/s)": lambda c: fmt(c, "cost_window_rps", "int"),
}
FRONTIER = {label: (lambda c, n=name: frontier(c, n)) for name, label in BOUNDS}
STREAMING = {
    "Added TTFT p50 (µs)": lambda c: fmt(c, "added_ttft_p50_us", "int"),
    "Added TTFT p99 (µs)": lambda c: fmt(c, "added_ttft_p99_us", "int"),
    "Streams sustained": lambda c: fmt(c, "streams_sustained", "int"),
    "Frames/s": lambda c: fmt(c, "streams_sustained_fps", "int"),
    "Headroom": lambda c: fmt(c, "streams_sustained_headroom", "ratio"),
}
STREAM_GAP = {
    "Added gap p50 (µs)": lambda c: fmt(c, "added_gap_p50_us", "int"),
    "Added gap p99 (µs)": lambda c: fmt(c, "added_gap_p99_us", "int"),
}
MEMORY = {
    "Idle (MiB)": lambda c: fmt(c, "idle_rss_mib", "mib"),
    "Steady (MiB)": lambda c: fmt(c, "steady_state_rss_mib", "mib"),
    "Peak (MiB)": lambda c: fmt(c, "peak_rss_mib", "mib"),
    "Post-load (MiB)": lambda c: fmt(c, "recovered_rss_mib", "mib"),
    "Growth (MiB/min)": lambda c: fmt(c, "growth_rate_mib_per_min", "signed"),
    "Plateaued": lambda c: fmt(c, "plateaued", "bool"),
}


def summary(block, columns):
    return table(["Gateway", "Cell"] + list(columns), headline_rows(block, columns))


def per_gateway(block):
    out = ["## Full results per gateway", "",
           "Every served cell of every entrant. Translation cells (the client and the upstream speak different dialects) "
           "are published only when the harness proved the upstream request had the right shape.", ""]
    for e in measured(block["entrants"]):
        out += [f'### {e["display"]} `{e["version"]}`', ""]
        keys = list(e["cells"])
        def rows(columns):
            return [[cell_label(k)] + [render(e["cells"][k]) for render in columns.values()] for k in keys]
        xlate = {"Translation verified": lambda c: "yes" if c.get("egress_reverified") is True else "same dialect"}
        out += table(["Cell"] + list(xlate) + list(LATENCY) + list(COST), rows({**xlate, **LATENCY, **COST}))
        out += table(["Cell"] + list(FRONTIER), rows(FRONTIER))
        out += table(["Cell"] + list(STREAMING) + list(STREAM_GAP), rows({**STREAMING, **STREAM_GAP}))
        out += table(["Cell"] + list(MEMORY), rows(MEMORY))
    return out


METRIC_NAMES = {
    "added_latency_p50_us": "added latency p50 (µs)",
    "added_latency_p99_us": "added latency p99 (µs)",
    "cpu_us_per_request": "CPU per request (µs)",
    "added_ttft_p50_us": "added TTFT p50 (µs)",
    "added_ttft_p99_us": "added TTFT p99 (µs)",
    "streams_sustained": "streams sustained",
    "streams_sustained_fps": "frames/s",
    "idle_rss_mib": "idle memory (MiB)",
    "steady_state_rss_mib": "steady memory (MiB)",
    "peak_rss_mib": "peak memory (MiB)",
    "recovered_rss_mib": "post-load memory (MiB)",
}
for _name, _label in BOUNDS:
    METRIC_NAMES[f"frontier_{_name}_rps"] = "unbounded frontier (req/s)" if _name == "none" else f"frontier at {_label} (req/s)"


def number(value):
    return f"{value:,.0f}" if abs(value) >= 100 or float(value).is_integer() else f"{value:,.2f}"


def calibration_section(block):
    entrants = [e for e in measured(block["entrants"]) if e.get("calibration")]
    out = ["## Calibration against the board", "",
           "For each entrant, the same cells and metrics were compared with the board's own published snapshot of the same "
           "version, measured by the same engine commit. The comparison checks the instrument, not the gateways: "
           "a systematic offset means our boxes or our mock build read differently. Small absolute values (tens of "
           "microseconds of added time to first token) move by large percentages between runs.", ""]
    if not entrants:
        return out + ["No entrant has been calibrated yet.", ""]
    for e in entrants:
        c = e["calibration"]
        out += [f'### {e["display"]}', "",
                f'{c["within_band"]} of {c["compared"]} per-cell metrics are within ±{c["band_pct"]:g}% of the board snapshot '
                f'`{c["board_snapshot"]}` (measured {utc(c["board_measured_at"])}).', ""]
        if c.get("note"):
            note = paragraphs(c["note"])
            out += [f"**Known cause.** {note[0]}", ""] + [p for para in note[1:] for p in (para, "")]
        if c["outliers"]:
            rows = [[cell_label(o["cell"]), METRIC_NAMES.get(o["metric"], o["metric"]), number(o["board"]), number(o["ours"]),
                     f'{o["delta_pct"]:+.1f}%'] for o in c["outliers"]]
            out += table(["Cell", "Metric", "Board", "This run", "Difference"], rows)
    return out


def audit_section(block):
    rows, sums = [], []
    for e in block["entrants"]:
        if e.get("status") != "measured":
            rows.append([name_of(e), "pending", "pending", "pending", "pending"])
            continue
        teardown = e.get("teardown")
        down = (f'audited {utc(teardown["audited_at"])}: {teardown["result"]} (`{teardown["file"]}`, sha256 `{teardown["sha256"][:12]}`)'
                if teardown else "no teardown audit on file yet")
        for s in e["sources"]:
            rows.append([name_of(e), f'`{s["file"]}`', f'`{s["sha256"][:12]}`', utc(s["measured_at"]), down])
            sums.append(f'{s["sha256"]}  {s["file"]}')
    out = ["## Audit trail", "",
           "Each entrant was admitted to this page only after `scripts/import-bench-snapshot.py` checked its raw snapshot:", "",
           "- box health `pass`;",
           "- the pinned engine commit with a clean tree;",
           "- the expected mock digest;",
           "- every declared cell served, or not served with a reason;",
           "- translation cells verified upstream;",
           "- no null, non-finite or impossible negative metric without a published reason;",
           "- each throughput reading backed by a failure-free window under its bound;",
           "- all memory phases present.", "",
           "After the site is built, `scripts/check-benchmark-site.py` compares every number in these tables with the raw snapshots.", ""]
    out += table(["Gateway", "Snapshot", "sha256", "Run (UTC)", "Box teardown"], rows)
    if sums:
        out += ["Full digests, in `sha256sum -c` format:", "", "```text"] + sums + ["```", ""]
    return out


def render_page(block):
    inst = block["instrument"]
    out = [
        "# Gateway benchmark reproduction",
        "",
        "Per-cell results of other AI gateways and of this one, from a private run of a public, open-source gateway "
        "benchmark. It measures pure per-request proxy overhead, in microseconds.",
        "",
        "- **How:** each gateway on its own box, pinned to the same four cores, against an instant mock upstream.",
        "- **Source:** this page is generated from [`reproduction.json`](reproduction.json) by `scripts/render-performance.py`.",
        "- **Realistic upstream and persistence:** see [Same-machine comparison](same-machine.md), a comparison on one machine.",
        "",
    ]
    out += disclosure(block)
    # Imported here: benchmark_rerun builds on this module's formatters.
    from benchmark_rerun import render_sections
    out += render_sections(block)
    out += ["## Entrants", ""] + entrants_table(block)
    out += ["## Served cells", "",
            "The harness measures six client dialects (rows) against six upstream dialects (columns). A cell is measured only "
            "when the entrant declares it; the mock cannot stream Gemini, Cohere or Bedrock, so those cells are measured "
            "without streaming.", ""]
    out += chart("matrix") + matrix_table(block)
    out += ["## Added latency", "",
            f'What the gateway adds at concurrency 1, on each entrant\'s headline cell ({cell_label(block["headline_cell"])} '
            "where served): the gateway's percentile minus the same request sent directly to the mock. Lower is better.", ""]
    out += chart("latency") + summary(block, LATENCY)
    out += ["## CPU cost per request", "",
            "Gateway CPU time (user plus system, across its process tree) over one 6-second window at concurrency 8, divided by "
            "the requests served. Lower is better.", ""]
    out += chart("cpu") + summary(block, COST)
    out += ["## Throughput frontier", "",
            "The most requests per second the cell carried in a 6-second window with no failures and a p99 under each bound, "
            "climbing a doubling concurrency ladder. A bound with no qualifying window reads *below resolution*. Higher is better.", ""]
    out += chart("frontier") + summary(block, FRONTIER)
    out += ["## Streaming", "",
            "Added time to first token at concurrency 1, and the most concurrent streams the cell carried with every frame "
            "delivered and no stall. Headroom is the frame rate held divided by the mock's paced ceiling. The benchmark's "
            "authors note that streams sustained varies by up to 2.1× between runs.", ""]
    out += chart("ttft") + chart("streams") + summary(block, STREAMING)
    out += ["## Memory", "",
            "Resident memory of the gateway's process tree: idle for 60 s after a cold start, then 300 s of load at "
            "concurrency 32, then 60 s with the load removed. Growth is the slope over the last 60 s of load. Lower is better.", ""]
    out += chart("memory") + summary(block, MEMORY)
    out += per_gateway(block)
    out += calibration_section(block)
    out += audit_section(block)
    out += ["## How to add an entrant", "",
            "Validate the snapshot and record it; the script refuses a snapshot that fails any check and writes nothing:", "",
            "```sh",
            "python3 scripts/import-bench-snapshot.py <result_<entrant>_<time>.json> \\",
            "  --definition <harness>/gateways/<entrant>/definition.json \\",
            "  --calibrate <harness>/results/snapshots/<board snapshot>.json \\",
            "  --teardown <teardown audit>.txt",
            "python3 scripts/render-performance.py",
            "npm --prefix docs-site run build",
            "python3 scripts/check-benchmark-site.py --snapshots <directory with the snapshots>",
            "```",
            "",
            "The options:",
            "",
            "- `--ours` marks our own gateway.",
            "- `--calibrate` and `--teardown` are optional; without them the page says the entrant is not calibrated or its "
            "teardown is not audited yet.",
            "- `--box <instance id>` goes with an audit taken while a later box of the campaign still runs: the entrant's own "
            "instance must be gone and no volume left detached.",
            "- `--calibration-note` records a known cause of a poor calibration, and `--note` (repeatable) a fact about the run; "
            "both are shown on this page. A blank line in `--calibration-note` starts a new paragraph.",
            "",
            ]
    return "\n".join(out)
