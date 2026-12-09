#!/usr/bin/env python3
"""End-to-end comparison of the analytics stores through the gateway.

scripts/bench-analytics-store.py measures the engines alone. This
harness runs the gateway binary itself against PostgreSQL and ClickHouse and
measures what an operator sees: the latency of the real admin endpoints with
each store (PostgreSQL as shipped, PostgreSQL with rollup reads, ClickHouse),
the cost of the copy on the inference path, the copy lag under load and after
a ClickHouse outage, the resources of both engines, and whether both stores
return the same answers.

    python3 scripts/bench-gateway-store.py setup
    python3 scripts/bench-gateway-store.py run --volumes 1000000,10000000 --out docs/benchmarks/gateway-store.json
    python3 scripts/bench-gateway-store.py teardown
    python3 scripts/bench-gateway-store.py render docs/benchmarks/gateway-store.json --page docs/benchmarks/analytics-store.md [--check]

Everything it creates carries the label cc-store-bench and the prefix
cc-store-bench-; teardown removes it and fails if anything remains. The
gateway and the load generator are built from this checkout into a temporary
directory and run as native processes; no provider is called (gwbench -mock
is the upstream).
"""
import argparse
import datetime as dt
import hashlib
import http.client
import json
import math
import os
import re
import secrets
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
LABEL = "cc-store-bench"
NET = "cc-store-bench"
PG = "cc-store-bench-pg"
CH = "cc-store-bench-ch"
PG_IMAGE = "postgres:16.15-alpine@sha256:0cefaabd882e42bcb2a2f3dc56d3ce4770560ba62fd7f197f1a2e008fd5731ab"
CH_IMAGE = "clickhouse/clickhouse-server:25.12.11.4@sha256:8a790dd3468db22b1d4e7b18a176f378ff5ff6053b9c48dd4ea1fa71a24c5ba6"
LIMITS = ["--cpus", "4", "--memory", "6g"]
PG_SETTINGS = ["shared_buffers=1536MB", "effective_cache_size=4GB", "work_mem=64MB", "maintenance_work_mem=1GB",
               "max_wal_size=8GB", "max_parallel_workers_per_gather=4", "random_page_cost=1.1"]
PG_PORT, CH_PORT, GW_PORT, MOCK_PORT = 55290, 59290, 18290, 18291
WORK = Path(tempfile.gettempdir()) / "cc-store-bench"
RUNS = 7  # measured runs per endpoint after one warm-up; p95 of 7 is the slowest run

# The same synthetic events as scripts/bench-analytics-store.py:
# 91 days before T0, 500 keys, 300 principals, 50 teams, 40 models on 8
# providers; 30% with an end user, 20% in a session.
T0 = dt.datetime(2026, 11, 1, tzinfo=dt.timezone.utc)
SPAN_DAYS = 91
END = T0 - dt.timedelta(hours=12)
CHUNK = 5_000_000
sys.path.insert(0, str(ROOT / "scripts"))
GENERATOR = None  # loaded from bench-analytics-store.py


def load_generator():
    global GENERATOR
    import importlib.util
    spec = importlib.util.spec_from_file_location("bench_analytics_store", ROOT / "scripts" / "bench-analytics-store.py")
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    GENERATOR = mod.GENERATOR


def run(args, stdin=None, timeout=7200, check=True):
    p = subprocess.run(args, input=stdin, capture_output=True, text=True, timeout=timeout)
    if check and p.returncode:
        raise RuntimeError(f"{args[:4]} exit {p.returncode}: {p.stderr.strip()[-400:]}")
    return p.stdout


def secret(name):
    path = WORK / name
    if not path.exists():
        WORK.mkdir(parents=True, exist_ok=True)
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w") as f:
            f.write(secrets.token_hex(16))
    return path.read_text().strip()


def psql(sql, timeout=7200):
    return run(["docker", "exec", "-i", PG, "psql", "-X", "-q", "-A", "-t", "-F", "|", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "bench"], sql, timeout)


def chq(sql, timeout=600):
    env = WORK / "ch.env"
    if not env.exists():
        fd = os.open(env, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
        with os.fdopen(fd, "w") as f:
            f.write("CLICKHOUSE_PASSWORD=" + secret("ch-password") + "\n")
    return run(["docker", "exec", "-i", "--env-file", str(env), CH, "clickhouse-client", "--user", "gateway", "--multiquery"], sql, timeout)


def at(moment):
    return moment.strftime("%Y-%m-%dT%H:%M:%SZ")


# The rollup build is the store's own statement, read from the file
# internal/store/bench_read_sql_test.go keeps equal to the store's text.
STORE_SQL = json.loads((ROOT / "scripts" / "bench-analytics-store.sql.json").read_text())


def rollup_seed(first_day, last_day):
    """The product's rollup build for whole days [first_day, last_day],
    bound as the store binds it: the build by instants, the markers by
    dates."""
    return ("PREPARE rollup_build AS " + STORE_SQL["rollup_build"] + ";\n"
            f"EXECUTE rollup_build('{first_day}T00:00:00Z','{last_day}T00:00:00Z');\n"
            "PREPARE rollup_days AS " + STORE_SQL["rollup_days"] + ";\n"
            f"EXECUTE rollup_days('{first_day}','{last_day}');\n")


# --- containers and processes -------------------------------------------------

def cmd_setup(_args):
    WORK.mkdir(parents=True, exist_ok=True)
    run(["docker", "network", "create", "--label", LABEL, NET])
    for volume in (PG, CH):
        run(["docker", "volume", "create", "--label", LABEL, volume])
    pg_cmd = [x for s in PG_SETTINGS for x in ("-c", s)]
    run(["docker", "run", "-d", "--name", PG, "--label", LABEL, "--network", NET, "-p", f"127.0.0.1:{PG_PORT}:5432", *LIMITS, "--shm-size", "2g",
         "--env-file", "/dev/stdin", "-e", "POSTGRES_DB=bench", "-v", f"{PG}:/var/lib/postgresql/data", PG_IMAGE, *pg_cmd],
        stdin="POSTGRES_PASSWORD=" + secret("pg-password") + "\n")
    run(["docker", "run", "-d", "--name", CH, "--label", LABEL, "--network", NET, "-p", f"127.0.0.1:{CH_PORT}:9000", *LIMITS,
         "--ulimit", "nofile=262144:262144", "--env-file", "/dev/stdin", "-e", "CLICKHOUSE_DB=gateway", "-e", "CLICKHOUSE_USER=gateway",
         "-v", f"{CH}:/var/lib/clickhouse", CH_IMAGE], stdin="CLICKHOUSE_PASSWORD=" + secret("ch-password") + "\n")
    for _ in range(120):
        ok_pg = subprocess.run(["docker", "exec", PG, "pg_isready", "-q", "-U", "postgres"], capture_output=True).returncode == 0
        ok_ch = subprocess.run(["docker", "exec", CH, "wget", "-qO-", "http://127.0.0.1:8123/ping"], capture_output=True).returncode == 0
        if ok_pg and ok_ch:
            break
        time.sleep(1)
    else:
        raise RuntimeError("engines did not become ready")
    build()
    gw = Gateway({})  # migrates the empty database
    gw.stop()
    return 0


def cmd_teardown(_args):
    for name in (PG, CH):
        subprocess.run(["docker", "rm", "-f", "-v", name], capture_output=True)
    for name in (PG, CH):
        subprocess.run(["docker", "volume", "rm", name], capture_output=True)
    subprocess.run(["docker", "network", "rm", NET], capture_output=True)
    left = run(["docker", "ps", "-a", "-q", "--filter", "label=" + LABEL]) + run(["docker", "volume", "ls", "-q", "--filter", "label=" + LABEL]) + \
        run(["docker", "network", "ls", "-q", "--filter", "label=" + LABEL])
    shutil.rmtree(WORK, ignore_errors=True)
    if left.strip():
        raise SystemExit("labelled resources remain: " + left.replace("\n", " "))
    return 0


def build():
    for name in ("gateway", "gwbench"):
        run(["go", "build", "-o", str(WORK / name), "./cmd/" + name], timeout=1800)
    if not (ROOT / "web" / "dist").exists():
        raise SystemExit("build the console first: npm --prefix web ci && npm --prefix web run build")


def revision():
    """The commit, and a hash of any uncommitted change to the measured
    code (the Go packages, modules and this harness)."""
    head = run(["git", "-C", str(ROOT), "rev-parse", "--short=8", "HEAD"]).strip()
    diff = run(["git", "-C", str(ROOT), "diff", "HEAD", "--", "internal", "cmd", "go.mod", "go.sum", "scripts/bench-gateway-store.py"])
    untracked = run(["git", "-C", str(ROOT), "ls-files", "--others", "--exclude-standard", "--", "internal", "cmd", "scripts/bench-gateway-store.py"])
    for name in sorted(untracked.split()):
        diff += name + "\n" + (ROOT / name).read_text()
    return head + ("+" + hashlib.sha256(diff.encode()).hexdigest()[:12] if diff else "")


BASE_FEATURES = ["ui", "chat_completions", "usage_analytics", "request_logs", "analytics_comparison",
                 "analytics_status_breakdown", "usage_tags", "end_user_tracking", "session_tracking", "request_log_status_code",
                 "request_timing", "durable_usage", "usage_valuation"]
MODES = {
    "postgresql": [],
    "postgresql_rollups": ["analytics_rollups", "analytics_rollup_reads"],
    "clickhouse": ["analytics_store_usage", "analytics_store_request_logs"],
}


class Gateway:
    """The gateway binary of this checkout with the given extra flags."""

    def __init__(self, extra):
        self.admin = secret("admin-token")
        self.client = "gw_" + secret("client-token")
        features = {f: True for f in BASE_FEATURES}
        features.update(extra)
        flags = "\n".join(f"  {k}: {'true' if v else 'false'}" for k, v in sorted(features.items()))
        config = f"""version: 1
listen: "127.0.0.1:{GW_PORT}"
logging:
  level: warn
features:
{flags}
storage:
  database_url_env: BENCH_DATABASE_URL
  database:
    tls:
      mode: disable
admin:
  token_sha256_env: BENCH_ADMIN_HASH
  session_key_env: BENCH_SESSION_KEY
  allow_insecure_http: true
keys:
  - id: bench
    principal: bench
    team: team_1
    kind: service_account
    sha256_env: BENCH_CLIENT_HASH
    allowed_models: [m]
    scopes: ["route:chat"]
providers:
  - id: mock
    protocol: openai
    base_url: http://127.0.0.1:{MOCK_PORT}/v1
    api_key_env: BENCH_MOCK_KEY
models:
  - id: m
    capabilities: [chat]
    targets: [{{provider: mock, model: "m@0ms,0ms"}}]
analytics_store:
  engine: clickhouse
  addresses: ["127.0.0.1:{CH_PORT}"]
  database: gateway
  username_env: BENCH_CH_USER
  password_env: BENCH_CH_PASSWORD
  tls:
    mode: disable
"""
        path = WORK / "gateway.yaml"
        path.write_text(config)
        env = dict(os.environ, GATEWAY_CONFIG=str(path),
                   BENCH_DATABASE_URL=f"postgres://postgres:{secret('pg-password')}@127.0.0.1:{PG_PORT}/bench?sslmode=disable",
                   BENCH_ADMIN_HASH=hashlib.sha256(self.admin.encode()).hexdigest(), BENCH_SESSION_KEY=secret("session-key") * 2,
                   BENCH_CLIENT_HASH=hashlib.sha256(self.client.encode()).hexdigest(), BENCH_MOCK_KEY="mock",
                   BENCH_CH_USER="gateway", BENCH_CH_PASSWORD=secret("ch-password"))
        try:
            probe = http.client.HTTPConnection("127.0.0.1", GW_PORT, timeout=1)
            probe.request("GET", "/health/live")
            probe.getresponse()
            raise RuntimeError(f"port {GW_PORT} is already served: stop the gateway left by an earlier run")
        except OSError:
            pass
        self.log = open(WORK / "gateway.log", "a")
        self.proc = subprocess.Popen([str(WORK / "gateway")], env=env, stdout=self.log, stderr=self.log)
        for _ in range(600):
            if self.proc.poll() is not None:
                raise RuntimeError("gateway exited; see " + str(WORK / "gateway.log"))
            try:
                c = http.client.HTTPConnection("127.0.0.1", GW_PORT, timeout=2)
                c.request("GET", "/health/ready")
                if c.getresponse().status == 200:
                    break
            except OSError:
                pass
            time.sleep(0.5)
        else:
            raise RuntimeError("gateway not ready")
        c = http.client.HTTPConnection("127.0.0.1", GW_PORT, timeout=10)
        c.request("POST", "/api/admin/login", json.dumps({"token": self.admin}), {"Content-Type": "application/json"})
        r = c.getresponse()
        r.read()
        cookie = r.getheader("Set-Cookie") or ""
        if r.status != 200 or not cookie:
            raise RuntimeError(f"login {r.status}")
        self.cookie = cookie.split(";")[0]
        self.conn = http.client.HTTPConnection("127.0.0.1", GW_PORT, timeout=120)

    def get(self, path):
        started = time.perf_counter()
        try:
            self.conn.request("GET", path, headers={"Cookie": self.cookie})
            r = self.conn.getresponse()
            body = r.read()
        except (OSError, http.client.HTTPException):
            self.conn = http.client.HTTPConnection("127.0.0.1", GW_PORT, timeout=120)
            raise
        return r.status, body, (time.perf_counter() - started) * 1000

    def status(self):
        code, body, _ = self.get("/api/admin/analytics-store")
        return json.loads(body) if code == 200 else {}

    def usage(self):
        out = run(["ps", "-o", "rss=,time=", "-p", str(self.proc.pid)]).split()
        rss_kib, cpu = int(out[0]), out[1]
        parts = [float(x) for x in re.split("[:]", cpu)]
        seconds = parts[-1] + (parts[-2] * 60 if len(parts) > 1 else 0) + (parts[-3] * 3600 if len(parts) > 2 else 0)
        return seconds, rss_kib / 1024

    def stop(self):
        self.proc.terminate()
        try:
            self.proc.wait(timeout=60)
        except subprocess.TimeoutExpired:
            self.proc.kill()
        self.log.close()


def cgroup(name):
    """CPU seconds and memory (MiB) of a container, from its cgroup."""
    out = run(["docker", "exec", name, "cat", "/sys/fs/cgroup/cpu.stat", "/sys/fs/cgroup/memory.current"])
    usage = int(re.search(r"usage_usec (\d+)", out).group(1)) / 1e6
    memory = int(out.strip().splitlines()[-1]) / 2**20
    return usage, memory


class Sampler(threading.Thread):
    """Peak memory of both engines and the gateway, and optional copy lag."""

    def __init__(self, gateway=None, lag=False, every=1.0):
        super().__init__(daemon=True)
        self.gateway, self.lag, self.every = gateway, lag, every
        self.stop_event = threading.Event()
        self.peak = {"postgresql": 0.0, "clickhouse": 0.0, "gateway": 0.0}
        self.lags, self.pending, self.count = [], [], 0
        self.start_cpu = {n: cgroup(c)[0] for n, c in (("postgresql", PG), ("clickhouse", CH))}
        self.start_gw = gateway.usage()[0] if gateway else 0.0
        self.t0 = time.monotonic()

    def run(self):
        while not self.stop_event.is_set():
            for n, c in (("postgresql", PG), ("clickhouse", CH)):
                try:
                    self.peak[n] = max(self.peak[n], cgroup(c)[1])
                except RuntimeError:
                    pass
            if self.gateway:
                try:
                    self.peak["gateway"] = max(self.peak["gateway"], self.gateway.usage()[1])
                except (RuntimeError, ValueError, IndexError):
                    pass
            self.count += 1
            if self.lag and self.gateway:
                v = self.gateway.statusq()
                if v.get("lag_seconds") is not None:
                    self.lags.append(v["lag_seconds"])
                    self.pending.append(v.get("copy", {}).get("pending_rows", 0))
            self.stop_event.wait(self.every)

    def finish(self):
        self.stop_event.set()
        self.join()
        elapsed = time.monotonic() - self.t0
        cpu = {n: cgroup(c)[0] - self.start_cpu[n] for n, c in (("postgresql", PG), ("clickhouse", CH))}
        out = {"elapsed_s": elapsed, "cpu_s": cpu, "peak_memory_mib": self.peak, "samples": self.count,
               "sample_interval_s": elapsed / max(self.count, 1)}
        if self.gateway:
            out["cpu_s"]["gateway"] = self.gateway.usage()[0] - self.start_gw
        return out


def statusq(self):
    # A separate connection: the sampler thread must not share the measured one.
    c = http.client.HTTPConnection("127.0.0.1", GW_PORT, timeout=10)
    try:
        c.request("GET", "/api/admin/analytics-store", headers={"Cookie": self.cookie})
        r = c.getresponse()
        body = r.read()
        return json.loads(body) if r.status == 200 else {}
    except (OSError, ValueError, http.client.HTTPException):
        return {}
    finally:
        c.close()


Gateway.statusq = statusq


# --- data ---------------------------------------------------------------------

def load(n):
    """The engine benchmark's events, then rollups for every complete day, as the
    product's own rollup build writes them."""
    report = {}
    psql("TRUNCATE gateway_usage_rollups, gateway_usage_rollup_days, gateway_usage_events, gateway_analytics_copy_gaps, gateway_analytics_copy_changes CASCADE;"
         "UPDATE gateway_analytics_copy_state SET enabled=false,truncate_pending=false,copied_through_id=0,caught_up_through=NULL;")
    started = time.monotonic()
    for first in range(1, n + 1, CHUNK):
        psql(GENERATOR.format(t0=T0.strftime("%Y-%m-%d %H:%M:%S+00"), span=SPAN_DAYS * 86400, n=n, start=first, end=min(n, first + CHUNK - 1)))
    psql(f"SELECT setval('gateway_usage_events_id_seq', {n});\nVACUUM (ANALYZE) gateway_usage_events;")
    report["load_ms"] = (time.monotonic() - started) * 1000
    first_day, last_day = (T0 - dt.timedelta(days=SPAN_DAYS)).date(), (T0 - dt.timedelta(days=1)).date()
    psql(rollup_seed(first_day, last_day) + "VACUUM (ANALYZE) gateway_usage_rollups;")
    return report


def sizes():
    pg = psql("SELECT pg_total_relation_size('gateway_usage_events'), pg_total_relation_size('gateway_usage_rollups'), pg_database_size('bench'), (SELECT count(*) FROM gateway_usage_events);").strip().split("|")
    ch = chq("SELECT sum(rows), sum(bytes_on_disk) FROM system.parts WHERE active AND database='gateway' AND table='gateway_usage_events_v1' FORMAT TSV").split()
    return {"postgresql_events_bytes": int(pg[0]), "postgresql_rollups_bytes": int(pg[1]), "postgresql_database_bytes": int(pg[2]), "postgresql_rows": int(pg[3]),
            "clickhouse_rows": int(ch[0]) if ch and ch[0] != "\\N" else 0, "clickhouse_bytes": int(ch[1]) if len(ch) > 1 and ch[1] != "\\N" else 0}


def samples():
    """A request, a trace and a session that exist, from the middle of the data."""
    rid, trace = psql("SELECT request_id, trace_id FROM gateway_usage_events ORDER BY id LIMIT 1 OFFSET (SELECT count(*)/2 FROM gateway_usage_events);").strip().split("|")
    session = psql("SELECT session_id FROM gateway_usage_events WHERE session_id IS NOT NULL AND occurred_at > TIMESTAMPTZ '2026-10-25' LIMIT 1;").strip()
    return rid, trace, session


def endpoints(rid, trace, session):
    def window(days):
        return {"from": at(END - dt.timedelta(days=days)), "to": at(END)}

    def q(path, **params):
        return path + "?" + urllib.parse.urlencode(params)
    out = []
    for days in (7, 30, 90):
        out.append(("view", f"view_{days}d", q("/api/admin/analytics", **window(days))))
    out.append(("rankings", "end_user_and_tag_ranking_30d", q("/api/admin/analytics", **window(30), tag_dimension="app")))
    out.append(("rankings", "end_user_and_tag_ranking_90d", q("/api/admin/analytics", **window(90), tag_dimension="app")))
    out.append(("filters", "team_model_90d", q("/api/admin/analytics", **window(90), team="team_1", model="model-0")))
    out.append(("filters", "tag_env_90d", q("/api/admin/analytics", **window(90), tags='{"env":"prod"}')))
    out.append(("logs", "log_first_page_90d", q("/api/admin/logs", **window(90), limit=50)))
    out.append(("logs", "log_team_errors_30d", q("/api/admin/logs", **window(30), team="team_3", status="error", limit=50)))
    out.append(("logs", "log_rare_filter_90d", q("/api/admin/logs", **window(90), provider="provider-7", operation="images", status_code=502, limit=50)))
    out.append(("logs", "log_offset_5000_90d", q("/api/admin/logs", **window(90), limit=50, offset=5000)))
    out.append(("lookups", "trace_90d", q("/api/admin/logs", **window(90), trace_id=trace, limit=50)))
    out.append(("lookups", "request_lookup", "/api/admin/requests/" + urllib.parse.quote(rid)))
    out.append(("sessions", "session_page_90d", q("/api/admin/logs", **window(90), session_id=session, limit=50)))
    out.append(("sessions", "session_summary_90d", q("/api/admin/sessions/" + urllib.parse.quote(session), **window(90))))
    return out


def pct(values, p):
    s = sorted(values)
    return s[max(0, math.ceil(p * len(s)) - 1)]


def measure(gw, catalog):
    results, bodies = {}, {}
    sampler = Sampler(gw)
    sampler.start()
    for group, name, path in catalog:
        gw.get(path)  # warm-up
        times, codes, sources = [], [], set()
        for _ in range(RUNS):
            code, body, ms = gw.get(path)
            times.append(ms)
            codes.append(code)
            if code == 200:
                try:
                    v = json.loads(body)
                except ValueError:
                    continue
                store = v.get("read_store") if isinstance(v, dict) else None
                source = "postgresql"
                if store:
                    source = store["source"] + (":" + store["fallback_reason"] if store.get("fallback_reason") else "")
                sources.add(source)
                # Every answer is kept with the store that gave it, so the
                # comparison never pairs PostgreSQL with PostgreSQL.
                bodies.setdefault(name, []).append((source, v))
        results[name] = {"group": group, "p50_ms": pct(times, 0.5), "p95_ms": pct(times, 0.95), "runs": len(times),
                         "statuses": sorted(set(codes)), "answered_by": sorted(sources)}
    return results, bodies, sampler.finish()


# --- equivalence --------------------------------------------------------------

def strip(v):
    if isinstance(v, dict):
        return {k: strip(x) for k, x in v.items() if k not in ("read_store", "rollup_coverage")}
    if isinstance(v, list):
        return [strip(x) for x in v]
    return v


def same(a, b):
    if isinstance(a, float) or isinstance(b, float):
        if not isinstance(a, (int, float)) or not isinstance(b, (int, float)):
            return False
        return a == b or abs(a - b) <= 1e-9 * max(abs(a), abs(b))
    if isinstance(a, dict) and isinstance(b, dict):
        return a.keys() == b.keys() and all(same(a[k], b[k]) for k in a)
    if isinstance(a, list) and isinstance(b, list):
        return len(a) == len(b) and all(same(x, y) for x, y in zip(a, b))
    if isinstance(a, str) and isinstance(b, str) and re.match(r"\d{4}-\d\d-\d\dT", a) and re.match(r"\d{4}-\d\d-\d\dT", b):
        try:
            return dt.datetime.fromisoformat(a.replace("Z", "+00:00")) == dt.datetime.fromisoformat(b.replace("Z", "+00:00"))
        except ValueError:
            return a == b
    return a == b


def equivalence(pg, ch, results_pg, results_ch):
    """Each ClickHouse answer against PostgreSQL's (as shipped): equal only
    when every one of them matches."""
    out = {}
    for name in results_ch:
        from_ch = [v for source, v in ch.get(name, []) if source == "clickhouse"]
        from_pg = [v for source, v in pg.get(name, []) if source == "postgresql"]
        if not from_ch:
            out[name] = "postgresql_in_both_modes"
        elif not from_pg:
            out[name] = "postgresql_did_not_answer"
        else:
            out[name] = "equal" if all(same(strip(from_pg[0]), strip(v)) for v in from_ch) else "different"
    return out


# --- write side ---------------------------------------------------------------

def wait_current(gw, timeout=7200):
    started = time.monotonic()
    while time.monotonic() - started < timeout:
        v = gw.statusq()
        if v.get("state") == "current" and v.get("copy", {}).get("pending_rows", 1) == 0:
            return (time.monotonic() - started) * 1000, v
        time.sleep(0.5)
    raise RuntimeError("copy did not catch up")


def gwbench(requests, concurrency):
    cfg = WORK / "bench.json"
    cfg.write_text(json.dumps({"targets": [{"name": "gateway", "base_url": f"http://127.0.0.1:{GW_PORT}/v1", "model": "m", "key_env": "BENCH_KEY", "http1": True}],
                               "options": {"requests": requests, "concurrency": concurrency, "rounds": 1, "warmup": 200, "max_tokens": 16, "prompt": "hello"}}))
    p = subprocess.run([str(WORK / "gwbench"), "-config", str(cfg)], capture_output=True, text=True, timeout=3600,
                       env=dict(os.environ, BENCH_KEY="gw_" + secret("client-token")))
    if p.returncode:
        raise RuntimeError("gwbench: " + p.stderr[-400:])
    report = json.loads(p.stdout)
    if isinstance(report, list):  # one report per concurrency level
        report = report[0]
    stats = report["results"][0]
    return stats


ROUNDS = 3  # alternating copy-on / copy-off rounds
LOAD_REQUESTS = 50000


def one_round(label):
    gw = Gateway({f: True for f in MODES["clickhouse"]} if label == "copy_on" else {})
    try:
        if label == "copy_on":
            wait_current(gw)
        gwbench(2000, 32)  # warm the process and the pools
        # The status endpoint is polled in both modes, so both pay its cost.
        sampler = Sampler(gw, lag=True, every=0.25)
        sampler.start()
        stats = gwbench(LOAD_REQUESTS, 32)
        res = sampler.finish()
        ok = stats["requests"] - stats["errors"]
        entry = {"requests": stats["requests"], "errors": stats["errors"], "requests_per_second": stats["requests_per_second"],
                 "latency_ms": stats["latency_ms"], "gateway_cpu_ms_per_request": res["cpu_s"]["gateway"] * 1000 / max(ok, 1),
                 "gateway_peak_rss_mib": res["peak_memory_mib"]["gateway"], "postgresql_cpu_ms_per_request": res["cpu_s"]["postgresql"] * 1000 / max(ok, 1),
                 "clickhouse_cpu_s": res["cpu_s"]["clickhouse"], "elapsed_s": res["elapsed_s"], "sample_interval_s": res["sample_interval_s"]}
        if label == "copy_on" and sampler.lags:
            entry["lag_s"] = sampler.lags
            entry["drain_after_load_ms"], _ = wait_current(gw)
        return entry, gw
    except BaseException:
        gw.stop()
        raise


def summary(values):
    s_ = sorted(values)
    return {"median": s_[len(s_) // 2], "min": s_[0], "max": s_[-1]}


def write_side():
    mock = subprocess.Popen([str(WORK / "gwbench"), "-mock", f"127.0.0.1:{MOCK_PORT}"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    rounds = {"copy_on": [], "copy_off": []}
    out = {"rounds": ROUNDS, "requests_per_round": LOAD_REQUESTS}
    try:
        for _ in range(60):
            try:
                c = http.client.HTTPConnection("127.0.0.1", MOCK_PORT, timeout=1)
                c.request("GET", "/")
                c.getresponse().read()
                break
            except OSError:
                time.sleep(0.2)
        else:
            raise RuntimeError("mock provider did not start")
        for _ in range(ROUNDS):
            for label in ("copy_on", "copy_off"):
                entry, gw = one_round(label)
                gw.stop()
                rounds[label].append(entry)
        for label, entries in rounds.items():
            agg = {k: summary([e[k] for e in entries]) for k in ("requests_per_second", "gateway_cpu_ms_per_request", "gateway_peak_rss_mib",
                                                                  "postgresql_cpu_ms_per_request", "clickhouse_cpu_s", "sample_interval_s")}
            agg["latency_p50_ms"] = summary([e["latency_ms"]["p50"] for e in entries])
            agg["latency_p99_ms"] = summary([e["latency_ms"]["p99"] for e in entries])
            agg["errors"] = sum(e["errors"] for e in entries)
            if label == "copy_on":
                lags = [x for e in entries for x in e["lag_s"]]
                agg["lag_s"] = {"p50": pct(lags, 0.5), "p95": pct(lags, 0.95), "max": max(lags), "samples": len(lags)}
                agg["drain_after_load_ms"] = summary([e["drain_after_load_ms"] for e in entries])
            out[label] = agg
        gw = Gateway({f: True for f in MODES["clickhouse"]})
        try:
            wait_current(gw)
            out["outage"] = outage(gw)
        finally:
            gw.stop()
    finally:
        mock.terminate()
        mock.wait(timeout=30)
    return out


def outage(gw, pause_s=60):
    """Load at c=8 throughout, in chunks timed on their own; ClickHouse paused
    for pause_s in the middle; the Usage view and a log page read every 2 s
    from the start of the pause until the copy is current again."""
    stop = threading.Event()
    chunks, failure = [], []

    def load_loop():
        try:
            while not stop.is_set():
                started = time.monotonic()
                st = gwbench(5000, 8)
                chunks.append({"start": started, "end": time.monotonic(), "requests": st["requests"], "errors": st["errors"]})
        except BaseException as e:  # reported after the outage
            failure.append(repr(e))
    loader = threading.Thread(target=load_loop, daemon=True)
    loader.start()
    time.sleep(20)
    view = "/api/admin/analytics?" + urllib.parse.urlencode({"from": at(END - dt.timedelta(days=7)), "to": at(END)})
    logs = "/api/admin/logs?" + urllib.parse.urlencode({"from": at(END - dt.timedelta(days=90)), "to": at(END), "limit": 50})
    reads = []
    worst_pending, worst_lag = 0, 0.0

    def read_both(phase):
        for name, path in (("view_7d", view), ("log_first_page_90d", logs)):
            try:
                code, body, ms = gw.get(path)
            except (OSError, http.client.HTTPException):
                code, body, ms = 0, b"", 0.0
            source = ""
            if code == 200:
                store = json.loads(body).get("read_store") or {}
                source = store.get("source", "") + (":" + store["fallback_reason"] if store.get("fallback_reason") else "")
            reads.append({"phase": phase, "endpoint": name, "status": code, "ms": ms, "answered_by": source})

    run(["docker", "pause", CH])
    paused_at = time.monotonic()
    try:
        while time.monotonic() - paused_at < pause_s:
            v = gw.statusq()
            worst_pending = max(worst_pending, v.get("copy", {}).get("pending_rows", 0) or 0)
            worst_lag = max(worst_lag, v.get("lag_seconds") or 0)
            read_both("paused")
            time.sleep(2)
    finally:
        run(["docker", "unpause", CH])
    resumed = time.monotonic()
    while True:
        v = gw.statusq()
        worst_pending = max(worst_pending, v.get("copy", {}).get("pending_rows", 0) or 0)
        lag = v.get("lag_seconds")
        if lag is not None:
            worst_lag = max(worst_lag, lag)
        if v.get("state") == "current" and lag is not None and lag < 5:
            break
        if time.monotonic() - resumed > 1800:
            raise RuntimeError("no catch-up after the outage")
        read_both("catching_up")
        time.sleep(2)
    caught = time.monotonic()
    time.sleep(20)
    read_both("after")
    stop.set()
    loader.join()
    if failure:
        raise RuntimeError("load during the outage failed: " + failure[0])

    def rate(lo, hi):
        inside = [c for c in chunks if c["start"] >= lo and c["end"] <= hi]
        n = sum(c["requests"] for c in inside)
        t = sum(c["end"] - c["start"] for c in inside)
        return {"requests_per_second": n / t if t else None, "errors": sum(c["errors"] for c in inside), "chunks": len(inside)}

    def read_summary(phase):
        rs = [r for r in reads if r["phase"] == phase]
        return {"reads": len(rs), "statuses": sorted({r["status"] for r in rs}), "answered_by": sorted({r["answered_by"] for r in rs if r["answered_by"]}),
                "max_ms": max((r["ms"] for r in rs), default=0.0)}
    return {"pause_s": pause_s, "catch_up_ms": (caught - resumed) * 1000, "max_pending_rows": worst_pending, "pending_rows_capped_at": 100000,
            "max_lag_s": worst_lag, "load_before": rate(0, paused_at), "load_paused": rate(paused_at, resumed), "load_after": rate(caught, float("inf")),
            "reads_paused": read_summary("paused"), "reads_catching_up": read_summary("catching_up"), "reads_after": read_summary("after"),
            "errors_total": sum(c["errors"] for c in chunks)}


# --- run ----------------------------------------------------------------------

def run_volume(n, write):
    out = {"events": n, "load": load(n)}
    rid, trace, session = samples()
    catalog = endpoints(rid, trace, session)
    modes = {}
    for mode in ("clickhouse", "postgresql", "postgresql_rollups"):
        gw = Gateway({f: True for f in MODES[mode]})
        try:
            if mode == "clickhouse":
                ms, status = wait_current(gw)
                out["initial_copy"] = {"ms": ms, "events_per_second": n / (ms / 1000)}
                # At rest: copy current, no reads, 10 s.
                start = {k: cgroup(c) for k, c in (("postgresql", PG), ("clickhouse", CH))}
                time.sleep(10)
                end = {k: cgroup(c) for k, c in (("postgresql", PG), ("clickhouse", CH))}
                out["at_rest"] = {k + "_cpu_percent": (end[k][0] - start[k][0]) * 10 for k in start}
                out["at_rest"].update({k + "_memory_mib": end[k][1] for k in end})
            results, bodies, res = measure(gw, catalog)
            modes[mode] = {"endpoints": results, "resources": res}
            if mode == "clickhouse":
                ch_bodies = bodies
            elif mode == "postgresql":
                pg_bodies = bodies
        finally:
            gw.stop()
    out["modes"] = modes
    out["sizes"] = sizes()
    out["equivalence"] = equivalence(pg_bodies, ch_bodies, modes["postgresql"]["endpoints"], modes["clickhouse"]["endpoints"])
    if write:
        out["write_side"] = write_side()
    return out


def cmd_run(args):
    load_generator()
    build()
    result = {"harness_sha256": hashlib.sha256(Path(__file__).read_bytes()).hexdigest(), "revision": revision(),
              "date": dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%d"), "runs_per_endpoint": RUNS,
              "engines": {"postgresql": PG_IMAGE, "clickhouse": CH_IMAGE, "limits": " ".join(LIMITS), "postgresql_settings": PG_SETTINGS},
              "host": run(["sysctl", "-n", "machdep.cpu.brand_string"], check=False).strip() + ", " + run(["sysctl", "-n", "hw.ncpu"], check=False).strip() + " CPUs",
              "volumes": []}
    for i, n in enumerate(int(v) for v in args.volumes.split(",")):
        free = shutil.disk_usage("/").free / 2**30
        if free < 10:
            raise SystemExit(f"only {free:.1f} GiB free; stopping before {n} events")
        print(f"volume {n}", file=sys.stderr, flush=True)
        result["volumes"].append(run_volume(n, write=i == 0))
        Path(args.out).write_text(json.dumps(result, indent=1) + "\n")
    return 0


# --- render -------------------------------------------------------------------

BEGIN = "<!-- generated by scripts/bench-gateway-store.py from gateway-store.json: do not edit below -->"
END_MARK = "<!-- end of gateway tables -->"


def ms(v):
    if v >= 100:
        return f"{v:,.0f}"
    if v >= 10:
        return f"{v:.1f}"
    return f"{v:.2f}"


def gib(b):
    return f"{b / 2**30:.2f} GiB"


def span(d, fmt):
    return f"{fmt(d['median'])} ({fmt(d['min'])}–{fmt(d['max'])})"


def answered(sources):
    names = {"clickhouse": "ClickHouse", "postgresql": "PostgreSQL"}
    return ", ".join(names.get(x.split(":")[0], x) + (" (" + x.split(":")[1].replace("_", " ") + ")" if ":" in x else "") for x in sources)


def tables(data):
    lines = [f"Measured {data['date']} at `{data['revision']}` (commit, and a hash of uncommitted changes to the measured code) on {data['host']}; engines `{data['engines']['limits']}` each; "
             f"{data['runs_per_endpoint']} runs per endpoint after one warm-up (p95 of seven runs is the slowest). A cell marked 503 mixes answers and 5 s timeouts in its percentiles; "
             "a ClickHouse cell that names another store was answered, in some runs, by it."]
    for v in data["volumes"]:
        lines += ["", f"### {v['events']:,} events, through the gateway", ""]
        lines += ["| Endpoint | PostgreSQL p50 / p95 ms | PostgreSQL, rollup reads p50 / p95 ms | ClickHouse p50 / p95 ms | Same answer |", "|---|---:|---:|---:|---|"]
        m = v["modes"]
        for name in m["postgresql"]["endpoints"]:
            def cell(mode):
                e = m[mode]["endpoints"][name]
                txt = f"{ms(e['p50_ms'])} / {ms(e['p95_ms'])}"
                if e["statuses"] != [200]:
                    txt += " (" + ", ".join(str(x) for x in e["statuses"]) + ")"
                if mode == "clickhouse" and e["answered_by"] != ["clickhouse"]:
                    txt += " (" + answered(e["answered_by"]) + ")"
                return txt
            lines.append(f"| `{name}` | {cell('postgresql')} | {cell('postgresql_rollups')} | {cell('clickhouse')} | {v['equivalence'].get(name, '—').replace('_', ' ')} |")
        s_, rest = v["sizes"], v["at_rest"]
        lines += ["", "| Resources | PostgreSQL | ClickHouse |", "|---|---:|---:|",
                  f"| Disk: events table and indexes / copied table | {gib(s_['postgresql_events_bytes'])} (rollups {gib(s_['postgresql_rollups_bytes'])}) | {gib(s_['clickhouse_bytes'])} |",
                  f"| At rest, copy current (10 s): CPU / memory (cgroup, page cache included) | {rest['postgresql_cpu_percent']:.1f}% / {rest['postgresql_memory_mib']:,.0f} MiB | {rest['clickhouse_cpu_percent']:.1f}% / {rest['clickhouse_memory_mib']:,.0f} MiB |"]
        for mode, label in (("postgresql", "PostgreSQL as shipped"), ("postgresql_rollups", "PostgreSQL, rollup reads"), ("clickhouse", "ClickHouse")):
            r = m[mode]["resources"]
            lines.append(f"| During the endpoint runs with reads on {label} ({r['elapsed_s']:.0f} s): CPU / peak memory | {r['cpu_s']['postgresql']:.1f} s / {r['peak_memory_mib']['postgresql']:,.0f} MiB | {r['cpu_s']['clickhouse']:.1f} s / {r['peak_memory_mib']['clickhouse']:,.0f} MiB |")
        ic = v.get("initial_copy")
        if ic:
            lines.append(f"| Initial copy through the gateway (default batch 5,000) | — | {ic['ms'] / 1000:,.1f} s ({ic['events_per_second']:,.0f} events/s) |")
        w = v.get("write_side")
        if w:
            on, off = w["copy_on"], w["copy_off"]
            lines += ["", f"### Inference path with the copy on and off ({v['events']:,} events stored, instant upstream, c=32)", "",
                      f"{w['rounds']} alternating rounds of {w['requests_per_round']:,} requests per condition; median (min–max) of the rounds.", "",
                      "| | Copy off | Copy on |", "|---|---:|---:|"]
            rows = [("Requests per second", "requests_per_second", lambda x: f"{x:,.0f}"),
                    ("Latency p50 ms", "latency_p50_ms", ms), ("Latency p99 ms", "latency_p99_ms", ms),
                    ("Gateway CPU per request", "gateway_cpu_ms_per_request", lambda x: f"{x:.3f} ms"),
                    ("Gateway peak RSS", "gateway_peak_rss_mib", lambda x: f"{x:,.0f} MiB"),
                    ("PostgreSQL CPU per request", "postgresql_cpu_ms_per_request", lambda x: f"{x:.3f} ms"),
                    ("ClickHouse CPU in the round", "clickhouse_cpu_s", lambda x: f"{x:.1f} s")]
            for label, key, f in rows:
                lines.append(f"| {label} | {span(off[key], f)} | {span(on[key], f)} |")
            lines.append(f"| Errors | {off['errors']} | {on['errors']} |")
            lag = on["lag_s"]
            lines.append(f"| Copy lag during the rounds p50 / p95 / max | — | {lag['p50']:.1f} / {lag['p95']:.1f} / {lag['max']:.1f} s ({lag['samples']} samples, one every {on['sample_interval_s']['median']:.2f} s) |")
            lines.append(f"| Copy current again after a round | — | {span(on['drain_after_load_ms'], lambda x: f'{x / 1000:.1f} s')} |")
            o = w["outage"]
            paused, catching = o["reads_paused"], o["reads_catching_up"]
            before, during = o["load_before"]["requests_per_second"], o["load_paused"]["requests_per_second"]
            lines += ["", f"**ClickHouse outage** (load at c=8 throughout; ClickHouse paused for {o['pause_s']} s, then resumed):", "",
                      f"- **Inference:** {before:,.0f} requests/s before the pause and {during:,.0f} during it, with {o['errors_total']} errors in all.",
                      f"- **Copy:** current again {o['catch_up_ms'] / 1000:.1f} s after the resume; the lag peaked at {o['max_lag_s']:.0f} s and the backlog at "
                      f"{o['max_pending_rows']:,} events{' (the counter stops at 100,000)' if o['max_pending_rows'] >= 100000 else ''}.",
                      f"- **Reads during the pause:** {paused['reads']} reads of the Usage view and a log page answered with status {', '.join(str(x) for x in paused['statuses'])} "
                      f"from {answered(paused['answered_by']) or 'no store'}, the slowest in {paused['max_ms']:,.0f} ms.",
                      f"- **Reads while the copy caught up:** {catching['reads']} reads answered with status {', '.join(str(x) for x in catching['statuses']) or '—'} from {answered(catching['answered_by']) or '—'}."]
    return "\n".join(lines)


def cmd_render(args):
    data = json.loads(Path(args.result).read_text())
    block = BEGIN + "\n\n" + tables(data) + "\n\n" + END_MARK
    page = Path(args.page).read_text()
    if page.count(BEGIN) != 1 or page.count(END_MARK) != 1:
        raise SystemExit(args.page + ": gateway table markers missing")
    updated = page[:page.index(BEGIN)] + block + page[page.index(END_MARK) + len(END_MARK):]
    if args.check:
        if updated != page:
            raise SystemExit(args.page + " differs from " + args.result)
        return 0
    Path(args.page).write_text(updated)
    return 0


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    sub.add_parser("setup")
    sub.add_parser("teardown")
    r = sub.add_parser("run")
    r.add_argument("--volumes", default="1000000,10000000")
    r.add_argument("--out", required=True)
    d = sub.add_parser("render")
    d.add_argument("result")
    d.add_argument("--page", required=True)
    d.add_argument("--check", action="store_true")
    args = parser.parse_args()
    return {"setup": cmd_setup, "teardown": cmd_teardown, "run": cmd_run, "render": cmd_render}[args.command](args)


if __name__ == "__main__":
    sys.exit(main())
