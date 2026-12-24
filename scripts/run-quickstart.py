#!/usr/bin/env python3
"""Run docs/quickstart.md as written, so the first page of the guide stays true.

The Quickstart marks every fenced shell block (bash, sh, shell) with an HTML
comment on the line right before its opening fence. The comment does not
render on the site:

  <!-- run: <id> -->        the block runs, in document order
  <!-- no-run: <reason> --> the block is shown only, and the reason says why
                            (a placeholder value, a private image, a newer
                            version that does not exist yet)

An unmarked shell block, a marker with no shell block under it, a repeated id,
or a required id missing or out of order fails `check`, which the fast gate
runs (it reads the file and starts nothing). Blocks in other languages (python,
yaml, text) are examples and are never run.

`run` executes the runnable blocks one after another in bash, from the
project directory, as a reader would in one terminal: what a block exports is
seen by the next one. After each block with a known id it checks the result
(the image reports this commit, the gateway is healthy, the first call answers
200 with a chat completion, the console and Swagger answer, the volume
survives `down` and goes with `down -v`). It changes the commands in only two
optional, exact ways, each refused when its text is missing:

  --port N     localhost:8080 becomes localhost:N (and GATEWAY_PORT=N)
  --image TAG  GATEWAY_IMAGE=gateway:local becomes GATEWAY_IMAGE=TAG; use it
               when the machine already has a gateway:local you want to
               keep, since the build moves that tag to the new image

and sets four variables of the documented Compose interface, so the reader's
commands stay as written:

  COMPOSE_PROJECT_NAME  its own project (default m7gtw-quickstart), so the
                        run never touches a reader's m7gtw containers or
                        volumes; refused when that project already exists
  GATEWAY_CONFIG_FILE   a copy of config/gateway.yaml whose openai provider
                        points at a simulated provider on the gateway's loopback
  OPENAI_API_KEY        a random key that only the simulated provider accepts
  GATEWAY_PORT          with --port

The simulated provider is a few lines of Node in the Dockerfile's own pinned
node image, started after `up` in the gateway container's network namespace:
the gateway accepts plain HTTP only to a local endpoint, so it listens on the
gateway's 127.0.0.1 (the pinned image already on the machine, else through
mirror.gcr.io by the same digest, else Docker Hub). Nothing calls a real
provider. The run refuses to start when the files the Quickstart writes
(deploy/docker/*.env.local, gateway-backup.sql), its Compose project, its
provider container or the port already exist, and then removes nothing. Once
preflight passed, it removes exactly what it created and checks that none is
left: a file only when it appeared while the block that writes it ran (secrets
for the .env.local files, backup for gateway-backup.sql) and is still the same
file (lstat device, inode, mtime, size); a symlink at one of those paths
refuses the run, and a file that appears at any other moment stops it and is
left alone; its project's containers, volumes and network; and the containers
carrying its own random run label, by id. SIGTERM, SIGHUP and SIGINT stop the
current block's whole process group and still run the cleanup (exit 128 plus
the signal); a second signal during the cleanup is ignored. The work directory is 0711 and the saved shell
state 0600; only the configuration copy the container mounts is readable.
Secrets read from the token files are masked in its output.

`relevant` reads changed paths (relative to the repository root, one per line)
and prints `quickstart=true` when any of them can change the Quickstart's
outcome: the CI job runs only then.

usage: run-quickstart.py check [--file PATH]
       run-quickstart.py run [--file PATH] [--port N] [--image TAG] [--project NAME] [--report FILE] [--summary FILE]
       run-quickstart.py relevant < paths
"""

import argparse
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

ROOT = Path(__file__).resolve().parent.parent
QUICKSTART = ROOT / "docs" / "quickstart.md"
COMPOSE = ROOT / "deploy" / "docker" / "compose.yaml"

SHELL_LANGUAGES = {"bash", "sh", "shell"}
MARKER = re.compile(r"^<!--\s*(run|no-run):\s*(.*?)\s*-->$")
ID = re.compile(r"^[a-z][a-z0-9-]*$")

# Every id the runner checks, in the order the Quickstart must hold them. A
# runnable block with another id only has to exit 0.
REQUIRED = ("build", "image-version", "secrets", "up", "health", "first-call", "console",
            "sign-in", "swagger", "status", "logs", "validate", "backup", "down", "down-volumes")

# What the Quickstart writes into the checkout (relative to the project).
WRITTEN = ("deploy/docker/.env.local", "deploy/docker/admin-token.env.local",
           "deploy/docker/viewer-token.env.local", "deploy/docker/client-token.env.local",
           "gateway-backup.sql")

# The block that writes each of them. A WRITTEN file is this run's only if it
# appeared while that block ran; one that appears at any other time is the
# reader's, and the run stops without touching it.
WRITERS = {"secrets": WRITTEN[:4], "backup": WRITTEN[4:]}

# Paths (from the repository root) whose change can change the Quickstart's
# outcome; a trailing slash is a directory. Go and console code change the
# image too, but a run on every such push would cost minutes on each one:
# the full suite runs the Quickstart before every version instead.
RELEVANT = (
    "docs/quickstart.md",
    "deploy/docker/",
    "deploy/base/collector/collector.yaml",
    "Dockerfile",
    ".dockerignore",
    "scripts/build-image.sh",
    "scripts/bootstrap-local-secrets.py",
    "scripts/console-sign-in.py",
    "scripts/run-quickstart.py",
    "config/gateway.yaml",
    "cmd/edition/",
    "deploy/npx/package.json",
    "go.mod",
    "go.sum",
    "web/package.json",
    "web/package-lock.json",
    ".github/workflows/pipeline.yml",
    ".github/workflows/full.yml",
)

PROVIDER_PORT = 18081  # on the gateway container's loopback
PROVIDER_REPLY = "Hello from the simulated provider."
OPENAI_BASE = "base_url: https://api.openai.com/v1"
TIMEOUTS = {"build": 1800, "up": 600}


class Failure(Exception):
    pass


class Interrupted(Exception):
    """SIGTERM, SIGHUP or SIGINT: raised in the main thread so that teardown runs."""

    def __init__(self, signum):
        self.signum = signum
        super().__init__(f"interrupted by {signal.Signals(signum).name}")


def interrupt(signum, _frame):
    raise Interrupted(signum)


def identity(path):
    """lstat identity of a file, so a replaced or edited file is never taken for this run's."""
    st = os.lstat(path)
    return (st.st_dev, st.st_ino, st.st_mtime_ns, st.st_size)


# ---------------------------------------------------------------- parsing

class Block:
    def __init__(self, kind, value, language, code, line):
        self.kind, self.value, self.language, self.code, self.line = kind, value, language, code, line

    @property
    def runnable(self):
        return self.kind == "run"


def parse(text):
    """Return (blocks, problems): every fenced block, with its marker when it has one."""
    blocks, problems = [], []
    lines = text.splitlines()
    pending = None  # (kind, value, line) of a marker waiting for its block
    i = 0
    while i < len(lines):
        line = lines[i]
        marker = MARKER.match(line.strip())
        if marker:
            if pending:
                problems.append(f"line {pending[2]}: marker without a shell block right after it")
            pending = (marker.group(1), marker.group(2), i + 1)
            i += 1
            continue
        fence = re.match(r"^(\s*)(```+|~~~+)\s*([\w+-]*)", line)
        if fence:
            indent, ticks, language = fence.group(1), fence.group(2), fence.group(3).lower()
            start = i + 1
            body = []
            i += 1
            while i < len(lines) and not lines[i].strip().startswith(ticks):
                body.append(lines[i][len(indent):] if lines[i].startswith(indent) else lines[i])
                i += 1
            i += 1  # the closing fence
            if language in SHELL_LANGUAGES:
                if pending is None:
                    problems.append(f"line {start}: {language} block without a <!-- run: id --> or <!-- no-run: reason --> marker")
                    blocks.append(Block(None, "", language, "\n".join(body), start))
                else:
                    blocks.append(Block(pending[0], pending[1], language, "\n".join(body), start))
            elif pending:
                problems.append(f"line {pending[2]}: marker before a {language or 'plain'} block; only shell blocks run")
            pending = None
            continue
        if line.strip() and pending:
            problems.append(f"line {pending[2]}: marker without a shell block right after it")
            pending = None
        i += 1
    if pending:
        problems.append(f"line {pending[2]}: marker without a shell block right after it")
    seen = []
    for block in blocks:
        if block.kind == "run":
            if not ID.match(block.value):
                problems.append(f"line {block.line}: run id {block.value!r} is not lowercase-with-dashes")
            elif block.value in seen:
                problems.append(f"line {block.line}: run id {block.value!r} is used twice")
            seen.append(block.value)
        elif block.kind == "no-run" and not block.value:
            problems.append(f"line {block.line}: no-run needs a reason")
    order = [name for name in seen if name in REQUIRED]
    missing = [name for name in REQUIRED if name not in seen]
    if missing:
        problems.append("required runnable blocks missing: " + ", ".join(missing))
    elif order != list(REQUIRED):
        problems.append("required runnable blocks out of order: " + ", ".join(order) + " (expected " + ", ".join(REQUIRED) + ")")
    return blocks, problems


def relevant(paths):
    for path in paths:
        path = path.strip()
        if path and any(path == p or (p.endswith("/") and path.startswith(p)) for p in RELEVANT):
            return True
    return False


# ---------------------------------------------------------------- helpers

def run(argv, **kw):
    """subprocess.run with captured text; a missing program is exit 127, not a traceback."""
    kw.setdefault("capture_output", True)
    kw.setdefault("text", True)
    kw.setdefault("timeout", 120)
    try:
        return subprocess.run(argv, **kw)
    except FileNotFoundError:
        return subprocess.CompletedProcess(argv, 127, "", f"{argv[0]}: command not found")


def run_group(argv, timeout, **kw):
    """Run a block in its own process group, and end the whole group (docker
    compose included) when it times out or the runner is interrupted, so
    nothing it started outlives the teardown."""
    process = subprocess.Popen(argv, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, start_new_session=True, **kw)
    try:
        out, err = process.communicate(timeout=timeout)
        return subprocess.CompletedProcess(argv, process.returncode, out, err)
    except BaseException:
        for sig, wait in ((signal.SIGTERM, 10), (signal.SIGKILL, 10)):
            try:
                os.killpg(process.pid, sig)
            except ProcessLookupError:
                break
            try:
                process.communicate(timeout=wait)
                break
            except subprocess.TimeoutExpired:
                continue
        raise


def node_image():
    """The Dockerfile's pinned node image: one pin, already reviewed and moved by Dependabot."""
    match = re.search(r"^FROM\s+(?:--platform=\S+\s+)?(node:\S+@sha256:[0-9a-f]{64})", (ROOT / "Dockerfile").read_text(), re.M)
    if not match:
        raise Failure("no pinned node image in the Dockerfile")
    return match.group(1)


# The same digest through Google's Docker Hub mirror, which has no anonymous
# pull limit; the digest pins the content whichever registry serves it.
MIRROR = "mirror.gcr.io/library/"


def provider_image():
    """The pinned node image already on the machine (a build may have left it), else from the mirror, else Docker Hub."""
    image = node_image()
    for candidate in (image, MIRROR + image):
        if run(["docker", "image", "inspect", candidate]).returncode == 0:
            return candidate
    try:
        if run(["docker", "pull", "--quiet", MIRROR + image], timeout=300).returncode == 0:
            return MIRROR + image
    except subprocess.TimeoutExpired:
        pass  # a stalled mirror is not a verdict: Docker Hub serves the same digest
    return image


# The simulated OpenAI provider: one route, the key the run generated, a fixed
# reply with usage. Each call is logged as one line the runner reads back.
PROVIDER_JS = r"""
const http = require("http");
const key = process.env.QUICKSTART_PROVIDER_KEY;
http.createServer((req, res) => {
  let body = "";
  req.on("data", (c) => { body += c; });
  req.on("end", () => {
    const ok = req.headers.authorization === "Bearer " + key;
    if (req.method !== "POST" || req.url !== "/v1/chat/completions" || !ok) {
      console.log(JSON.stringify({call: req.url, method: req.method, authorized: ok, status: 401}));
      res.writeHead(401, {"Content-Type": "application/json"});
      res.end(JSON.stringify({error: {message: "simulated provider: wrong route or key", type: "invalid_request_error"}}));
      return;
    }
    let model = "";
    try { model = JSON.parse(body).model || ""; } catch (e) {}
    console.log(JSON.stringify({call: req.url, method: req.method, authorized: ok, model: model, status: 200}));
    res.writeHead(200, {"Content-Type": "application/json"});
    res.end(JSON.stringify({id: "chatcmpl-quickstart", object: "chat.completion", created: Math.floor(Date.now() / 1000), model: model,
      choices: [{index: 0, message: {role: "assistant", content: process.env.QUICKSTART_PROVIDER_REPLY}, finish_reason: "stop"}],
      usage: {prompt_tokens: 9, completion_tokens: 7, total_tokens: 16}}));
  });
}).listen(Number(process.env.QUICKSTART_PROVIDER_PORT), "127.0.0.1", () => console.log(JSON.stringify({listening: true})));
"""


class Runner:
    def __init__(self, args):
        self.args = args
        self.project = args.project
        self.port = args.port or 8080
        # mkdtemp is 0700; preflight opens it to traversal only (0711), so
        # the container can read the one file it mounts, and nothing else.
        self.work = Path(tempfile.mkdtemp(prefix="quickstart-run-"))
        self.state = self.work / "state.sh"  # export -p of each block: the caller's environment and TOKEN
        self.state.touch(mode=0o600)
        self.state.chmod(0o600)
        # Nothing outside the work directory is removed unless this run
        # created it: armed only once preflight proved the project, the
        # provider container and the written files absent.
        self.armed = False
        self.owned = {}  # WRITTEN path -> identity right after the block that wrote it
        # Every container this run starts carries this label; teardown removes
        # exactly those, by id, even when docker run itself failed or timed out.
        self.run_label = f"quickstart.run.id={secrets.token_hex(8)}"
        self.masks = set()
        self.timings = []
        self.provider = f"{self.project}-simulated-provider"
        self.provider_key = "sk-quickstart-" + secrets.token_hex(16)
        self.masks.add(self.provider_key)
        self.env = {k: v for k, v in os.environ.items() if not k.startswith(("COMPOSE_", "GATEWAY_")) and k not in ("OPENAI_API_KEY", "DOCKER_DEFAULT_PLATFORM")}
        self.env.update({"COMPOSE_PROJECT_NAME": self.project, "OPENAI_API_KEY": self.provider_key,
                         "GATEWAY_CONFIG_FILE": str(self.work / "gateway.yaml")})
        if args.port:
            self.env["GATEWAY_PORT"] = str(args.port)

    # -- output

    def mask(self, text):
        for value in sorted(self.masks, key=len, reverse=True):
            if value:
                text = text.replace(value, "***")
        return text

    def say(self, text):
        print(self.mask(text), flush=True)

    # -- preparation

    def preflight(self):
        if run(["docker", "info", "--format", "{{.ServerVersion}}"]).returncode != 0:
            raise Failure("docker is not reachable")
        if run(["docker", "compose", "version"]).returncode != 0:
            raise Failure("docker compose is not available")
        label = f"label=com.docker.compose.project={self.project}"
        # A listing that fails is not an empty one: arming on it would let
        # teardown run `down -v` on a project that may hold someone's data.
        for kind in ("ps -a", "volume ls", "network ls"):
            listed = run(["docker", *kind.split(), "--filter", label, "-q"])
            if listed.returncode != 0:
                raise Failure(f"docker {kind} failed, so the run cannot prove project {self.project} is free: " + listed.stderr.strip()[-200:])
            if listed.stdout.strip():
                raise Failure(f"Compose project {self.project} already has {kind.split()[0]} objects; pick another --project or remove them")
        listed = run(["docker", "ps", "-a", "--filter", f"name=^{self.provider}$", "-q"])
        if listed.returncode != 0:
            raise Failure("docker ps failed, so the run cannot prove the provider name is free: " + listed.stderr.strip()[-200:])
        if listed.stdout.strip():
            raise Failure(f"container {self.provider} already exists")
        # lexists: a dangling symlink is something the reader put there too,
        # and writing through it would land outside the checkout.
        existing = [p for p in WRITTEN if os.path.lexists(ROOT / p)]
        if existing:
            raise Failure("the Quickstart would overwrite or reuse existing files or symlinks: " + ", ".join(existing) + "; move them away first")
        with socket.socket() as s:
            s.settimeout(1)
            if s.connect_ex(("127.0.0.1", self.port)) == 0:
                raise Failure(f"port {self.port} is already in use on 127.0.0.1; pass --port")
        config = (ROOT / "config" / "gateway.yaml").read_text()
        if config.count(OPENAI_BASE) != 1:
            raise Failure(f"config/gateway.yaml must hold exactly one {OPENAI_BASE!r} for the simulated provider")
        target = self.work / "gateway.yaml"
        target.write_text(config.replace(OPENAI_BASE, f"base_url: http://127.0.0.1:{PROVIDER_PORT}/v1"))
        target.chmod(0o644)  # the gateway runs as 65532 in its container
        self.work.chmod(0o711)
        self.armed = True

    def guard(self):
        """Before each block: a WRITTEN file this run did not write must still be absent."""
        appeared = [p for p in WRITTEN if p not in self.owned and os.path.lexists(ROOT / p)]
        if appeared:
            raise Failure("appeared during the run without being written by it, and left alone: " + ", ".join(appeared))

    def claim(self, name):
        """After a block (finished or not): the files it is the writer of and that appeared are this run's."""
        for path in WRITERS.get(name, ()):
            full = ROOT / path
            if path not in self.owned and os.path.lexists(full) and not os.path.islink(full):
                self.owned[path] = identity(full)

    def rewrite(self, blocks):
        # Every container the reader's blocks start carries this run's label
        # too, so teardown finds one whose client was killed on a timeout.
        rewrites = [("docker run --rm ", f"docker run --rm --label {self.run_label} ")]
        if self.args.port:
            rewrites.append(("localhost:8080", f"localhost:{self.args.port}"))
        if self.args.image:
            rewrites.append(("GATEWAY_IMAGE=gateway:local", f"GATEWAY_IMAGE={self.args.image}"))
        for old, new in rewrites:
            hits = 0
            for block in blocks:
                hits += block.code.count(old)
                block.code = block.code.replace(old, new)
            if not hits:
                raise Failure(f"{old!r} is not in any runnable block; the rewrite would not apply")

    # -- blocks

    def exec_block(self, block):
        script = self.work / f"block-{block.value}.sh"
        script.touch(mode=0o600)
        script.write_text(block.code + "\n")
        # The runner's own variables stay out of the saved state, so an
        # earlier block's path never comes back with it.
        wrapper = ('set -eo pipefail\nqs_state=$QS_STATE qs_root=$QS_ROOT qs_block=$QS_BLOCK\n'
                   'unset QS_STATE QS_ROOT QS_BLOCK\nsource "$qs_state"\ncd "$qs_root"\nsource "$qs_block"\n'
                   'export -p > "$qs_state"\n')
        env = dict(self.env, QS_STATE=str(self.state), QS_ROOT=str(ROOT), QS_BLOCK=str(script))
        self.say(f"\n$ # [{block.value}] {self.args.file.name} line {block.line}\n" + "\n".join("$ " + l for l in block.code.splitlines()))
        self.guard()
        started = time.monotonic()
        try:
            result = run_group(["bash", "--noprofile", "--norc", "-c", wrapper], TIMEOUTS.get(block.value, 180), env=env, cwd=ROOT)
        except subprocess.TimeoutExpired:
            raise Failure(f"block {block.value} did not finish in {TIMEOUTS.get(block.value, 180)} s")
        finally:
            self.claim(block.value)
        seconds = round(time.monotonic() - started, 1)
        self.timings.append({"id": block.value, "seconds": seconds, "exit": result.returncode})
        if result.stdout.strip():
            self.say(result.stdout.rstrip())
        if result.stderr.strip():
            tail = result.stderr.rstrip().splitlines()
            self.say("\n".join(tail if block.value != "build" or result.returncode else tail[-5:]))
        if result.returncode != 0:
            raise Failure(f"block {block.value} (line {block.line}) exited {result.returncode}")
        return result.stdout

    def exported(self, name):
        text = self.state.read_text()
        match = re.search(rf'^declare -x {name}="(.*)"$', text, re.M)
        return match.group(1).replace('\\"', '"') if match else None

    # -- checks after each block

    def compose_objects(self):
        label = f"label=com.docker.compose.project={self.project}"
        containers = run(["docker", "ps", "-a", "--filter", label, "--format",
                          '{{.Label "com.docker.compose.service"}}\t{{.State}}\t{{.Status}}\t{{.Image}}']).stdout.splitlines()
        volumes = run(["docker", "volume", "ls", "--filter", label, "-q"]).stdout.split()
        networks = run(["docker", "network", "ls", "--filter", label, "-q"]).stdout.split()
        return [c.split("\t") for c in containers if c], volumes, networks

    def http(self, method, path, body=None, headers=None, timeout=30):
        request = urllib.request.Request(f"http://127.0.0.1:{self.port}{path}", method=method,
                                         data=json.dumps(body).encode() if body is not None else None, headers=headers or {})
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        try:
            with opener.open(request, timeout=timeout) as response:
                return response.status, response.headers, response.read()
        except urllib.error.HTTPError as error:
            return error.code, error.headers, error.read()

    def provider_calls(self):
        logs = run(["docker", "logs", self.provider]).stdout.splitlines()
        return [json.loads(l) for l in logs if l.startswith("{")]

    def check(self, name, out):
        lines = [l.strip() for l in out.strip().splitlines()]
        image = self.exported("GATEWAY_IMAGE")
        if name == "build":
            if not image:
                raise Failure("the build block did not export GATEWAY_IMAGE")
            if run(["docker", "image", "inspect", image]).returncode != 0:
                raise Failure(f"the build block exited 0 but there is no image {image}")
        elif name == "image-version":
            report = json.loads(lines[-1])
            head = run(["git", "rev-parse", "HEAD"], cwd=ROOT).stdout.strip()
            if not head:
                raise Failure("cannot read the checkout's commit with git rev-parse HEAD")
            if report.get("revision") != head:
                raise Failure(f"the image reports revision {report.get('revision')}, the checkout is at {head}: it is not this build")
            if not report.get("version"):
                raise Failure("the image reports no version")
        elif name == "secrets":
            for path in WRITTEN[:4]:
                full = ROOT / path
                if not full.exists():
                    raise Failure(f"the secrets block did not write {path}")
                if full.stat().st_mode & 0o077:
                    raise Failure(f"{path} is readable by others")
                for line in full.read_text().splitlines():
                    if "=" in line:
                        key, value = line.split("=", 1)
                        if any(word in key for word in ("TOKEN", "PASSWORD", "KEY", "URL")) and len(value) >= 8:
                            self.masks.add(value)
            values = dict(l.split("=", 1) for l in (ROOT / WRITTEN[0]).read_text().splitlines() if "=" in l)
            if values.get("OPENAI_API_KEY") != self.provider_key:
                raise Failure("the secrets block did not carry OPENAI_API_KEY from the environment into deploy/docker/.env.local")
        elif name == "up":
            containers, volumes, _ = self.compose_objects()
            services = {c[0]: c for c in containers}
            for service in ("gateway", "db"):
                if service not in services or services[service][1] != "running":
                    raise Failure(f"service {service} is not running after up: {services.get(service)}")
            # The example Collector is opt-in (profile "collector").
            if "collector" in services:
                raise Failure(f"the example Collector started without its profile: {services['collector']}")
            if "(healthy)" not in services["gateway"][2]:
                raise Failure(f"the gateway is not healthy after up --wait: {services['gateway'][2]}")
            if services["gateway"][3] != image:
                raise Failure(f"the gateway runs {services['gateway'][3]}, not GATEWAY_IMAGE {image}")
            if not volumes:
                raise Failure("no database volume after up")
            self.start_provider()
        elif name == "health":
            if lines != ["200"]:
                raise Failure(f"health check printed {lines}, expected 200")
            status, _, _ = self.http("GET", "/health/live")
            if status != 200:
                raise Failure(f"/health/live answered {status}")
        elif name == "first-call":
            answer = json.loads(out)
            if answer.get("object") != "chat.completion" or answer["choices"][0]["message"]["content"] != PROVIDER_REPLY:
                raise Failure("the first call did not return the simulated provider's chat completion")
            calls = [c for c in self.provider_calls() if c.get("status") == 200]
            if len(calls) != 1 or calls[0].get("model") != "gpt-4o-mini":
                raise Failure(f"the simulated provider saw {calls}, expected one authorized call for gpt-4o-mini")
        elif name == "console":
            if lines != ["200"]:
                raise Failure(f"the console answered {lines}, expected 200")
            status, headers, body = self.http("GET", "/ui/")
            if status != 200 or "text/html" not in headers.get("Content-Type", ""):
                raise Failure(f"/ui/ answered {status} {headers.get('Content-Type')}")
        elif name == "sign-in":
            # The block names the console and the token's file, never the
            # token: CI runs it without a terminal, so no menu either.
            token = (ROOT / "deploy/docker/admin-token.env.local").read_text().strip().split("=", 1)[1]
            if token in out:
                raise Failure("the sign-in block printed the admin token")
            for want in (f"Console:      http://localhost:{self.port}/ui/", "Admin token:  deploy/docker/admin-token.env.local"):
                if want not in out:
                    raise Failure(f"the sign-in block did not print {want!r}")
            if "Copy the admin token" in out:
                raise Failure("the sign-in block offered its menu without a terminal")
            self.check_app_key(token)
        elif name == "swagger":
            if lines != ["200", "200"]:
                raise Failure(f"Swagger and the contract answered {lines}, expected 200 twice")
        elif name == "status":
            if not any("gateway" in l and "healthy" in l for l in lines):
                raise Failure("docker compose ps does not show a healthy gateway")
        elif name == "logs":
            if not any('"level"' in l for l in lines):
                raise Failure("the gateway logs hold no structured log line")
        elif name == "validate":
            if "configuration valid" not in out:
                raise Failure("gateway validate did not print configuration valid")
        elif name == "backup":
            dump = ROOT / "gateway-backup.sql"
            if not dump.exists() or "PostgreSQL database dump" not in dump.read_text(errors="replace")[:4096]:
                raise Failure("gateway-backup.sql is not a PostgreSQL dump")
        elif name == "down":
            containers, volumes, _ = self.compose_objects()
            if containers:
                raise Failure(f"containers left after down: {containers}")
            if not volumes:
                raise Failure("down removed the database volume; the Quickstart says it keeps the data")
        elif name == "down-volumes":
            _, volumes, networks = self.compose_objects()
            if volumes or networks:
                raise Failure(f"left after down -v: volumes {volumes}, networks {networks}")

    def start_provider(self):
        gateway = run(["docker", "ps", "-q", "--filter", f"label=com.docker.compose.project={self.project}",
                       "--filter", "label=com.docker.compose.service=gateway"]).stdout.split()
        if len(gateway) != 1:
            raise Failure(f"expected one gateway container, found {len(gateway)}")
        env = dict(self.env, QUICKSTART_PROVIDER_KEY=self.provider_key, QUICKSTART_PROVIDER_REPLY=PROVIDER_REPLY,
                   QUICKSTART_PROVIDER_PORT=str(PROVIDER_PORT))
        image = provider_image()
        result = run(["docker", "run", "-d", "--name", self.provider, "--label", f"quickstart.run={self.project}",
                      "--label", self.run_label,
                      "--network", f"container:{gateway[0]}",
                      "--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true", "--user", "1000:1000",
                      "-e", "QUICKSTART_PROVIDER_KEY", "-e", "QUICKSTART_PROVIDER_REPLY", "-e", "QUICKSTART_PROVIDER_PORT",
                      image, "node", "-e", PROVIDER_JS], env=env, timeout=300)
        if result.returncode != 0:
            raise Failure("the simulated provider did not start: " + result.stderr.strip())
        # Running is not listening: wait for the line the server prints once
        # its port is bound, or the first call can meet a refused connection.
        for _ in range(60):
            if any(c.get("listening") for c in self.provider_calls()):
                return
            if run(["docker", "inspect", "-f", "{{.State.Running}}", self.provider]).stdout.strip() == "false":
                break
            time.sleep(0.5)
        logs = run(["docker", "logs", "--tail", "20", self.provider])
        raise Failure("the simulated provider is not listening: " + (logs.stdout + logs.stderr).strip()[-500:])

    def check_app_key(self, admin):
        """Step 7 is done in the console; this does the same through the console's own API."""
        origin = {"Origin": f"http://127.0.0.1:{self.port}", "Content-Type": "application/json"}
        status, headers, body = self.http("POST", "/api/v1/admin/login", {"token": admin}, origin)
        if status != 200:
            raise Failure(f"signing in with the admin token answered {status}")
        cookies = [v.split(";", 1)[0] for v in headers.get_all("Set-Cookie") or []]
        session = json.loads(body)
        csrf = session.get("csrf_token") or session.get("data", {}).get("csrf_token")
        if not csrf:
            raise Failure("the console session carries no CSRF token")
        auth = dict(origin, Cookie="; ".join(cookies), **{"X-CSRF-Token": csrf})
        key = {"alias": "quickstart-app", "kind": "virtual", "principal": "quickstart-app", "team": "platform",
               "allowed_models": ["chat-default"], "scopes": ["route:chat"]}
        status, _, body = self.http("POST", "/api/v1/admin/keys", key, auth)
        if status != 201:
            raise Failure(f"creating an app key for the platform team answered {status}: {body[:300]!r}")
        created = json.loads(body)
        data = created.get("data", created)
        secret = next((data[k] for k in ("key", "token", "secret", "bearer") if isinstance(data.get(k), str)), None)
        if not secret:
            raise Failure("the created key carries no one-time secret")
        self.masks.add(secret)
        status, _, body = self.http("POST", "/v1/chat/completions",
                                    {"model": "chat-default", "messages": [{"role": "user", "content": "Hello!"}]},
                                    {"Authorization": "Bearer " + secret, "Content-Type": "application/json"})
        if status != 200 or json.loads(body)["choices"][0]["message"]["content"] != PROVIDER_REPLY:
            raise Failure(f"a call with the new app key answered {status}")
        self.say("[check] the console signs in with the admin token; a key created for the platform team answers 200")

    # -- teardown

    def own_containers(self):
        """The containers carrying this run's label, by id: nothing else is ever removed by name."""
        return run(["docker", "ps", "-a", "-q", "--filter", f"label={self.run_label}"]).stdout.split()

    def teardown(self):
        """Remove what this run created, and only that; audit it."""
        problems = []
        if not self.armed:
            shutil.rmtree(self.work, ignore_errors=True)
            return problems

        def step(label, action, default=None):
            # A hung Docker daemon times one step out; the others, the
            # owned-file removal and the report still run.
            try:
                return action()
            except subprocess.TimeoutExpired:
                problems.append(f"{label} timed out")
                return default

        for container in step("listing this run's containers", self.own_containers, []):
            step(f"docker rm {container}", lambda c=container: run(["docker", "rm", "-f", "-v", c], timeout=60))
        env_file = ROOT / WRITTEN[0]
        env = dict(self.env)
        argv = ["docker", "compose", "-f", str(COMPOSE)]
        if env_file.exists():
            argv[2:2] = ["--env-file", str(env_file)]
        else:
            env["GATEWAY_DATABASE_PASSWORD"] = "unused"
            env["GATEWAY_ENV_FILE"] = "/dev/null"
        result = step("compose down -v", lambda: run([*argv, "down", "-v", "--remove-orphans", "--timeout", "30"], env=env, cwd=ROOT, timeout=300))
        if result is not None and result.returncode != 0:
            problems.append("compose down -v failed: " + result.stderr.strip()[-300:])
        listed = step("the leftover audit", self.compose_objects)
        if listed is not None:
            containers, volumes, networks = listed
            if containers or volumes or networks:
                problems.append(f"left behind: containers {containers}, volumes {volumes}, networks {networks}")
        if step("the provider audit", self.own_containers, []):
            problems.append(f"container {self.provider} left behind")
        for path, written in self.owned.items():
            full = ROOT / path
            if not os.path.lexists(full):
                continue
            if identity(full) == written:
                full.unlink()
            else:
                problems.append(f"{path} changed after this run wrote it; left in place")
        shutil.rmtree(self.work, ignore_errors=True)
        return problems


def command_run(args):
    blocks, problems = parse(args.file.read_text())
    if problems:
        raise Failure(f"{args.file.name}: " + "; ".join(problems))
    runner = Runner(args)
    started = time.monotonic()
    verdict, error = "passed", None
    runnable = [b for b in blocks if b.runnable]
    handled = (signal.SIGTERM, signal.SIGHUP, signal.SIGINT)
    previous = {sig: signal.signal(sig, interrupt) for sig in handled}
    interrupted = None
    try:
        runner.preflight()
        runner.rewrite(runnable)
        for block in runnable:
            out = runner.exec_block(block)
            runner.check(block.value, out)
            runner.say(f"[ok] {block.value}")
    except (Failure, Interrupted, json.JSONDecodeError, KeyError, IndexError, ValueError, OSError, subprocess.TimeoutExpired) as caught:
        for sig in handled:  # from here on a signal must not cut the cleanup short
            signal.signal(sig, signal.SIG_IGN)
        verdict, error = "failed", runner.mask(str(caught) or type(caught).__name__)
        if isinstance(caught, Interrupted):
            interrupted = caught.signum
        runner.say(f"\nFAILED: {error}")
        # The services' last lines, masked, before teardown removes them;
        # only this run's project, never one preflight refused.
        if runner.armed:
            logs = run(["docker", "compose", "-p", args.project, "-f", str(COMPOSE), "logs", "--no-color", "--tail", "60"],
                       env=dict(runner.env, GATEWAY_DATABASE_PASSWORD="unused", GATEWAY_ENV_FILE="/dev/null"), cwd=ROOT)
            if logs.stdout.strip():
                runner.say("--- last Compose logs ---\n" + logs.stdout.rstrip())
    finally:
        for sig in handled:
            signal.signal(sig, signal.SIG_IGN)
        try:
            leftovers = runner.teardown()
        finally:
            for sig, handler in previous.items():
                signal.signal(sig, handler)
    if leftovers:
        verdict = "failed"
        error = (error + "; " if error else "") + "; ".join(leftovers)
        runner.say("CLEANUP FAILED: " + "; ".join(leftovers))
    total = round(time.monotonic() - started, 1)
    report = {"verdict": verdict, "error": error, "seconds": total, "blocks": runner.timings, "project": args.project}
    if args.report:
        Path(args.report).parent.mkdir(parents=True, exist_ok=True)
        Path(args.report).write_text(json.dumps(report, indent=2) + "\n")
    if args.summary:
        rows = "".join(f"| `{t['id']}` | {t['seconds']} |\n" for t in runner.timings)
        Path(args.summary).write_text(f"### Executable Quickstart: {verdict} in {total} s\n\n"
                                      + (f"{error}\n\n" if error else "") + "| Block | Seconds |\n| --- | ---: |\n" + rows)
    print(f"\nQuickstart {verdict} in {total} s ({len(runner.timings)} of {len(runnable)} blocks ran)")
    if interrupted:
        return 128 + interrupted
    return 0 if verdict == "passed" else 1


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n", 1)[0])
    sub = parser.add_subparsers(dest="command", required=True)
    check = sub.add_parser("check", help="check the markers only; starts nothing")
    check.add_argument("--file", type=Path, default=QUICKSTART)
    go = sub.add_parser("run", help="run the Quickstart against a local build")
    go.add_argument("--file", type=Path, default=QUICKSTART, help="a draft of the page; commands still run from the project")
    go.add_argument("--port", type=int)
    go.add_argument("--image")
    go.add_argument("--project", default="m7gtw-quickstart")
    go.add_argument("--report")
    go.add_argument("--summary")
    sub.add_parser("relevant", help="read changed paths on stdin, print quickstart=true|false")
    args = parser.parse_args(argv)
    if args.command == "check":
        blocks, problems = parse(args.file.read_text())
        for problem in problems:
            print(f"{args.file.name}: {problem}", file=sys.stderr)
        if problems:
            return 1
        print(f"quickstart markers ok: {sum(b.runnable for b in blocks)} runnable, {sum(not b.runnable for b in blocks)} shown only")
        return 0
    if args.command == "relevant":
        print("quickstart=" + ("true" if relevant(sys.stdin.read().splitlines()) else "false"))
        return 0
    if args.project and not re.fullmatch(r"[a-z0-9][a-z0-9_-]*", args.project):
        print("--project must be a Compose project name (lowercase letters, digits, - and _)", file=sys.stderr)
        return 2
    try:
        return command_run(args)
    except Failure as error:
        print(f"FAILED: {error}", file=sys.stderr)
        return 1


def _self_test():
    import sys
    import unittest

    rq = sys.modules[__name__]

    PAGE = rq.QUICKSTART.read_text()

    def problems(text):
        return rq.parse(text)[1]

    class Markers(unittest.TestCase):

        def test_the_quickstart_passes(self):
            blocks, found = rq.parse(PAGE)
            self.assertEqual(found, [])
            self.assertEqual([b.value for b in blocks if b.runnable and b.value in rq.REQUIRED], list(rq.REQUIRED))

        def test_an_unmarked_shell_block_fails(self):
            text = PAGE.replace("<!-- run: health -->\n", "")
            self.assertTrue(any("without a <!-- run: id -->" in p for p in problems(text)), problems(text))

    suite = unittest.TestSuite([
        Markers('test_an_unmarked_shell_block_fails'),
        Markers('test_the_quickstart_passes'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
