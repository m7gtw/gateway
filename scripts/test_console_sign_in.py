#!/usr/bin/env python3
"""scripts/console-sign-in.py offers the copy and the open, and never shows the token.

Each case runs a copy of the script in a scratch tree, with a token made at
run time and PATH holding only fake tools. A fake clipboard tool or browser
opener records its own arguments and what it read on standard input. The
interactive cases run the script on a pseudo-terminal and answer its menu;
every case checks that the token is in no output, no tool's arguments, and
reaches the clipboard only through standard input.
"""
import json
import os
from pathlib import Path
import pty
import secrets
import select
import shutil
import subprocess
import sys
import tempfile
import time
import unittest

SCRIPT = Path(__file__).resolve().parent / "console-sign-in.py"
FAKE_TOOL = f"""#!{sys.executable}
import json, os, sys
with open(os.path.join(os.environ["FAKE_RECORD"], os.path.basename(sys.argv[0]) + ".json"), "w") as out:
    json.dump({{"argv": sys.argv, "stdin": sys.stdin.read() if not sys.stdin.isatty() else ""}}, out)
"""


class ConsoleSignIn(unittest.TestCase):
    def setUp(self):
        self.tree = Path(tempfile.mkdtemp(prefix="console-sign-in-"))
        self.addCleanup(shutil.rmtree, self.tree)
        (self.tree / "scripts").mkdir()
        shutil.copy(SCRIPT, self.tree / "scripts" / SCRIPT.name)
        (self.tree / "deploy/docker").mkdir(parents=True)
        self.token = "gw_admin_" + secrets.token_hex(32)
        (self.tree / "deploy/docker/admin-token.env.local").write_text("TOKEN=" + self.token + "\n")
        self.bin = self.tree / "bin"
        self.bin.mkdir()
        self.record = self.tree / "record"
        self.record.mkdir()

    def tool(self, name):
        path = self.bin / name
        path.write_text(FAKE_TOOL)
        path.chmod(0o755)

    def recorded(self, name):
        path = self.record / (name + ".json")
        return json.loads(path.read_text()) if path.exists() else None

    def env(self, **extra):
        # A clean environment: no CI, SSH or display variable of the runner.
        return {"PATH": str(self.bin), "FAKE_RECORD": str(self.record), **extra}

    def command(self, *args):
        return [sys.executable, "-I", str(self.tree / "scripts" / SCRIPT.name), *args]

    def assert_never_shown(self, output):
        self.assertNotIn(self.token, output)
        for record in self.record.glob("*.json"):
            self.assertNotIn(self.token, " ".join(json.loads(record.read_text())["argv"]), record.name)

    def run_tty(self, answers, env, *args):
        """Run on a pseudo-terminal; send each answer after the next menu prompt."""
        master, slave = pty.openpty()
        process = subprocess.Popen(self.command(*args), stdin=slave, stdout=slave, stderr=slave, env=env)
        os.close(slave)
        output, pending, answered = b"", list(answers), 0
        deadline = time.monotonic() + 30
        try:
            while time.monotonic() < deadline:
                ready, _, _ = select.select([master], [], [], max(0.0, deadline - time.monotonic()))
                if not ready:
                    break
                try:
                    chunk = os.read(master, 4096)
                except OSError:  # the child closed the terminal
                    break
                if not chunk:
                    break
                output += chunk
                if pending and output.count(b"press Enter to finish:") > answered:
                    os.write(master, pending.pop(0).encode() + b"\n")
                    answered += 1
            self.assertEqual(process.wait(timeout=30), 0, output.decode(errors="replace"))
        finally:
            os.close(master)
            if process.poll() is None:
                process.kill()
        self.assertEqual(pending, [], "the menu did not ask for every answer: " + output.decode(errors="replace"))
        return output.decode(errors="replace").replace("\r\n", "\n")

    def test_copy_then_open_from_the_menu(self):
        self.tool("pbcopy")
        self.tool("xdg-open")
        out = self.run_tty(["1", "2", ""], self.env())
        self.assertIn("Console:      http://localhost:8080/ui/", out)
        self.assertIn("Admin token:  deploy/docker/admin-token.env.local (mode 0600)", out)
        self.assertIn("1) Copy the admin token to the clipboard", out)
        self.assertIn("2) Open the console in your browser", out)
        self.assertIn("Copied the admin token.", out)
        self.assertEqual(self.recorded("pbcopy")["stdin"], self.token)
        self.assertEqual(self.recorded("pbcopy")["argv"][1:], [])
        self.assertEqual(self.recorded("xdg-open")["argv"][1:], ["http://localhost:8080/ui/"])
        self.assert_never_shown(out)

    def test_x11_tool_needs_a_display_and_reads_stdin(self):
        self.tool("xclip")
        out = self.run_tty([], self.env())
        self.assertIn("No clipboard here:", out)
        self.assertNotIn("Copy the admin token", out)
        out = self.run_tty(["1", ""], self.env(DISPLAY=":0"))
        self.assertEqual(self.recorded("xclip")["argv"][1:], ["-selection", "clipboard"])
        self.assertEqual(self.recorded("xclip")["stdin"], self.token)
        self.assert_never_shown(out)

    def test_over_ssh_only_the_file_is_named(self):
        self.tool("pbcopy")
        self.tool("xdg-open")
        out = self.run_tty([], self.env(SSH_CONNECTION="192.0.2.1 50000 192.0.2.2 22"))
        self.assertIn("No clipboard here (SSH session): the token is the value after TOKEN= in deploy/docker/admin-token.env.local", out)
        self.assertNotIn("1)", out)
        self.assertIsNone(self.recorded("pbcopy"))
        self.assertIsNone(self.recorded("xdg-open"))
        self.assert_never_shown(out)

    def test_without_a_clipboard_tool_only_open_is_offered(self):
        self.tool("xdg-open")
        out = self.run_tty(["1", ""], self.env(GATEWAY_PORT="9090"))
        self.assertIn("No clipboard here: the token is the value after TOKEN= in deploy/docker/admin-token.env.local", out)
        self.assertIn("1) Open the console in your browser", out)
        self.assertEqual(self.recorded("xdg-open")["argv"][1:], ["http://localhost:9090/ui/"])
        self.assert_never_shown(out)

    def test_ci_on_a_terminal_skips_the_menu(self):
        self.tool("pbcopy")
        out = self.run_tty([], self.env(CI="true"))
        self.assertIn("Console:      http://localhost:8080/ui/", out)
        self.assertNotIn("1)", out)
        self.assertIsNone(self.recorded("pbcopy"))
        self.assert_never_shown(out)

    def test_piped_stdin_prints_the_summary_only(self):
        self.tool("pbcopy")
        self.tool("xdg-open")
        result = subprocess.run(self.command("--url", "https://gateway.example.com/ui/"), input="1\n2\n",
                                capture_output=True, text=True, env=self.env(), timeout=30)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Console:      https://gateway.example.com/ui/", result.stdout)
        self.assertNotIn("Copy the admin token", result.stdout)
        self.assertIsNone(self.recorded("pbcopy"))
        self.assertIsNone(self.recorded("xdg-open"))
        self.assert_never_shown(result.stdout + result.stderr)

    def test_a_failing_clipboard_tool_names_the_file(self):
        path = self.bin / "pbcopy"
        path.write_text(f"#!{sys.executable}\nimport sys\nsys.stdin.read()\nsys.exit(1)\n")
        path.chmod(0o755)
        out = self.run_tty(["1", ""], self.env())
        self.assertIn("The clipboard tool pbcopy failed; the token is in", out)
        self.assert_never_shown(out)

    def test_an_empty_token_file_copies_nothing(self):
        self.tool("pbcopy")
        (self.tree / "deploy/docker/admin-token.env.local").write_text("TOKEN=\n")
        out = self.run_tty(["1", ""], self.env())
        self.assertIn("holds no token", out)
        self.assertNotIn("Copied", out)
        self.assertIsNone(self.recorded("pbcopy"))

    def test_missing_token_file_fails(self):
        (self.tree / "deploy/docker/admin-token.env.local").unlink()
        result = subprocess.run(self.command(), capture_output=True, text=True, env=self.env(), timeout=30)
        self.assertEqual(result.returncode, 1)
        self.assertIn("run python3 scripts/bootstrap-local-secrets.py --target docker first", result.stderr)


if __name__ == "__main__":
    unittest.main()
