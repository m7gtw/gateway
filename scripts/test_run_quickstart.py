#!/usr/bin/env python3
"""scripts/run-quickstart.py: the markers of docs/quickstart.md and the CI path filter.

The runner's `check` is what the fast gate runs on the Quickstart: every
shell block marked, the checked steps present and in order. These tests
prove each gap fails, on copies of the real page, and that the path filter
selects the Quickstart's inputs and nothing else. The ownership tests run
the runner against a recording fake docker in a scratch Git tree: nothing
here starts Docker or touches the checkout's deploy/docker.
"""
import argparse
import importlib.util
import os
from pathlib import Path
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

SCRIPT = Path(__file__).resolve().parent / "run-quickstart.py"
spec = importlib.util.spec_from_file_location("run_quickstart", SCRIPT)
rq = importlib.util.module_from_spec(spec)
spec.loader.exec_module(rq)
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

    def test_a_step_turned_into_no_run_fails(self):
        text = PAGE.replace("<!-- run: first-call -->", "<!-- no-run: later -->")
        self.assertIn("required runnable blocks missing: first-call", problems(text))

    def test_steps_out_of_order_fail(self):
        text = PAGE.replace("<!-- run: health -->", "<!-- run: tmp -->").replace("<!-- run: console -->", "<!-- run: health -->")
        text = text.replace("<!-- run: tmp -->", "<!-- run: console -->")
        self.assertTrue(any("out of order" in p for p in problems(text)), problems(text))

    def test_a_repeated_id_fails(self):
        text = PAGE.replace("<!-- run: status -->", "<!-- run: logs -->")
        self.assertTrue(any("used twice" in p for p in problems(text)), problems(text))

    def test_a_marker_must_sit_right_above_a_shell_block(self):
        text = PAGE.replace("```python\n", "<!-- run: sdk -->\n```python\n", 1)
        self.assertTrue(any("only shell blocks run" in p for p in problems(text)), problems(text))
        text = PAGE.replace("<!-- run: health -->\n", "<!-- run: health -->\nSome prose.\n")
        self.assertTrue(any("marker without a shell block" in p for p in problems(text)), problems(text))

    def test_no_run_needs_a_reason(self):
        text = PAGE.replace("<!-- no-run: placeholder for the reader's own key -->", "<!-- no-run: -->")
        self.assertTrue(any("no-run needs a reason" in p for p in problems(text)), problems(text))

    def test_check_command_exit_codes(self):
        broken = Path(tempfile.mkdtemp(prefix="quickstart-check-"))
        self.addCleanup(shutil.rmtree, broken, ignore_errors=True)
        page = broken / "quickstart.md"
        page.write_text(PAGE.replace("<!-- run: backup -->\n", ""))
        ok = subprocess.run([sys.executable, "-I", str(SCRIPT), "check"], capture_output=True, text=True, timeout=30)
        self.assertEqual(ok.returncode, 0, ok.stderr)
        bad = subprocess.run([sys.executable, "-I", str(SCRIPT), "check", "--file", str(page)], capture_output=True, text=True, timeout=30)
        self.assertEqual(bad.returncode, 1)
        self.assertIn("backup", bad.stderr)


class Rewrites(unittest.TestCase):
    def runner(self, **kw):
        args = argparse.Namespace(project="unit", port=kw.get("port"), image=kw.get("image"), report=None, summary=None)
        runner = rq.Runner(args)
        self.addCleanup(shutil.rmtree, runner.work, ignore_errors=True)
        return runner

    def test_rewrites_apply_or_refuse(self):
        blocks = [b for b in rq.parse(PAGE)[0] if b.runnable]
        self.runner(port=18080, image="unit:1").rewrite(blocks)
        code = "\n".join(b.code for b in blocks)
        self.assertNotIn("localhost:8080", code)
        self.assertIn("GATEWAY_IMAGE=unit:1", code)
        bare = [rq.Block("run", "x", "bash", "echo hi", 1)]
        with self.assertRaises(rq.Failure):
            self.runner(port=18080).rewrite(bare)
        with self.assertRaises(rq.Failure):
            self.runner(image="unit:1").rewrite(bare)

    def test_the_runner_owns_its_compose_variables(self):
        runner = self.runner()
        self.assertEqual(runner.env["COMPOSE_PROJECT_NAME"], "unit")
        self.assertTrue(runner.env["OPENAI_API_KEY"].startswith("sk-quickstart-"))
        self.assertNotIn("GATEWAY_IMAGE", runner.env)


class Paths(unittest.TestCase):
    def test_relevant_paths(self):
        for path in ("docs/quickstart.md", "deploy/docker/compose.yaml", "Dockerfile",
                     "scripts/build-image.sh", "config/gateway.yaml", "cmd/edition/main.go",
                     ".github/workflows/pipeline.yml", "web/package-lock.json"):
            with self.subTest(path=path):
                self.assertTrue(rq.relevant([path]))
        for path in ("internal/gateway/server.go", "docs/operations.md", "deploy/helm/gateway/values.yaml",
                     "Dockerfile.extra", "docs/quickstart.md.orig", "1-local/README.md", ""):
            with self.subTest(path=path):
                self.assertFalse(rq.relevant([path]))

    def test_relevant_command(self):
        def ask(text):
            return subprocess.run([sys.executable, "-I", str(SCRIPT), "relevant"], input=text, capture_output=True, text=True, timeout=30).stdout.strip()
        self.assertEqual(ask("internal/x.go\ndeploy/docker/compose.yaml\n"), "quickstart=true")
        self.assertEqual(ask("internal/x.go\n"), "quickstart=false")
        self.assertEqual(ask(""), "quickstart=false")


# A docker that records its arguments and owns nothing. Its answers come from
# the environment: FAKE_PROJECT_EXISTS lists a container of the project,
# FAKE_GATEWAY names the gateway container, FAKE_LABELLED the containers that
# carry the run's label, FAKE_RUN_FAIL fails `docker run -d`, FAKE_LIST_FAIL
# fails `docker volume ls`, FAKE_REVISION is
# what the image reports; every other command succeeds silently.
FAKE_DOCKER = """#!/bin/sh
printf '%s\\n' "$*" >> "$FAKE_DOCKER_LOG"
case "$*" in
  "info "*) echo 29.0 ;;
  "ps -a --filter label=com.docker.compose.project="*) [ -n "$FAKE_PROJECT_EXISTS" ] && echo 0123abcd ;;
  "ps -q --filter label=com.docker.compose.project="*"service=gateway") [ -n "$FAKE_GATEWAY" ] && echo "$FAKE_GATEWAY" ;;
  "ps -a -q --filter label=quickstart.run.id="*) [ -n "$FAKE_LABELLED" ] && echo "$FAKE_LABELLED" ;;
  "run -d "*) [ -n "$FAKE_RUN_FAIL" ] && exit 125 ;;
  "volume ls "*) [ -n "$FAKE_LIST_FAIL" ] && { echo "daemon error" >&2; exit 1; } ;;
  "run --rm "*" version") printf '{"version":"0.0.0","revision":"%s"}\\n' "$FAKE_REVISION" ;;
esac
exit 0
"""

BUILD = 'export GATEWAY_IMAGE=gateway:local\nscripts/build-image.sh "$GATEWAY_IMAGE"'
SECRETS = "python3 scripts/bootstrap-local-secrets.py --target docker"


def draft(build=None, secrets=None):
    page = PAGE
    if build is not None:
        assert BUILD in page
        page = page.replace(BUILD, "export GATEWAY_IMAGE=gateway:local\n" + build)
    if secrets is not None:
        assert page.count(SECRETS) == 1
        page = page.replace(SECRETS, secrets)
    return page


class Ownership(unittest.TestCase):
    """The run removes only what it created, and nothing when preflight refuses."""

    def tree(self, page=PAGE):
        tree = Path(tempfile.mkdtemp(prefix="quickstart-own-"))
        self.addCleanup(shutil.rmtree, tree, ignore_errors=True)
        for sub in ("scripts", "docs", "config", "deploy/docker", "bin"):
            (tree / sub).mkdir(parents=True)
        shutil.copy(SCRIPT, tree / "scripts" / SCRIPT.name)
        (tree / "docs/quickstart.md").write_text(page)
        (tree / "config/gateway.yaml").write_text("providers:\n  - id: openai\n    base_url: https://api.openai.com/v1\n")
        (tree / "Dockerfile").write_text("FROM node:22.23.4-alpine@sha256:" + "0" * 64 + " AS frontend\n")
        (tree / "deploy/docker/compose.yaml").write_text("services: {}\n")
        shim = tree / "bin/docker"
        shim.write_text(FAKE_DOCKER)
        shim.chmod(0o755)
        git = ["git", "-C", str(tree), "-c", "user.name=t", "-c", "user.email=t@example.invalid"]
        subprocess.run([*git, "init", "-q"], check=True, timeout=30)
        subprocess.run([*git, "commit", "-q", "--allow-empty", "-m", "t"], check=True, timeout=30)
        self.revision = subprocess.run([*git, "rev-parse", "HEAD"], capture_output=True, text=True, check=True, timeout=30).stdout.strip()
        return tree

    def environ(self, tree, path=None, **env):
        log = tree / "docker.log"
        log.touch()
        return {"PATH": path if path is not None else f"{tree / 'bin'}:/usr/bin:/bin", "FAKE_DOCKER_LOG": str(log),
                "FAKE_REVISION": self.revision, "HOME": str(tree), **env}

    def argv(self, tree, *extra):
        return [sys.executable, "-I", str(tree / "scripts" / SCRIPT.name), "run", "--project", "unit-own", *extra]

    def run_tree(self, tree, *extra, path=None, **env):
        environ = self.environ(tree, path, **env)
        result = subprocess.run(self.argv(tree, *extra), capture_output=True, text=True, timeout=60, env=environ, cwd=tree)
        return result, (tree / "docker.log").read_text().splitlines()

    def destructive(self, calls):
        return [c for c in calls if c.startswith("rm ") or (c.startswith("compose") and (" down" in c or " logs" in c))]

    def wait_for(self, path, process):
        deadline = time.monotonic() + 30
        while not path.exists():
            self.assertIsNone(process.poll(), "the runner ended before the block started")
            self.assertLess(time.monotonic(), deadline, "the block never started")
            time.sleep(0.05)

    # -- refusals: nothing is removed

    def test_existing_reader_files_are_left_alone(self):
        tree = self.tree()
        for name in rq.WRITTEN:
            (tree / name).write_text("reader's own " + name)
        result, calls = self.run_tree(tree)
        self.assertEqual(result.returncode, 1)
        self.assertIn("would overwrite or reuse existing files", result.stdout + result.stderr)
        for name in rq.WRITTEN:
            self.assertEqual((tree / name).read_text(), "reader's own " + name)
        self.assertEqual(self.destructive(calls), [])

    def test_a_dangling_symlink_refuses_the_run_and_survives(self):
        tree = self.tree()
        outside = tree / "outside-target"
        (tree / "deploy/docker/.env.local").symlink_to(outside)
        result, calls = self.run_tree(tree)
        self.assertEqual(result.returncode, 1)
        self.assertIn("deploy/docker/.env.local", result.stdout + result.stderr)
        self.assertTrue(os.path.islink(tree / "deploy/docker/.env.local"))
        self.assertFalse(outside.exists(), "the run wrote through the reader's symlink")
        self.assertEqual(self.destructive(calls), [])

    def test_an_existing_project_is_never_brought_down(self):
        tree = self.tree()
        result, calls = self.run_tree(tree, FAKE_PROJECT_EXISTS="1")
        self.assertEqual(result.returncode, 1)
        self.assertIn("already has", result.stdout + result.stderr)
        self.assertEqual(self.destructive(calls), [])

    def test_a_failed_listing_is_not_an_empty_project(self):
        tree = self.tree()
        result, calls = self.run_tree(tree, FAKE_LIST_FAIL="1")
        self.assertEqual(result.returncode, 1)
        self.assertIn("cannot prove project", result.stdout + result.stderr)
        self.assertEqual(self.destructive(calls), [])

    def test_a_busy_port_is_refused_without_cleanup(self):
        tree = self.tree()
        with socket.socket() as busy:
            busy.bind(("127.0.0.1", 0))
            busy.listen()
            result, calls = self.run_tree(tree, "--port", str(busy.getsockname()[1]))
        self.assertEqual(result.returncode, 1)
        self.assertIn("already in use", result.stdout + result.stderr)
        self.assertEqual(self.destructive(calls), [])

    def test_without_docker_it_fails_cleanly(self):
        tree = self.tree()
        empty = tree / "empty"
        empty.mkdir()
        result, _ = self.run_tree(tree, path=str(empty))
        self.assertEqual(result.returncode, 1)
        self.assertIn("docker is not reachable", result.stdout + result.stderr)
        self.assertNotIn("Traceback", result.stdout + result.stderr)

    # -- armed runs: only this run's files and containers go

    def test_an_armed_run_removes_only_what_it_wrote(self):
        modes = 'ls -ld "$(dirname "$GATEWAY_CONFIG_FILE")" > modes.txt; ls -l "$(dirname "$GATEWAY_CONFIG_FILE")" >> modes.txt'
        tree = self.tree(draft(build=modes, secrets="echo made > deploy/docker/.env.local; false"))
        result, calls = self.run_tree(tree)
        self.assertEqual(result.returncode, 1)
        self.assertIn("block secrets", result.stdout)
        self.assertFalse(os.path.lexists(tree / "deploy/docker/.env.local"), "the file this run wrote was left behind")
        downs = [c for c in calls if c.startswith("compose") and " down -v" in c]
        self.assertEqual(len(downs), 1, calls)
        self.assertFalse([c for c in calls if c.startswith("rm ")], "no container carries this run's label")
        lines = (tree / "modes.txt").read_text().splitlines()
        self.assertTrue(lines[0].startswith("drwx--x--x"), lines[0])
        self.assertTrue([l for l in lines if l.endswith("state.sh") and l.startswith("-rw-------")], lines)
        self.assertTrue([l for l in lines if l.endswith("gateway.yaml") and l.startswith("-rw-r--r--")], lines)
        blocks = [l for l in lines if "block-" in l]
        self.assertTrue(blocks and all(l.startswith("-rw-------") for l in blocks), lines)

    def test_a_file_the_reader_creates_during_the_run_is_left_alone(self):
        tree = self.tree(draft(build="touch started.flag; sleep 1"))
        process = subprocess.Popen(self.argv(tree), stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
                                   env=self.environ(tree), cwd=tree)
        self.addCleanup(process.kill)
        self.wait_for(tree / "started.flag", process)
        (tree / "deploy/docker/.env.local").write_text("the reader's")
        out, _ = process.communicate(timeout=60)
        self.assertEqual(process.returncode, 1, out)
        self.assertIn("appeared during the run", out)
        self.assertEqual((tree / "deploy/docker/.env.local").read_text(), "the reader's")

    def test_sigterm_stops_the_block_and_still_cleans_up(self):
        block = 'echo made > deploy/docker/.env.local; echo $$ > block.pid; touch started.flag; sleep 60'
        tree = self.tree(draft(build="true", secrets=block))
        process = subprocess.Popen(self.argv(tree), stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
                                   env=self.environ(tree), cwd=tree)
        self.addCleanup(process.kill)
        self.wait_for(tree / "started.flag", process)
        process.send_signal(signal.SIGTERM)
        out, _ = process.communicate(timeout=60)
        self.assertEqual(process.returncode, 128 + signal.SIGTERM, out)
        self.assertIn("interrupted by SIGTERM", out)
        self.assertFalse(os.path.lexists(tree / "deploy/docker/.env.local"), out)
        calls = (tree / "docker.log").read_text().splitlines()
        self.assertEqual(len([c for c in calls if c.startswith("compose") and " down -v" in c]), 1, calls)
        with self.assertRaises(ProcessLookupError, msg="the block's shell outlived the runner"):
            os.kill(int((tree / "block.pid").read_text()), 0)


class InProcess(unittest.TestCase):
    """Runner methods against the fake docker, with ROOT pointed at a scratch tree."""

    def setUp(self):
        self.tree = Ownership.tree(self)
        self.log = self.tree / "docker.log"
        self.log.touch()
        env = {"PATH": f"{self.tree / 'bin'}:/usr/bin:/bin", "FAKE_DOCKER_LOG": str(self.log)}
        patcher = mock.patch.dict(os.environ, env)
        patcher.start()
        self.addCleanup(patcher.stop)
        root = mock.patch.object(rq, "ROOT", self.tree)
        root.start()
        self.addCleanup(root.stop)

    def runner(self):
        args = argparse.Namespace(project="unit-in", port=None, image=None, report=None, summary=None, file=rq.QUICKSTART)
        runner = rq.Runner(args)
        self.addCleanup(shutil.rmtree, runner.work, ignore_errors=True)
        runner.armed = True
        return runner

    def calls(self):
        return self.log.read_text().splitlines()

    def test_a_failed_docker_run_removes_only_the_labelled_container(self):
        with mock.patch.dict(os.environ, {"FAKE_GATEWAY": "gw1", "FAKE_RUN_FAIL": "1", "FAKE_LABELLED": "feedface"}):
            runner = self.runner()  # it copies the environment, the fake's answers included
            with self.assertRaisesRegex(rq.Failure, "did not start"):
                runner.start_provider()
            run = [c for c in self.calls() if c.startswith("run -d ")]
            self.assertIn(runner.run_label, run[0])
            runner.teardown()
        self.assertIn("rm -f -v feedface", self.calls())
        self.assertFalse([c for c in self.calls() if c.startswith("rm ") and "feedface" not in c])

    def test_nothing_is_removed_by_name(self):
        runner = self.runner()
        runner.teardown()
        self.assertFalse([c for c in self.calls() if c.startswith("rm ")])

    def test_a_file_changed_after_the_run_wrote_it_is_kept(self):
        runner = self.runner()
        path = self.tree / "gateway-backup.sql"
        path.write_text("dump")
        runner.claim("backup")
        self.assertIn("gateway-backup.sql", runner.owned)
        time.sleep(0.01)
        path.write_text("the reader's edit")
        problems = runner.teardown()
        self.assertEqual(path.read_text(), "the reader's edit")
        self.assertTrue(any("changed after this run wrote it" in p for p in problems), problems)

    def test_only_the_writer_block_claims_a_file(self):
        runner = self.runner()
        (self.tree / "deploy/docker/.env.local").write_text("x")
        runner.claim("build")
        self.assertEqual(runner.owned, {})
        with self.assertRaises(rq.Failure):
            runner.guard()
        runner.claim("secrets")
        self.assertIn("deploy/docker/.env.local", runner.owned)
        runner.guard()

    def test_the_reader_blocks_containers_carry_the_run_label(self):
        runner = self.runner()
        blocks = [b for b in rq.parse(rq.QUICKSTART.read_text())[0] if b.runnable]
        runner.rewrite(blocks)
        runs = [l for b in blocks for l in b.code.splitlines() if "docker run" in l]
        self.assertTrue(runs)
        self.assertTrue(all(f"--label {runner.run_label}" in l for l in runs), runs)

    def test_a_hung_docker_still_removes_the_owned_files(self):
        runner = self.runner()
        path = self.tree / "gateway-backup.sql"
        path.write_text("dump")
        runner.claim("backup")

        def hung(argv, **kw):
            raise subprocess.TimeoutExpired(argv, kw.get("timeout"))
        with mock.patch.object(rq, "run", hung):
            problems = runner.teardown()
        self.assertFalse(path.exists(), "a timed-out docker step skipped the file removal")
        self.assertFalse(runner.work.exists())
        self.assertTrue(any("compose down -v timed out" in p for p in problems), problems)
        self.assertTrue(any("leftover audit timed out" in p for p in problems), problems)

    def test_a_stalled_mirror_falls_back_to_docker_hub(self):
        def fake(argv, **kw):
            if argv[:2] == ["docker", "pull"]:
                raise subprocess.TimeoutExpired(argv, kw.get("timeout"))
            return subprocess.CompletedProcess(argv, 1, "", "")
        with mock.patch.object(rq, "run", fake):
            self.assertEqual(rq.provider_image(), "node:22.23.4-alpine@sha256:" + "0" * 64)


if __name__ == "__main__":
    unittest.main()
