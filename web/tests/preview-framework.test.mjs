// Real pinned Playwright + wrapper and real sockets; a synthetic compiler/server
// keeps this regression independent of browsers and paid providers. The wrapper
// refuses a missing or stale web/dist, so the gate builds the console first.
import { test } from "node:test";
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import {
  mkdtempSync,
  writeFileSync,
  readFileSync,
  existsSync,
  rmSync,
  watch,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { pathToFileURL } from "node:url";

function readyFile(path, closed) {
  return new Promise((resolveReady, reject) => {
    const watcher = watch(dirname(path), () => {
      if (existsSync(path)) {
        watcher.close();
        resolveReady();
      }
    });
    if (existsSync(path)) {
      watcher.close();
      resolveReady();
    }
    closed.then(() => {
      watcher.close();
      reject(new Error("parent exited before helper handshake"));
    });
  });
}

function compilerFixture(dir) {
  const source = join(dir, "source.mjs");
  const meta = join(dir, "meta.json");
  writeFileSync(
    source,
    `#!${process.execPath}
import http from 'node:http';
import { writeFileSync } from 'node:fs';
const server = http.createServer((_, response) => response.end('fixture'));
server.listen(0, '127.0.0.1', () => {
  writeFileSync(process.env.PROBE_META, JSON.stringify({pid: process.pid, state: process.env.CONSOLE_PREVIEW_STATE_FILE}));
  const mode = process.env.PROBE_MODE;
  if (mode === 'eof') { server.close(() => process.exit(0)); return; }
  if (mode === 'partial') { process.stdout.write('CONSOLE_PREVIEW_URL=http://'); return; }
  if (mode === 'oversized') { console.log('x'.repeat(2048)); return; }
  if (mode === 'foreign-origin') { console.log('CONSOLE_PREVIEW_URL=http://example.invalid:1234'); return; }
  if (mode === 'collision') writeFileSync(process.env.CONSOLE_PREVIEW_STATE_FILE, 'private sentinel');
  console.log('CONSOLE_PREVIEW_URL=http://127.0.0.1:' + server.address().port);
});
process.on('SIGTERM', () => server.close(() => process.exit(process.env.PROBE_MODE === 'bad-stop' ? 7 : 0)));
`,
    { mode: 0o700 },
  );
  writeFileSync(
    join(dir, "go"),
    `#!${process.execPath}
import { copyFileSync, chmodSync } from 'node:fs';
const destination = process.argv[process.argv.indexOf('-o') + 1];
copyFileSync(process.env.PROBE_PREVIEW_SOURCE, destination);
chmodSync(destination, 0o700);
`,
    { mode: 0o700 },
  );
  return { source, meta };
}

test(
  "one owner propagates preview failures after passing Playwright assertions",
  { timeout: 120_000 },
  async (t) => {
    const dir = mkdtempSync(join(tmpdir(), "m7gtw-framework-test-"));
    t.after(() => rmSync(dir, { recursive: true, force: true }));
    const { source, meta } = compilerFixture(dir);
    const foreign = join(dir, "foreign-state.json");
    writeFileSync(foreign, "sentinel");
    const playwright = pathToFileURL(
      resolve("node_modules/@playwright/test/index.mjs"),
    ).href;
    writeFileSync(
      join(dir, "probe.spec.mjs"),
      `import { test, expect } from ${JSON.stringify(playwright)};
test('controlled passing assertion', async ({request}) => {
  const response = await request.get(process.env.PLAYWRIGHT_TEST_BASE_URL);
  expect(response.status()).toBe(200);
});
`,
    );
    const config = join(dir, "config.mjs");
    writeFileSync(
      config,
      `export default ${JSON.stringify({ testDir: dir, testMatch: "probe.spec.mjs", workers: 1, reporter: "line", outputDir: join(dir, "output") })};\n`,
    );
    for (const [mode, expected, runsTest] of [
      ["clean", 0, true],
      ["bad-stop", 1, true],
      ["eof", 1, false],
      ["partial", 1, false],
      ["oversized", 1, false],
      ["foreign-origin", 1, false],
      ["collision", 1, false],
      ["list", 0, false],
    ]) {
      await t.test(mode, async (t) => {
        const args = [
          resolve("../scripts/with-console-preview.py"),
          "--command-timeout-seconds",
          "30",
        ];
        if (mode === "partial") args.push("--startup-timeout-seconds", "1");
        args.push(
          "--",
          process.execPath,
          resolve("node_modules/playwright/cli.js"),
          "test",
          "--config",
          config,
        );
        if (mode === "list") args.push("--list");
        const child = spawn("python3", args, {
          env: {
            ...process.env,
            PATH: dir + ":" + process.env.PATH,
            PROBE_PREVIEW_SOURCE: source,
            PROBE_META: meta,
            PROBE_MODE: mode,
            CONSOLE_PREVIEW_STATE_FILE: foreign,
          },
          stdio: ["ignore", "pipe", "pipe"],
        });
        const closed = once(child, "close");
        t.after(async () => {
          if (child.exitCode === null && child.signalCode === null)
            child.kill("SIGTERM");
          await closed;
        });
        let stdout = "",
          stderr = "";
        child.stdout.on("data", (data) => {
          stdout += data;
        });
        child.stderr.on("data", (data) => {
          stderr += data;
        });
        assert.equal((await closed)[0], expected, stderr);
        if (runsTest) assert.match(stdout, /1 passed/);
        if (mode === "bad-stop")
          assert.match(stderr, /preview shutdown failed/);
        if (mode === "list") assert.match(stdout, /Total: 1 test/);
        const actual = JSON.parse(readFileSync(meta, "utf8"));
        assert.throws(() => process.kill(actual.pid, 0), { code: "ESRCH" });
        assert.equal(existsSync(dirname(actual.state)), false);
        assert.equal(readFileSync(foreign, "utf8"), "sentinel");
      });
    }
  },
);

test(
  "parent cancellation leaves no nested helper, preview or private state",
  { timeout: 60_000 },
  async (t) => {
    const dir = mkdtempSync(join(tmpdir(), "m7gtw-nested-test-"));
    const { source, meta } = compilerFixture(dir);
    const ready = join(dir, "helper-ready.json");
    const helper = join(dir, "helper.py");
    const parent = join(dir, "parent.py");
    writeFileSync(
      helper,
      `import json,os,signal,threading
from pathlib import Path
signal.signal(signal.SIGTERM,signal.SIG_IGN)
ready=os.environ['PROBE_HELPER_READY']
Path(ready+'.tmp').write_text(json.dumps({'pid':os.getpid()}))
os.replace(ready+'.tmp',ready)
threading.Event().wait()
`,
    );
    writeFileSync(
      parent,
      `import os,signal,sys
sys.path.insert(0,${JSON.stringify(resolve("../scripts"))})
from test_process import Cancellation,RunCancelled,run_owned,require_parent_budget,PARENT_SHUTDOWN_BUDGET
require_parent_budget(os.environ,16)
cancellation=Cancellation()
signal.signal(signal.SIGTERM,cancellation.request)
signal.signal(signal.SIGINT,cancellation.request)
try:
 command=['sh','-c','"$@" & wait','owned-shell',*sys.argv[1:]]
 result=run_owned(command,env=dict(os.environ,**{PARENT_SHUTDOWN_BUDGET:'7'}),timeout=30,grace=7,cancellation=cancellation)
 code=result.returncode
except RunCancelled as error:
 code=128+error.signum
sys.exit(128+cancellation.signum if cancellation.signum else code)
`,
    );
    const child = spawn(
      "python3",
      [
        parent,
        "python3",
        resolve("../scripts/with-console-preview.py"),
        "--shutdown-grace-seconds",
        "1",
        "--",
        "python3",
        helper,
      ],
      {
        env: {
          ...process.env,
          PATH: dir + ":" + process.env.PATH,
          PROBE_PREVIEW_SOURCE: source,
          PROBE_META: meta,
          PROBE_MODE: "clean",
          PROBE_HELPER_READY: ready,
        },
        stdio: ["ignore", "pipe", "pipe"],
      },
    );
    const closed = once(child, "close");
    child.stdout.resume();
    let stderr = "";
    child.stderr.on("data", (data) => {
      stderr += data;
    });
    t.after(async () => {
      if (child.exitCode === null && child.signalCode === null)
        child.kill("SIGTERM");
      await closed;
      // Only exact PIDs written by this fixture; clean counterexamples too.
      for (const path of [meta, ready]) {
        if (!existsSync(path)) continue;
        try {
          process.kill(-JSON.parse(readFileSync(path, "utf8")).pid, "SIGKILL");
        } catch (error) {
          if (error.code !== "ESRCH") throw error;
        }
      }
      rmSync(dir, { recursive: true, force: true });
    });
    await readyFile(ready, closed);
    child.kill("SIGTERM");
    assert.equal((await closed)[0], 143, stderr);
    const preview = JSON.parse(readFileSync(meta, "utf8"));
    const helperPID = JSON.parse(readFileSync(ready, "utf8")).pid;
    for (const pid of [preview.pid, helperPID])
      assert.throws(() => process.kill(pid, 0), { code: "ESRCH" });
    assert.equal(existsSync(dirname(preview.state)), false);
  },
);
