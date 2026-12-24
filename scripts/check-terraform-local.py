#!/usr/bin/env python3
"""Prove the downloadable Terraform install (deploy/terraform/local) end to end.

It needs Docker, k3d, Terraform, kubectl, Helm and Node, takes several minutes
and reaches public registries, so it is not part of the quality gate (which
runs the module's static checks instead). Run it before offering a change of
the module, the chart or the zip to readers:

  python3 scripts/check-terraform-local.py [--prerelease] [--image TAG] [--report FILE]

--prerelease proves instead the Quickstart's steps for before the first
public release: no registry; the image is loaded with `k3d image import` and
the chart is the checkout's folder (image_repository=gateway, image_tag the
run's own local tag, chart_repository empty, chart the folder's path).

What it does, in order, each step timed:

  1. builds the zip the docs site publishes (docs-site/scripts/terraform-zip.mjs)
     and unpacks it into a work directory outside the checkout;
  2. starts a throwaway registry container standing in for ghcr.io, and an
     ephemeral k3d cluster that pulls localhost:<port>/... from it, created
     with the port mappings the Quickstart gives for expose = nodeport
     (-p N:N@server:0) and expose = loadbalancer (-p L:L@loadbalancer);
  3. builds the image from this checkout with scripts/build-image.sh (in a
     buildx builder of its own, so its cache goes with it; --image reuses a
     local image instead), and pushes it, and the packaged chart, at the
     version the module installs by default;
  4. runs `terraform init` and `terraform apply -auto-approve` in the unpacked
     copy, with exactly four variables set: image_repository and
     chart_repository (the stand-in registry), kubeconfig_path (the
     throwaway cluster's own file, so the reader's kubeconfig is never read
     or written) and local_port (a free port, since 8080 may be taken here).
     TF_VAR_openai_api_key carries a random key that only the simulated
     provider accepts;
  5. checks, with no port-forward of its own: right after apply, the printed
     console_url and api_base_url answer; every Pod is ready; the Secret
     holds exactly the keys of scripts/bootstrap-local-secrets.py and the
     hashes of the output tokens; a second plan shows no change; the admin
     and viewer tokens sign in; the client token's first call through
     api_base_url returns 200 from the simulated provider and a wrong token
     gets 401;
  6. the managed forward: it survives a rollout of the gateway Pod; killed
     by hand (kill -9, as a reboot leaves it), the next plan replaces it and
     the next apply brings the URLs back, after which a plan is empty again;
     `apply -replace` restarts a running forward on the same port; an apply
     on a local port something else holds fails naming the port and
     local_port, and leaves no forward behind;
  7. runs `terraform destroy -auto-approve` and checks the forward stopped,
     its port is free, its .port-forward directory is gone, and the
     namespace and its volume are gone;
  8. expose = nodeport, then (by apply) expose = loadbalancer: the printed
     URLs answer through the k3d port mappings, local_cluster says k3d and
     the admin token signs in; then destroy again.
  No token or password appears in the output of any Terraform command.

The simulated provider is the Quickstart's (scripts/run-quickstart.py): the
same few lines of Node, in the Dockerfile's pinned node image, run as an
ephemeral container of the gateway Pod, so it listens on the Pod's loopback
(the gateway accepts plain HTTP only to a local endpoint). The admin token
points the YAML's openai connection at it through the console API, as an
operator would in Providers. Nothing calls a real provider.

Teardown always runs, on failure and on SIGINT, SIGTERM or SIGHUP: any
port-forward process of the work directory, the cluster, the registry container and its volume, the
network, the builder and its cache, the work directory, and the images this
run pulled or built (by ID, only those absent when it started). Then it
audits that none of them is left and that ~/.kube/config is unchanged.
Nothing is pruned, and no object it did not create is touched.
"""

import argparse
import base64
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import secrets
import shlex
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
import zipfile

ROOT = Path(__file__).resolve().parent.parent
MODULE = ROOT / "deploy" / "terraform" / "local"
CHART = ROOT / "deploy" / "helm" / "gateway"
BOOTSTRAP = ROOT / "scripts" / "bootstrap-local-secrets.py"

# Pinned third-party images of the harness itself (the chart pins its own).
REGISTRY_IMAGE = "registry:2@sha256:a3d8aaa63ed8681a604f1dea0aa03f100d5895b6a58ace528858a7b332415373"
K3S_IMAGE = "rancher/k3s:v1.36.4-k3s1@sha256:edad48e12bf81c3a09ac1c05c0c0ffaaa22145980b989d6fae84543a76b83657"
BUILDKIT_IMAGE = "moby/buildkit:v0.33.1@sha256:cec9f139f45e93c5c69c60f8b07cfad9f43f4ef6b6a6cd917527fea5ff2e3dea"
# Repositories whose images this run may pull; only those are ever removed,
# and only by an ID that was absent when the run started.
PULLED_REPOSITORIES = ("registry", "rancher/k3s", "ghcr.io/k3d-io/k3d-tools", "ghcr.io/k3d-io/k3d-proxy", "moby/buildkit")
TIMEOUTS = {"build": 2400, "apply": 900, "destroy": 600, "cluster": 420}


def load_quickstart():
    spec = importlib.util.spec_from_file_location("run_quickstart", ROOT / "scripts" / "run-quickstart.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


QUICKSTART = load_quickstart()


class Failure(Exception):
    pass


class Interrupted(Exception):
    def __init__(self, signum):
        self.signum = signum
        super().__init__(f"interrupted by {signal.Signals(signum).name}")


def interrupt(signum, _frame):
    raise Interrupted(signum)


def module_default(name):
    """The default of a string variable in variables.tf: the public value the run must keep."""
    text = (MODULE / "variables.tf").read_text()
    match = re.search(r'variable "' + re.escape(name) + r'" \{.*?\n  default\s*=\s*"([^"]*)"', text, re.S)
    if not match:
        raise Failure(f"variables.tf has no string default for {name}")
    return match.group(1)


def bootstrap_keys():
    """The Secret keys scripts/bootstrap-local-secrets.py writes for --target kubernetes."""
    text = BOOTSTRAP.read_text()
    keys = set(re.findall(r'values\["([A-Z0-9_]+)"\]\s*=', text)) | set(re.findall(r'values\.setdefault\(\s*"([A-Z0-9_]+)"', text))
    # Keys only read to carry an old name forward (renamed_key) are not written.
    keys -= set(re.findall(r'renamed_key\("([A-Z0-9_]+)"', text))
    return keys


def module_secret_keys():
    """The data keys of the module's kubernetes_secret_v1, read from main.tf."""
    block = re.search(r'resource "kubernetes_secret_v1" "gateway" \{.*?\n  data = \{\n(.*?)\n  \}', (MODULE / "main.tf").read_text(), re.S)
    if not block:
        raise Failure("main.tf has no kubernetes_secret_v1 data block")
    return set(re.findall(r"^\s*([A-Z0-9_]+)\s*=", block.group(1), re.M))


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def free_node_port():
    """A port in the Kubernetes node port range that is free here, for the k3d mapping N:N."""
    for _ in range(200):
        port = 30000 + secrets.randbelow(2768)
        with socket.socket() as s:
            try:
                s.bind(("0.0.0.0", port))
                return port
            except OSError:
                continue
    raise Failure("no free port in 30000-32767")


def port_refused(port):
    """True when nothing listens on 127.0.0.1:port."""
    with socket.socket() as s:
        s.settimeout(2)
        return s.connect_ex(("127.0.0.1", port)) != 0


def run(argv, timeout=120, **kw):
    kw.setdefault("capture_output", True)
    kw.setdefault("text", True)
    try:
        return subprocess.run(argv, timeout=timeout, **kw)
    except FileNotFoundError:
        return subprocess.CompletedProcess(argv, 127, "", f"{argv[0]}: command not found")


def run_group(argv, timeout, **kw):
    """Run in its own process group and end the whole group on timeout or interruption."""
    process = subprocess.Popen(argv, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, start_new_session=True, **kw)
    try:
        out, _ = process.communicate(timeout=timeout)
        return subprocess.CompletedProcess(argv, process.returncode, out, "")
    except BaseException:
        stop_group(process)
        raise


def stop_group(process):
    for sig, wait in ((signal.SIGTERM, 10), (signal.SIGKILL, 10)):
        try:
            os.killpg(process.pid, sig)
        except ProcessLookupError:
            return
        try:
            process.wait(timeout=wait)
            return
        except subprocess.TimeoutExpired:
            continue


class Check:
    def __init__(self, args):
        self.args = args
        self.name = "tfcheck-" + secrets.token_hex(3)
        self.label = f"m7gtw.check={self.name}"
        self.port = free_port()
        self.local_port = free_port()
        self.node_port = free_node_port()
        self.lb_port = free_port()
        self.registry_host = f"localhost:{self.port}"
        self.registry = f"{self.name}-registry"
        self.network = f"{self.name}-net"
        self.builder = f"{self.name}-builder"
        self.version_tag = module_default("image_tag")
        self.chart_version = module_default("chart_version")
        self.prerelease = args.prerelease
        if self.prerelease:
            self.local_tag = self.name
            self.image = f"gateway:{self.local_tag}"
        else:
            self.image = f"{self.registry_host}/m7gtw/gateway:{self.version_tag}"
        self.provider_key = "sk-tfcheck-" + secrets.token_hex(16)
        # Resolved (/var is /private/var on macOS): Terraform names the folder by its real path.
        self.work = Path(tempfile.mkdtemp(prefix=f"{self.name}-")).resolve()
        self.work.chmod(0o700)
        self.kubeconfig = self.work / "kubeconfig"
        self.module = self.work / "m7gtw-terraform-local"
        self.masks = {self.provider_key}
        self.timings = []
        self.results = []
        self.created = []  # (kind, value), in creation order
        self.baseline_images = set()
        self.kube_home = Path.home() / ".kube" / "config"
        # Taken before anything can fail, so an early failure never reads as a change.
        self.kube_home_before = hashlib.sha256(self.kube_home.read_bytes()).hexdigest() if self.kube_home.exists() else None
        self.tf_logs = []
        helm = self.work / "helm"
        self.env = {k: v for k, v in os.environ.items() if not k.startswith(("TF_", "HELM_", "KUBE"))}
        self.env.update({
            "TF_IN_AUTOMATION": "1", "TF_INPUT": "0", "CHECKPOINT_DISABLE": "1",
            "TF_VAR_openai_api_key": self.provider_key,
            "HELM_CACHE_HOME": str(helm / "cache"), "HELM_CONFIG_HOME": str(helm / "config"), "HELM_DATA_HOME": str(helm / "data"),
        })

    # -- output

    def mask(self, text):
        for value in sorted(self.masks, key=len, reverse=True):
            text = text.replace(value, "***")
        return text

    def say(self, text):
        print(self.mask(text), flush=True)

    def step(self, label, action):
        start = time.monotonic()
        self.say(f"[step] {label}")
        try:
            return action()
        finally:
            seconds = round(time.monotonic() - start, 1)
            self.timings.append({"step": label, "seconds": seconds})
            self.say(f"[time] {label}: {seconds}s")

    def ok(self, text):
        self.results.append(text)
        self.say(f"[check] {text}")

    def must(self, result, what):
        if result.returncode != 0:
            raise Failure(f"{what} failed ({result.returncode}): {self.mask((result.stdout or '') + (result.stderr or ''))[-2000:]}")
        return result

    # -- preflight

    def preflight(self):
        for tool in ("docker", "k3d", "terraform", "kubectl", "helm", "node"):
            if not shutil.which(tool):
                raise Failure(f"{tool} is required (k3d: brew install k3d)")
        self.must(run(["docker", "info", "--format", "{{.ServerVersion}}"]), "docker info")
        if self.args.image:
            self.must(run(["docker", "image", "inspect", self.args.image]), f"the image {self.args.image}")
        if sorted(module_secret_keys()) != sorted(bootstrap_keys()):
            raise Failure(f"main.tf Secret keys {sorted(module_secret_keys())} differ from bootstrap-local-secrets.py {sorted(bootstrap_keys())}")
        self.baseline_images = set(run(["docker", "images", "-a", "-q", "--no-trunc"]).stdout.split())
        self.say(f"[info] run {self.name}: registry {self.registry_host}, image tag {self.version_tag}, chart {self.chart_version}, work {self.work}")

    # -- setup

    def unpack_zip(self):
        archive = self.work / "m7gtw-terraform-local.zip"
        self.must(run(["node", str(ROOT / "docs-site/scripts/terraform-zip.mjs"), str(archive)]), "building the zip")
        again = self.work / "again.zip"
        self.must(run(["node", str(ROOT / "docs-site/scripts/terraform-zip.mjs"), str(again)]), "building the zip again")
        if archive.read_bytes() != again.read_bytes():
            raise Failure("two builds of the zip differ")
        again.unlink()
        with zipfile.ZipFile(archive) as z:
            names = z.namelist()
            if any(not n.startswith("m7gtw-terraform-local/") or ".." in n for n in names):
                raise Failure(f"unexpected entries in the zip: {names}")
            z.extractall(self.work)
        self.ok(f"the zip is reproducible ({len(archive.read_bytes())} bytes, sha256 {hashlib.sha256(archive.read_bytes()).hexdigest()[:16]}...) and unpacks {len(names)} files outside the checkout")

    def start_registry(self):
        self.must(run(["docker", "network", "create", "--label", self.label, self.network]), "creating the network")
        self.created.append(("network", self.network))
        if self.prerelease:
            return
        result = self.must(run(["docker", "run", "-d", "--name", self.registry, "--label", self.label, "--network", self.network,
                                "-p", f"127.0.0.1:{self.port}:5000", REGISTRY_IMAGE], timeout=300), "starting the registry")
        self.created.append(("container", result.stdout.strip()))
        for _ in range(60):
            try:
                with urllib.request.build_opener(urllib.request.ProxyHandler({})).open(f"http://127.0.0.1:{self.port}/v2/", timeout=2):
                    return
            except (urllib.error.URLError, OSError):
                time.sleep(0.5)
        raise Failure("the registry did not answer")

    def start_cluster(self):
        registry = []
        if not self.prerelease:
            config = self.work / "registries.yaml"
            config.write_text(f'mirrors:\n  "{self.registry_host}":\n    endpoint:\n      - "http://{self.registry}:5000"\n')
            registry = ["--registry-config", str(config)]
        self.created.append(("cluster", self.name))
        # The mappings the Quickstart gives for expose = nodeport and loadbalancer,
        # on the loopback address only.
        ports = ["-p", f"127.0.0.1:{self.node_port}:{self.node_port}@server:0",
                 "-p", f"127.0.0.1:{self.lb_port}:{self.lb_port}@loadbalancer"]
        self.must(run_group(["k3d", "cluster", "create", self.name, "--image", K3S_IMAGE, "--network", self.network,
                             *registry, *ports, "--k3s-arg", "--disable=traefik@server:0",
                             "--kubeconfig-update-default=false", "--kubeconfig-switch-context=false",
                             "--wait", "--timeout", "300s"], TIMEOUTS["cluster"], env=self.env), "creating the k3d cluster")
        kubeconfig = self.must(run(["k3d", "kubeconfig", "get", self.name]), "reading the cluster kubeconfig").stdout
        self.kubeconfig.write_text(kubeconfig)
        self.kubeconfig.chmod(0o600)
        self.must(run(self.kubectl("get", "nodes"), timeout=60), "reaching the cluster")

    def kubectl(self, *argv):
        return ["kubectl", "--kubeconfig", str(self.kubeconfig), *argv]

    def build_image(self):
        if self.args.image:
            self.must(run(["docker", "tag", self.args.image, self.image]), "tagging the image")
            self.created.append(("tag", self.image))
            return
        self.created.append(("builder", self.builder))
        self.must(run(["docker", "buildx", "create", "--name", self.builder, "--driver", "docker-container",
                       "--driver-opt", f"image={BUILDKIT_IMAGE}", "--driver-opt", "default-load=true"]), "creating the builder")
        env = dict(self.env, BUILDX_BUILDER=self.builder)
        self.created.append(("image", self.image))
        self.must(run_group(["sh", str(ROOT / "scripts/build-image.sh"), self.image], TIMEOUTS["build"], env=env, cwd=ROOT), "scripts/build-image.sh")
        version = json.loads(self.must(run(["docker", "run", "--rm", self.image, "version"]), "image version").stdout.strip().splitlines()[-1])
        head = run(["git", "rev-parse", "HEAD"], cwd=ROOT).stdout.strip()
        if version.get("revision") != head:
            raise Failure(f"the image reports revision {version.get('revision')}, not {head}")
        self.ok(f"the image built from this checkout reports revision {head[:12]} (modified={version.get('modified')})")

    def push(self):
        if self.prerelease:
            self.must(run(["k3d", "image", "import", self.image, "-c", self.name], timeout=600), "k3d image import")
            self.ok(f"k3d image import loaded {self.image} into the cluster; the chart is the checkout's {CHART.relative_to(ROOT)}")
            return
        self.must(run(["docker", "push", self.image], timeout=600), "pushing the image")
        charts = self.work / "chart"
        self.must(run(["helm", "package", str(CHART), "--version", self.chart_version, "--app-version", self.version_tag, "-d", str(charts)], env=self.env), "helm package")
        self.must(run(["helm", "push", str(charts / f"gateway-{self.chart_version}.tgz"), f"oci://{self.registry_host}/charts", "--plain-http"],
                      env=self.env, timeout=300), "helm push")
        self.ok(f"the stand-in registry holds {self.image} and oci://{self.registry_host}/charts/gateway:{self.chart_version}")

    # -- terraform

    def tf_vars(self, local_port=None, **extra):
        if self.prerelease:
            # The Quickstart's pre-release command, with the run's own tag for local.
            base = ["-var", "image_repository=gateway", "-var", f"image_tag={self.local_tag}",
                    "-var", "chart_repository=", "-var", f"chart={CHART}"]
        else:
            base = ["-var", f"image_repository={self.registry_host}/m7gtw/gateway",
                    "-var", f"chart_repository=oci://{self.registry_host}/charts"]
        base += ["-var", f"kubeconfig_path={self.kubeconfig}", "-var", f"local_port={local_port or self.local_port}"]
        for name, value in extra.items():
            base += ["-var", f"{name}={value}"]
        return base

    def terraform(self, *argv, timeout=300, check=True):
        result = run_group(["terraform", *argv], timeout, env=self.env, cwd=self.module)
        # `output -json` and `show -json` print sensitive values on purpose;
        # every other command a reader runs must never show one.
        if argv[0] not in ("output", "show"):
            self.tf_logs.append(result.stdout)
        if check:
            self.must(result, "terraform " + argv[0])
        return result

    def expect_line(self, result, line, what):
        if line not in re.sub(r"\x1b\[[0-9;]*m", "", result.stdout):
            raise Failure(f"{what} did not end with {line!r}: {self.mask(result.stdout)[-1500:]}")

    def read_outputs(self):
        self.outputs = json.loads(self.terraform("output", "-json").stdout)
        for name in ("admin_token", "viewer_token", "client_token"):
            self.masks.add(self.outputs[name]["value"])
            if not self.outputs[name]["sensitive"]:
                raise Failure(f"the output {name} is not sensitive")
        return self.outputs

    def apply(self):
        self.terraform("init", "-input=false", timeout=300)
        self.created.append(("terraform", str(self.module)))
        applied = self.terraform("apply", "-auto-approve", "-input=false", *self.tf_vars(), timeout=TIMEOUTS["apply"])
        # The Quickstart quotes this line as the expected result.
        self.expect_line(applied, "Apply complete! Resources: 11 added, 0 changed, 0 destroyed.", "apply")
        # Checked at once, before anything else: the URLs work when apply ends.
        self.read_outputs()
        console, api = self.outputs["console_url"]["value"], self.outputs["api_base_url"]["value"]
        if (console, api) != (f"http://localhost:{self.local_port}/ui/", f"http://localhost:{self.local_port}/v1"):
            raise Failure(f"console_url {console!r} and api_base_url {api!r} are not the port-forward's")
        status, headers, _ = self.http("GET", console)
        if status != 200 or "text/html" not in headers.get("Content-Type", ""):
            raise Failure(f"right after apply, console_url answered {status}")
        status, _, body = self.http("GET", api + "/models", headers={"Authorization": "Bearer " + self.outputs["client_token"]["value"]})
        if status != 200 or "data" not in json.loads(body or b"{}"):
            raise Failure(f"right after apply, {api}/models answered {status}")
        self.ok(f"terraform init and apply succeeded from the unpacked zip (11 added); right after it, with no port-forward of this run, console_url {console} answers 200 text/html and api_base_url/models 200; the token outputs are sensitive")
        self.check_forward_running("after apply")

    # -- the managed port-forward

    def forward_dir(self):
        return self.module / ".port-forward"

    def forward_pids(self):
        pids = {}
        for name in ("supervisor", "kubectl"):
            path = self.forward_dir() / f"{name}.pid"
            pids[name] = int(path.read_text().strip()) if path.exists() and path.read_text().strip().isdigit() else None
        return pids

    def our_processes(self):
        """Processes whose command line names this run's work directory: the loop (its script path) and kubectl (its kubeconfig)."""
        out = run(["ps", "-axo", "pid=,args="]).stdout.splitlines()
        return [line.strip() for line in out if str(self.work) in line and "ps -axo" not in line]

    def check_forward_running(self, when):
        pids = self.forward_pids()
        for name, needle in (("supervisor", f"{self.module}/port-forward.sh run"), ("kubectl", f"port-forward svc/gateway-gateway {self.local_port}:8080")):
            pid = pids[name]
            args = run(["ps", "-p", str(pid), "-o", "args="]).stdout.strip() if pid else ""
            if needle not in args:
                raise Failure(f"{when}: the {name} PID file of .port-forward names {pid}, running {args!r}")
        if not (self.forward_dir() / "log").exists() or "Forwarding from 127.0.0.1" not in (self.forward_dir() / "log").read_text():
            raise Failure(f"{when}: .port-forward/log does not show kubectl forwarding")
        return pids

    def wait_url(self, url, seconds):
        for _ in range(seconds):
            status, _, _ = self.http("GET", url, timeout=3)
            if status == 200:
                return True
            time.sleep(1)
        return False

    def check_forward_survives_rollout(self):
        before = self.forward_pids()
        self.must(run(self.kubectl("-n", "m7gtw", "rollout", "restart", "deployment/gateway-gateway")), "rollout restart")
        self.must(run(self.kubectl("-n", "m7gtw", "rollout", "status", "deployment/gateway-gateway", "--timeout=300s"), timeout=320), "rollout status")
        ready = self.outputs["console_url"]["value"].replace("/ui/", "/health/ready")
        if not self.wait_url(ready, 60):
            raise Failure("after a rollout of the gateway, the URL did not answer again within 60 s")
        after = self.check_forward_running("after a rollout")
        if after["supervisor"] != before["supervisor"]:
            raise Failure("the rollout replaced the background loop instead of its kubectl")
        self.check_no_drift("after a rollout")
        self.ok(f"after `rollout restart` of the gateway, the background loop started kubectl again (PID {before['kubectl']} -> {after['kubectl']}) and the URL answers, with no apply; a plan stays empty")

    def check_forward_restart(self):
        pids = self.forward_pids()
        # As a reboot leaves it: both processes gone, their PID files still there.
        for pid in (pids["supervisor"], pids["kubectl"]):
            os.kill(pid, signal.SIGKILL)
        time.sleep(1)
        ready = self.outputs["console_url"]["value"].replace("/ui/", "/health/ready")
        if self.http("GET", ready, timeout=3)[0] != 0 or not port_refused(self.local_port):
            raise Failure("the URL still answers after the forward was killed")
        plan = self.terraform("plan", "-detailed-exitcode", "-input=false", *self.tf_vars(), timeout=300, check=False)
        text = re.sub(r"\x1b\[[0-9;]*m", "", plan.stdout)
        if plan.returncode != 2 or "terraform_data.port_forward[0] must be replaced" not in text or "1 to add, 0 to change, 1 to destroy" not in text:
            raise Failure(f"with the forward killed, the plan does not replace it (exit {plan.returncode}): {self.mask(text)[-1500:]}")
        applied = self.terraform("apply", "-auto-approve", "-input=false", *self.tf_vars(), timeout=TIMEOUTS["apply"])
        self.expect_line(applied, "Apply complete! Resources: 1 added, 0 changed, 1 destroyed.", "the apply after a kill")
        status, _, _ = self.http("GET", self.outputs["console_url"]["value"])
        if status != 200:
            raise Failure(f"right after the second apply, console_url answered {status}")
        new = self.check_forward_running("after the second apply")
        self.check_no_drift("after the second apply")
        self.ok(f"killed with -9 (PID files left, as after a reboot), the forward is noticed by the next plan (1 to add, 1 to destroy); that apply starts it again (PID {new['supervisor']}), console_url answers right after it, and a plan is empty again")

    def check_replace(self):
        before = self.forward_pids()
        applied = self.terraform("apply", "-auto-approve", "-input=false", "-replace=terraform_data.port_forward[0]", *self.tf_vars(), timeout=TIMEOUTS["apply"])
        self.expect_line(applied, "Apply complete! Resources: 1 added, 0 changed, 1 destroyed.", "apply -replace")
        if self.http("GET", self.outputs["console_url"]["value"])[0] != 200:
            raise Failure("right after apply -replace, console_url does not answer")
        after = self.check_forward_running("after apply -replace")
        if after["supervisor"] == before["supervisor"] or run(["ps", "-p", str(before["supervisor"])]).returncode == 0:
            raise Failure(f"apply -replace did not replace the running forward ({before} -> {after})")
        self.check_no_drift("after apply -replace")
        self.ok(f"apply -replace='terraform_data.port_forward[0]' stops the running forward and starts a new one on the same port (PID {before['supervisor']} -> {after['supervisor']}); console_url answers right after it")

    def check_port_taken(self):
        taken = socket.socket()
        taken.bind(("127.0.0.1", 0))
        taken.listen(1)
        port = taken.getsockname()[1]
        try:
            result = self.terraform("apply", "-auto-approve", "-input=false", *self.tf_vars(local_port=port), timeout=TIMEOUTS["apply"], check=False)
        finally:
            taken.close()
        text = re.sub(r"\x1b\[[0-9;]*m", "", result.stdout)
        if result.returncode == 0 or f"local port {port} is already in use on this machine" not in text or "-var local_port=" not in text:
            raise Failure(f"an apply on a taken port did not fail naming it and local_port (exit {result.returncode}): {self.mask(text)[-1500:]}")
        if self.our_processes():
            raise Failure(f"the failed apply left processes behind: {self.our_processes()}")
        if not port_refused(self.local_port):
            raise Failure("the old forward still holds its port after the replacement")
        applied = self.terraform("apply", "-auto-approve", "-input=false", *self.tf_vars(), timeout=TIMEOUTS["apply"])
        self.expect_line(applied, "Apply complete! Resources: 1 added, 0 changed, 1 destroyed.", "the apply back on the free port")
        if self.http("GET", self.outputs["console_url"]["value"])[0] != 200:
            raise Failure("back on the free port, console_url does not answer")
        self.check_forward_running("back on the free port")
        self.check_no_drift("back on the free port")
        self.ok(f"apply with local_port={port}, a port another process holds, fails with 'local port {port} is already in use on this machine' and the -var local_port= hint, and leaves no process; the next apply on the free port works")

    # -- checks

    def check_pods(self):
        pods = json.loads(self.must(run(self.kubectl("-n", "m7gtw", "get", "pods", "-o", "json")), "listing pods").stdout)["items"]
        names = []
        for pod in pods:
            statuses = pod["status"].get("containerStatuses", [])
            if pod["status"].get("phase") != "Running" or not statuses or not all(s.get("ready") for s in statuses):
                raise Failure(f"pod {pod['metadata']['name']} is not ready: {pod['status'].get('phase')}")
            names.append(pod["metadata"]["name"])
        kinds = {"gateway": any(re.fullmatch(r"gateway-gateway-[a-z0-9]+-[a-z0-9]+", n) for n in names),
                 "postgres": "gateway-postgres-0" in names}
        if not all(kinds.values()):
            raise Failure(f"missing pods: {[k for k, v in kinds.items() if not v]} in {names}")
        # The chart's example Collector is opt-in (var.collector).
        if any(n.startswith("gateway-gateway-otel-") for n in names):
            raise Failure(f"the example Collector runs without var.collector: {names}")
        self.gateway_pod = next(n for n in names if re.fullmatch(r"gateway-gateway-[a-z0-9]+-[a-z0-9]+", n) and "otel" not in n)
        self.ok(f"{len(names)} pods ready: {', '.join(sorted(names))}")

    def check_secret(self):
        secret = json.loads(self.must(run(self.kubectl("-n", "m7gtw", "get", "secret", "gateway-secrets", "-o", "json")), "reading the Secret").stdout)
        data = {k: base64.b64decode(v).decode() for k, v in secret["data"].items()}
        self.masks.update(v for v in data.values() if len(v) >= 8)
        expected = bootstrap_keys()
        if set(data) != expected:
            raise Failure(f"Secret keys {sorted(data)} are not those of bootstrap-local-secrets.py {sorted(expected)}")
        for key, output in (("GATEWAY_UI_ADMIN_SHA256", "admin_token"), ("GATEWAY_UI_VIEWER_SHA256", "viewer_token"), ("GATEWAY_CLIENT_KEY_SHA256", "client_token")):
            if data[key] != hashlib.sha256(self.outputs[output]["value"].encode()).hexdigest():
                raise Failure(f"{key} is not the SHA-256 of the {output} output")
        for key in ("GATEWAY_UI_SESSION_KEY", "GATEWAY_PROVIDER_ENCRYPTION_KEY"):
            if not re.fullmatch(r"[0-9a-f]{64}", data[key]):
                raise Failure(f"{key} is not 32 bytes of hex")
        if data["OPENAI_API_KEY"] != self.provider_key:
            raise Failure("OPENAI_API_KEY does not carry TF_VAR_openai_api_key")
        if data["GATEWAY_DATABASE_URL"] != f"postgres://gateway:{data['GATEWAY_DATABASE_PASSWORD']}@gateway-postgres:5432/gateway?sslmode=disable":
            raise Failure("GATEWAY_DATABASE_URL does not use the database password and the chart's PostgreSQL Service")
        self.ok(f"the Secret holds exactly the {len(expected)} keys of bootstrap-local-secrets.py, with the hashes of the output tokens and the provider key from TF_VAR_openai_api_key")

    def check_no_drift(self, when="after apply", **extra):
        result = self.terraform("plan", "-detailed-exitcode", "-input=false", *self.tf_vars(**extra), timeout=300, check=False)
        if result.returncode != 0:
            raise Failure(f"{when}, a plan is not empty (exit {result.returncode}): {self.mask(result.stdout)[-1500:]}")

    def check_plan_empty(self):
        self.check_no_drift()
        self.ok("a second terraform plan shows no change: the running forward keeps its token")

    def check_printed_command(self):
        command = self.outputs["port_forward_command"]["value"]
        # The run's kubeconfig is not kubectl's default, so the printed command must name it.
        expected = f"kubectl --kubeconfig {self.kubeconfig} -n m7gtw port-forward svc/gateway-gateway {self.local_port}:8080"
        if command != expected:
            raise Failure(f"port_forward_command is {command!r}, expected {expected!r}")
        steps = self.terraform("output", "-raw", "next_steps").stdout
        if f"The gateway answers at http://localhost:{self.local_port}" not in steps or "run terraform apply again" not in steps:
            raise Failure(f"next_steps does not say where the gateway answers and how to restart the forward: {steps[:600]}")
        copy = self.outputs["admin_token_copy_command"]["value"]
        if not copy.startswith("terraform output -raw admin_token | sh -c ") or copy not in steps:
            raise Failure(f"next_steps does not give the copy command of the admin token: {steps[:600]}")
        self.ok("port_forward_command names the run's kubeconfig; next_steps gives the URL, the token's copy command and how to restart the forward")

    def http(self, method, url, body=None, headers=None, timeout=30):
        request = urllib.request.Request(url, method=method,
                                         data=json.dumps(body).encode() if body is not None else None, headers=headers or {})
        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
        try:
            with opener.open(request, timeout=timeout) as response:
                return response.status, response.headers, response.read()
        except urllib.error.HTTPError as error:
            return error.code, error.headers, error.read()
        except (urllib.error.URLError, OSError):
            return 0, {}, b""

    def origin(self):
        return self.outputs["console_url"]["value"].rsplit("/ui/", 1)[0]

    def api(self, path):
        return self.origin() + path

    def login(self, token):
        origin = {"Origin": self.origin(), "Content-Type": "application/json"}
        status, headers, body = self.http("POST", self.api("/api/v1/admin/login"), {"token": token}, origin)
        if status != 200:
            return status, None
        cookies = [v.split(";", 1)[0] for v in headers.get_all("Set-Cookie") or []]
        session = json.loads(body)
        csrf = session.get("csrf_token") or session.get("data", {}).get("csrf_token")
        return status, dict(origin, Cookie="; ".join(cookies), **{"X-CSRF-Token": csrf or ""})

    def check_console(self):
        status, headers, _ = self.http("GET", self.outputs["console_url"]["value"])
        if status != 200 or "text/html" not in headers.get("Content-Type", ""):
            raise Failure(f"console_url answered {status}")
        status, self.admin = self.login(self.outputs["admin_token"]["value"])
        if status != 200:
            raise Failure(f"signing in with the admin token answered {status}")
        status, viewer = self.login(self.outputs["viewer_token"]["value"])
        if status != 200:
            raise Failure(f"signing in with the viewer token answered {status}")
        status, _, body = self.http("GET", self.api("/api/v1/admin/config"), headers=viewer)
        view = json.loads(body) if status == 200 else {}
        if view.get("data", view).get("can_manage") is not False:
            raise Failure(f"the viewer session reads the configuration as a manager ({status})")
        status, _ = self.login("gw_admin_wrong" + secrets.token_hex(16))
        if status != 401:
            raise Failure(f"a wrong console token answered {status}, expected 401")
        self.ok("at console_url the admin and viewer tokens sign in (the viewer cannot manage); a wrong token gets 401")

    def start_provider(self):
        image = QUICKSTART.MIRROR + QUICKSTART.node_image()
        name = "simulated-provider"
        patch = {"spec": {"ephemeralContainers": [{
            # Node as PID 1 ignores SIGTERM; without the handler every Pod
            # deletion would wait the gateway's whole 180 s grace period.
            "name": name, "image": image, "command": ["node", "-e", 'process.on("SIGTERM", () => process.exit(0));' + QUICKSTART.PROVIDER_JS],
            "env": [{"name": "QUICKSTART_PROVIDER_KEY", "value": self.provider_key},
                    {"name": "QUICKSTART_PROVIDER_REPLY", "value": QUICKSTART.PROVIDER_REPLY},
                    {"name": "QUICKSTART_PROVIDER_PORT", "value": str(QUICKSTART.PROVIDER_PORT)}],
            "securityContext": {"runAsUser": 1000, "runAsGroup": 1000, "runAsNonRoot": True, "allowPrivilegeEscalation": False,
                                "readOnlyRootFilesystem": True, "capabilities": {"drop": ["ALL"]}},
        }]}}
        patch_file = self.work / "provider-patch.json"
        patch_file.write_text(json.dumps(patch))
        patch_file.chmod(0o600)
        self.must(run(self.kubectl("-n", "m7gtw", "patch", "pod", self.gateway_pod, "--subresource", "ephemeralcontainers",
                                   "--type", "strategic", "--patch-file", str(patch_file))), "adding the simulated provider")
        for _ in range(240):
            if any(c.get("listening") for c in self.provider_calls()):
                self.ok(f"the simulated provider listens on the gateway Pod's loopback ({image.split('@')[0]})")
                return
            time.sleep(1)
        raise Failure("the simulated provider is not listening: " + self.mask(run(self.kubectl("-n", "m7gtw", "describe", "pod", self.gateway_pod)).stdout[-1500:]))

    def provider_calls(self):
        logs = run(self.kubectl("-n", "m7gtw", "logs", self.gateway_pod, "-c", "simulated-provider")).stdout.splitlines()
        return [json.loads(line) for line in logs if line.startswith("{")]

    def point_provider(self):
        status, _, body = self.http("GET", self.api("/api/v1/admin/config"), headers=self.admin)
        if status != 200:
            raise Failure(f"reading the configuration answered {status}")
        view = json.loads(body)
        view = view.get("data", view)
        provider = next((p for p in view.get("providers", []) if p.get("id") == "openai"), None)
        if not provider:
            raise Failure("the configuration has no openai provider")
        edit = {"id": "openai", "protocol": provider.get("protocol", "openai"),
                "base_url": f"http://127.0.0.1:{QUICKSTART.PROVIDER_PORT}/v1"}
        if provider.get("auth"):
            edit["auth"] = provider["auth"]
        status, _, body = self.http("PUT", self.api("/api/v1/admin/providers/openai"), {"version": view["version"], "provider": edit}, self.admin)
        if status not in (200, 201):
            raise Failure(f"pointing the openai connection at the simulated provider answered {status}: {self.mask(body.decode(errors='replace'))[:400]}")
        self.ok("the admin token points the openai connection at the simulated provider through the console API, keeping its key from the Secret")

    def check_first_call(self):
        call = {"model": "chat-default", "messages": [{"role": "user", "content": "Hello!"}]}
        url = self.outputs["api_base_url"]["value"] + "/chat/completions"
        status, _, body = self.http("POST", url, call,
                                    {"Authorization": "Bearer " + self.outputs["client_token"]["value"], "Content-Type": "application/json"})
        if status != 200:
            raise Failure(f"the first call answered {status}: {self.mask(body.decode(errors='replace'))[:400]}")
        if json.loads(body)["choices"][0]["message"]["content"] != QUICKSTART.PROVIDER_REPLY:
            raise Failure("the first call did not return the simulated provider's completion")
        calls = [c for c in self.provider_calls() if "call" in c]
        if calls != [{"call": "/v1/chat/completions", "method": "POST", "authorized": True, "model": "gpt-4o-mini", "status": 200}]:
            raise Failure(f"the simulated provider saw {calls}, expected one authorized call for gpt-4o-mini")
        status, _, _ = self.http("POST", url, call, {"Authorization": "Bearer gw_wrong" + secrets.token_hex(16), "Content-Type": "application/json"})
        if status != 401:
            raise Failure(f"a wrong client token answered {status}, expected 401")
        self.ok(f"the client token's first call through api_base_url ({url}) returns 200 with the simulated provider's completion, sent with the key from TF_VAR_openai_api_key; a wrong token gets 401")

    def check_no_secret_in_output(self):
        joined = "\n".join(self.tf_logs)
        leaked = [v for v in self.masks if v in joined]
        if leaked:
            raise Failure(f"{len(leaked)} secret values appear in the Terraform output")
        self.ok(f"no token, password or key appears in the output of {len(self.tf_logs)} Terraform commands")

    def destroy(self, **extra):
        destroyed = self.terraform("destroy", "-auto-approve", "-input=false", *self.tf_vars(**extra), timeout=TIMEOUTS["destroy"])
        self.expect_line(destroyed, "Destroy complete! Resources: 11 destroyed.", "destroy")
        for _ in range(120):
            result = run(self.kubectl("get", "namespace", "m7gtw"))
            if result.returncode != 0 and "NotFound" in result.stderr:
                break
            time.sleep(1)
        else:
            raise Failure("the namespace m7gtw is still there after destroy")
        volumes = json.loads(self.must(run(self.kubectl("get", "pv", "-o", "json")), "listing volumes").stdout)["items"]
        claims = json.loads(self.must(run(self.kubectl("get", "pvc", "-A", "-o", "json")), "listing claims").stdout)["items"]
        for _ in range(60):
            if not volumes and not claims:
                break
            time.sleep(1)
            volumes = json.loads(run(self.kubectl("get", "pv", "-o", "json")).stdout)["items"]
            claims = json.loads(run(self.kubectl("get", "pvc", "-A", "-o", "json")).stdout)["items"]
        if volumes or claims:
            raise Failure(f"left after destroy: {len(volumes)} volumes, {len(claims)} claims")
        state = json.loads(self.terraform("show", "-json").stdout or "{}")
        if state.get("values", {}).get("root_module", {}).get("resources"):
            raise Failure("the Terraform state still holds resources")
        return destroyed

    def destroy_forward(self):
        pids = self.forward_pids()
        self.destroy()
        alive = [pid for pid in pids.values() if pid and run(["ps", "-p", str(pid)]).returncode == 0]
        if alive or self.our_processes():
            raise Failure(f"destroy left the forward running: {alive} {self.our_processes()}")
        if not port_refused(self.local_port):
            raise Failure(f"local port {self.local_port} still answers after destroy")
        if self.forward_dir().exists():
            raise Failure(f".port-forward is still there after destroy: {sorted(p.name for p in self.forward_dir().iterdir())}")
        self.ok(f"terraform destroy (11 destroyed) stopped the forward (PIDs {pids['supervisor']} and {pids['kubectl']} gone), freed local port {self.local_port}, removed .port-forward, the release, the Secret, the namespace and the database volume; the state is empty")

    # -- nodeport and loadbalancer

    def check_exposed(self, mode, port, applied, added):
        self.expect_line(applied, added, f"apply with expose={mode}")
        outputs = self.read_outputs()
        base = f"http://localhost:{port}"
        if (outputs["console_url"]["value"], outputs["api_base_url"]["value"]) != (base + "/ui/", base + "/v1"):
            raise Failure(f"expose={mode}: console_url {outputs['console_url']['value']!r} is not {base}/ui/")
        if outputs["local_cluster"]["value"] != "k3d" or outputs["expose"]["value"] != mode:
            raise Failure(f"expose={mode}: local_cluster is {outputs['local_cluster']['value']!r}, expose {outputs['expose']['value']!r}")
        steps = self.terraform("output", "-raw", "next_steps").stdout
        mapping = f"{port}:{port}@server:0" if mode == "nodeport" else f"{port}:{port}@loadbalancer"
        if mapping not in steps:
            raise Failure(f"expose={mode}: next_steps does not give the k3d mapping {mapping}: {steps[:800]}")
        # ServiceLB starts its Pod after the Service exists: a few seconds.
        if not self.wait_url(base + "/health/ready", 90):
            raise Failure(f"expose={mode}: {base}/health/ready did not answer")
        status, headers, _ = self.http("GET", base + "/ui/")
        if status != 200 or "text/html" not in headers.get("Content-Type", ""):
            raise Failure(f"expose={mode}: console_url answered {status}")
        status, _ = self.login(outputs["admin_token"]["value"])
        if status != 200:
            raise Failure(f"expose={mode}: the admin token sign-in answered {status}")
        status, _, _ = self.http("GET", outputs["api_base_url"]["value"] + "/models", headers={"Authorization": "Bearer " + outputs["client_token"]["value"]})
        if status != 200:
            raise Failure(f"expose={mode}: api_base_url/models answered {status}")
        if self.forward_dir().exists() or self.our_processes():
            raise Failure(f"expose={mode} runs a port-forward: {self.our_processes()}")
        self.ok(f"expose={mode}: local_cluster k3d, next_steps names the mapping {mapping}, and through it console_url {base}/ui/ answers, the admin token signs in and api_base_url/models answers 200; no port-forward runs")

    def nodeport(self):
        applied = self.terraform("apply", "-auto-approve", "-input=false", *self.tf_vars(expose="nodeport", node_port=self.node_port), timeout=TIMEOUTS["apply"])
        self.check_exposed("nodeport", self.node_port, applied, "Apply complete! Resources: 11 added, 0 changed, 0 destroyed.")
        self.check_no_drift("with expose=nodeport", expose="nodeport", node_port=self.node_port)

    def loadbalancer(self):
        applied = self.terraform("apply", "-auto-approve", "-input=false", *self.tf_vars(expose="loadbalancer", load_balancer_port=self.lb_port), timeout=TIMEOUTS["apply"])
        self.check_exposed("loadbalancer", self.lb_port, applied, "Apply complete! Resources: 1 added, 0 changed, 1 destroyed.")
        self.check_no_drift("with expose=loadbalancer", expose="loadbalancer", load_balancer_port=self.lb_port)
        self.destroy(expose="loadbalancer", load_balancer_port=self.lb_port)
        self.created.remove(("terraform", str(self.module)))
        self.ok("terraform destroy with expose=loadbalancer removed everything (11 destroyed); the state is empty")

    # -- teardown

    def stop_processes(self):
        """Kills what is left of this run's port-forward: processes naming its work directory."""
        for line in self.our_processes():
            pid = int(line.split(None, 1)[0])
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass

    def teardown(self):
        problems = []

        def attempt(label, argv, timeout=300):
            try:
                result = run(argv, timeout=timeout)
            except subprocess.TimeoutExpired:
                problems.append(f"{label}: no answer in {timeout}s")
                return
            if result.returncode != 0:
                problems.append(f"{label}: {self.mask(result.stderr or result.stdout).strip()[-300:]}")

        self.stop_processes()
        for kind, value in reversed(self.created):
            if kind == "terraform":
                # Apply ran but destroy did not: the cluster goes next, which takes everything in it.
                continue
            if kind == "cluster":
                attempt("deleting the cluster", ["k3d", "cluster", "delete", value])
            elif kind == "container":
                attempt("removing the registry", ["docker", "rm", "-f", "-v", value])
            elif kind == "network":
                attempt("removing the network", ["docker", "network", "rm", value])
            elif kind == "builder":
                attempt("removing the builder", ["docker", "buildx", "rm", "--force", value])
            elif kind in ("image", "tag"):
                if run(["docker", "image", "inspect", value]).returncode == 0:
                    attempt(f"removing {value}", ["docker", "rmi", value])
        # Images this run pulled: the pinned repositories only, by an ID absent at the start.
        for line in run(["docker", "images", "-a", "--no-trunc", "--format", "{{.Repository}} {{.ID}}"]).stdout.splitlines():
            repository, image_id = line.split(" ", 1)
            if repository in PULLED_REPOSITORIES and image_id not in self.baseline_images:
                attempt(f"removing pulled {repository}", ["docker", "rmi", "-f", image_id])
        shutil.rmtree(self.work, ignore_errors=True)
        return problems + self.audit()

    def audit(self):
        left = []
        if run(["docker", "ps", "-a", "-q", "--filter", f"label={self.label}"]).stdout.split():
            left.append("containers with the run label")
        if run(["docker", "ps", "-a", "-q", "--filter", f"label=k3d.cluster={self.name}"]).stdout.split():
            left.append("k3d node containers")
        if [v for v in run(["docker", "volume", "ls", "-q"]).stdout.split() if self.name in v]:
            left.append("volumes named after the run")
        if [n for n in run(["docker", "network", "ls", "--format", "{{.Name}}"]).stdout.split() if self.name in n]:
            left.append("networks named after the run")
        if self.name in run(["docker", "buildx", "ls"]).stdout:
            left.append("the builder")
        if self.name in run(["k3d", "cluster", "list"]).stdout:
            left.append("the k3d cluster")
        new = [line for line in run(["docker", "images", "-a", "--no-trunc", "--format", "{{.Repository}}:{{.Tag}} {{.ID}}"]).stdout.splitlines()
               if line.split(" ", 1)[1] not in self.baseline_images and (line.startswith(PULLED_REPOSITORIES) or self.registry_host in line or self.name in line)]
        if new:
            left.append(f"images {new}")
        if self.our_processes():
            left.append(f"port-forward processes {self.our_processes()}")
        if self.work.exists():
            left.append(f"the work directory {self.work}")
        after = hashlib.sha256(self.kube_home.read_bytes()).hexdigest() if self.kube_home.exists() else None
        if after != self.kube_home_before:
            left.append("~/.kube/config changed")
        if not left:
            self.say("[audit] nothing left: no container, volume, network, builder, cluster, pulled image, port-forward process or work directory of this run; ~/.kube/config unchanged")
        return [f"left after teardown: {item}" for item in left]

    def main(self):
        self.step("preflight", self.preflight)
        self.step("build and unpack the zip", self.unpack_zip)
        self.step("create the network" if self.prerelease else "start the stand-in registry", self.start_registry)
        self.step("create the k3d cluster", self.start_cluster)
        self.step("build the image" if not self.args.image else "tag the given image", self.build_image)
        self.step("import the image" if self.prerelease else "push the image and the chart", self.push)
        self.step("terraform init and apply, then the URLs at once", self.apply)
        self.step("check pods", self.check_pods)
        self.step("check the Secret", self.check_secret)
        self.step("check a second plan", self.check_plan_empty)
        self.step("check the printed command and next steps", self.check_printed_command)
        self.step("check the console and the tokens", self.check_console)
        self.step("start the simulated provider", self.start_provider)
        self.step("point the provider at it", self.point_provider)
        self.step("first call through api_base_url", self.check_first_call)
        self.step("the forward survives a rollout", self.check_forward_survives_rollout)
        self.step("a killed forward comes back with apply", self.check_forward_restart)
        self.step("apply -replace restarts a running forward", self.check_replace)
        self.step("a taken local port fails clearly", self.check_port_taken)
        self.step("terraform destroy stops the forward", self.destroy_forward)
        self.step("expose = nodeport", self.nodeport)
        self.step("expose = loadbalancer, then destroy", self.loadbalancer)
        self.check_no_secret_in_output()

def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.split("\n", 1)[0])
    parser.add_argument("--prerelease", action="store_true", help="prove the pre-release steps: k3d image import and the checkout's chart folder")
    parser.add_argument("--image", help="use this local image instead of building one (it is tagged for the registry, never removed)")
    parser.add_argument("--report", help="write the steps, timings and results as JSON here")
    args = parser.parse_args(argv)
    for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
        signal.signal(sig, interrupt)
    check = Check(args)
    started = time.monotonic()
    failure = None
    try:
        check.main()
    except (Failure, Interrupted, subprocess.TimeoutExpired) as error:
        failure = str(error)
        check.say(f"[fail] {failure}")
    finally:
        for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            signal.signal(sig, signal.SIG_IGN)
        teardown_start = time.monotonic()
        problems = check.teardown()
        check.timings.append({"step": "teardown and audit", "seconds": round(time.monotonic() - teardown_start, 1)})
        for problem in problems:
            check.say(f"[fail] {problem}")
    total = round(time.monotonic() - started, 1)
    verdict = "pass" if not failure and not problems else "fail"
    check.say(f"[{verdict}] {len(check.results)} checks in {total}s")
    if args.report:
        Path(args.report).write_text(json.dumps({"run": check.name, "verdict": verdict, "seconds": total, "failure": failure,
                                                 "cleanup_problems": problems, "checks": check.results, "timings": check.timings}, indent=2) + "\n")
    return 0 if verdict == "pass" else 1


def _self_test():
    import os
    from pathlib import Path
    import shutil
    import subprocess
    import tempfile
    import time
    import unittest
    import zipfile

    ROOT = Path(__file__).resolve().parent.parent

    MODULE = ROOT / "deploy" / "terraform" / "local"

    ZIPPER = ROOT / "docs-site" / "scripts" / "terraform-zip.mjs"

    def build(out, directory=None):
        argv = ["node", str(ZIPPER), str(out)] + ([str(directory)] if directory else [])
        subprocess.run(argv, check=True, capture_output=True, text=True, timeout=60)
        return Path(out).read_bytes()

    class ZipTest(unittest.TestCase):

        def test_reproducible_and_exact(self):
            with tempfile.TemporaryDirectory() as tmp:
                tmp = Path(tmp)
                copy = tmp / "module"
                shutil.copytree(MODULE, copy, ignore=shutil.ignore_patterns(".terraform", "*.tfstate*", ".port-forward"))
                first = build(tmp / "a.zip", copy)
                # Other timestamps and stray local files must change nothing.
                later = time.time() + 3600
                for path in copy.iterdir():
                    os.utime(path, (later, later))
                (copy / ".terraform").mkdir()
                (copy / ".terraform" / "providers.txt").write_text("cache")
                (copy / "terraform.tfstate").write_text("{}")
                (copy / "my.tfvars").write_text('openai_api_key = "x"')
                (copy / "local_override.tf").write_text('variable "x" {}')
                (copy / ".port-forward").mkdir()
                (copy / ".port-forward" / "log").write_text("Forwarding from 127.0.0.1:8080")
                self.assertEqual(first, build(tmp / "b.zip", copy))
                with zipfile.ZipFile(tmp / "a.zip") as archive:
                    self.assertIsNone(archive.testzip())
                    infos = archive.infolist()
                    names = [i.filename for i in infos]
                    self.assertEqual(names, sorted(names))
                    expected = sorted([".gitignore", ".terraform.lock.hcl", "README.md", "expose.tf", "main.tf", "outputs.tf", "port-forward.sh", "variables.tf", "versions.tf"])
                    self.assertEqual(names, [f"m7gtw-terraform-local/{n}" for n in expected])
                    for info in infos:
                        self.assertEqual(info.date_time, (1980, 1, 1, 0, 0, 0))
                        self.assertEqual(info.external_attr >> 16, 0o100644)
                        self.assertEqual(info.compress_type, zipfile.ZIP_STORED)
                        self.assertEqual(archive.read(info), (MODULE / info.filename.split("/", 1)[1]).read_bytes())

        def test_missing_file_refused(self):
            with tempfile.TemporaryDirectory() as tmp:
                copy = Path(tmp) / "module"
                shutil.copytree(MODULE, copy, ignore=shutil.ignore_patterns(".terraform", "*.tfstate*", ".port-forward"))
                (copy / ".terraform.lock.hcl").unlink()
                result = subprocess.run(["node", str(ZIPPER), str(Path(tmp) / "c.zip"), str(copy)], capture_output=True, text=True, timeout=60)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(".terraform.lock.hcl is missing", result.stderr)

    suite = unittest.TestSuite([
        ZipTest('test_missing_file_refused'),
        ZipTest('test_reproducible_and_exact'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())

    sys.exit(main())
