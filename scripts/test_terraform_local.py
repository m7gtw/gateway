#!/usr/bin/env python3
"""Static contracts of the Terraform local install (deploy/terraform/local).

Hermetic, a few seconds: no cluster, no provider download. The end to end
proof is scripts/check-terraform-local.py, which needs Docker and k3d.

- the zip the docs site publishes is byte-identical across builds and file
  timestamps, holds exactly the module's named files (never a .terraform/
  directory, a state, a tfvars, an override file or a .port-forward/
  directory left in the folder), dated 1980-01-01 and 0644;
- the Secret the module writes has exactly the keys of
  scripts/bootstrap-local-secrets.py --target kubernetes;
- every variable has a default and a description, the provider key is
  sensitive, and so are the token outputs;
- admin_token_copy_command, which next_steps prints, run as documented
  (eval of the output) by sh with a stand-in terraform: the token reaches
  the first usable clipboard tool (pbcopy, wl-copy with a Wayland display,
  xclip or xsel with an X display, clip.exe) on standard input only, never
  the output or an argument; with no tool, over SSH, or with an empty
  output it copies nothing, fails and says why;
- the providers are pinned to exact versions that the lock file records,
  with checksums for five platforms;
- port-forward.sh, with a stand-in kubectl that serves /health/ready on the
  local port: start waits until it answers and records its token, which
  status then reports; the loop starts kubectl again when it exits; killed
  with -9 (as a reboot leaves it) status asks for a new token; stop ends
  both processes, frees the port and removes the directory, and never
  stops a process whose command line is not this folder's, even in a path
  ps escapes; a port taken on 127.0.0.1 or ::1 and a missing kubectl fail
  with their own message, and so do a missing curl or ps and a ps without -p
  (BusyBox); the context is pinned at start; a deleted folder, or a start
  killed before it finished (an interrupted apply), stops the loop. Under dash too, when installed, since Linux runs /bin/sh
  as dash;
- with terraform on PATH, the module is formatted (`terraform fmt -check`,
  which reads no provider); without it that one check is skipped, explicitly.
"""

import importlib.util
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import time
import unittest
import zipfile

ROOT = Path(__file__).resolve().parent.parent
MODULE = ROOT / "deploy" / "terraform" / "local"
ZIPPER = ROOT / "docs-site" / "scripts" / "terraform-zip.mjs"


def load_check():
    spec = importlib.util.spec_from_file_location("check_terraform_local", ROOT / "scripts" / "check-terraform-local.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


CHECK = load_check()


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


class ModuleTest(unittest.TestCase):
    def test_secret_keys_match_bootstrap(self):
        self.assertEqual(CHECK.module_secret_keys(), CHECK.bootstrap_keys())
        self.assertIn("GATEWAY_DATABASE_URL", CHECK.bootstrap_keys())
        self.assertNotIn("GATEWAY_POSTGRES_PASSWORD", CHECK.bootstrap_keys())

    def test_variables_have_defaults(self):
        text = (MODULE / "variables.tf").read_text()
        blocks = re.findall(r'variable "([a-z_]+)" \{(.*?)\n\}', text, re.S)
        self.assertGreater(len(blocks), 10)
        for name, body in blocks:
            with self.subTest(variable=name):
                self.assertRegex(body, r"\n  default\s*=", f"{name} has no default")
                self.assertRegex(body, r"\n  description\s*=", f"{name} has no description")
        self.assertRegex(dict(blocks)["openai_api_key"], r"sensitive\s*=\s*true")
        self.assertEqual(CHECK.module_default("image_repository"), "ghcr.io/m7gtw/gateway")
        self.assertEqual(CHECK.module_default("chart_repository"), "oci://ghcr.io/m7gtw/charts")
        self.assertEqual(CHECK.module_default("image_tag"), CHECK.module_default("chart_version"))
        # The URLs work when apply ends only with the managed forward.
        self.assertEqual(CHECK.module_default("expose"), "port-forward")
        self.assertIn('contains(["port-forward", "nodeport", "loadbalancer", "none"], var.expose)', dict(blocks)["expose"])

    def test_token_outputs_sensitive(self):
        outputs = dict(re.findall(r'output "([a-z_]+)" \{(.*?)\n\}', (MODULE / "outputs.tf").read_text(), re.S))
        for name in ("admin_token", "viewer_token", "client_token"):
            self.assertRegex(outputs[name], r"sensitive\s*=\s*true", name)
        for name, body in outputs.items():
            if name not in ("admin_token", "viewer_token", "client_token"):
                self.assertNotIn("random_", body, f"{name} exposes a generated value")

    def test_admin_token_copy_command_never_shows_the_token(self):
        """The printed line, run as documented (eval of the output) by sh with
        stand-in terraform and clipboard tools."""
        source = (MODULE / "outputs.tf").read_text()
        command = re.search(r'^  admin_token_copy_command = "(.*)"$', source, re.M).group(1).replace('\\"', '"')
        self.assertIn("local.admin_token_copy_command", re.search(r'output "next_steps" \{(.*?)\n\}', source, re.S).group(1))
        token = "gw_admin_" + os.urandom(32).hex()
        with tempfile.TemporaryDirectory() as scratch:
            scratch = Path(scratch)
            tools, record = scratch / "bin", scratch / "record"
            tools.mkdir()
            record.mkdir()
            (scratch / "command").write_text(command)
            for name in ("sh", "cat"):
                (tools / name).symlink_to(shutil.which(name))
            # Answers both outputs the documented line reads; EMPTY models a
            # token output that came back empty (a wrong folder, an old state).
            (tools / "terraform").write_text(
                "#!/bin/sh\n"
                f"[ \"$*\" = 'output -raw admin_token_copy_command' ] && exec cat '{scratch / 'command'}'\n"
                "[ \"$*\" = 'output -raw admin_token' ] || exit 9\n"
                f"[ -n \"$EMPTY\" ] || printf %s '{token}'\n")
            recorder = '#!/bin/sh\nprintf "%s\\n" "$0" "$@" > "$RECORD/argv"\ncat > "$RECORD/stdin"\n'
            cases = (
                ("macOS", ["pbcopy"], {}, "pbcopy", ""),
                ("X11", ["xclip"], {"DISPLAY": ":0"}, "xclip", "-selection clipboard"),
                ("X11 with an idle Wayland tool", ["wl-copy", "xsel"], {"DISPLAY": ":0"}, "xsel", "--clipboard --input"),
                ("Wayland", ["wl-copy", "xclip"], {"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"}, "wl-copy", ""),
                ("WSL", ["clip.exe"], {}, "clip.exe", ""),
                ("X11 tool without a display", ["xclip"], {}, None, "no clipboard tool"),
                ("none", [], {}, None, "no clipboard tool"),
                ("SSH", ["pbcopy"], {"SSH_CONNECTION": "192.0.2.1 50000 192.0.2.2 22"}, None, "over SSH"),
                ("empty output", ["pbcopy"], {"EMPTY": "1"}, None, "no token read"),
            )
            for case, present, env, tool, expected in cases:
                with self.subTest(case):
                    for stale in list(tools.glob("*")):
                        if stale.name not in ("sh", "cat", "terraform"):
                            stale.unlink()
                    for stale in record.glob("*"):
                        stale.unlink()
                    for name in present:
                        (tools / name).write_text(recorder)
                    for path in tools.glob("*"):
                        if not path.is_symlink():
                            path.chmod(0o755)
                    result = subprocess.run(["sh", "-c", 'eval "$(terraform output -raw admin_token_copy_command)"'],
                                            capture_output=True, text=True, timeout=30,
                                            env={"PATH": str(tools), "RECORD": str(record), **env})
                    self.assertNotIn(token, result.stdout + result.stderr)
                    if tool:
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertEqual((record / "stdin").read_text(), token)
                        self.assertEqual((record / "argv").read_text().split("\n")[:-1], [str(tools / tool)] + expected.split())
                    else:
                        self.assertNotEqual(result.returncode, 0)
                        self.assertIn(expected, result.stderr)
                        self.assertFalse((record / "stdin").exists(), "a clipboard tool ran")

    def test_providers_pinned_and_locked(self):
        versions = dict(re.findall(r'source\s*=\s*"hashicorp/([a-z]+)"\s*\n\s*version\s*=\s*"([^"]+)"', (MODULE / "versions.tf").read_text()))
        self.assertEqual(set(versions), {"kubernetes", "helm", "random", "external"})
        lock = (MODULE / ".terraform.lock.hcl").read_text()
        for name, version in versions.items():
            with self.subTest(provider=name):
                self.assertRegex(version, r"^\d+\.\d+\.\d+$")
                block = re.search(r'provider "registry\.terraform\.io/hashicorp/' + name + r'" \{(.*?)\n\}', lock, re.S)
                self.assertIsNotNone(block, f"{name} is not in the lock")
                self.assertIn(f'version     = "{version}"', block.group(1))
                self.assertEqual(block.group(1).count('"h1:'), 5, f"{name}: one h1 checksum per platform")

    def test_formatted(self):
        terraform = shutil.which("terraform")
        if not terraform:
            print("SKIP terraform fmt -check: terraform is not on PATH")
            return
        result = subprocess.run([terraform, "fmt", "-check", "-diff", str(MODULE)], capture_output=True, text=True, timeout=60)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)


# A stand-in for kubectl: `config current-context` prints a context, and
# `port-forward svc/<service> <local>:<remote>` listens on the local port and
# answers 200, or prints kubectl's own messages for a taken port and exits 1.
# Its command line keeps kubectl's arguments, which is what port-forward.sh
# checks before it stops a PID.
FAKE_KUBECTL = r'''#!/bin/sh
case " $* " in
  *" config current-context "*) echo fake-context; exit 0 ;;
esac
for last; do :; done
exec python3 -c '
import http.server, os, socket, sys, time
port = int(sys.argv[1])
time.sleep(float(os.environ.get("FAKE_DELAY", "0")))
if os.environ.get("FAKE_ONLY_IPV6"):
    # What kubectl prints when 127.0.0.1 is taken and ::1 is not.
    print(f"Forwarding from [::1]:{port} -> 8080", flush=True)
    time.sleep(60)
    sys.exit(0)
class Ok(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200); self.end_headers(); self.wfile.write(b"ok")
    def log_message(self, *a):
        pass
try:
    server = http.server.HTTPServer(("127.0.0.1", port), Ok)
except OSError:
    print(f"Unable to listen on port {port}: Listeners failed to create with the following errors: [unable to create listener: Error listen tcp4 127.0.0.1:{port}: bind: address already in use]")
    print("error: unable to listen on any of the requested ports: [{%d 8080}]" % port, flush=True)
    sys.exit(1)
print(f"Forwarding from 127.0.0.1:{port} -> 8080", flush=True)
server.serve_forever()
' "${last%%:*}" "$@"
'''


def free_port():
    import socket
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def answers(port):
    import urllib.request
    try:
        with urllib.request.build_opener(urllib.request.ProxyHandler({})).open(f"http://127.0.0.1:{port}/health/ready", timeout=2) as r:
            return r.status == 200
    except OSError:
        return False


def args_of(pid):
    if not pid:
        return ""
    return subprocess.run(["ps", "-p", str(pid), "-o", "args="], capture_output=True, text=True).stdout.strip()


def alive(pid):
    """Running, not a zombie: a killed child whose parent has not reaped it
    yet (the supervisor held with SIGSTOP) is gone. Linux's `ps -p` lists a
    zombie and macOS's showed none here, so the test passed only on the Mac
    until it ran in the isolated Linux runner."""
    if not pid:
        return False
    state = subprocess.run(["ps", "-o", "stat=", "-p", str(pid)], capture_output=True, text=True)
    return state.returncode == 0 and state.stdout.strip() != "" and not state.stdout.strip().startswith("Z")


def wait(predicate, seconds=20):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        if predicate():
            return True
        time.sleep(0.1)
    return False


def kill_leftovers(tmp):
    """Kills every process whose command line names this test's directory, so no failure leaves a loop running."""
    import signal
    needle = str(Path(tmp).resolve())
    for line in subprocess.run(["ps", "-axo", "pid=,args="], capture_output=True, text=True).stdout.splitlines():
        pid, _, args = line.strip().partition(" ")
        if needle in args and pid.isdigit() and int(pid) != os.getpid():
            try:
                os.kill(int(pid), signal.SIGKILL)
            except ProcessLookupError:
                pass


class PortForwardScriptTest(unittest.TestCase):
    SHELLS = ["sh"] + (["dash"] if shutil.which("dash") else [])

    def test_lifecycle(self):
        for shell in self.SHELLS:
            with self.subTest(shell=shell):
                self.lifecycle(shell)

    def setup_folder(self, tmp, shell, with_kubectl=True):
        tmp = Path(tmp).resolve()
        # A space and a non-ASCII letter, as in a reader's path; without a
        # UTF-8 locale (the environment below has none) ps escapes the letter.
        folder = tmp / "m7gtw pasta-ç"
        folder.mkdir()
        script = folder / "port-forward.sh"
        shutil.copy(MODULE / "port-forward.sh", script)
        bin_dir = tmp / "bin"
        bin_dir.mkdir()
        if with_kubectl:
            (bin_dir / "kubectl").write_text(FAKE_KUBECTL)
            (bin_dir / "kubectl").chmod(0o755)
        if shell != "sh":
            # `nohup sh port-forward.sh run` inside the script runs this shell too.
            (bin_dir / "sh").write_text(f"#!/bin/sh\nexec {shutil.which(shell)} \"$@\"\n")
            (bin_dir / "sh").chmod(0o755)
        # Only what the script may use: a POSIX base, plus curl.
        tools = ["python3", "ps", "head", "tr", "sed", "grep", "tail", "date", "sleep", "kill", "rm", "mkdir", "chmod", "rmdir", "nohup", "curl"]
        for tool in tools:
            found = shutil.which(tool)
            if found and not (bin_dir / tool).exists():
                (bin_dir / tool).symlink_to(found)
        if not (bin_dir / "sh").exists():
            (bin_dir / "sh").symlink_to(shutil.which("sh"))
        port = free_port()
        env = {
            "PATH": str(bin_dir), "HOME": str(tmp),
            "PF_SCRIPT": str(script), "PF_DIR": str(folder / ".port-forward"), "PF_KUBECONFIG": str(tmp / "kubeconfig"),
            "PF_CONTEXT": "", "PF_NAMESPACE": "m7gtw", "PF_SERVICE": "gateway-gateway", "PF_LOCAL_PORT": str(port),
            "PF_SERVICE_PORT": "8080", "PF_TOKEN": "restart-20261128T100000Z-1", "PF_TIMEOUT": "20",
        }
        return folder, script, env, port

    def call(self, shell, script, env, *args):
        return subprocess.run([shutil.which(shell), str(script), *args], env=env, capture_output=True, text=True, timeout=60)

    def pids(self, folder):
        values = {}
        for name in ("supervisor", "kubectl"):
            path = folder / ".port-forward" / f"{name}.pid"
            values[name] = int(path.read_text()) if path.exists() and path.read_text().strip() else None
        return values

    def status(self, shell, script, env, folder, port, context=""):
        import json
        result = self.call(shell, script, env, "status", str(folder / ".port-forward"), str(port), env["PF_KUBECONFIG"], "ctx:" + context)
        self.assertEqual(result.returncode, 0, result.stderr)
        return json.loads(result.stdout)

    def lifecycle(self, shell):
        with tempfile.TemporaryDirectory() as tmp:
            folder, script, env, port = self.setup_folder(tmp, shell)
            try:
                first = self.status(shell, script, env, folder, port)
                self.assertEqual(first["running"], "false")
                self.assertRegex(first["token"], r"^restart-\d{8}T\d{6}Z-\d+$")

                started = self.call(shell, script, env, "start")
                self.assertEqual(started.returncode, 0, started.stdout + started.stderr)
                self.assertIn(f"the gateway answers at http://localhost:{port}", started.stdout)
                self.assertTrue(answers(port))
                # An empty context is the kubeconfig's current one, read at plan
                # time; a given one is returned as is.
                self.assertEqual(self.status(shell, script, env, folder, port), {"token": env["PF_TOKEN"], "running": "true", "context": "fake-context"})
                self.assertEqual(self.status(shell, script, env, folder, port, "k3d-lab")["context"], "k3d-lab")
                pids = self.pids(folder)
                # The loop's kubectl runs with the context start resolved.
                self.assertIn("--context fake-context", args_of(pids["kubectl"]))

                # kubectl exits (its Pod was replaced): the loop starts it again,
                # and a plan during the gap still sees it running.
                subprocess.run(["kill", str(pids["kubectl"])], check=True)
                self.assertEqual(self.status(shell, script, env, folder, port)["running"], "true")
                self.assertTrue(wait(lambda: self.pids(folder)["kubectl"] not in (None, pids["kubectl"]) and answers(port)))
                self.assertEqual(self.pids(folder)["supervisor"], pids["supervisor"])
                self.assertIn("starting it again", (folder / ".port-forward" / "log").read_text())

                # A replacement: stop and start back to back, on the same port.
                self.assertEqual(self.call(shell, script, env, "stop").returncode, 0)
                again = self.call(shell, script, env, "start")
                self.assertEqual(again.returncode, 0, again.stdout + again.stderr)

                # A reboot: both gone, the PID files left behind.
                now = self.pids(folder)
                subprocess.run(["kill", "-9", str(now["supervisor"]), str(now["kubectl"])], check=True)
                self.assertTrue(wait(lambda: not alive(now["supervisor"]) and not alive(now["kubectl"])))
                self.assertEqual(self.status(shell, script, env, folder, port)["running"], "false")

                # A stale PID file naming another process: never stopped.
                bystander = subprocess.Popen(["sleep", "30"])
                try:
                    (folder / ".port-forward" / "supervisor.pid").write_text(f"{bystander.pid}\n")
                    (folder / ".port-forward" / "kubectl.pid").write_text(f"{bystander.pid}\n")
                    self.assertEqual(self.status(shell, script, env, folder, port)["running"], "false")
                    again = self.call(shell, script, env, "start")
                    self.assertEqual(again.returncode, 0, again.stdout + again.stderr)
                    self.assertTrue(alive(bystander.pid))
                finally:
                    bystander.kill()
                    bystander.wait()
                self.assertTrue(answers(port))

                pids = self.pids(folder)
                stopped = self.call(shell, script, env, "stop")
                self.assertEqual(stopped.returncode, 0, stopped.stderr)
                self.assertFalse(alive(pids["supervisor"]) or alive(pids["kubectl"]))
                self.assertFalse(answers(port))
                self.assertFalse((folder / ".port-forward").exists())
                # Stopping twice is harmless: destroy must never fail on it.
                self.assertEqual(self.call(shell, script, env, "stop").returncode, 0)

                # The folder deleted by hand: the loop notices and stops.
                self.assertEqual(self.call(shell, script, env, "start").returncode, 0)
                pids = self.pids(folder)
                shutil.rmtree(folder / ".port-forward")
                self.assertTrue(wait(lambda: not alive(pids["supervisor"]) and not alive(pids["kubectl"]), 10))
            finally:
                self.call(shell, script, env, "stop")
                kill_leftovers(tmp)

    def taken(self, env, script, folder, port):
        try:
            result = self.call("sh", script, env, "start")
        finally:
            self.call("sh", script, env, "stop")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn(f"local port {port} is already in use on this machine", result.stderr)
        self.assertIn("terraform apply -var local_port=", result.stderr)
        self.assertIsNone(self.pids(folder)["supervisor"])

    def test_taken_port_and_missing_tools(self):
        import socket
        cases = [("127.0.0.1", socket.AF_INET)]
        if socket.has_ipv6:
            cases.append(("::1", socket.AF_INET6))
        for address, family in cases:
            with self.subTest(taken=address), tempfile.TemporaryDirectory() as tmp:
                folder, script, env, _ = self.setup_folder(tmp, "sh")
                try:
                    with socket.socket(family) as listener:
                        try:
                            listener.bind((address, 0))
                        except OSError:
                            continue  # no IPv6 loopback here
                        listener.listen(1)
                        port = listener.getsockname()[1]
                        env["PF_LOCAL_PORT"] = str(port)
                        self.taken(env, script, folder, port)
                finally:
                    kill_leftovers(tmp)
        with tempfile.TemporaryDirectory() as tmp:
            # 127.0.0.1 taken between the check and kubectl: kubectl keeps
            # only ::1, and localhost could reach the other program.
            folder, script, env, port = self.setup_folder(tmp, "sh")
            env["FAKE_ONLY_IPV6"] = "1"
            try:
                self.taken(env, script, folder, port)
            finally:
                kill_leftovers(tmp)
        for tool in ("kubectl", "curl", "ps"):
            with self.subTest(missing=tool), tempfile.TemporaryDirectory() as tmp:
                folder, script, env, _ = self.setup_folder(tmp, "sh")
                (Path(env["PATH"]) / tool).unlink()
                result = self.call("sh", script, env, "start")
                self.assertEqual(result.returncode, 1)
                self.assertIn(f"{tool} is not on PATH", result.stderr)
                self.assertFalse((folder / ".port-forward" / "supervisor.pid").exists())
        with tempfile.TemporaryDirectory() as tmp:
            # BusyBox ps: no -p, so no PID could be checked before a kill.
            folder, script, env, _ = self.setup_folder(tmp, "sh")
            fake_ps = Path(env["PATH"]) / "ps"
            fake_ps.unlink()
            fake_ps.write_text("#!/bin/sh\necho 'ps: unrecognized option: p' >&2\nexit 1\n")
            fake_ps.chmod(0o755)
            result = self.call("sh", script, env, "start")
            self.assertEqual(result.returncode, 1)
            self.assertIn("this ps cannot show a process's command line", result.stderr)

    def test_interrupted_start(self):
        """Terraform may kill start outright on Ctrl-C; the loop must then end by itself."""
        for shell in self.SHELLS:
            with self.subTest(shell=shell):
                self.interrupted_start(shell)

    def test_status_needs_kubectl(self):
        """The loop alive, kubectl gone and another program on the port: not running."""
        import socket
        with tempfile.TemporaryDirectory() as tmp:
            folder, script, env, port = self.setup_folder(tmp, "sh")
            try:
                self.assertEqual(self.call("sh", script, env, "start").returncode, 0)
                pids = self.pids(folder)
                # Stop kubectl and hold the loop in its back-off, as during a restart.
                subprocess.run(["kill", "-STOP", str(pids["supervisor"])], check=True)
                subprocess.run(["kill", str(pids["kubectl"])], check=True)
                self.assertTrue(wait(lambda: not alive(pids["kubectl"]) and not answers(port)))
                (folder / ".port-forward" / "kubectl.pid").write_text(f"{os.getpid()}\n")
                with socket.socket() as other:
                    other.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
                    other.bind(("127.0.0.1", port))
                    other.listen(4)
                    self.assertEqual(self.status("sh", script, env, folder, port)["running"], "false")
                subprocess.run(["kill", "-CONT", str(pids["supervisor"])], check=True)
            finally:
                self.call("sh", script, env, "stop")
                kill_leftovers(tmp)

    def interrupted_start(self, shell):
        import signal
        with tempfile.TemporaryDirectory() as tmp:
            folder, script, env, port = self.setup_folder(tmp, shell)
            env["FAKE_DELAY"] = "30"
            starter = subprocess.Popen([shutil.which(shell), str(script), "start"], env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            try:
                self.assertTrue(wait(lambda: self.pids(folder)["kubectl"] is not None, 10))
                pids = self.pids(folder)
                starter.send_signal(signal.SIGKILL)
                starter.wait()
                self.assertTrue(wait(lambda: not alive(pids["supervisor"]) and not alive(pids["kubectl"]), 10))
                self.assertFalse(answers(port))
            finally:
                if starter.poll() is None:
                    starter.kill()
                self.call(shell, script, env, "stop")
                kill_leftovers(tmp)

    def test_posix_syntax(self):
        for shell in self.SHELLS:
            with self.subTest(shell=shell):
                result = subprocess.run([shutil.which(shell), "-n", str(MODULE / "port-forward.sh")], capture_output=True, text=True)
                self.assertEqual(result.returncode, 0, result.stderr)

if __name__ == "__main__":
    unittest.main()
