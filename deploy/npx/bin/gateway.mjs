#!/usr/bin/env node
import { spawn } from "node:child_process";
import { existsSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { constants } from "node:os";
import { binaryName } from "./target.mjs";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const name = binaryName(process.platform, process.arch);
if (!name || !existsSync(join(root, "binaries", name))) {
  console.error(`m7gtw binary is not packaged for ${process.platform}/${process.arch}`);
  process.exit(1);
}
const binary = join(root, "binaries", name);

const posix = process.platform !== "win32";
// The listeners exist before the gateway does: a signal that arrived while
// spawn() runs, with no listener, would end Node at once. One that arrives
// before the child exists is queued and forwarded right after spawn().
let child = null;
const queued = [];
const forward = (signal) => (child ? child.kill(signal) : queued.push(signal));
if (!posix) {
  // A console control event (Ctrl+C, Ctrl+Break) reaches every process on
  // the console, the gateway included, which drains on it. Forwarding would
  // be child.kill(), which on Windows is TerminateProcess: an abrupt stop
  // that skips the drain. Without a listener, Ctrl+Break would end the
  // launcher at once and orphan the draining gateway. So the launcher
  // listens, does nothing, and exits with the gateway.
  for (const signal of ["SIGINT", "SIGBREAK"]) {
    process.on(signal, () => {});
  }
} else {
  // Every signal the launcher receives is forwarded once, whether a terminal
  // sent it to the foreground group or a process manager to the launcher
  // alone. SIGHUP becomes SIGTERM: the gateway drains on SIGINT and SIGTERM
  // only, and closing the terminal or a supervisor's hangup should drain it,
  // not end it at once. Without these listeners Node would exit and orphan
  // the gateway. A copy that reaches the gateway directly as well (systemd's
  // default KillMode=control-group signals the whole cgroup) arrives within
  // the gateway's repeated-signal window and is ignored there.
  const forwarded = { SIGINT: "SIGINT", SIGQUIT: "SIGQUIT", SIGTERM: "SIGTERM", SIGHUP: "SIGTERM" };
  for (const [received, sent] of Object.entries(forwarded)) {
    process.on(received, () => forward(sent));
  }
}

const env = { ...process.env };
delete env.GATEWAY_PARENT_LIFELINE_FD;
if (posix) {
  // The lifeline: descriptor 3 of the gateway is one end of a pipe whose
  // other end only this process holds and never writes. When the launcher
  // dies in a way it cannot forward (SIGKILL to it or its group, from
  // `timeout -k`, `kill -9 -PGID` or a test runner; a crash), the kernel
  // closes that end and the gateway drains as on SIGTERM instead of running
  // on as an orphan that keeps its port.
  env.GATEWAY_PARENT_LIFELINE_FD = "3";
}
child = spawn(binary, process.argv.slice(2), {
  stdio: posix ? ["inherit", "inherit", "inherit", "pipe"] : "inherit",
  env,
  // POSIX: the gateway leads a session and process group of its own, so the
  // launcher is the only one that hands it a stop signal, and hands it once.
  // Sharing the launcher's group, a terminal's Ctrl+C reached both and any
  // forward was a second signal; ignoring instead left `kill -INT <launcher>`
  // (an IDE or supervisor that signals one PID, npm forwarding the interrupt
  // it alone received) stopping nothing. The output still reaches the
  // terminal through the inherited descriptors; terminal job control (Ctrl+Z,
  // fg, bg) now acts on the launcher only. On Windows, detached would open
  // a new console, so it stays off there. `antigravity` starts the
  // Antigravity CLI, an interactive program that needs this terminal as
  // its controlling terminal, which a new session would not have: it stays
  // in the launcher's group, and Ctrl+C reaches agy from the terminal.
  detached: posix && process.argv[2] !== "antigravity",
});
for (const signal of queued.splice(0)) {
  child.kill(signal);
}
child.on("error", (error) => {
  console.error(error.message);
  process.exitCode = 1;
});
child.on("exit", (code, signal) => {
  process.exitCode = signal ? 128 + (constants.signals[signal] ?? 1) : (code ?? 1);
});
