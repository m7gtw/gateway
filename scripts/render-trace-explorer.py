#!/usr/bin/env python3
"""Generate the tables of the explorer's performance pages from their JSON.

docs/performance/trace-explorer.json holds the recorded runs of the trace
explorer's read probe, docs/performance/query-language.json those of the
query language's and docs/performance/topics.json those of Topics: the same
traces written to each span engine and every read timed 20 times.
docs/performance/prompt-traffic.json holds the prompt traffic reads without
and with their indexes, and docs/performance/sessions-and-users.json the
session and end user lists: PostgreSQL before and with the end user rollup,
and the analytics store; docs/performance/otlp-ingest.json the OTLP ingest
load runs. A page's prose is written by hand; the tables between the "generated" markers come from its JSON and are
never edited by hand. --check fails when a page is out of date.
"""
import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
PAGES = ["trace-explorer", "query-language", "topics", "prompt-traffic", "sessions-and-users", "otlp-ingest"]
END = "<!-- end of generated tables -->"
ENGINES = [("database", "PostgreSQL"), ("analytics_store", "the analytics store")]


def ms(v):
    return f"{v:,.1f}" if v < 100 else f"{round(v):,}"


def tables(data):
    out = []
    sizes = sorted({run["traces"] for run in data["runs"]})
    for size in sizes:
        runs = {run["engine"]: run for run in data["runs"] if run["traces"] == size}
        if len(runs) != len(ENGINES):
            raise SystemExit(f"{size} traces: one run per engine is required")
        first = runs["database"]
        if any(run["spans"] != first["spans"] for run in runs.values()):
            raise SystemExit(f"{size} traces: the engines did not hold the same spans")
        out.append(f"### {size:,} traces, {first['spans']:,} spans over {round(first['window_hours'])} hours")
        out.append("")
        out.append("| Read | Rows matched or returned | PostgreSQL p50 (ms) | PostgreSQL p95 (ms) | Analytics store p50 (ms) | Analytics store p95 (ms) |")
        out.append("| --- | ---: | ---: | ---: | ---: | ---: |")
        names = [f["name"] for f in first["figures"]]
        for name in names:
            row = {engine: next(f for f in run["figures"] if f["name"] == name) for engine, run in runs.items()}
            if row["database"]["rows"] != row["analytics_store"]["rows"] and not name.startswith("detail: the Logs"):
                raise SystemExit(f"{size} traces, {name}: the engines answered different row counts")
            out.append(f"| {name[0].upper() + name[1:]} | {row['database']['rows']:,} | {ms(row['database']['p50_ms'])} | {ms(row['database']['p95_ms'])} | {ms(row['analytics_store']['p50_ms'])} | {ms(row['analytics_store']['p95_ms'])} |")
        out.append("")
        out.append("Writing the data took " + " and ".join(f"{runs[e]['write_seconds']:.0f} s on {label}" for e, label in ENGINES) + f"; each read ran {first['runs_per_case']} times after one warm-up.")
        out.append("")
    return "\n".join(out).rstrip() + "\n"


def index_tables(data):
    out = []
    for run in data["runs"]:
        label = dict(ENGINES)[run["engine"]]
        out.append(f"### {label[0].upper() + label[1:]}, {run['rows']:,} requests")
        out.append("")
        out.append("| Read | Rows matched | Without index p50 (ms) | Without index p95 (ms) | With index p50 (ms) | With index p95 (ms) |")
        out.append("| --- | ---: | ---: | ---: | ---: | ---: |")
        names = [f["name"] for f in run["figures"] if not f["index"]]
        for name in names:
            before = next(f for f in run["figures"] if f["name"] == name and not f["index"])
            after = next(f for f in run["figures"] if f["name"] == name and f["index"])
            if before["rows"] != after["rows"]:
                raise SystemExit(f"{name}: the index changed the answer")
            out.append(f"| {name[0].upper() + name[1:]} | {before['rows']:,} | {ms(before['p50_ms'])} | {ms(before['p95_ms'])} | {ms(after['p50_ms'])} | {ms(after['p95_ms'])} |")
        out.append("")
        out.append(f"Writing the data took {run['write_seconds']:.0f} s and building the indexes {run['index_build_seconds']:.1f} s; each read ran {data['runs_per_case']} times after one warm-up.")
        out.append("")
    return "\n".join(out).rstrip() + "\n"


def session_tables(data):
    runs = {(r["engine"], r["variant"]): r for r in data["runs"]}
    before, after, ch = runs[("database", "read_time")], runs[("database", "rollup")], runs[("analytics_store", "")]
    out = [f"### {data['traces']:,} traces, {data['sessions']:,} sessions, {data['end_users']:,} end users, 2 teams in 2 organizations, {data['days']} days", ""]
    out.append("| Read | Rows | PostgreSQL, summed on read p50 (ms) | p95 (ms) | PostgreSQL, with the rollup p50 (ms) | p95 (ms) | Analytics store p50 (ms) | p95 (ms) |")
    out.append("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
    for f in after["figures"]:
        b = next(x for x in before["figures"] if x["name"] == f["name"])
        c = next(x for x in ch["figures"] if x["name"] == f["name"])
        if not (f["rows"] == b["rows"] == c["rows"]):
            raise SystemExit(f"{f['name']}: the runs answered different row counts")
        out.append(f"| {f['name'][0].upper() + f['name'][1:]} | {f['rows']:,} | {ms(b['p50_ms'])} | {ms(b['p95_ms'])} | {ms(f['p50_ms'])} | {ms(f['p95_ms'])} | {ms(c['p50_ms'])} | {ms(c['p95_ms'])} |")
    out.append("")
    out.append(f"Loading the data took {before['load_seconds']:.0f} s, {after['load_seconds']:.0f} s and {ch['load_seconds']:.0f} s; each read ran {data['runs_per_case']} times after one warm-up. A page asks for 51 rows (50 and one to know whether a page follows).")
    out.append("")
    return "\n".join(out).rstrip() + "\n"


def ingest_tables(data):
    out = ["| Engine | Uploads | Spans per upload | Concurrency | Spans per second | Uploads per second | p50 (ms) | p95 (ms) | p99 (ms) | Max (ms) | Database CPU during the run | Failed |",
           "| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- | ---: |"]
    for run in data["runs"]:
        label = dict(ENGINES)[run["engine"]]
        out.append(f"| {label[0].upper() + label[1:]} | {run['uploads']:,} | {run['spans_per_upload']} | {run['concurrency']} | {round(run['spans_per_second']):,} | {round(run['uploads_per_second']):,} | {ms(run['p50_ms'])} | {ms(run['p95_ms'])} | {ms(run['p99_ms'])} | {ms(run['max_ms'])} | {run['database_cpu']} | {run['failed']} |")
    return "\n".join(out) + "\n"


def render(name, check):
    data = json.loads((ROOT / "docs" / "performance" / f"{name}.json").read_text())
    path = ROOT / "docs" / "performance" / f"{name}.md"
    start = f"<!-- generated by scripts/render-trace-explorer.py from {name}.json: do not edit below -->"
    page = path.read_text()
    if start not in page or END not in page:
        raise SystemExit(f"{path.name} lacks the generated markers")
    head, rest = page.split(start, 1)
    tail = rest.split(END, 1)[1]
    body = index_tables(data) if name == "prompt-traffic" else session_tables(data) if name == "sessions-and-users" else ingest_tables(data) if name == "otlp-ingest" else tables(data)
    rendered = head + start + "\n\n" + body + "\n" + END + tail
    if check:
        if rendered != page:
            raise SystemExit(f"docs/performance/{path.name} is out of date: run scripts/render-trace-explorer.py")
        return
    path.write_text(rendered)


def main():
    check = "--check" in sys.argv[1:]
    for name in PAGES:
        render(name, check)
    print("explorer benchmark pages are up to date" if check else "rendered")


if __name__ == "__main__":
    main()
