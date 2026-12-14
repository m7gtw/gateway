#!/usr/bin/env python3
"""End a local install: say where the console is, and offer to sign in.

scripts/bootstrap-local-secrets.py writes the console administrator's token
into deploy/<target>/admin-token.env.local. This script runs once the gateway
answers. It prints a short summary (the console URL and the file that holds
the token) and, in an interactive terminal, offers two choices: copy the
token to the clipboard, and open the console in the browser.

The token is never printed. The copy writes it to the clipboard tool's
standard input, so it never appears in a process's arguments, in the
environment of another process or in a log. Over SSH, without a terminal, in
CI or without a clipboard tool, the copy is not offered and the summary's
file path is the way to the token; a run without a terminal prints the
summary and exits.

usage: console-sign-in.py [--target docker|kubernetes|local] [--url URL]
"""

import argparse
import os
from pathlib import Path
import shutil
import subprocess
import sys

ROOT = Path(__file__).resolve().parent.parent

# Each clipboard tool with the arguments that make it read the clipboard's
# content from standard input, and the variable its display needs, if any.
# The first one found on PATH is used: pbcopy (macOS), wl-copy (Wayland),
# xclip or xsel (an X11 display), clip.exe (Windows and WSL).
CLIPBOARD_TOOLS = (
    (("pbcopy",), None),
    (("wl-copy",), "WAYLAND_DISPLAY"),
    (("xclip", "-selection", "clipboard"), "DISPLAY"),
    (("xsel", "--clipboard", "--input"), "DISPLAY"),
    (("clip.exe",), None),
)


def over_ssh() -> bool:
    # A clipboard or browser of the remote machine is not the person's.
    return any(os.environ.get(name) for name in ("SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"))


def clipboard_tool():
    for command, display in CLIPBOARD_TOOLS:
        if display and not os.environ.get(display):
            continue
        path = shutil.which(command[0])
        if path:
            return (path,) + command[1:]
    return None


def opener(url: str):
    if sys.platform == "darwin":
        tool = shutil.which("open")
        return (tool, url) if tool else None
    if os.name == "nt":
        # start is a command of cmd.exe, not a program; the empty title keeps
        # it from reading the URL as the window's title.
        return ("cmd", "/c", "start", "", url)
    tool = shutil.which("xdg-open")
    return (tool, url) if tool else None


def read_token(path: Path) -> str:
    text = path.read_text().strip()
    return text.split("=", 1)[1] if "=" in text else text


def summary(url: str, where: str) -> str:
    lines = ["m7gtw is running", "", "Console:      " + url, "Admin token:  " + where]
    width = max(len(line) for line in lines)
    edge = "+" + "-" * (width + 2) + "+"
    return "\n".join([edge] + ["| " + line.ljust(width) + " |" for line in lines] + [edge])


def interactive() -> bool:
    if os.environ.get("CI"):
        return False
    return sys.stdin.isatty() and sys.stdout.isatty()


def menu(token_file: Path, url: str, copy, open_command) -> None:
    choices = []
    if copy:
        choices.append(("Copy the admin token to the clipboard", "copy"))
    if open_command:
        choices.append(("Open the console in your browser", "open"))
    if not choices:
        return
    print()
    for number, (label, _) in enumerate(choices, 1):
        print(f"  {number}) {label}")
    keys = "/".join(str(n) for n in range(1, len(choices) + 1))
    while True:
        try:
            answer = input(f"Choose {keys}, or press Enter to finish: ").strip()
        except EOFError:
            print()
            return
        if answer in ("", "q"):
            return
        if not answer.isdigit() or not 1 <= int(answer) <= len(choices):
            print(f"Type {keys}, or press Enter.")
            continue
        action = choices[int(answer) - 1][1]
        if action == "copy":
            # Standard input only: never an argument, never echoed. The
            # tool's own output is discarded, since xclip stays in the
            # background serving the selection and would hold a pipe open.
            token = read_token(token_file)
            if not token:
                # Copying nothing would empty the clipboard and still say "Copied".
                print(f"{token_file} holds no token: delete it, run scripts/bootstrap-local-secrets.py again and restart the gateway.")
                continue
            done = subprocess.run(copy, input=token.encode(),
                                  stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0
            print("Copied the admin token. Paste it in the console's sign-in page." if done
                  else f"The clipboard tool {Path(copy[0]).name} failed; the token is in {token_file}.")
        else:
            done = subprocess.run(open_command, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL).returncode == 0
            print(f"Opened {url}." if done else f"Could not open a browser; open {url} yourself.")


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    parser.add_argument("--target", choices=("docker", "kubernetes", "local"), default="docker")
    parser.add_argument("--url", help="the console URL (default http://localhost:$GATEWAY_PORT/ui/, port 8080)")
    args = parser.parse_args()
    url = args.url or f"http://localhost:{os.environ.get('GATEWAY_PORT') or '8080'}/ui/"
    token_file = ROOT / "deploy" / args.target / "admin-token.env.local"
    relative = token_file.relative_to(ROOT).as_posix()
    if not token_file.is_file():
        print(f"{relative} does not exist: run python3 scripts/bootstrap-local-secrets.py --target {args.target} first.",
              file=sys.stderr)
        return 1
    print(summary(url, f"{relative} (mode 0600)"))
    if not interactive():
        return 0
    remote = over_ssh()
    copy = None if remote else clipboard_tool()
    if not copy:
        print("No clipboard here" + (" (SSH session)" if remote else "") + f": the token is the value after TOKEN= in {relative}.")
    menu(token_file, url, copy, None if remote else opener(url))
    return 0


if __name__ == "__main__":
    sys.exit(main())
