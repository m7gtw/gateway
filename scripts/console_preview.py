"""Direct ownership of the synthetic Go preview; Playwright owns no server."""

import json
import os
from pathlib import Path
import re
import selectors
import subprocess
import time

from test_process import terminate_group


class PreviewError(Exception):
    """Safe diagnostics containing no environment or command text."""


# What `npm run build` reads to write web/dist (public is copied before Vite
# writes dist, so a fresh build is always newer than it).
BUILD_INPUTS = ("src", "public", "index.html", "vite.config.ts", "tsconfig.json",
                "package.json", "package-lock.json", "scripts/copy-swagger.mjs",
                "scripts/copy-endpoint-catalog.mjs")


def stale_build_input(web):
    """Why web/dist is stale (missing, or older than a build input), or None.

    The preview embeds web/dist as it is and never rebuilds it, so a source
    edit would otherwise be tested against the previous bundle and pass."""
    try:
        built = (web / "dist" / "asset-manifest.json").stat().st_mtime
    except FileNotFoundError:
        return "web/dist is missing"
    for name in BUILD_INPUTS:
        root = web / name
        paths = root.rglob("*") if root.is_dir() else [root]
        for path in paths:
            if path.is_file() and path.stat().st_mtime > built:
                return "web/dist is older than web/" + str(path.relative_to(web))
    return None


class PreviewProcess:
    def __init__(self, binary, directory, cancellation, *, startup_timeout=60, grace=5):
        self.binary = binary
        self.directory = Path(directory)
        self.cancellation = cancellation
        self.startup_timeout = startup_timeout
        self.grace = grace
        self.child = None
        self.clean = False

    def __enter__(self):
        return self

    def check(self):
        self.cancellation.check()
        if self.child is not None and self.child.poll() is not None:
            raise PreviewError("preview exited before checks completed")

    def start(self):
        self.cancellation.check()
        env = dict(os.environ, CONSOLE_PREVIEW_PORT=os.environ.get("CONSOLE_PREVIEW_PORT") or "0")
        env.update(CONSOLE_PREVIEW_STATE_FILE=str(self.directory / "state.json"),
                   CONSOLE_PREVIEW_BINARY=self.binary)
        self.child = subprocess.Popen([self.binary], env=env, start_new_session=True,
                                      stdout=subprocess.PIPE)
        deadline = time.monotonic() + self.startup_timeout
        output = bytearray()
        with selectors.DefaultSelector() as selector:
            selector.register(self.child.stdout, selectors.EVENT_READ)
            while b"\n" not in output:
                self.check()
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    raise PreviewError("preview readiness deadline exceeded")
                if not selector.select(min(remaining, 0.2)):
                    continue
                chunk = os.read(self.child.stdout.fileno(), 1025)
                if not chunk:
                    raise PreviewError("preview closed before readiness")
                output.extend(chunk)
                if len(output) > 1024:
                    raise PreviewError("preview readiness output exceeds its bound")
        match = re.fullmatch(rb"CONSOLE_PREVIEW_URL=(http://127\.0\.0\.1:([0-9]{1,5}))\n", output)
        if match is None or not 0 < int(match[2]) <= 65535:
            raise PreviewError("invalid preview readiness origin")
        state = self.directory / "state.json"
        fd = os.open(state, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
        with os.fdopen(fd, "w") as stream:
            json.dump({"cookies": [], "origins": [{
                "origin": match[1].decode("ascii"),
                # The suite starts with every filter in view and in the dark
                # theme; the specs of the folded defaults and of the light
                # theme set their own state.
                "localStorage": [{"name": "filters-open:" + label, "value": "1"}
                                 for label in ("Analytics filters", "Request log filters", "Audit filters", "Receipt filters")]
                                + [{"name": "filters-more:Request log filters", "value": "1"},
                                   {"name": "starlight-theme", "value": "dark"}],
            }]}, stream)
        env.update(PLAYWRIGHT_TEST_BASE_URL=match[1].decode("ascii"),
                   CONSOLE_PREVIEW_STATE_FILE=str(state), CONSOLE_PREVIEW_BINARY=self.binary)
        return env

    def __exit__(self, *_):
        if self.child is not None:
            try:
                was_running = self.child.poll() is None
                terminate_group(self.child, self.grace)
                self.clean = was_running and self.child.returncode == 0
            finally:
                self.child.stdout.close()


def _self_test():
    import os
    from pathlib import Path
    import tempfile
    import unittest
    from console_preview import stale_build_input  # noqa: E402

    INPUTS = ("src/nested/App.tsx", "public/api-docs.js", "index.html", "vite.config.ts", "tsconfig.json",
              "package.json", "package-lock.json", "scripts/copy-swagger.mjs",
              "scripts/copy-endpoint-catalog.mjs")

    def touch(path, mtime):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("x")
        os.utime(path, (mtime, mtime))

    class StaleBuildInputTest(unittest.TestCase):

        def test_fresh_bundle_passes(self):
            with tempfile.TemporaryDirectory() as tmp:
                web = Path(tmp)
                for name in INPUTS:
                    touch(web / name, 100)
                touch(web / "dist" / "asset-manifest.json", 200)
                self.assertIsNone(stale_build_input(web))

        def test_each_input_newer_than_the_bundle_is_reported(self):
            for name in INPUTS:
                with self.subTest(name=name), tempfile.TemporaryDirectory() as tmp:
                    web = Path(tmp)
                    touch(web / "dist" / "asset-manifest.json", 200)
                    touch(web / name, 300)
                    self.assertEqual(stale_build_input(web), "web/dist is older than web/" + name)

    suite = unittest.TestSuite([
        StaleBuildInputTest('test_each_input_newer_than_the_bundle_is_reported'),
        StaleBuildInputTest('test_fresh_bundle_passes'),
    ])
    return 0 if unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful() else 1


if __name__ == "__main__":
    import sys

    if sys.argv[1:] == ["--self-test"]:
        raise SystemExit(_self_test())
