#!/usr/bin/env python3
"""Measure ClickHouse against PostgreSQL for the usage analytics and log reads.

Benchmark tooling only, never product code. Both engines run as local
containers with the same CPU and memory limits, and only one runs while it
is measured. PostgreSQL holds the product schema (migrated by the gateway
binary itself) and generates the synthetic events deterministically and in
time order, as an append-only deployment writes them; ClickHouse copies the
very same rows from it, so every answer can be compared value by value.

The PostgreSQL statements are the product's own (internal/store/analytics.go,
postgres.go, rollup_reads.go), executed as prepared statements with custom
plans. The ClickHouse statements are hand-written equivalents.

    go build -o /tmp/gateway ./cmd/gateway
    python3 scripts/bench-analytics-store.py setup --gateway /tmp/gateway
    python3 scripts/bench-analytics-store.py run --volumes 1000000,10000000,50000000 --out docs/benchmarks/analytics-store.json
    python3 scripts/bench-analytics-store.py teardown
    python3 scripts/bench-analytics-store.py render docs/benchmarks/analytics-store.json --page docs/benchmarks/analytics-store.md [--check]

setup keeps a random database password in a file under $TMPDIR that run
reads and teardown removes; it never reaches the command line or the result.
"""

import argparse
import base64
import datetime as dt
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import statistics
import subprocess
import sys
import tempfile
import time

PG, CH, NET, LABEL = "m7gtw-analytics-pg", "m7gtw-analytics-ch", "m7gtw-analytics", "io.m7gtw.analytics-bench=1"
PG_IMAGE = "postgres:16.15-alpine@sha256:0cefaabd882e42bcb2a2f3dc56d3ce4770560ba62fd7f197f1a2e008fd5731ab"
CH_IMAGE = "clickhouse/clickhouse-server:25.12@sha256:8a790dd3468db22b1d4e7b18a176f378ff5ff6053b9c48dd4ea1fa71a24c5ba6"
LIMITS = ["--cpus", "4", "--memory", "6g"]
PG_SETTINGS = ["shared_buffers=1536MB", "effective_cache_size=4GB", "work_mem=64MB", "maintenance_work_mem=1GB",
               "max_wal_size=8GB", "max_parallel_workers_per_gather=4", "random_page_cost=1.1"]
SECRET = Path(tempfile.gettempdir()) / "m7gtw-analytics-pg-password"

# Events cover the 91 days before ORIGIN. Every window ends at noon of the last
# day, so the rollup path also reads its two partial days from raw events,
# as the product does with to=now.
ORIGIN = dt.datetime(2026, 11, 1, tzinfo=dt.timezone.utc)
SPAN_DAYS = 91
END = ORIGIN - dt.timedelta(hours=12)
WINDOWS = (7, 30, 90)
CHUNK = 5_000_000
SLOW_MS = 10_000
VIEW_BUDGET_MS = 5_000  # loadAnalytics deadline (internal/gateway/admin.go)

# --- product SQL -----------------------------------------------------------
#
# The statements are not copied here: they are read from
# bench-analytics-store.sql.json, which internal/store/bench_read_sql_test.go
# builds from the store's own text (the filters, the aggregates and their
# counting rules, the recent events, the request log page, the statement
# that reads rollup days with raw edges, and the rollup build) and rewrites
# on request. Only the single-request lookup below is written here.

PRODUCT_SQL = json.loads(Path(__file__).resolve().with_suffix(".sql.json").read_text())
SUMMARY = PRODUCT_SQL["summary"]
RECENT = PRODUCT_SQL["recent"]
LOG_PAGE = PRODUCT_SQL["log_page"]
EVENT_COLS = "occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,tags,coalesce(owner_kind,''),coalesce(owner_id,''),coalesce(end_user,''),ttfb_ms,coalesce(session_id,''),attempts,coalesce(timeout_kind,'')"
REQUEST = "SELECT " + EVENT_COLS + " FROM gateway_usage_events WHERE request_id=$1 ORDER BY occurred_at DESC,id DESC LIMIT 1"


def timeline_sql(granularity):
    return PRODUCT_SQL["timeline"].replace("<<granularity>>", granularity)


def breakdown_sql(column, limit=21):
    """The store's ranking by one column; the store reads 21 rows, the
    top-N queries ask for more of the same statement."""
    sql = PRODUCT_SQL["breakdown"].replace("<<column>>", column)
    if not sql.endswith(" LIMIT 21"):
        raise RuntimeError("the store's breakdown no longer ends in LIMIT 21")
    return sql[:-len("21")] + str(limit)


def parameters(sql):
    return max(int(n) for n in re.findall(r"\$(\d+)", sql))


def rollup_seed(first_day, last_day):
    """The product's own rollup build for whole days [first_day, last_day],
    bound as the store binds it: the build by instants, the markers by
    dates."""
    midnight = lambda d: at(dt.datetime.combine(d, dt.time(), dt.timezone.utc))
    return ("PREPARE rollup_build AS " + PRODUCT_SQL["rollup_build"] + ";\n"
            f"EXECUTE rollup_build({lit(midnight(first_day))},{lit(midnight(last_day))});\n"
            "PREPARE rollup_days AS " + PRODUCT_SQL["rollup_days"] + ";\n"
            f"EXECUTE rollup_days({lit(str(first_day))},{lit(str(last_day))});\n")


def mixed_sql(rollup_group, event_group, tail):
    return PRODUCT_SQL["mixed_sql"].replace("<<rollup_group>>", rollup_group).replace("<<event_group>>", event_group).replace("<<tail>>", tail)


# --- ClickHouse equivalents ------------------------------------------------

CH_AGG = ("count(), countIf(status BETWEEN 200 AND 399), countIf(status >= 400), sum(ifNull(input_tokens,0)), sum(ifNull(output_tokens,0)), "
          "countIf(input_tokens IS NOT NULL OR output_tokens IS NOT NULL), ifNotFinite(avg(duration_ms),0), ifNotFinite(quantileExactInclusive(0.95)(duration_ms),0)")
CH_RECENT_COLS = ("occurred_at,request_id,trace_id,principal,key_id,team,operation,model,provider,status,duration_ms,input_tokens,output_tokens,tags,ifNull(owner_kind,''),ifNull(owner_id,''),"
                  "ifNull(end_user,''),ttfb_ms")
CH_EVENT_COLS = CH_RECENT_COLS + ",ifNull(session_id,''),attempts,ifNull(timeout_kind,'')"

# Every column of gateway_usage_events, so storage compares like for like.
CH_SCHEMA = """
CREATE TABLE usage_events (
  id UInt64,
  occurred_at DateTime64(6, 'UTC'),
  request_id String,
  trace_id String,
  principal LowCardinality(String),
  key_id LowCardinality(String),
  operation LowCardinality(String),
  model LowCardinality(String),
  provider LowCardinality(String),
  status UInt16,
  duration_ms UInt64,
  input_tokens Nullable(UInt64),
  output_tokens Nullable(UInt64),
  team LowCardinality(String),
  internal_event_id Nullable(String),
  event_fingerprint Nullable(String),
  tags Map(LowCardinality(String), String),
  owner_kind LowCardinality(Nullable(String)),
  owner_id Nullable(String),
  end_user Nullable(String),
  ttfb_ms Nullable(UInt64),
  session_id Nullable(String),
  attempts Nullable(UInt8),
  cache_kind LowCardinality(Nullable(String)),
  avoided_input_tokens Nullable(UInt64),
  avoided_output_tokens Nullable(UInt64),
  cached_input_tokens Nullable(UInt64),
  auto_route Nullable(String),
  auto_route_baseline Nullable(String),
  timeout_kind LowCardinality(Nullable(String)),
  INDEX request_bf request_id TYPE bloom_filter GRANULARITY 4,
  INDEX trace_bf trace_id TYPE bloom_filter GRANULARITY 4
) ENGINE = MergeTree PARTITION BY toYYYYMM(occurred_at) ORDER BY (occurred_at, id)
"""
CH_COPY = ("INSERT INTO usage_events SELECT id, toDateTime64(occurred_at, 6, 'UTC'), request_id, trace_id, principal, key_id, operation, model, provider, status, duration_ms, "
           "input_tokens, output_tokens, team, internal_event_id, event_fingerprint, CAST(JSONExtract(tags, 'Map(String, String)'), 'Map(LowCardinality(String), String)'), "
           "owner_kind, owner_id, end_user, ttfb_ms, session_id, attempts, cache_kind, avoided_input_tokens, avoided_output_tokens, cached_input_tokens, auto_route, "
           "auto_route_baseline, timeout_kind FROM {src}")

# --- synthetic events --------------------------------------------------------
# Rows are generated in time order: event i sits in the i-th slot of the span.
# A key belongs to one principal and a principal to one team, as in the
# product; a key mostly uses one operation and up to three neighbouring
# models, as one application does. 500 keys, 300 principals, 50 teams, 40
# models on 8 providers, skewed toward the first ones.

GENERATOR = """
CREATE OR REPLACE FUNCTION bench_u(i bigint, s int) RETURNS float8 LANGUAGE sql IMMUTABLE PARALLEL SAFE
AS $$ SELECT (hashint8(i*64+s)::bigint & 2147483647)::float8/2147483648.0 $$;
INSERT INTO gateway_usage_events(id,occurred_at,request_id,trace_id,principal,key_id,operation,model,provider,status,duration_ms,input_tokens,output_tokens,team,internal_event_id,tags,end_user,ttfb_ms,session_id,attempts)
SELECT i,
  TIMESTAMPTZ '{t0}' - make_interval(secs => {span}::float8 * ({n} - i + bench_u(i,1)) / {n}),
  'req_'||to_hex(i)||'_'||to_hex(hashint8(i)::bigint & 2147483647),
  lpad(to_hex(hashint8(i*7)::bigint & 2147483647),8,'0')||lpad(to_hex(i),24,'0'),
  'user_'||((k*7)%300),
  'key_'||k,
  CASE WHEN bench_u(i,4)<0.95 THEN (ARRAY['chat','chat','chat','chat','chat','chat','chat','responses','embeddings','messages'])[1+(k%10)]
       ELSE (ARRAY['chat','responses','embeddings','messages','images','audio_transcriptions'])[1+floor(6*bench_u(i,18))::int] END,
  'model-'||m, 'provider-'||(m%8),
  CASE WHEN bench_u(i,6)<0.95 THEN 200 WHEN bench_u(i,6)<0.97 THEN 429 WHEN bench_u(i,6)<0.98 THEN 500 WHEN bench_u(i,6)<0.99 THEN 400 ELSE 502 END,
  d,
  CASE WHEN bench_u(i,7)<0.03 THEN NULL ELSE floor(exp(bench_u(i,7)*ln(32000)))::bigint END,
  CASE WHEN bench_u(i,7)<0.03 THEN NULL ELSE floor(exp(bench_u(i,8)*ln(4000)))::bigint END,
  'team_'||floor(50*power((((k*7)%300)+0.5)/300.0,2))::int,
  'evt_'||i,
  jsonb_build_object('env',(ARRAY['prod','staging','dev'])[1+floor(3*power(bench_u(i,10),2))::int],'app','app'||(k%50)),
  CASE WHEN bench_u(i,12)<0.30 THEN 'eu_'||floor(100000*bench_u(i,13))::int END,
  floor(d*(0.2+0.4*bench_u(i,14)))::bigint,
  CASE WHEN bench_u(i,15)<0.20 THEN 'sess_'||(i/7) END,
  CASE WHEN bench_u(i,16)<0.03 THEN 2 ELSE 1 END
FROM (SELECT i, k, (floor(38*power(((k*13)%500+0.5)/500.0,3))::int + floor(3*power(bench_u(i,5),2))::int) AS m,
             floor(exp(ln(50)+bench_u(i,17)*ln(1200)))::bigint AS d
      FROM (SELECT i, floor(500*power(bench_u(i,3),1.5))::int AS k FROM generate_series({start}::bigint,{end}::bigint) i) s) g;
"""


def run(args, stdin=None, timeout=7200):
    started = time.monotonic()
    p = subprocess.run(args, input=stdin, capture_output=True, text=True, timeout=timeout)
    if p.returncode:
        # Never echo the statement: the ClickHouse copy carries the password.
        raise RuntimeError(f"{args[:3]} failed with exit {p.returncode}: {p.stderr.strip()[-400:].replace(password(), '***')}")
    return p.stdout, p.stderr, (time.monotonic() - started) * 1000


def password():
    return SECRET.read_text().strip() if SECRET.exists() else "\0"


def psql(sql, timeout=7200):
    return run(["docker", "exec", "-i", PG, "psql", "-X", "-q", "-A", "-t", "-F", "|", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "bench"], sql, timeout)


def chq(sql, timeout=7200, fmt="TSV"):
    return run(["docker", "exec", "-i", CH, "clickhouse-client", "--multiquery", "--time", "--format", fmt], sql, timeout)


def lit(v):
    if isinstance(v, (int, float)):
        return str(v)
    return "'" + str(v).replace("'", "''") + "'"


def at(moment):
    return moment.strftime("%Y-%m-%d %H:%M:%S+00")


def ch_at(moment):
    return "toDateTime64('" + moment.strftime("%Y-%m-%d %H:%M:%S") + "', 6, 'UTC')"


def window(days):
    return END - dt.timedelta(days=days), END


# --- query catalog ------------------------------------------------------------

def usage_params(days, principal="", model="", team="", tags="{}", end_user=""):
    start, end = window(days)
    return [at(start), at(end), principal, model, team, "", "", "", tags, end_user]


def ch_where(days, team="", model="", env=""):
    start, end = window(days)
    w = f"occurred_at >= {ch_at(start)} AND occurred_at < {ch_at(end)}"
    if team:
        w += f" AND team = {lit(team)}"
    if model:
        w += f" AND model = {lit(model)}"
    if env:
        w += f" AND tags['env'] = {lit(env)}"
    return w


DIMS = [("model", "model"), ("provider", "provider"), ("principal", "principal"), ("team", "team"), ("key_id", "key_id"),
        ("operation", "operation"), ("status::text", "toString(status)")]
# Statements one analytics view runs in sequence under its 5 s deadline as
# shipped (internal/store/analytics.go Analytics, then the status panel of
# internal/gateway/admin.go, which always reads raw events). The comparison
# panel's previous-period summary is not measured and not included.
VIEW = ("summary", "timeline", "by_model", "by_provider", "by_principal", "by_team", "by_key_id", "by_operation", "recent", "by_status")
ROLLUP_VIEW = ("rollup_summary", "rollup_timeline", "rollup_by_model", "rollup_by_provider", "rollup_by_principal", "rollup_by_team",
               "rollup_by_key_id", "rollup_by_operation", "recent", "by_status")


def catalog(request_id, trace_id):
    q = []
    for w in WINDOWS:
        p = usage_params(w)
        q.append(dict(name=f"summary_{w}d", group="aggregate", pg=(SUMMARY, p),
                      ch=f"SELECT {CH_AGG} FROM usage_events WHERE {ch_where(w)}"))
        gran, chg = ("hour", "toStartOfHour") if w <= 7 else ("day", "toStartOfDay")
        q.append(dict(name=f"timeline_{w}d", group="aggregate",
                      pg=(timeline_sql(gran), p),
                      ch=f"SELECT {chg}(occurred_at) AS bucket, {CH_AGG} FROM usage_events WHERE {ch_where(w)} GROUP BY bucket ORDER BY bucket"))
        for pg_col, ch_col in DIMS:
            name = pg_col.split(":")[0]
            q.append(dict(name=f"by_{name}_{w}d", group="breakdown",
                          pg=(breakdown_sql(pg_col), p),
                          ch=f"SELECT {ch_col} AS g, {CH_AGG} FROM usage_events WHERE {ch_where(w)} GROUP BY g ORDER BY 2 DESC, g LIMIT 21"))
        q.append(dict(name=f"by_end_user_{w}d", group="breakdown",
                      pg=(PRODUCT_SQL["by_end_user"], p),
                      ch=f"SELECT assumeNotNull(end_user) AS g, {CH_AGG} FROM usage_events WHERE {ch_where(w)} AND end_user IS NOT NULL GROUP BY g ORDER BY 2 DESC, g LIMIT 21"))
        q.append(dict(name=f"by_tag_app_{w}d", group="breakdown",
                      pg=(PRODUCT_SQL["by_tag"], p + ["app"]),
                      ch=f"SELECT tags['app'] AS g, {CH_AGG} FROM usage_events WHERE {ch_where(w)} GROUP BY g ORDER BY 2 DESC, g LIMIT 21"))
        q.append(dict(name=f"recent_{w}d", group="recent", pg=(RECENT, p),
                      ch=f"SELECT {CH_RECENT_COLS} FROM usage_events WHERE {ch_where(w)} ORDER BY occurred_at DESC, id DESC LIMIT 50", compare=(0, 1, 9)))
        q.append(dict(name=f"filter_team_model_{w}d", group="filtered", pg=(SUMMARY, usage_params(w, model="model-0", team="team_1")),
                      ch=f"SELECT {CH_AGG} FROM usage_events WHERE {ch_where(w, team='team_1', model='model-0')}"))
        q.append(dict(name=f"filter_tag_env_{w}d", group="filtered", pg=(SUMMARY, usage_params(w, tags='{"env":"prod"}')),
                      ch=f"SELECT {CH_AGG} FROM usage_events WHERE {ch_where(w, env='prod')}"))
        if w > 7:
            # Rollup reads (opt-in flag analytics_rollup_reads): complete days
            # from rollups plus the partial edge days from raw events, no p95.
            start, end = window(w)
            covered = [at(dt.datetime.combine(start.date() + dt.timedelta(days=1), dt.time(), dt.timezone.utc)),
                       at(dt.datetime.combine(end.date(), dt.time(), dt.timezone.utc))]
            m = p + covered
            q.append(dict(name=f"rollup_summary_{w}d", group="rollup", pg=(mixed_sql("''::text", "''::text", ""), m), ch=None))
            q.append(dict(name=f"rollup_timeline_{w}d", group="rollup", pg=(mixed_sql("day::timestamp AT TIME ZONE 'UTC'", "date_trunc('day', occurred_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'", "ORDER BY g"), m), ch=None))
            for col in ("model", "provider", "principal", "team", "key_id", "operation"):
                q.append(dict(name=f"rollup_by_{col}_{w}d", group="rollup", pg=(mixed_sql(col, col, "ORDER BY 2 DESC,1 LIMIT 21"), m), ch=None))
    for col in ("principal", "key_id"):
        for n in (101, 1001):
            q.append(dict(name=f"top{n - 1}_{col}_90d", group="top_n",
                          pg=(breakdown_sql(col, n), usage_params(90)),
                          ch=f"SELECT {col} AS g, {CH_AGG} FROM usage_events WHERE {ch_where(90)} GROUP BY g ORDER BY 2 DESC, g LIMIT {n}"))

    def log_params(days, team="", status="all", trace="", offset=0, provider="", operation="", code=0):
        # The positions are the store's (logWhere in internal/store/postgres.go):
        # from, to, principal, model, team, request, trace, key, provider,
        # operation, status, status code, tags, limit + 1, offset, owner
        # kind, owner, end user, session, client address, origin.
        start, end = window(days)
        return [at(start), at(end), "", "", team, "", trace, "", provider, operation, status, code, "{}", 51, offset, "", "", "", "", "", ""]

    def ch_log(days, cond="", offset=0):
        return f"SELECT {CH_EVENT_COLS} FROM usage_events WHERE {ch_where(days)}{cond} ORDER BY occurred_at DESC, id DESC LIMIT 51 OFFSET {offset}"

    q.append(dict(name="log_first_page_90d", group="logs", pg=(LOG_PAGE, log_params(90)), ch=ch_log(90), compare=(0, 1, 9)))
    q.append(dict(name="log_team_errors_30d", group="logs", pg=(LOG_PAGE, log_params(30, team="team_3", status="error")),
                  ch=ch_log(30, " AND team = 'team_3' AND status >= 400"), compare=(0, 1, 9)))
    q.append(dict(name="log_rare_filter_90d", group="logs", pg=(LOG_PAGE, log_params(90, provider="provider-7", operation="images", code=502)),
                  ch=ch_log(90, " AND provider = 'provider-7' AND operation = 'images' AND status = 502"), compare=(0, 1, 9)))
    q.append(dict(name="log_offset_10000_90d", group="logs", pg=(LOG_PAGE, log_params(90, offset=10000)), ch=ch_log(90, offset=10000), compare=(0, 1, 9)))
    q.append(dict(name="log_trace_90d", group="correlation", pg=(LOG_PAGE, log_params(90, trace=trace_id)), ch=ch_log(90, f" AND trace_id = {lit(trace_id)}"), compare=(0, 1, 2)))
    q.append(dict(name="request_lookup", group="correlation", pg=(REQUEST, [request_id]),
                  ch=f"SELECT {CH_EVENT_COLS} FROM usage_events WHERE request_id = {lit(request_id)} ORDER BY occurred_at DESC, id DESC LIMIT 1", compare=(0, 1, 2)))
    # The statements come from the store and the values from here: a
    # statement that gained a parameter must not reach PostgreSQL short.
    for entry in q:
        sql, values = entry["pg"]
        if parameters(sql) != len(values):
            raise RuntimeError(f"{entry['name']}: the statement takes {parameters(sql)} parameters and {len(values)} are bound")
    return q


# --- execution ----------------------------------------------------------------

def pg_session(sql, params, executions):
    script = ["SET plan_cache_mode = force_custom_plan;", "SET statement_timeout = '600s';",
              "PREPARE q AS " + sql + ";", "\\timing on"]
    script += ["EXECUTE q(" + ",".join(lit(v) for v in params) + ");"] * executions
    out, _, _ = psql("\n".join(script) + "\n", timeout=3600)
    times, rows, first = [], [], True
    for line in out.splitlines():
        m = re.match(r"^Time: ([0-9.]+) ms", line)
        if m:
            times.append(float(m.group(1)))
            first = False
        elif first and line:
            rows.append(line.split("|"))
    return times, rows


def ch_session(sql, executions):
    out, err, _ = chq(";\n".join([sql] * executions) + ";\n", timeout=3600)
    times = [float(x) * 1000 for x in re.findall(r"^([0-9]+\.[0-9]+)$", err, re.M)]
    lines = out.splitlines()
    if executions and len(lines) % executions:
        raise RuntimeError("ClickHouse output does not split into equal results")
    per = len(lines) // executions if executions else 0
    return times, [line.split("\t") for line in lines[:per]]


def measure(session):
    times, rows = session(2)
    if len(times) == 2 and max(times) < SLOW_MS:
        more, rows = session(5)
        return {"first_ms": more[0], "runs_ms": more[1:], "median_ms": statistics.median(more[1:])}, rows
    return {"first_ms": times[0], "runs_ms": times[1:], "median_ms": times[-1]}, rows


TIMESTAMP = re.compile(r"\d{4}-\d\d-\d\d[ T]\d\d:\d\d:\d\d(\.\d+)?(\+00)?")


def cell(value):
    """A comparable cell: ('ts', text), ('int', int), ('float', float) or ('text', text)."""
    v = value.strip()
    if v in ("", "\\N", "NULL"):
        return ("text", "")
    if TIMESTAMP.fullmatch(v):
        base, _, frac = v.removesuffix("+00").partition(".")
        return ("ts", base.replace("T", " ") + "." + (frac + "000000")[:6])
    if re.fullmatch(r"-?\d+", v):
        return ("int", int(v))
    try:
        return ("float", float(v))
    except ValueError:
        return ("text", v)


def compare(pg_rows, ch_rows, cols):
    """Rows in each engine's own order. Integers (counts, sums), names and
    timestamps must be equal; only a double (average, percentile) may differ
    in its last digits, by a relative 1e-9."""
    if len(pg_rows) != len(ch_rows):
        return "different"
    within = False
    for a, b in zip(pg_rows, ch_rows):
        if cols:
            a, b = [a[i] for i in cols], [b[i] for i in cols]
        if len(a) != len(b):
            return "different"
        for u, v in zip(a, b):
            x, y = cell(u), cell(v)
            if x == y:
                continue
            numbers = {x[0], y[0]} <= {"int", "float"} and "float" in (x[0], y[0])
            if numbers and abs(x[1] - y[1]) <= 1e-9 * max(1.0, abs(x[1])):
                within = True
                continue
            return "different"
    return "equal_within_1e-9" if within else "equal"


def running(name):
    p = subprocess.run(["docker", "inspect", "--format", "{{.State.Running}}", name], capture_output=True, text=True)
    return p.returncode == 0 and p.stdout.strip() == "true"


def stop(name):
    subprocess.run(["docker", "stop", name], capture_output=True)
    if running(name):
        raise RuntimeError(name + " is still running")


def start(name):
    subprocess.run(["docker", "start", name], capture_output=True, check=True)
    for _ in range(180):
        probe = ["pg_isready", "-q", "-h", "127.0.0.1", "-U", "postgres"] if name == PG else ["clickhouse-client", "--query", "SELECT 1"]
        if subprocess.run(["docker", "exec", name, *probe], capture_output=True).returncode == 0:
            return
        time.sleep(1)
    raise RuntimeError(name + " did not become ready")


def load_pg(n):
    report = {}
    psql("TRUNCATE gateway_usage_rollups, gateway_usage_rollup_days, gateway_usage_events CASCADE;")
    defs, _, _ = psql("SELECT indexdef FROM pg_indexes WHERE tablename='gateway_usage_events' AND indexname NOT IN ('gateway_usage_events_pkey','gateway_usage_events_internal_event_id_key') ORDER BY indexname;")
    defs = [d for d in defs.splitlines() if d]
    if len(defs) != 11:
        raise RuntimeError(f"expected 11 secondary indexes, found {len(defs)}")
    psql("ALTER TABLE gateway_usage_events DROP CONSTRAINT gateway_usage_events_internal_event_id_key;\n" +
         "\n".join("DROP INDEX " + re.search(r"INDEX (\S+) ON", d).group(1) + ";" for d in defs))
    started = time.monotonic()
    for first in range(1, n + 1, CHUNK):
        psql(GENERATOR.format(t0=at(ORIGIN), span=SPAN_DAYS * 86400, n=n, start=first, end=min(n, first + CHUNK - 1)))
    report["generate_ms"] = (time.monotonic() - started) * 1000
    started = time.monotonic()
    psql("ALTER TABLE gateway_usage_events ADD CONSTRAINT gateway_usage_events_internal_event_id_key UNIQUE (internal_event_id);\n" + "\n".join(d + ";" for d in defs))
    report["index_build_ms"] = (time.monotonic() - started) * 1000
    started = time.monotonic()
    psql(f"SELECT setval('gateway_usage_events_id_seq', {n});\nVACUUM (ANALYZE) gateway_usage_events;")
    report["vacuum_analyze_ms"] = (time.monotonic() - started) * 1000
    ordered, _, _ = psql("SELECT bool_and(occurred_at > prev) FROM (SELECT occurred_at, lag(occurred_at) OVER (ORDER BY id) AS prev FROM gateway_usage_events) s WHERE prev IS NOT NULL;")
    corr, _, _ = psql("SELECT correlation FROM pg_stats WHERE tablename='gateway_usage_events' AND attname='occurred_at';")
    report.update(time_ordered=ordered.strip() == "t", occurred_at_correlation=float(corr.strip()))
    started = time.monotonic()
    first_day, last_day = (ORIGIN - dt.timedelta(days=SPAN_DAYS)).date(), (ORIGIN - dt.timedelta(days=1)).date()
    # The product's own rollup build (internal/store/rollups.go) for every complete day.
    psql(rollup_seed(first_day, last_day) + "VACUUM (ANALYZE) gateway_usage_rollups;")
    report["rollup_build_ms"] = (time.monotonic() - started) * 1000
    sizes, _, _ = psql("SELECT pg_table_size('gateway_usage_events'), pg_indexes_size('gateway_usage_events'), pg_total_relation_size('gateway_usage_events'), pg_total_relation_size('gateway_usage_rollups'), (SELECT count(*) FROM gateway_usage_rollups);")
    t, i, total, rollup, rollup_rows = (int(x) for x in sizes.strip().split("|"))
    report.update(table_bytes=t, index_bytes=i, total_bytes=total, rollup_bytes=rollup, rollup_rows=rollup_rows)
    return report


def load_ch(n):
    report = {}
    chq("DROP TABLE IF EXISTS usage_events SYNC;\n" + CH_SCHEMA + ";")
    started = time.monotonic()
    src = f"postgresql('pg:5432','bench','gateway_usage_events','postgres','{password()}')"
    chq(CH_COPY.format(src=src) + ";", timeout=14400)
    report["copy_from_pg_ms"] = (time.monotonic() - started) * 1000
    started = time.monotonic()
    chq("OPTIMIZE TABLE usage_events FINAL;", timeout=14400)
    report["optimize_ms"] = (time.monotonic() - started) * 1000
    out, _, _ = chq("SELECT sum(rows), sum(bytes_on_disk), sum(data_uncompressed_bytes) FROM system.parts WHERE active AND database = currentDatabase() AND table = 'usage_events'")
    rows, disk, raw = (int(x) for x in out.split())
    if rows != n:
        raise RuntimeError(f"ClickHouse holds {rows} rows, expected {n}")
    report.update(rows=rows, total_bytes=disk, uncompressed_bytes=raw)
    return report


def pg_insert_cost():
    """In-engine copy of the first 1M events into an empty table of the same
    definition, with every product index and constraint."""
    psql("DROP TABLE IF EXISTS bench_insert; CREATE TABLE bench_insert (LIKE gateway_usage_events INCLUDING ALL);")
    out, _, _ = psql("\\timing on\nINSERT INTO bench_insert SELECT * FROM gateway_usage_events WHERE id <= 1000000;")
    psql("DROP TABLE bench_insert;")
    return float(re.search(r"^Time: ([0-9.]+) ms", out, re.M).group(1))


def ch_insert_cost(last):
    """The same 1M events, selected on the sort key (ids follow time)."""
    chq("DROP TABLE IF EXISTS bench_insert SYNC; CREATE TABLE bench_insert AS usage_events;")
    _, err, _ = chq(f"INSERT INTO bench_insert SELECT * FROM usage_events WHERE occurred_at <= toDateTime64('{last}', 6, 'UTC');")
    rows, _, _ = chq("SELECT count() FROM bench_insert")
    chq("DROP TABLE bench_insert SYNC;")
    if int(rows) != 1_000_000:
        raise RuntimeError(f"ClickHouse insert copied {rows.strip()} rows")
    return float(re.findall(r"^([0-9]+\.[0-9]+)$", err, re.M)[-1]) * 1000


def run_volume(n, log):
    result = {"rows": n}
    stop(CH)
    start(PG)
    result["pg_load"] = load_pg(n)
    result["pg_insert_1m_ms"] = pg_insert_cost() if n >= 1_000_000 else None
    ids, _, _ = psql(f"SELECT request_id || '|' || trace_id FROM gateway_usage_events WHERE id = {n // 2};")
    request_id, trace_id = ids.strip().split("|")
    last, _, _ = psql("SELECT to_char(occurred_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS.US') FROM gateway_usage_events WHERE id = 1000000;") if n >= 1_000_000 else ("", "", 0)
    queries = catalog(request_id, trace_id)
    pg_rows = {}
    result["queries"] = {}
    for q in queries:
        sql, params = q["pg"]
        timing, rows = measure(lambda k: pg_session(sql, params, k))
        pg_rows[q["name"]] = rows
        result["queries"][q["name"]] = {"group": q["group"], "pg": timing, "pg_rows": len(rows)}
        log(f"{n} pg {q['name']} {timing['median_ms']:.1f} ms")
    # ClickHouse copies the same rows from PostgreSQL; then PostgreSQL stops.
    start(CH)
    result["ch_load"] = load_ch(n)
    stop(PG)
    result["ch_insert_1m_ms"] = ch_insert_cost(last.strip()) if n >= 1_000_000 else None
    for q in queries:
        if not q["ch"]:
            continue
        timing, rows = measure(lambda k: ch_session(q["ch"], k))
        entry = result["queries"][q["name"]]
        entry.update(ch=timing, ch_rows=len(rows), answer=compare(pg_rows[q["name"]], rows, q.get("compare")))
        log(f"{n} ch {q['name']} {timing['median_ms']:.1f} ms {entry['answer']}")
    # Rollups must agree with the raw events they summarize: counts and sums.
    for w in (30, 90):
        raw = [cell(c) for c in pg_rows[f"summary_{w}d"][0][:6]]
        roll = [cell(c) for c in pg_rows[f"rollup_summary_{w}d"][0][1:7]]
        result["queries"][f"rollup_summary_{w}d"]["answer"] = "equal" if raw == roll else "different"
    return result


def container(name):
    out, _, _ = run(["docker", "inspect", "--format", "{{json .}}", name])
    c = json.loads(out)
    h = c["HostConfig"]
    return {"image": c["Config"]["Image"], "cmd": c["Config"]["Cmd"], "cpus": h["NanoCpus"] / 1e9, "memory_bytes": h["Memory"], "shm_bytes": h["ShmSize"]}


def cmd_setup(args):
    """Create the network, volumes and containers, and migrate the empty
    database with the gateway binary, which owns the schema."""
    if not SECRET.exists():
        SECRET.write_text(secrets.token_hex(16))
        SECRET.chmod(0o600)
    run(["docker", "network", "create", "--label", LABEL, NET])
    for volume in ("m7gtw-analytics-pg", "m7gtw-analytics-ch"):
        run(["docker", "volume", "create", "--label", LABEL, volume])
    pg_cmd = [x for s in PG_SETTINGS for x in ("-c", s)]
    run(["docker", "run", "-d", "--name", PG, "--label", LABEL, "--network", NET, "--network-alias", "pg", "-p", f"127.0.0.1:{args.port}:5432",
         *LIMITS, "--shm-size", "2g", "--env-file", "/dev/stdin", "-e", "POSTGRES_DB=bench", "-v", "m7gtw-analytics-pg:/var/lib/postgresql/data", PG_IMAGE, *pg_cmd],
        stdin="POSTGRES_PASSWORD=" + password() + "\n")
    run(["docker", "run", "-d", "--name", CH, "--label", LABEL, "--network", NET, *LIMITS, "--ulimit", "nofile=262144:262144",
         "-v", "m7gtw-analytics-ch:/var/lib/clickhouse", CH_IMAGE])
    start(PG)
    config = Path(tempfile.gettempdir()) / "m7gtw-analytics-migrate.yaml"
    config.write_text("""version: 1
listen: "127.0.0.1:0"
features: {chat_completions: true, usage_analytics: true, analytics_rollups: true, end_user_tracking: true, request_timing: true, usage_tags: true, ui: false, console_users: false}
storage: {database_url_env: BENCH_DATABASE_URL, provider_encryption_key_env: BENCH_PROVIDER_KEY}
keys: [{id: bench, team: platform, principal: bench, kind: service_account, sha256_env: BENCH_KEY_SHA256, allowed_models: [m], scopes: ["route:*"]}]
providers: [{id: p, protocol: openai, base_url: "http://127.0.0.1:9/v1", api_key_env: BENCH_UPSTREAM}]
models: [{id: m, targets: [{provider: p, model: m}]}]
""")
    env = dict(os.environ, GATEWAY_CONFIG=str(config), BENCH_DATABASE_URL=f"postgres://postgres:{password()}@127.0.0.1:{args.port}/bench?sslmode=disable",
               BENCH_KEY_SHA256=hashlib.sha256(b"unused").hexdigest(), BENCH_UPSTREAM="unused", BENCH_PROVIDER_KEY=base64.b64encode(secrets.token_bytes(32)).decode())
    gateway = subprocess.Popen([args.gateway], env=env, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
    try:
        for _ in range(120):
            out, _, _ = psql("SELECT count(*) FROM pg_tables WHERE tablename = 'gateway_usage_rollup_days';")
            if out.strip() == "1":
                break
            if gateway.poll() is not None:
                raise RuntimeError("gateway exited during migration: " + gateway.stderr.read()[-400:])
            time.sleep(1)
        else:
            raise RuntimeError("migrations did not finish")
    finally:
        gateway.terminate()
        gateway.wait(timeout=30)
        config.unlink()
    start(CH)


def cmd_teardown(_args):
    for name in (PG, CH):
        subprocess.run(["docker", "rm", "-f", name], capture_output=True)
    subprocess.run(["docker", "network", "rm", NET], capture_output=True)
    for volume in ("m7gtw-analytics-pg", "m7gtw-analytics-ch"):
        subprocess.run(["docker", "volume", "rm", volume], capture_output=True)
    left = [run(["docker", kind, *verb, "-q", "--filter", "label=" + LABEL])[0].split() for kind, verb in (("ps", ["-a"]), ("network", ["ls"]), ("volume", ["ls"]))]
    SECRET.unlink(missing_ok=True)
    if any(left):
        raise SystemExit(f"labelled resources remain: {left}")
    print("removed every labelled container, network and volume")


def cmd_run(args):
    volumes = [int(v) for v in args.volumes.split(",")]
    harness = hashlib.sha256(Path(__file__).read_bytes()).hexdigest()
    out = {"task": "analytics-store", "harness_sha256": harness, "started_at": dt.datetime.now(dt.timezone.utc).isoformat(timespec="seconds"),
           "span": [at(ORIGIN - dt.timedelta(days=SPAN_DAYS)), at(ORIGIN)], "window_end": at(END), "windows_days": list(WINDOWS),
           "slow_threshold_ms": SLOW_MS, "view_budget_ms": VIEW_BUDGET_MS, "volumes": []}

    def log(line):
        print(line, flush=True)
    start(PG)
    start(CH)
    pg_version, _, _ = psql("SELECT version();")
    ch_version, _, _ = chq("SELECT version()")
    info, _, _ = run(["docker", "info", "--format", "{{.NCPU}} {{.MemTotal}} {{.OperatingSystem}} {{.KernelVersion}}"])
    out["environment"] = {"postgres": pg_version.strip(), "clickhouse": ch_version.strip(), "docker_host": info.strip(),
                          "containers": {PG: container(PG), CH: container(CH)}}
    for n in volumes:
        out["volumes"].append(run_volume(n, log))
        Path(args.out).write_text(json.dumps(out, indent=1) + "\n")
    out["finished_at"] = dt.datetime.now(dt.timezone.utc).isoformat(timespec="seconds")
    Path(args.out).write_text(json.dumps(out, indent=1) + "\n")


# --- page ---------------------------------------------------------------------

BEGIN = "<!-- generated by scripts/bench-analytics-store.py from analytics-store.json: do not edit below -->"
END_MARK = "<!-- end of generated tables -->"


def fmt_ms(v):
    if v is None:
        return "—"
    if v < 1:
        return "< 1"
    return f"{v:,.0f}" if v >= 100 else f"{v:,.1f}"


def view_total(queries, names, w, engine):
    total = 0.0
    for name in names:
        entry = queries.get(f"{name}_{w}d")
        if not entry or engine not in entry:
            return None
        total += entry[engine]["median_ms"]
    return total


def tables(data):
    out = []
    for vol in data["volumes"]:
        n, q = vol["rows"], vol["queries"]
        pl, cl = vol["pg_load"], vol["ch_load"]
        out.append(f"\n### {n:,} events\n")
        out.append("| | PostgreSQL | ClickHouse |\n|---|---:|---:|")
        out.append(f"| Storage on disk | {pl['total_bytes'] / 2**30:,.2f} GiB (table {pl['table_bytes'] / 2**30:,.2f}, indexes {pl['index_bytes'] / 2**30:,.2f}) | {cl['total_bytes'] / 2**30:,.2f} GiB |")
        out.append(f"| Daily rollups (`analytics_rollups`) | {pl['rollup_bytes'] / 2**20:,.1f} MiB, {pl['rollup_rows']:,} rows | — |")
        out.append(f"| Insert 1M events in-engine (ms) | {fmt_ms(vol['pg_insert_1m_ms'])} (all 13 product indexes) | {fmt_ms(vol['ch_insert_1m_ms'])} |")
        out.append("\n| Analytics view as shipped, without the comparison summary (sum of 10 statements, ms) | 7 days | 30 days | 90 days |\n|---|---:|---:|---:|")
        for label, names, engine in (("PostgreSQL, raw events (default)", VIEW, "pg"), ("PostgreSQL, rollup reads on (7 days and the status panel stay raw)", ROLLUP_VIEW, "pg"),
                                     ("ClickHouse", VIEW, "ch")):
            cells = []
            for w in WINDOWS:
                total = view_total(q, names, w, engine) if (names is VIEW or w > 7) else view_total(q, VIEW, w, engine)
                cells.append("—" if total is None else fmt_ms(total) + (" (over the 5 s budget)" if total > data["view_budget_ms"] else ""))
            out.append(f"| {label} | " + " | ".join(cells) + " |")
        out.append("\n| Query | Group | PostgreSQL ms | ClickHouse ms | PostgreSQL ÷ ClickHouse | Same answer |\n|---|---|---:|---:|---:|---|")
        for name, entry in q.items():
            pg = entry["pg"]["median_ms"]
            ch = entry.get("ch", {}).get("median_ms")
            if ch is None:
                ratio = "—"
            elif ch < 1:
                ratio = "ClickHouse < 1 ms"
            else:
                ratio = f"{pg / ch:,.1f}×" if pg >= ch else f"{pg / ch:.2f}×"
            out.append(f"| `{name}` | {entry['group']} | {fmt_ms(pg)} | {fmt_ms(ch)} | {ratio} | {entry.get('answer', '—')} |")
    return "\n".join(out).strip("\n")


def cmd_render(args):
    data = json.loads(Path(args.result).read_text())
    block = BEGIN + "\n\n" + tables(data) + "\n\n" + END_MARK
    if not args.page:
        print(block)
        return 0
    page = Path(args.page).read_text()
    if page.count(BEGIN) != 1 or page.count(END_MARK) != 1:
        raise SystemExit(args.page + ": generated-table markers missing")
    updated = page[:page.index(BEGIN)] + block + page[page.index(END_MARK) + len(END_MARK):]
    if args.check:
        if updated != page:
            raise SystemExit(args.page + " differs from " + args.result + "; run render --page without --check")
        return 0
    Path(args.page).write_text(updated)
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    s = sub.add_parser("setup")
    s.add_argument("--gateway", required=True, help="gateway binary built from this checkout; it migrates the schema")
    s.add_argument("--port", type=int, default=55871, help="loopback port for the migration")
    sub.add_parser("teardown")
    r = sub.add_parser("run")
    r.add_argument("--volumes", default="1000000,10000000,50000000")
    r.add_argument("--out", required=True)
    d = sub.add_parser("render")
    d.add_argument("result")
    d.add_argument("--page", help="rewrite the generated tables of this page in place")
    d.add_argument("--check", action="store_true", help="fail if the page tables differ from the result")
    args = parser.parse_args()
    return {"setup": cmd_setup, "teardown": cmd_teardown, "run": cmd_run, "render": cmd_render}[args.command](args)


if __name__ == "__main__":
    sys.exit(main())
