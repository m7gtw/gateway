import test from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  chmodSync,
  rmSync,
  statSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { platform, tmpdir } from "node:os";
import { join } from "node:path";
import {
  clientScopes,
  codexModel,
  connectValuesValid,
  plainHTTPElsewhere,
  setupCommand,
} from "../src/clientConnect.ts";

// Values of the shape the console fills in. The key is built at run time:
// no credential-shaped literal in a test.
const origin = "https://gateway.example.com";
const key = ["gw", "0123456789abcdef".repeat(4)].join("_");
const rotated = ["gw", "fedcba9876543210".repeat(4)].join("_");
const values = { origin, key, model: "gpt-5-codex" };

// Golden outputs: what the dialog shows for each client and system, with
// the key replaced by a marker. A change to a command changes its golden
// file on purpose (UPDATE_GOLDEN=1 rewrites them).
const golden = new URL("./client-connect/", import.meta.url);
for (const client of ["claude_code", "codex"])
  for (const system of ["posix", "windows"])
    test(`${client} on ${system}: the command matches its golden file`, () => {
      const command = setupCommand(client, system, values).replaceAll(
        key,
        "GATEWAY_KEY_VALUE",
      );
      const file = new URL(`${client}-${system}.txt`, golden);
      if (process.env.UPDATE_GOLDEN) writeFileSync(file, command + "\n");
      assert.equal(command + "\n", readFileSync(file, "utf8"));
    });

test("values that could break out of a quoted string give no command", () => {
  for (const bad of [
    { origin: "https://gw.example.com/path", key },
    { origin: "https://gw.example.com'; rm -rf ~", key },
    { origin: "ftp://gw.example.com", key },
    { origin, key: "gw_with'quote_000000" },
    { origin, key: "gw_with space_000000" },
    { origin, key: "short" },
    { origin, key, model: 'gpt"5' },
    { origin, key, model: "gpt 5" },
  ]) {
    assert.equal(connectValuesValid(bad), false, JSON.stringify(bad));
    assert.equal(setupCommand("codex", "posix", bad), null);
  }
  for (const good of [
    { origin: "http://localhost:8080", key },
    { origin: "https://[::1]:8443", key },
    { origin: "https://gw.example.com", key, model: "openai/gpt-5:latest" },
  ])
    assert.equal(connectValuesValid(good), true, JSON.stringify(good));
  assert.deepEqual(clientScopes.claude_code, [
    "route:messages",
    "route:models",
  ]);
  assert.deepEqual(clientScopes.codex, ["route:responses", "route:models"]);
});

test("the Codex profile names no model when none is known", () => {
  const command = setupCommand("codex", "posix", { origin, key });
  assert.match(command, /model_provider = "m7gtw"\n\[model_providers\.m7gtw\]/);
  assert.doesNotMatch(command, /^model = /m);
});

// Real execution of the macOS/Linux commands, as pasted into zsh and bash:
// in a temporary HOME, with a PATH that holds only the tools the command
// may use and the JSON tool under test, run twice. The second run must
// change no byte, and existing settings must be kept.
const which = (name) => {
  const found = spawnSync("/bin/sh", ["-c", `command -v ${name}`], {
    encoding: "utf8",
  }).stdout.trim();
  return found.startsWith("/") ? found : "";
};
const baseTools = [
  "sh",
  "bash",
  "zsh",
  "mkdir",
  "cat",
  "cp",
  "chmod",
  "grep",
  "awk",
  "tail",
  "rm",
  "uname",
  "xcode-select",
];
const interpreters = ["node", "python3", "perl"].filter(which);

function sandbox(tool) {
  const root = mkdtempSync(join(tmpdir(), "m7gtw-connect-"));
  const home = join(root, "home"),
    bin = join(root, "bin");
  mkdirSync(home);
  mkdirSync(bin);
  // Every program but the shells is a wrapper that logs its arguments
  // and runs the real one: no command may give the key to another program
  // in its arguments, which other users of the machine can read.
  const argv = join(root, "argv.log");
  for (const name of [...baseTools, ...(tool ? [tool] : [])]) {
    const path = which(name);
    if (!path) continue;
    if (["sh", "bash", "zsh"].includes(name))
      symlinkSync(path, join(bin, name));
    else {
      writeFileSync(
        join(bin, name),
        `#!/bin/sh\nprintf '%s\\n' "${name} $*" >> '${argv}'\nexec '${path}' "$@"\n`,
      );
      chmodSync(join(bin, name), 0o755);
    }
  }
  const run = (command, shell = "zsh", env = {}) => {
    // macOS pastes into zsh; a Linux runner without zsh runs the same
    // command in bash. The command picks its files from $SHELL and
    // $ZDOTDIR, not from the shell running it, so the assertions hold.
    const exe =
      shell === "zsh" && !existsSync(join(bin, "zsh")) ? "bash" : shell;
    const result = spawnSync(join(bin, exe), ["-c", command], {
      // zsh writes a here-document to a temporary file.
      env: {
        HOME: home,
        PATH: bin,
        SHELL: "/bin/zsh",
        TMPDIR: root,
        TMPPREFIX: join(root, "zsh"),
        ...env,
      },
      encoding: "utf8",
    });
    return {
      status: result.status,
      out: result.stdout + result.stderr,
    };
  };
  const programs = () => read(argv) ?? "";
  return {
    root,
    home,
    run,
    programs,
    done: () => rmSync(root, { recursive: true }),
  };
}

const read = (path) => (existsSync(path) ? readFileSync(path, "utf8") : null);

test("Claude Code: a clean machine, twice, without any JSON tool", () => {
  const box = sandbox(null);
  try {
    const command = setupCommand("claude_code", "posix", values);
    const file = join(box.home, ".claude", "settings.json");
    const first = box.run(command);
    assert.equal(first.status, 0, first.out);
    assert.match(first.out, /Created/);
    const written = read(file);
    assert.deepEqual(JSON.parse(written), {
      env: {
        ANTHROPIC_BASE_URL: origin,
        ANTHROPIC_CUSTOM_HEADERS: `X-Gateway-Key: ${key}`,
      },
    });
    const second = box.run(command, "bash");
    assert.equal(second.status, 0, second.out);
    assert.match(second.out, /nothing changed/);
    assert.equal(read(file), written);
    assert.equal(existsSync(file + ".m7gtw-backup"), false);
  } finally {
    box.done();
  }
});

for (const tool of interpreters)
  test(`Claude Code: existing settings merged with ${tool}, twice`, () => {
    const box = sandbox(tool);
    try {
      const file = join(box.home, ".claude", "settings.json");
      mkdirSync(join(box.home, ".claude"));
      const existing = {
        model: "opus",
        permissions: { allow: ["Bash(git status)"], deny: [] },
        env: {
          DISABLE_TELEMETRY: "1",
          ANTHROPIC_CUSTOM_HEADERS: "X-Team: café\nx-gateway-key: old_value",
        },
        hooks: { Stop: [{ hooks: [{ type: "command", command: "true" }] }] },
        statusLine: { type: "command", padding: 0 },
        includeCoAuthoredBy: false,
      };
      writeFileSync(file, JSON.stringify(existing, null, 2) + "\n");
      chmodSync(file, 0o644);
      const command = setupCommand("claude_code", "posix", values);
      const first = box.run(command);
      assert.equal(first.status, 0, first.out);
      assert.match(first.out, /Updated/);
      const merged = JSON.parse(read(file));
      assert.deepEqual(merged, {
        ...existing,
        env: {
          DISABLE_TELEMETRY: "1",
          ANTHROPIC_CUSTOM_HEADERS: `X-Team: café\nX-Gateway-Key: ${key}`,
          ANTHROPIC_BASE_URL: origin,
        },
      });
      assert.deepEqual(
        JSON.parse(read(file + ".m7gtw-backup")),
        existing,
        "the previous file is kept",
      );
      const after = read(file),
        backup = read(file + ".m7gtw-backup");
      const second = box.run(command, "bash");
      assert.equal(second.status, 0, second.out);
      assert.match(second.out, /nothing changed/);
      assert.equal(read(file), after);
      assert.equal(read(file + ".m7gtw-backup"), backup);

      // A new key replaces the old one and nothing else.
      const third = box.run(
        setupCommand("claude_code", "posix", { origin, key: rotated }),
      );
      assert.equal(third.status, 0, third.out);
      const rotatedSettings = JSON.parse(read(file));
      assert.equal(
        rotatedSettings.env.ANTHROPIC_CUSTOM_HEADERS,
        `X-Team: café\nX-Gateway-Key: ${rotated}`,
      );
      assert.deepEqual(rotatedSettings.permissions, existing.permissions);
      // The backup is the file as it was before the first change, kept.
      assert.deepEqual(JSON.parse(read(file + ".m7gtw-backup")), existing);
      // The file holds the key now: readable by its owner only.
      assert.equal(statSync(file).mode & 0o777, 0o600);
      // No program got the key in its arguments.
      assert.ok(!box.programs().includes(key), box.programs());
      assert.ok(!box.programs().includes(rotated), box.programs());

      // A key that replaces the plan sign-in is pointed out.
      const withKey = JSON.parse(read(file));
      withKey.env.ANTHROPIC_API_KEY = "x";
      writeFileSync(file, JSON.stringify(withKey));
      assert.match(box.run(command).out, /replaces your plan sign-in/);
    } finally {
      box.done();
    }
  });

for (const tool of interpreters)
  test(`Claude Code: a file that is not a JSON object is left alone (${tool})`, () => {
    const box = sandbox(tool);
    try {
      const file = join(box.home, ".claude", "settings.json");
      mkdirSync(join(box.home, ".claude"));
      for (const content of ['{"env": ', "[1, 2]\n", '{"env": "x"}\n']) {
        writeFileSync(file, content);
        const result = box.run(setupCommand("claude_code", "posix", values));
        assert.equal(result.status, 1, result.out);
        assert.match(result.out, /nothing was changed/);
        assert.equal(read(file), content);
        assert.equal(existsSync(file + ".m7gtw-backup"), false);
      }
    } finally {
      box.done();
    }
  });

test("Claude Code: no JSON tool and an existing file: the manual entries", () => {
  const box = sandbox(null);
  try {
    const file = join(box.home, ".claude", "settings.json");
    mkdirSync(join(box.home, ".claude"));
    writeFileSync(file, '{"model": "opus"}\n');
    const result = box.run(setupCommand("claude_code", "posix", values));
    assert.equal(result.status, 1);
    assert.match(result.out, /"ANTHROPIC_BASE_URL": "https:\/\/gateway/);
    assert.equal(read(file), '{"model": "opus"}\n');
  } finally {
    box.done();
  }
});

// Python's tomllib parses the result as Codex would read it.
const tomlTool = which("python3");
const parseToml = (path) =>
  JSON.parse(
    spawnSync(
      tomlTool,
      [
        "-c",
        "import json, sys, tomllib; print(json.dumps(tomllib.load(open(sys.argv[1], 'rb'))))",
        path,
      ],
      { encoding: "utf8" },
    ).stdout,
  );

// A PowerShell that reads the command line by line (standard input, a
// console without PSReadLine) drops an empty line inside a here-string, and
// some hosts end a multi-line block at one. Found on a real Windows host:
// the Codex profile lost its empty line and the next run rewrote the file.
test("the Windows commands hold no empty line", () => {
  for (const client of ["claude_code", "codex"])
    for (const v of [values, { origin, key }]) {
      const command = setupCommand(client, "windows", v);
      assert.equal(/^\s*$/m.test(command), false, client);
    }
});

const profileFor = (url, model) => ({
  model_provider: "m7gtw",
  ...(model ? { model } : {}),
  model_providers: {
    m7gtw: {
      name: "m7gtw",
      base_url: url,
      wire_api: "responses",
      requires_openai_auth: true,
      env_http_headers: { "X-Gateway-Key": "M7GTW_GATEWAY_KEY" },
    },
  },
});

// The key's own file and the line a login shell reads it with.
const keyFile = (home) => join(home, ".config", "m7gtw", "gateway-key");
const loader =
  '[ -r "$HOME/.config/m7gtw/gateway-key" ] && export M7GTW_GATEWAY_KEY="$(cat "$HOME/.config/m7gtw/gateway-key")" # m7gtw';

test("Codex: a clean machine, twice", () => {
  const box = sandbox(null);
  try {
    const command = setupCommand("codex", "posix", values);
    const profile = join(box.home, ".codex", "m7gtw.config.toml"),
      rc = join(box.home, ".zshrc");
    const first = box.run(command);
    assert.equal(first.status, 0, first.out);
    const toml = read(profile);
    if (tomlTool)
      assert.deepEqual(
        parseToml(profile),
        profileFor(origin + "/v1", "gpt-5-codex"),
      );
    // config.toml, the person's own, is never created or touched.
    assert.equal(existsSync(join(box.home, ".codex", "config.toml")), false);
    // The key is in its own file, for its owner only; the shell profile
    // holds only the line that reads it.
    assert.equal(read(keyFile(box.home)), key + "\n");
    assert.equal(statSync(keyFile(box.home)).mode & 0o777, 0o600);
    assert.equal(read(rc), loader + "\n");
    assert.ok(!read(rc).includes(key));
    // A new zsh has the key.
    assert.equal(
      spawnSync(
        existsSync("/bin/zsh") ? "/bin/zsh" : "/bin/bash",
        ["-c", `. ${rc}; printf %s "$M7GTW_GATEWAY_KEY"`],
        {
          env: { HOME: box.home, PATH: "/usr/bin:/bin" },
          encoding: "utf8",
        },
      ).stdout,
      key,
    );
    const second = box.run(command, "bash", { SHELL: "/bin/zsh" });
    assert.equal(second.status, 0, second.out);
    assert.match(second.out, /nothing changed/);
    assert.equal(read(profile), toml);
    assert.equal(read(rc), loader + "\n");
    assert.equal(read(keyFile(box.home)), key + "\n");
    assert.equal(existsSync(profile + ".m7gtw-backup"), false);
    assert.ok(!box.programs().includes(key), box.programs());
  } finally {
    box.done();
  }
});

test("Codex: a shared background server gets the restart note", () => {
  // The server (remote control) makes the requests with the environment it
  // started with, so a key added afterwards does not reach it.
  const note = /shared background server[^\n]*--no-daemon/;
  const clean = sandbox(null);
  try {
    const run = clean.run(setupCommand("codex", "posix", values));
    assert.equal(run.status, 0, run.out);
    assert.doesNotMatch(run.out, note);
  } finally {
    clean.done();
  }
  const box = sandbox(null);
  try {
    const daemon = join(box.home, ".codex", "app-server-daemon");
    mkdirSync(daemon, { recursive: true });
    writeFileSync(join(daemon, "app-server.pid"), "1\n");
    const command = setupCommand("codex", "posix", values);
    for (const round of [1, 2]) {
      const run = box.run(command);
      assert.equal(run.status, 0, run.out);
      assert.match(run.out, note, `round ${round}`);
    }
  } finally {
    box.done();
  }
});

test("Codex: an existing configuration and shell profile, twice", () => {
  const box = sandbox(null);
  try {
    const dir = join(box.home, ".codex");
    mkdirSync(dir);
    const config = join(dir, "config.toml"),
      profile = join(dir, "m7gtw.config.toml");
    // The person's own configuration, no newline at the end: it stays byte
    // for byte, with its own default provider.
    const existing =
      'model = "o3"\nmodel_provider = "openai"\n\n[mcp_servers.docs]\ncommand = "docs-server"';
    writeFileSync(config, existing);
    const older = 'model_provider = "older"\n';
    writeFileSync(profile, older);
    const bashrc = platform() === "darwin" ? ".bash_profile" : ".bashrc";
    const rc = join(box.home, bashrc);
    writeFileSync(rc, "alias ll='ls -l'\nexport GATEWAY_KEY='other' # mine");
    const command = setupCommand("codex", "posix", values);
    const env = { SHELL: "/bin/bash" };
    const first = box.run(command, "zsh", env);
    assert.equal(first.status, 0, first.out);
    assert.equal(read(config), existing);
    const toml = read(profile);
    assert.equal(read(profile + ".m7gtw-backup"), older);
    // The person's own GATEWAY_KEY is left alone.
    const shellrc = `alias ll='ls -l'\nexport GATEWAY_KEY='other' # mine\n${loader}\n`;
    assert.equal(read(rc), shellrc);
    const second = box.run(command, "bash", env);
    assert.equal(second.status, 0, second.out);
    assert.equal(read(config), existing);
    assert.equal(read(profile), toml);
    assert.equal(read(rc), shellrc);

    // A new key replaces the key file only.
    const third = box.run(
      setupCommand("codex", "posix", { ...values, key: rotated }),
      "zsh",
      env,
    );
    assert.equal(third.status, 0, third.out);
    assert.equal(read(profile), toml);
    assert.equal(read(rc), shellrc);
    assert.equal(read(keyFile(box.home)), rotated + "\n");

    // Another gateway address rewrites the profile; the backup stays the
    // file as it was before the first change.
    const moved = box.run(
      setupCommand("codex", "posix", {
        ...values,
        origin: "https://other.example.com",
      }),
      "zsh",
      env,
    );
    assert.equal(moved.status, 0, moved.out);
    assert.equal(read(profile + ".m7gtw-backup"), older);
    if (tomlTool)
      assert.deepEqual(
        parseToml(profile),
        profileFor("https://other.example.com/v1", "gpt-5-codex"),
      );
    assert.equal(read(config), existing);

    // A legacy [profiles.m7gtw] table, which Codex refuses beside the
    // profile file, is pointed out and left for the person to remove.
    writeFileSync(config, existing + '\n\n[profiles.m7gtw]\nmodel = "x"\n');
    const legacy = box.run(command, "zsh", env);
    assert.equal(legacy.status, 0, legacy.out);
    assert.match(legacy.out, /Codex refuses/);
    assert.equal(
      read(config),
      existing + '\n\n[profiles.m7gtw]\nmodel = "x"\n',
    );
    assert.ok(!box.programs().includes(key), box.programs());
    assert.ok(!box.programs().includes(rotated), box.programs());
  } finally {
    box.done();
  }
});

test("Codex: zsh with ZDOTDIR reads its own .zshrc", () => {
  const box = sandbox(null);
  try {
    const zdotdir = join(box.root, "zdot");
    mkdirSync(zdotdir);
    const result = box.run(setupCommand("codex", "posix", values), "zsh", {
      ZDOTDIR: zdotdir,
    });
    assert.equal(result.status, 0, result.out);
    assert.equal(read(join(zdotdir, ".zshrc")), loader + "\n");
    assert.equal(existsSync(join(box.home, ".zshrc")), false);
  } finally {
    box.done();
  }
});

test("Codex: fish gets a conf.d file that reads the key", () => {
  const box = sandbox(null);
  try {
    const command = setupCommand("codex", "posix", values);
    const env = { SHELL: "/opt/homebrew/bin/fish" };
    const first = box.run(command, "zsh", env);
    assert.equal(first.status, 0, first.out);
    const conf = join(box.home, ".config", "fish", "conf.d", "m7gtw.fish");
    assert.equal(
      read(conf),
      "test -r ~/.config/m7gtw/gateway-key; and set -gx M7GTW_GATEWAY_KEY (cat ~/.config/m7gtw/gateway-key) # m7gtw\n",
    );
    assert.ok(!read(conf).includes(key));
    for (const rc of [".profile", ".zshrc", ".bashrc"])
      assert.equal(existsSync(join(box.home, rc)), false, rc);
    const second = box.run(command, "zsh", env);
    assert.equal(second.status, 0, second.out);
    assert.match(second.out, /nothing changed/);
    const fish = which("fish");
    if (fish)
      assert.equal(
        spawnSync(
          fish,
          ["-c", `source ${conf}; printf %s $M7GTW_GATEWAY_KEY`],
          {
            env: { HOME: box.home, PATH: "/usr/bin:/bin" },
            encoding: "utf8",
          },
        ).stdout,
        key,
      );
  } finally {
    box.done();
  }
});

test("Codex: CODEX_HOME is where the profile goes", () => {
  const box = sandbox(null);
  try {
    const custom = join(box.root, "codex-home");
    const result = box.run(setupCommand("codex", "posix", values), "zsh", {
      CODEX_HOME: custom,
    });
    assert.equal(result.status, 0, result.out);
    assert.match(
      read(join(custom, "m7gtw.config.toml")),
      /\[model_providers\.m7gtw\]/,
    );
    assert.equal(existsSync(join(box.home, ".codex")), false);
  } finally {
    box.done();
  }
});

test("new files hold the key for their owner only", () => {
  const box = sandbox(null);
  try {
    assert.equal(
      box.run(setupCommand("claude_code", "posix", values)).status,
      0,
    );
    assert.equal(box.run(setupCommand("codex", "posix", values)).status, 0);
    for (const file of [
      join(box.home, ".claude", "settings.json"),
      join(box.home, ".codex", "m7gtw.config.toml"),
      keyFile(box.home),
    ])
      assert.equal(statSync(file).mode & 0o777, 0o600, file);
  } finally {
    box.done();
  }
});

test("an internal host name with an underscore gets a command", () => {
  for (const client of ["claude_code", "codex"])
    for (const system of ["posix", "windows"])
      assert.ok(
        setupCommand(client, system, {
          ...values,
          origin: "https://gw_internal.corp.example:8443",
        }),
        `${client} ${system}`,
      );
});

// A here-document needs a temporary file. A shell that cannot make one
// (a full or read-only temporary directory, a sandboxed agent) runs on with
// the text empty (reproduced by the review in a sandbox whose /tmp it could
// not write), so the Codex command holds no here-document inside its own:
// the profile is a quoted string. The run below proves the whole profile
// is written; the last check is what fails on a here-document.
test("Codex: no temporary file is needed for the profile", () => {
  const box = sandbox(null);
  try {
    const command = setupCommand("codex", "posix", values);
    const body = command.split("\n").slice(1, -1).join("\n") + "\n";
    const result = spawnSync(join(box.root, "bin", "sh"), [], {
      input: body,
      env: {
        HOME: box.home,
        PATH: join(box.root, "bin"),
        SHELL: "/bin/zsh",
        TMPDIR: join(box.root, "missing"),
      },
      encoding: "utf8",
    });
    assert.equal(result.status, 0, result.stdout + result.stderr);
    if (tomlTool)
      assert.deepEqual(
        parseToml(join(box.home, ".codex", "m7gtw.config.toml")),
        profileFor(origin + "/v1", "gpt-5-codex"),
      );
    assert.doesNotMatch(command.split("\n").slice(1, -1).join("\n"), /<</);
  } finally {
    box.done();
  }
});

test("the Codex profile takes the first alias a command can name", () => {
  assert.equal(codexModel(["chatgpt/*", "gpt-5-codex"]), "gpt-5-codex");
  assert.equal(codexModel(["chatgpt/*"]), undefined);
  assert.equal(codexModel([]), undefined);
});

test("plain HTTP to another machine is pointed out", () => {
  for (const origin of [
    "http://gateway.example.com",
    "http://10.0.0.5:8080",
    "http://gw_internal:8080",
  ])
    assert.equal(plainHTTPElsewhere(origin), true, origin);
  for (const origin of [
    "https://gateway.example.com",
    "http://localhost:8080",
    "http://127.0.0.1:8080",
    "http://[::1]:8080",
    "http://console.localhost",
  ])
    assert.equal(plainHTTPElsewhere(origin), false, origin);
});
