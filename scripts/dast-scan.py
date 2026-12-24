#!/usr/bin/env python3
"""Attack a running gateway with the OWASP ZAP API scan and fail on any finding.

Static analysis reads the code; this drives the real binary. It builds the
gateway from this tree, starts it on loopback with the shipped configuration
against a database of its own and a local stand-in provider, and lets the
pinned ZAP image import api/openapi.yaml and attack every operation:
SQL injection, command injection, path traversal, cross-site scripting,
server-side template injection, CRLF injection, external redirects and the
passive header and leakage rules.

  target    the binary built here (or --binary), config/gateway.yaml with only
            the listener, the provider address and admin.token_bearer changed;
            secrets generated for the run and gone with it. Nothing leaves
            the machine: the provider is a local stand-in, never a paid call.
  profiles  shipped attacks the configuration as it ships, where most
            optional features are off and answer 404 before their handlers
            run. all-flags turns on every flag the configuration validates
            with (one at a time, kept when `gateway validate` accepts it),
            so those handlers are attacked too; the flags it leaves off need
            a service or trust setting and are printed.
  identity  two credentials, so the scan gets past authentication: a team's
            service key on the inference API and the administrator token on
            /api/v1/admin/. The scan refuses to start unless both answer 200.
  database  a database created for the run on the gate's owned PostgreSQL
            (GATEWAY_TEST_DATABASE_URL) and dropped afterwards: an
            administrator's attack writes whatever it can.
  scanner   zaproxy/zap-stable pinned by tag and digest (ZAP_IMAGE), started
            with -silent so it never updates its rules: the image is the rule
            set. Container and database are removed by the names recorded.
  scope     every operation of the contract except the emergency stop
            (NOT_ATTACKED): engaging it would refuse the rest of the scan.
            Both credentials must still answer 200 when the scan ends.
  verdict   every alert of risk Low or higher fails unless scripts/dast-exceptions.yaml
            accepts its rule on that exact method and path with a statement.
            Informational alerts and the scan script's two status-code
            alerts (NOT_JUDGED) are counted, not judged: server errors are
            read from the gateway's own log, where any 5xx other than 503
            fails and 503 is bounded. A gateway that crashed or logged a
            panic, a scan that imported too few operations, a malformed
            report or a timeout is a failure.

--self-test proves the scanner can see: the same pinned image against a
deliberately vulnerable local endpoint must report its planted
SQL injection and missing header, and the verdict must fail on them.

Usage: dast-scan.py [--profile shipped|all-flags] [--binary PATH] [--max-minutes N] [--report DIR]
       dast-scan.py --self-test
Needs Docker, Go and GATEWAY_TEST_DATABASE_URL (scripts/with-test-services.py).
"""
import argparse
import hashlib
import http.server
import json
import os
import platform
import re
import secrets
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
ZAP_IMAGE = "zaproxy/zap-stable:2.17.1@sha256:d0fa70b1d435b883ed66ab97f8b50a5406dc75e9fbaeef80a8884293c8f9437c"
# The PostgreSQL client comes from the image the owned fixture already runs.
COMPOSE = "deploy/validation/test-services/compose.yaml"
EXCEPTIONS = "scripts/dast-exceptions.yaml"
OPENAPI = "api/openapi.yaml"
CONFIG = "config/gateway.yaml"
ADMIN_PREFIX = "/api/v1/admin/"
# ZAP risk codes: 0 informational, 1 low, 2 medium, 3 high.
FAIL_FROM = 1
RISK = {0: "informational", 1: "low", 2: "medium", 3: "high"}
# The scan must import most of the contract: fewer means it read another file
# or the import broke, and a short scan would pass for the wrong reason.
MIN_IMPORTED_SHARE = 0.8
# Operations left out of what ZAP attacks, each because calling it switches
# the target off for the rest of the scan and everything after it would be
# refused untested. The scan fails when one is no longer in the contract.
NOT_ATTACKED = {
    "/api/v1/admin/panic": "the emergency stop: once engaged, the whole inference API answers 503",
}
# A Go panic, recovered by the request handler or not.
PANIC = re.compile(r'"panic in request"|^panic: |goroutine [0-9]+ \[running\]', re.M)
# Two alerts of the scan script itself are not judged: they restate a status
# code or a content type, with no attack behind them. Server errors are
# judged from the gateway's own log instead (server_errors).
NOT_JUDGED = {
    "100000": "a client or server error status was returned: judged from the gateway's log",
    "100001": "an answer that is not JSON: the console and the OAuth callback are HTML pages",
}
# One heuristic of ZAP's SQL injection rule is not judged either: it reports
# an operation whose answer differs between two requests that carry a "true"
# and a "false" condition, with no evidence from the database. Here answers
# differ for other reasons: a compare-and-swap write answers 409 the second
# time, an audit list grows while the scan runs, an inference route shapes
# its answer by the request. Which operation trips it changes from run to
# run. The same rule's error-based findings (a database message in the
# answer) and the time-based rules are judged. What replaces the heuristic
# is deterministic and runs in every gate mode: every statement the stores
# send is built only from constants and reviewed fragments
# (TestStoreSQLIsBuiltFromConstants in internal/store), and only the stores
# send statements (TestOnlyTheStoresSendSQL). The release scan's gosec
# rules for SQL string building do not see this code's driver calls and are
# not relied on for it.
BOOLEAN_SQLI = ("40018", "The page results were successfully manipulated using the boolean conditions")
# 503 is the gateway failing closed when its database misses a bound, which
# an attack at full speed on a busy host can cause. More than this share of
# the scan's requests means the target was down for part of it.
MAX_UNAVAILABLE_SHARE = 0.01
# The share of shipped-off flags required in the all-flags profile.
MIN_FLAGS_ON_SHARE = 0.85
PROFILES = ("shipped", "all-flags")
# The two passes (passes() below), each a CI job of its own with --pass: the
# same rules and floors, judged on the part of the contract the pass attacks.
PASSES = ("inference", "admin")
# The alias of the shipped configuration the scan calls. The contract's model
# fields carry no example, so ZAP would send a made-up name that every route
# refuses with 403 before its handler runs: the copy of the contract ZAP
# reads names this alias instead, and the alias is given every capability the
# configuration validates with, so each inference route reaches the stand-in
# provider.
SCAN_ALIAS = "chat-default"
CAPABILITIES = ("audio_speech", "audio_transcriptions", "chat", "code_assist", "decisions", "embeddings", "fine_tuning", "gemini_decisions",
                "generate_content", "image_edits", "images", "interactions", "messages", "moderations", "ocr", "passthrough",
                "realtime", "rerank", "responses", "systemone", "video")
# The scopes of the scan's key and of its team's policy in the shipped file,
# each widened by one scope per capability (and tool execution) that the
# configuration validates with: a team's policy narrows its keys.
SHIPPED_SCOPES = ('    scopes: ["mcp:read", "route:*"]\n',
                  '    scopes: ["route:models", "route:chat", "route:responses", "mcp:read"]\n')
EXTRA_SCOPES = ("route:models", "mcp:execute", "agents:invoke")
# A team policy holds at most 16 scopes, fewer than there are capabilities:
# the scopes the routes of REACHES_PROVIDER need are granted first, or a new
# capability ahead of them in CAPABILITIES pushes one out and its route
# answers 403.
PROVIDER_SCOPES = ("route:chat", "route:messages", "route:embeddings", "route:moderations", "route:images",
                   "route:audio_speech", "route:decisions")
# Flags the all-flags profile leaves off although they validate: each one
# turns the scan's own requests away until data the scan does not create
# exists, so with it on the handlers behind it would go unattacked.
ALL_FLAGS_LEFT_OFF = {
    "plan_entitlements": "every inference route answers 403 entitlement_forbidden until a plan grants the feature to the team",
}
# Coverage floors per profile, each a little under what the profile reached
# when it was written (see https://m7gtw.com/docs/security/secure-development/): the share of the
# gateway's routes that answered something other than 401, 403, 404 or 405
# at least once, and the routes that must have answered 2xx, which an
# inference route does only when the request reached the provider.
NOT_REACHED = (401, 403, 404, 405)
MIN_ROUTES_REACHED = {"shipped": 0.10, "all-flags": 0.55}
REACHES_PROVIDER = ("POST /v1/chat/completions", "POST /v1/messages", "POST /v1/embeddings", "POST /v1/moderations",
                    "POST /v1/images/generations", "POST /v1/audio/speech", "POST /v1/decisions")
# Admin routes the scan's own credential probe does not call: a 2xx on them
# says the administrator token reached ZAP's requests, not only the probe.
REACHES_ADMIN = ("GET /api/v1/admin/keys", "GET /api/v1/admin/config", "GET /api/v1/admin/audit")
MUST_ANSWER_2XX = {"shipped": REACHES_PROVIDER + REACHES_ADMIN, "all-flags": REACHES_PROVIDER + REACHES_ADMIN}
RULE_ID = re.compile(r"^[0-9]{1,6}(-[0-9]+)?$")
ACCEPTED_PATH = re.compile(r"^(GET|POST|PUT|PATCH|DELETE|HEAD|OPTIONS) (/\S*|\*)$")
SELF_TEST_RULES = {"40018": "the planted SQL injection", "10021": "the planted missing X-Content-Type-Options"}


class ScanError(Exception):
    """No verdict, or a failed one: always exit 1."""


# ------------------------------------------------------------ exceptions and verdict

def parse_exceptions(text):
    """The strict YAML subset of scripts/dast-exceptions.yaml.

    rules:
      - id: <ZAP plugin id>
        name: <the alert's name, for the reader>
        paths:
          - <METHOD> <path>     the exact method and path the alert was read on
        statement: <why it is accepted, one line>
        flaky: true           only for an alert that depends on timing

    An entry no run reports fails as unused, unless it is flaky: a rule
    that compares two answers of a stateful operation reports by timing.
    A path is the request path without the query string. An entry accepts
    only the pairs it lists: the same alert on another operation fails.
    """
    entries, current, in_paths, seen_root = [], None, False, False
    for number, raw in enumerate(text.splitlines(), 1):
        line = raw.rstrip()
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        if line == "rules: []" and not seen_root:
            seen_root = True
            continue
        if line == "rules:":
            seen_root = True
            continue
        if not seen_root:
            raise ScanError(f"{EXCEPTIONS} line {number}: expected 'rules:' first")
        match = re.fullmatch(r'  - id: "?([^"\s]+)"?', line)
        if match:
            current = {"id": match[1], "name": "", "paths": [], "statement": "", "flaky": False, "line": number}
            entries.append(current)
            in_paths = False
            continue
        if current is None:
            raise ScanError(f"{EXCEPTIONS} line {number}: expected '  - id: <plugin id>'")
        match = re.fullmatch(r"    name: (\S.*)", line)
        if match:
            current["name"], in_paths = match[1].strip(), False
            continue
        if line == "    paths:":
            in_paths = True
            continue
        match = re.fullmatch(r"      - (\S+ \S+)", line)
        if match and in_paths:
            current["paths"].append(match[1])
            continue
        match = re.fullmatch(r"    statement: (\S.*)", line)
        if match:
            current["statement"] = f"{current['statement']} {match[1].strip()}".strip()
            in_paths = False
            continue
        if line == "    flaky: true":
            current["flaky"], in_paths = True, False
            continue
        raise ScanError(f"{EXCEPTIONS} line {number}: not part of the format")
    ids = set()
    for entry in entries:
        where = f"{EXCEPTIONS}: exception for {entry['id']} (line {entry['line']})"
        if not RULE_ID.fullmatch(entry["id"]):
            raise ScanError(f"{where}: the id is a ZAP plugin id")
        if entry["id"] in ids:
            raise ScanError(f"{where}: one entry per rule; add the path to its paths")
        ids.add(entry["id"])
        if not entry["paths"]:
            raise ScanError(f"{where}: no paths; every accepted method and path is named")
        for path in entry["paths"]:
            if not ACCEPTED_PATH.fullmatch(path) or ("*" in path and not path.endswith(" *")):
                raise ScanError(f"{where}: {path!r} is not '<METHOD> /path'")
            if path.endswith(" *"):
                raise ScanError(f"{where}: paths are exact, never patterns")
        if len(set(entry["paths"])) != len(entry["paths"]):
            raise ScanError(f"{where}: duplicate path")
        if len(entry["statement"]) < 20:
            raise ScanError(f"{where}: the statement must say why the alert is accepted")
    return entries


def alerts(report):
    """[(plugin id, name, risk code, {"METHOD /path", ...})] from ZAP's JSON report."""
    try:
        found = {}
        for site in report["site"]:
            for alert in site.get("alerts", []):
                identifier, risk = str(alert["pluginid"]), int(alert["riskcode"])
                if not RULE_ID.fullmatch(identifier) or risk not in RISK:
                    raise ValueError("alert without a plugin id or risk")
                where, heuristic = set(), set()
                for instance in alert.get("instances", []):
                    request = f"{instance['method'].upper()} {urllib.parse.urlsplit(instance['uri']).path or '/'}"
                    if identifier == BOOLEAN_SQLI[0] and not instance.get("evidence") and BOOLEAN_SQLI[1] in str(instance.get("otherinfo", "")):
                        heuristic.add(request)
                    else:
                        where.add(request)
                if not where and not heuristic:
                    raise ValueError(f"alert {identifier} names no request")
                name = str(alert.get("alert") or alert.get("name") or "")
                if heuristic:
                    _, old_where = found.get((identifier, name + " (boolean heuristic, not judged)", 0), (None, set()))
                    found[(identifier, name + " (boolean heuristic, not judged)", 0)] = (None, old_where | heuristic)
                if not where:
                    continue
                # One plugin can raise alerts of different names and risks.
                _, old_where = found.get((identifier, name, risk), (None, set()))
                found[(identifier, name, risk)] = (None, old_where | where)
        return [(identifier, name, risk, found[(identifier, name, risk)][1]) for identifier, name, risk in sorted(found)]
    except (KeyError, TypeError, ValueError, AttributeError) as error:
        raise ScanError(f"the ZAP report is malformed ({error})") from None


def verdict(report, exceptions):
    """(failures, informational count, accepted count) for a report and the parsed exceptions."""
    accepted = {entry["id"]: set(entry["paths"]) for entry in exceptions}
    failures, informational, used = [], 0, {}
    for identifier, name, risk, where in alerts(report):
        if risk < FAIL_FROM or identifier in NOT_JUDGED:
            informational += 1
            continue
        allowed = accepted.get(identifier, set())
        used.setdefault(identifier, set()).update(where & allowed)
        for request in sorted(where - allowed):
            failures.append(f"{RISK[risk]}: {name} (ZAP {identifier}) on {request}")
    return failures, informational, sum(len(v) for v in used.values())


def unreported(report, exceptions, flaky):
    """Accepted entries this run did not report: the flaky ones, or the others."""
    seen = {}
    for identifier, _, _, where in alerts(report):
        seen.setdefault(identifier, set()).update(where)
    return [f"{entry['id']} on {path}" for entry in exceptions if entry["flaky"] == flaky
            for path in sorted(set(entry["paths"]) - seen.get(entry["id"], set()))]


def stale_failures(report, exceptions):
    """An accepted entry nothing reports is stale: judged on the all-flags
    profile (an operation behind a flag answers 404 in the shipped one), over
    both passes."""
    return [f"{EXCEPTIONS}: {entry} is accepted but ZAP did not report it; remove it, or mark it 'flaky: true' with the reason in its statement"
            for entry in unreported(report, exceptions, flaky=False)]


def coverage(log):
    """{route: set of statuses} from the gateway's request log."""
    routes = {}
    for line in log.splitlines():
        try:
            record = json.loads(line)
        except ValueError:
            continue
        if isinstance(record, dict) and record.get("msg") == "request" and isinstance(record.get("status"), int) and record.get("route"):
            routes.setdefault(str(record["route"]), set()).add(record["status"])
    return routes


def coverage_failures(routes, profile, provider_requests):
    """What the scan did not reach, against the profile's floors; also (reached, total)."""
    reached = sorted(route for route, statuses in routes.items() if statuses - set(NOT_REACHED))
    failures = []
    floor = MIN_ROUTES_REACHED[profile]
    if not routes or len(reached) < len(routes) * floor:
        failures.append(f"only {len(reached)} of {len(routes)} routes answered anything but {', '.join(map(str, NOT_REACHED))} "
                        f"(at least {floor:.0%} required in the {profile} profile): the scan was refused before the handlers")
    for route in MUST_ANSWER_2XX[profile]:
        if not any(200 <= status < 300 for status in routes.get(route, ())):
            failures.append(f"{route} never answered 2xx (it answered {sorted(routes.get(route, ())) or 'nothing'}): the attack on it did not get past the route's checks")
    if provider_requests < 1:
        failures.append("no request reached the stand-in provider: no inference route was exercised")
    return failures, len(reached), len(routes)


def server_errors(log):
    """(failures, requests, 503 count) from the gateway's request log.

    Any 5xx other than 503 is a defect an attack reached. 503 is counted and
    bounded by MAX_UNAVAILABLE_SHARE.
    """
    statuses, failures = {}, []
    for line in log.splitlines():
        try:
            record = json.loads(line)
        except ValueError:
            continue
        if isinstance(record, dict) and record.get("msg") == "request" and isinstance(record.get("status"), int):
            statuses[record["status"]] = statuses.get(record["status"], 0) + 1
    requests, unavailable = sum(statuses.values()), statuses.get(503, 0)
    for status in sorted(statuses):
        if status >= 500 and status != 503:
            failures.append(f"the gateway answered {status} to {statuses[status]} request(s) of the scan: see gateway.log in the report")
    if requests == 0:
        failures.append("the gateway logged no request: the scan did not reach it")
    elif unavailable > requests * MAX_UNAVAILABLE_SHARE:
        failures.append(f"the gateway answered 503 to {unavailable} of {requests} requests (limit {MAX_UNAVAILABLE_SHARE:.0%}): it was unavailable for part of the scan")
    return failures, requests, unavailable


def without_stops(spec_text):
    """The contract minus the NOT_ATTACKED paths; each must be there to remove."""
    for path in NOT_ATTACKED:
        spec_text, count = re.subn(r"(?ms)^  " + re.escape(path) + r":\n.*?(?=^  /|^[a-z])", "", spec_text, count=1)
        if count != 1:
            raise ScanError(f"{OPENAPI}: {path} is not in the contract any more; update NOT_ATTACKED in scripts/dast-scan.py")
    return spec_text


def with_scan_alias(spec_text):
    """The contract with the scan's alias as the example of every model field, and a chat message ZAP can send."""
    spec_text, count = re.subn(r"(\bmodel: \{type: string)(?:, example: [^,}]+)?", r"\1, example: " + SCAN_ALIAS, spec_text)
    if count < 10:
        raise ScanError(f"{OPENAPI}: only {count} model fields found to name the scan's alias in; update with_scan_alias in scripts/dast-scan.py")
    # The whole-body examples name models of their own.
    spec_text = re.sub(r"(?m)^( +model: )[a-z][a-z0-9_-]*$", r"\g<1>" + SCAN_ALIAS, spec_text)
    # A conversation ZAP can start from: for a message declared as a bare
    # object it sends a string, which every chat route refuses with 400
    # before the provider.
    spec_text, count = re.subn(r"(\bmessages: \{type: array, minItems: 1, items: )\{type: object\}\}",
                               r"\1{type: object, required: [role, content], properties: {role: {type: string, enum: [user]}, "
                               r"content: {type: string, example: hello}}}}", spec_text)
    if count < 1:
        raise ScanError(f"{OPENAPI}: no chat messages field found to describe a message in; update with_scan_alias in scripts/dast-scan.py")
    return spec_text


def without_header_parameters(spec_text):
    """The contract without its header parameters.

    ZAP fills every declared parameter with placeholder text. In a header
    that is a second credential, a malformed tag list or trace context, and
    the request is refused before its handler. ZAP's injection rules attack
    the path, the query and the body; the headers lose nothing.
    """
    block = re.search(r"(?ms)^  parameters:\n(.*?)(?=^  [a-zA-Z]|^[a-z])", spec_text)
    named = []
    if block:
        for name, body in re.findall(r"(?ms)^    ([A-Za-z0-9_.-]+):\n(.*?)(?=^    [A-Za-z0-9_.-]+:\n|\Z)", block.group(1)):
            if re.search(r"(?m)^\s+in: header\s*$|\bin: header\b", body):
                named.append(name)
    spec_text, inline = re.subn(r"(?m)^\s*- \{name: [^\n]*\bin: header\b[^\n]*\}\n", "", spec_text)
    referenced = 0
    for name in named:
        spec_text, count = re.subn(r"(?m)^\s*- (?:\{\s*)?\$ref: ['\"]#/components/parameters/" + re.escape(name) + r"['\"](?:\s*\})?\n", "", spec_text)
        referenced += count
    if inline + referenced < 5:
        raise ScanError(f"{OPENAPI}: only {inline + referenced} header parameters found to leave out; update without_header_parameters in scripts/dast-scan.py")
    return spec_text


def operations(spec_text):
    """How many operations the contract declares (a method line under a path)."""
    return len(re.findall(r"(?m)^    (get|post|put|patch|delete|head|options):\s*$", spec_text))


def imported(output):
    """The URLs ZAP imported, over every pass in the output; None when a pass imported none."""
    counts = [int(count) for count in re.findall(r"Number of Imported URLs: ([0-9]+)", output)]
    return sum(counts) if counts and all(counts) else None


def passes(spec_text):
    """[(name, contract)]: the contract without the admin API, then only the admin API."""
    start = re.search(r"(?m)^paths:\n", spec_text)
    if not start:
        raise ScanError(f"{OPENAPI}: no paths block")
    end = re.search(r"(?m)^[a-z]", spec_text[start.end():])
    stop = start.end() + end.start() if end else len(spec_text)
    entries = re.split(r"(?m)^(?=  /)", spec_text[start.end():stop])
    head, entries = entries[0], entries[1:]
    parts = []
    for name, admin in (("inference", False), ("admin", True)):
        kept = [entry for entry in entries if entry.startswith("  " + ADMIN_PREFIX) == admin]
        if not kept:
            raise ScanError(f"{OPENAPI}: no path for the {name} pass")
        parts.append((name, spec_text[:start.end()] + head + "".join(kept) + spec_text[stop:]))
    return parts


# ------------------------------------------------------------ fixtures

def docker(*args, timeout=120, env=None, check=True):
    try:
        result = subprocess.run(["docker", *args], capture_output=True, text=True, timeout=timeout,
                                env={**os.environ, **(env or {})})
    except FileNotFoundError:
        raise ScanError("docker is not installed: the dynamic scan needs it") from None
    except subprocess.TimeoutExpired:
        raise ScanError(f"docker {args[0]} did not finish in {timeout}s") from None
    if check and result.returncode != 0:
        raise ScanError(f"docker {args[0]} failed: {result.stderr.strip()[-400:]}")
    return result


def container_network():
    """How a container reaches this host's loopback: (docker run arguments, host name)."""
    if platform.system() == "Linux":
        return ["--network", "host"], "127.0.0.1"
    return ["--add-host", "host.docker.internal:host-gateway"], "host.docker.internal"


def free_port():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


def postgres_image():
    text = (ROOT / COMPOSE).read_text(encoding="utf-8")
    match = re.search(r"\$\{GATEWAY_TEST_POSTGRES_IMAGE:-(postgres:[^}\s]+@sha256:[a-f0-9]{64})\}", text)
    if not match:
        raise ScanError(f"{COMPOSE}: no pinned PostgreSQL image to take the client from")
    return match[1]


class Database:
    """A database of the run's own on the owned PostgreSQL, dropped on exit."""

    def __init__(self, url, run):
        parts = urllib.parse.urlsplit(url)
        if parts.scheme not in ("postgres", "postgresql") or parts.hostname not in ("127.0.0.1", "localhost") or not parts.port:
            raise ScanError("GATEWAY_TEST_DATABASE_URL must name the owned PostgreSQL on loopback")
        self.parts, self.name = parts, "dast_" + run
        self.url = urllib.parse.urlunsplit(parts._replace(path="/" + self.name))

    def psql(self, statement):
        network, host = container_network()
        docker("run", "--rm", *network, "-e", "PGPASSWORD", postgres_image(), "psql", "-v", "ON_ERROR_STOP=1",
               "-h", host, "-p", str(self.parts.port), "-U", urllib.parse.unquote(self.parts.username or ""),
               "-d", self.parts.path.lstrip("/"), "-c", statement,
               env={"PGPASSWORD": urllib.parse.unquote(self.parts.password or "")})

    def __enter__(self):
        self.psql(f'CREATE DATABASE "{self.name}"')
        return self

    def __exit__(self, *_):
        self.psql(f'DROP DATABASE IF EXISTS "{self.name}" WITH (FORCE)')


class Provider(http.server.BaseHTTPRequestHandler):
    """The stand-in provider: an OpenAI-shaped answer to anything, at no cost."""

    protocol_version = "HTTP/1.1"

    def log_message(self, *_):
        pass

    reached = 0

    def answer(self):
        # Listing models is discovery, not inference: it does not count.
        if not self.path.split("?")[0].endswith("/models"):
            Provider.reached += 1
        length = int(self.headers.get("Content-Length") or 0)
        if length:
            self.rfile.read(length)
        if self.path.endswith("/embeddings"):
            body = {"object": "list", "model": "stand-in", "data": [{"object": "embedding", "index": 0, "embedding": [0.0, 0.1]}],
                    "usage": {"prompt_tokens": 1, "total_tokens": 1}}
        elif self.path.endswith("/models"):
            body = {"object": "list", "data": [{"id": "gpt-4o-mini", "object": "model"}]}
        else:
            body = {"id": "chatcmpl-stand-in", "object": "chat.completion", "created": 1, "model": "gpt-4o-mini",
                    "choices": [{"index": 0, "message": {"role": "assistant", "content": "ok"}, "finish_reason": "stop"}],
                    "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}}
        data = json.dumps(body).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    do_GET = do_POST = do_DELETE = do_PUT = do_PATCH = answer


class Vulnerable(http.server.BaseHTTPRequestHandler):
    """The self-test's target: a query built from its parameter, and no security header.

    A quote in the parameter breaks the "query" and the database's error
    comes back in the answer, which is how error-based SQL injection shows.
    """

    protocol_version = "HTTP/1.1"

    def log_message(self, *_):
        pass

    def do_GET(self):
        value = urllib.parse.parse_qs(urllib.parse.urlsplit(self.path).query).get("q", [""])[0]
        broken = value.count("'") % 2 == 1
        data = json.dumps({"error": "You have an error in your SQL syntax; check the manual that corresponds to your "
                                    "MySQL server version for the right syntax to use near '" + value + "' at line 1"}
                          if broken else {"results": [], "query": "shoes"}).encode()
        self.send_response(500 if broken else 200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


VULNERABLE_SPEC = """openapi: 3.0.3
info: {title: planted, version: "1"}
servers:
  - url: /
paths:
  /search:
    get:
      operationId: search
      parameters:
        - {name: q, in: query, required: true, schema: {type: string, example: shoes}}
      responses:
        "200": {description: results, content: {application/json: {schema: {type: object}}}}
"""


def serve(handler):
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server


def gateway_config(text, port, provider_port):
    """The shipped configuration with the three changes the scan needs; each must apply."""
    changes = ((r"(?m)^listen: .*$", f'listen: "127.0.0.1:{port}"'),
               (r"(?m)^    base_url: https://api\.openai\.com/v1$", f"    base_url: http://127.0.0.1:{provider_port}/v1"),
               (r"(?m)^  token_bearer: false\b", "  token_bearer: true"))
    for pattern, replacement in changes:
        text, count = re.subn(pattern, replacement, text, count=1)
        if count != 1:
            raise ScanError(f"{CONFIG}: the scan's change {pattern!r} no longer applies; update scripts/dast-scan.py")
    return text


def enable_flags(text, valid):
    """The configuration with every feature flag on that it validates with.

    Each flag the shipped file turns off is turned on alone and kept when
    valid(text) accepts the result, in passes until none more is accepted (a
    flag may need one that comes later). What stays off needs a service or a
    trust setting the scan does not have. Returns (text, on, off).
    """
    block = re.search(r"(?ms)^features:\n(.*?)(?=^[a-z])", text)
    if not block:
        raise ScanError(f"{CONFIG}: no features block")
    remaining = [flag for flag in re.findall(r"(?m)^  ([a-z_0-9]+): false\b", block.group(1)) if flag not in ALL_FLAGS_LEFT_OFF]
    on = []
    while remaining:
        still = []
        for flag in remaining:
            candidate, count = re.subn(r"(?m)^(  " + re.escape(flag) + r"): false\b", r"\1: true", text, count=1)
            if count == 1 and valid(candidate):
                text = candidate
                on.append(flag)
            else:
                still.append(flag)
        if len(still) == len(remaining):
            break
        remaining = still
    return text, on, remaining


def enable_capabilities(text, valid):
    """The configuration with every capability on the scan's alias that it validates with."""
    anchor = f"  - id: {SCAN_ALIAS}\n"
    if text.count(anchor) != 1:
        raise ScanError(f"{CONFIG}: the alias {SCAN_ALIAS} is not declared once; update SCAN_ALIAS in scripts/dast-scan.py")
    kept = []
    for capability in CAPABILITIES:
        candidate = text.replace(anchor, anchor + f"    capabilities: [{', '.join(kept + [capability])}]\n")
        if valid(candidate):
            kept.append(capability)
    if "chat" not in kept:
        raise ScanError(f"{CONFIG}: the alias {SCAN_ALIAS} does not validate with the chat capability")
    return text.replace(anchor, anchor + f"    capabilities: [{', '.join(kept)}]\n"), kept


def enable_scopes(text, valid):
    """The configuration with the scan's key and its team's policy holding every scope that validates."""
    widened = []
    for shipped in SHIPPED_SCOPES:
        if text.count(shipped) != 1:
            raise ScanError(f"{CONFIG}: the shipped scopes line {shipped.strip()!r} changed; update SHIPPED_SCOPES in scripts/dast-scan.py")
        kept = re.findall(r'"([^"]+)"', shipped)
        line = lambda scopes: "    scopes: [" + ", ".join(f'"{scope}"' for scope in scopes) + "]\n"  # noqa: E731
        for scope in (*PROVIDER_SCOPES, *(f"route:{capability}" for capability in CAPABILITIES), *EXTRA_SCOPES):
            if scope not in kept and valid(text.replace(shipped, line(kept + [scope]))):
                kept.append(scope)
        missing = [scope for scope in PROVIDER_SCOPES if scope not in kept]
        if missing:
            raise ScanError(f"{CONFIG}: the scopes line {shipped.strip()!r} does not validate with {', '.join(missing)}, "
                            "which the routes the scan must reach need")
        text = text.replace(shipped, line(kept))
        widened.append(kept)
    return text, widened


def get_status(url, token):
    request = urllib.request.Request(url, headers={"Authorization": "Bearer " + token})
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    try:
        with opener.open(request, timeout=10) as response:
            return response.status
    except urllib.error.HTTPError as error:
        return error.code
    except OSError:
        return 0


class Gateway:
    """The binary under attack, on loopback, with secrets of the run's own."""

    def __init__(self, binary, work, database_url, provider_port, profile):
        self.port = free_port()
        self.key = "gw_" + secrets.token_hex(24)
        self.admin = secrets.token_hex(24)
        config = work / "gateway.yaml"
        text = gateway_config((ROOT / CONFIG).read_text(encoding="utf-8"), self.port, provider_port)
        digest = lambda value: hashlib.sha256(value.encode()).hexdigest()  # noqa: E731
        self.env = {"PATH": os.environ.get("PATH", ""), "HOME": str(work), "GATEWAY_CONFIG": str(config),
                    "GATEWAY_DATABASE_URL": database_url, "GATEWAY_CLIENT_KEY_SHA256": digest(self.key),
                    "GATEWAY_UI_ADMIN_SHA256": digest(self.admin), "GATEWAY_UI_VIEWER_SHA256": digest(secrets.token_hex(24)),
                    "GATEWAY_UI_SESSION_KEY": secrets.token_hex(32), "GATEWAY_PROVIDER_ENCRYPTION_KEY": secrets.token_hex(32),
                    "GATEWAY_CONTENT_ENCRYPTION_KEY": secrets.token_hex(32), "OPENAI_API_KEY": "stand-in-" + secrets.token_hex(8),
                    "GATEWAY_DRAIN_DELAY": "0s", "GATEWAY_SHUTDOWN_TIMEOUT": "5s"}
        self.flags_on, self.flags_off = [], []
        candidate = work / "candidate.yaml"

        def valid(candidate_text):
            candidate.write_text(candidate_text, encoding="utf-8")
            return subprocess.run([str(binary), "validate"], cwd=ROOT, env={**self.env, "GATEWAY_CONFIG": str(candidate)},
                                  capture_output=True, timeout=60).returncode == 0
        if profile == "all-flags":
            # What a flag family needs and a file alone can give: the MCP
            # execution protocol and a provisioning token of its own.
            text = text.replace('mcp_execution:\n  protocol_version: "2025-11-25"\n',
                                "mcp_execution:\n  protocol_version: auto\n", 1)
            self.env["GATEWAY_SCIM_SHA256"] = digest(secrets.token_hex(24))
        if not valid(text):
            raise ScanError(f"{CONFIG}: the scan's base configuration ({profile}) is not valid; update scripts/dast-scan.py")
        if profile == "all-flags":
            text, self.flags_on, self.flags_off = enable_flags(text, valid)
            total = len(self.flags_on) + len(self.flags_off)
            if total == 0 or len(self.flags_on) < total * MIN_FLAGS_ON_SHARE:
                raise ScanError(f"the all-flags profile turned on {len(self.flags_on)} of {total} flags "
                                f"(at least {MIN_FLAGS_ON_SHARE:.0%} required): it would not exercise what it is for")
        text, self.capabilities = enable_capabilities(text, valid)
        text, self.scopes = enable_scopes(text, valid)
        config.write_text(text, encoding="utf-8")
        self.binary, self.log_path, self.process = binary, work / "gateway.log", None

    def __enter__(self):
        self.log = self.log_path.open("wb")
        self.process = subprocess.Popen([str(self.binary)], cwd=ROOT, env=self.env, stdout=self.log, stderr=self.log)
        deadline = time.monotonic() + 120
        while get_status(f"http://127.0.0.1:{self.port}/health/ready", "") != 200:
            if self.process.poll() is not None or time.monotonic() > deadline:
                self.__exit__()
                raise ScanError("the gateway did not start: " + self.log_path.read_text(errors="replace")[-800:])
            time.sleep(0.1)
        return self

    def __exit__(self, *_):
        if self.process and self.process.poll() is None:
            self.process.send_signal(signal.SIGTERM)
            try:
                self.process.wait(timeout=15)
            except subprocess.TimeoutExpired:
                self.process.kill()
                self.process.wait(timeout=5)
        self.log.close()

    def alive(self):
        return self.process.poll() is None and get_status(f"http://127.0.0.1:{self.port}/health/ready", "") == 200

    def log_text(self):
        return self.log_path.read_text(encoding="utf-8", errors="replace")


# ------------------------------------------------------------ the scan

def zap(work, run, target, spec, max_minutes, options=""):
    """Run the pinned ZAP API scan over spec against target; returns (report, output)."""
    wrk = work / "wrk"
    wrk.mkdir()
    # The container's user is not ours: it reads and writes through the
    # directory's own permissions (the parent is ours alone).
    wrk.chmod(0o777)
    (wrk / "openapi.yaml").write_text(spec, encoding="utf-8")
    if options:
        (wrk / "zap.properties").write_text(options, encoding="utf-8")
    for path in wrk.iterdir():
        path.chmod(0o644)
    network, _ = container_network()
    name = "dast-zap-" + run
    extra = " -configfile /zap/wrk/zap.properties" if options else ""
    try:
        result = docker("run", "--rm", "--name", name, *network, "-v", f"{wrk}:/zap/wrk:rw", ZAP_IMAGE,
                        "zap-api-scan.py", "-t", "openapi.yaml", "-f", "openapi", "-O", target, "-J", "report.json",
                        "-T", str(max_minutes), "-z", "-silent" + extra, timeout=max_minutes * 60 + 300, check=False)
    finally:
        # By the recorded name only; gone already when the run ended normally.
        docker("rm", "-f", name, check=False)
        if (wrk / "zap.properties").exists():
            (wrk / "zap.properties").unlink()
    output = result.stdout + result.stderr
    # 0 no alert, 1 and 2 alerts at ZAP's own levels: the verdict is ours.
    if result.returncode not in (0, 1, 2):
        raise ScanError(f"ZAP gave no verdict (exit {result.returncode}): {output.strip()[-600:]}")
    try:
        report = json.loads((wrk / "report.json").read_text(encoding="utf-8"))
    except (OSError, ValueError) as error:
        raise ScanError(f"ZAP wrote no readable report ({error})") from None
    return report, output


def credentials_properties(key, admin):
    """ZAP's replacer: the team key on every request, the administrator token on the admin API.

    A properties file in the run's directory, never the command line.
    """
    rules = (("team key", rf"^(?!.*{re.escape(ADMIN_PREFIX)}).*$", key), ("administrator token", rf"^.*{re.escape(ADMIN_PREFIX)}.*$", admin))
    lines = []
    for index, (description, url, token) in enumerate(rules):
        prefix = f"replacer.full_list({index})."
        lines += [f"{prefix}description={description}", f"{prefix}enabled=true", f"{prefix}matchtype=REQ_HEADER",
                  f"{prefix}matchstr=Authorization", f"{prefix}regex=false", f"{prefix}replacement=Bearer {token}",
                  f"{prefix}url={url.replace(chr(92), chr(92) * 2)}"]
    return "\n".join(lines) + "\n"


def build(work):
    binary = work / "gateway"
    result = subprocess.run(["go", "build", "-o", str(binary), "./cmd/gateway"], cwd=ROOT, capture_output=True, text=True, timeout=900)
    if result.returncode != 0:
        raise ScanError("the gateway did not build: " + result.stderr.strip()[-600:])
    return binary


def scan(args):
    database_url = os.environ.get("GATEWAY_TEST_DATABASE_URL", "")
    if not database_url:
        raise ScanError("the dynamic scan needs the owned test PostgreSQL (GATEWAY_TEST_DATABASE_URL); run it under scripts/with-test-services.py")
    exceptions = parse_exceptions((ROOT / EXCEPTIONS).read_text(encoding="utf-8"))
    spec = without_header_parameters(with_scan_alias(without_stops((ROOT / OPENAPI).read_text(encoding="utf-8"))))
    selected = (args.pass_,) if args.pass_ else PASSES
    parts = [(name, part) for name, part in passes(spec) if name in selected]
    # The operations this run attacks: the import floor is judged on them.
    declared = sum(operations(part) for _, part in parts)
    if declared < 1:
        raise ScanError(f"{OPENAPI}: no operation found")
    docker("version", timeout=30)
    run = secrets.token_hex(6)
    started = time.monotonic()
    with tempfile.TemporaryDirectory(prefix="dast-") as directory:
        work = Path(directory).resolve()
        binary = args.binary.resolve() if args.binary else build(work)
        provider = serve(Provider)
        reports, outputs, logs, after_failures, crashed = [], [], [], [], False
        try:
            # Two passes, each on a gateway and database of its own: the
            # inference API first, then the admin API. In one pass the attack
            # on the admin API changes policies and keys, and the inference
            # routes attacked after it are refused before their handlers.
            for name, part in parts:
                work_pass = work / name
                work_pass.mkdir()
                with Database(database_url, f"{run}_{name}") as database, \
                        Gateway(binary, work_pass, database.url, provider.server_address[1], args.profile) as gateway:
                    base = f"http://127.0.0.1:{gateway.port}"
                    probes = (("the team key", base + "/v1/models", gateway.key),
                              ("the administrator token", base + ADMIN_PREFIX + "session", gateway.admin))
                    for what, url, token in probes:
                        status = get_status(url, token)
                        if status != 200:
                            raise ScanError(f"{what} answered {status}, not 200: the scan would not be authenticated")
                    _, host = container_network()
                    report, output = zap(work_pass, f"{run}-{name}", f"http://{host}:{gateway.port}", part, args.max_minutes,
                                         credentials_properties(gateway.key, gateway.admin))
                    crashed = crashed or not gateway.alive()
                    # Both credentials must still work: an attack that switched
                    # the target off or locked itself out left the rest untested.
                    for what, url, token in probes:
                        status = get_status(url, token)
                        if status != 200:
                            after_failures.append(f"{what} answered {status} after the {name} pass: the scan switched its own target off, so what followed was not tested")
                    reports.append(report)
                    outputs.append(output.replace(gateway.key, "<key>").replace(gateway.admin, "<token>"))
                    logs.append(gateway.log_text())
        finally:
            provider.shutdown()
        report = {"site": [site for part in reports for site in part.get("site", [])]}
        output, log = "\n".join(outputs), "\n".join(logs)
        count = imported(output)
        stats = {"profile": args.profile, "passes": list(selected), "imported": count, "declared": declared,
                 "provider_reached": Provider.reached}
        if args.report:
            args.report.mkdir(parents=True, exist_ok=True)
            (args.report / "zap-report.json").write_text(json.dumps(report, indent=1), encoding="utf-8")
            (args.report / "zap-output.txt").write_text(output, encoding="utf-8")
            (args.report / "gateway.log").write_text(log, encoding="utf-8")
            (args.report / "scan.json").write_text(json.dumps(stats), encoding="utf-8")
            (args.report / "coverage.json").write_text(json.dumps({route: sorted(statuses) for route, statuses in sorted(coverage(log).items())}, indent=1), encoding="utf-8")
    # What each request or run shows on its own: an alert not accepted, a
    # 5xx other than 503, a crash, a panic, a credential the attack broke.
    failures, informational, accepted = verdict(report, exceptions)
    failures += [f for f in server_errors(log)[0] if not f.startswith(("the gateway answered 503", "the gateway logged no request"))]
    if crashed:
        failures.append("the gateway stopped answering during the scan")
    if PANIC.search(log):
        failures.append("the gateway logged a panic during the scan")
    if not crashed:
        failures += after_failures
    whole = set(selected) == set(PASSES)
    if whole:
        # The profile's floors (503 share, routes reached, 2xx routes, the
        # provider, imported operations, stale accepted entries), over both
        # passes. A run of one pass leaves them to --judge over both passes'
        # reports (the CI's jobs of the two passes, then one job that reads
        # both): judged on one pass, a floor set for both would not hold.
        more, summary = judge(args.profile, report, log, Provider.reached, count, declared, exceptions)
        failures += more
    seconds = int(time.monotonic() - started)
    if failures:
        raise ScanError("\n".join(failures) + f"\n{len(failures)} dynamic-scan finding(s) in {seconds}s ({args.profile} profile); fix the gateway, or accept a false positive in {EXCEPTIONS}")
    print(f"alias capabilities: {', '.join(gateway.capabilities)}")
    if args.profile == "all-flags":
        print(f"all-flags profile: {len(gateway.flags_on)} flags turned on; left off, needing a service or trust setting: "
              + (", ".join(gateway.flags_off) or "none"))
    if whole:
        print(summary)
    print(f"dynamic scan ({args.profile}, {' and '.join(selected)} pass{'es' if whole else ''}) passed in {seconds}s: {count} URLs imported, "
          f"no alert of risk low or higher outside {accepted} accepted, {informational} not judged"
          + ("" if whole else "; the profile's floors are judged over both passes (--judge)"))


def judge(profile, report, log, provider_reached, count, declared, exceptions):
    """(failures, summary): a profile's floors over both passes."""
    failures = [f for f in server_errors(log)[0] if f.startswith(("the gateway answered 503", "the gateway logged no request"))]
    _, requests, unavailable = server_errors(log)
    routes = coverage(log)
    more, reached, total = coverage_failures(routes, profile, provider_reached)
    failures += more
    # An accepted entry nothing reports is stale. Only the all-flags profile
    # can say so: an operation behind a flag answers 404 in the shipped one.
    if profile == "all-flags":
        failures += stale_failures(report, exceptions)
    if count is None or count < declared * MIN_IMPORTED_SHARE:
        failures.append(f"ZAP imported {count} URLs of {declared} operations (at least {MIN_IMPORTED_SHARE:.0%} required): the scan did not cover the contract")
    quiet = unreported(report, exceptions, flaky=True)
    summary = ((f"flaky accepted alerts not reported by this run: {'; '.join(quiet)}\n" if quiet else "")
               + f"coverage ({profile}): {reached} of {total} routes answered beyond {', '.join(map(str, NOT_REACHED))}; "
               f"{sum(1 for statuses in routes.values() if any(200 <= c < 300 for c in statuses))} answered 2xx; "
               f"{provider_reached} requests reached the stand-in provider; {count} URLs imported from {declared} operations; "
               f"{requests} requests ({unavailable} answered 503)")
    return failures, summary


def judge_reports(directories):
    """--judge: a profile's two passes, from their --report directories:
    the floors a run of both passes judges itself."""
    reports, logs, metas = [], [], []
    for directory in directories:
        try:
            metas.append(json.loads((directory / "scan.json").read_text(encoding="utf-8")))
            reports.append(json.loads((directory / "zap-report.json").read_text(encoding="utf-8")))
            logs.append((directory / "gateway.log").read_text(encoding="utf-8"))
        except (OSError, ValueError) as error:
            raise ScanError(f"{directory}: no scan report ({error})") from None
    profiles = {meta.get("profile") for meta in metas}
    covered = sorted(name for meta in metas for name in meta.get("passes", []))
    if len(profiles) != 1 or covered != sorted(PASSES):
        raise ScanError(f"the reports are of the profiles {sorted(map(str, profiles))} and the passes {covered}, "
                        f"not both passes of one profile once each")
    profile = profiles.pop()
    counts = [meta.get("imported") for meta in metas]
    count = None if any(c is None for c in counts) else sum(counts)
    failures, summary = judge(profile, {"site": [s for r in reports for s in r.get("site", [])]}, "\n".join(logs),
                              sum(int(meta.get("provider_reached") or 0) for meta in metas), count,
                              sum(int(meta.get("declared") or 0) for meta in metas),
                              parse_exceptions((ROOT / EXCEPTIONS).read_text(encoding="utf-8")))
    if failures:
        raise ScanError("\n".join(failures) + f"\n{len(failures)} dynamic-scan finding(s) over both passes ({profile} profile)")
    print(summary)
    print(f"dynamic scan ({profile}): both passes judged together, every floor held")


def self_test(args):
    docker("version", timeout=30)
    run = secrets.token_hex(6)
    started = time.monotonic()
    target = serve(Vulnerable)
    try:
        with tempfile.TemporaryDirectory(prefix="dast-self-") as directory:
            _, host = container_network()
            report, _ = zap(Path(directory).resolve(), run, f"http://{host}:{target.server_address[1]}", VULNERABLE_SPEC, args.max_minutes)
    finally:
        target.shutdown()
    found = {identifier for identifier, _, risk, _ in alerts(report) if risk >= FAIL_FROM}
    if os.environ.get("DAST_DEBUG"):
        print(alerts(report))
    missing = [what for identifier, what in SELF_TEST_RULES.items() if identifier not in found]
    if missing:
        raise ScanError("the scanner is blind: it did not report " + " or ".join(missing))
    failures, _, _ = verdict(report, [])
    if not failures:
        raise ScanError("the verdict passed a vulnerable target")
    print(f"dynamic scan self-test passed in {int(time.monotonic() - started)}s: ZAP reported the planted "
          f"vulnerabilities and the verdict failed on {len(failures)} finding(s)")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--binary", type=Path, help="an existing gateway binary; otherwise built from this tree")
    parser.add_argument("--max-minutes", type=int, default=60, help="ZAP's own time limit for the scan (default 60)")
    parser.add_argument("--report", type=Path, help="keep ZAP's report and output in this directory")
    parser.add_argument("--profile", choices=PROFILES, default="shipped",
                        help="shipped: config/gateway.yaml as it is; all-flags: with every feature flag on that it validates with")
    parser.add_argument("--self-test", action="store_true", help="prove the scanner reports a planted vulnerability")
    parser.add_argument("--pass", dest="pass_", choices=PASSES,
                        help="run only this pass (a CI job each); without it, both, one after the other")
    parser.add_argument("--judge", type=Path, nargs="+", metavar="REPORT_DIR",
                        help="judge a profile's floors over its two passes' report directories")
    args = parser.parse_args(argv)
    try:
        if args.judge:
            judge_reports(args.judge)
        elif args.self_test:
            self_test(args)
        else:
            scan(args)
    except ScanError as error:
        print(error, file=sys.stderr)
        return 1
    return 0


def _self_test_contracts():
    import json
    import unittest

    dast = sys.modules[__name__]

    def alert(plugin, risk, *requests, name="Planted"):
        return {"pluginid": plugin, "alert": name, "riskcode": str(risk), "confidence": "2",
                "instances": [{"uri": "http://host.docker.internal:1234" + path, "method": method, "param": "q", "attack": "x"}
                              for method, path in requests]}

    def report(*alerts_):
        return {"site": [{"@name": "http://host.docker.internal:1234", "alerts": list(alerts_)}]}

    class Verdict(unittest.TestCase):

        def test_clean_and_informational_reports_pass(self):
            self.assertEqual(dast.verdict(report(), []), ([], 0, 0))
            failures, informational, accepted = dast.verdict(report(alert("10109", 0, ("GET", "/ui"))), [])
            self.assertEqual((failures, informational, accepted), ([], 1, 0))

        def test_alert_of_risk_low_or_higher_fails_with_rule_method_and_path(self):
            found = report(alert("40018", 3, ("GET", "/v1/models?limit=1"), ("POST", "/v1/chat/completions"), name="SQL Injection"),
                           alert("10021", 1, ("GET", "/health/ready"), name="X-Content-Type-Options Header Missing"))
            failures, _, _ = dast.verdict(found, [])
            self.assertEqual(failures, ["low: X-Content-Type-Options Header Missing (ZAP 10021) on GET /health/ready",
                                        "high: SQL Injection (ZAP 40018) on GET /v1/models",
                                        "high: SQL Injection (ZAP 40018) on POST /v1/chat/completions"])

        def test_malformed_report_is_no_verdict(self):
            for broken in ({}, {"site": [{"alerts": [{"alert": "x", "riskcode": "3", "instances": []}]}]},
                           report({"pluginid": "40018", "alert": "x", "riskcode": "9", "instances": [{"uri": "http://h/x", "method": "GET"}]}),
                           report({"pluginid": "40018", "alert": "x", "riskcode": "3", "instances": []}),
                           report({"pluginid": "40018", "alert": "x", "riskcode": "3", "instances": [{"uri": "http://h/x"}]})):
                with self.assertRaisesRegex(dast.ScanError, "malformed"):
                    dast.verdict(broken, [])

    class Inputs(unittest.TestCase):

        def test_coverage_floor_fails_a_scan_that_was_refused_before_the_handlers(self):
            line = lambda route, status: json.dumps({"msg": "request", "route": route, "status": status})  # noqa: E731
            log = "\n".join([line("POST /v1/chat/completions", 403), line("POST /v1/chat/completions", 200), line("GET /v1/models", 200),
                             line("POST /v1/embeddings", 403), line("GET /api/v1/admin/keys", 401), line("GET /x", 404), "noise",
                             json.dumps({"msg": "request_failed", "route": "GET /y", "status": 500})])
            routes = dast.coverage(log)
            self.assertEqual(routes, {"POST /v1/chat/completions": {403, 200}, "GET /v1/models": {200}, "POST /v1/embeddings": {403},
                                      "GET /api/v1/admin/keys": {401}, "GET /x": {404}})
            floors, musts = dast.MIN_ROUTES_REACHED, dast.MUST_ANSWER_2XX
            dast.MIN_ROUTES_REACHED = {"shipped": 0.4, "all-flags": 0.5}
            dast.MUST_ANSWER_2XX = {"shipped": ("POST /v1/chat/completions",), "all-flags": ("POST /v1/chat/completions", "POST /v1/embeddings", "POST /v1/rerank")}
            try:
                self.assertEqual(dast.coverage_failures(routes, "shipped", 3), ([], 2, 5))
                failures, _, _ = dast.coverage_failures(routes, "all-flags", 3)
                self.assertEqual(len(failures), 3)
                self.assertIn("only 2 of 5 routes answered anything but 401, 403, 404, 405 (at least 50% required in the all-flags profile)", failures[0])
                self.assertIn("POST /v1/embeddings never answered 2xx (it answered [403])", failures[1])
                self.assertIn("POST /v1/rerank never answered 2xx (it answered nothing)", failures[2])
                # A replacer that sent no credential: every answer is 401.
                refused = {route: {401} for route in routes}
                failures, reached, _ = dast.coverage_failures(refused, "shipped", 0)
                self.assertEqual(reached, 0)
                self.assertEqual(len(failures), 3)
                self.assertIn("no request reached the stand-in provider", failures[2])
                self.assertIn("only 0 of 0 routes", dast.coverage_failures({}, "shipped", 1)[0][0])
            finally:
                dast.MIN_ROUTES_REACHED, dast.MUST_ANSWER_2XX = floors, musts
            # The floors of the repository are real ones, and every profile has both.
            for profile in dast.PROFILES:
                self.assertGreater(dast.MIN_ROUTES_REACHED[profile], 0.05, profile)
                self.assertIn("POST /v1/chat/completions", dast.MUST_ANSWER_2XX[profile], profile)
            self.assertGreater(dast.MIN_ROUTES_REACHED["all-flags"], dast.MIN_ROUTES_REACHED["shipped"])

    suite = unittest.TestSuite([
        Verdict('test_alert_of_risk_low_or_higher_fails_with_rule_method_and_path'),
        Verdict('test_clean_and_informational_reports_pass'),
        Verdict('test_malformed_report_is_no_verdict'),
        Inputs('test_coverage_floor_fails_a_scan_that_was_refused_before_the_handlers'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test-contracts"]:
        raise SystemExit(_self_test_contracts())

    sys.exit(main())
