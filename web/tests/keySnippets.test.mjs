import test from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
  chmodSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
  existsSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  keySnippet,
  snippetClientsFor,
  snippetModel,
} from "../src/keySnippets.ts";

// Built at run time: no credential-shaped literal in a test.
const key = ["gw", "0a".repeat(32)].join("_");
const values = {
  origin: "https://gateway.example.com",
  key,
  model: "chat-default",
};

test("only the clients a key's scopes allow are offered", () => {
  assert.deepEqual(snippetClientsFor(["route:*"]), [
    "curl",
    "python",
    "claude_code",
    "codex",
  ]);
  assert.deepEqual(snippetClientsFor(["route:chat", "route:models"]), [
    "curl",
    "python",
  ]);
  assert.deepEqual(snippetClientsFor(["route:messages"]), ["claude_code"]);
  assert.deepEqual(snippetClientsFor(["route:responses"]), ["codex"]);
  assert.deepEqual(snippetClientsFor(["route:embeddings"]), []);
});

test("each app names a model that serves its route", () => {
  const catalog = [
    { id: "embed-only", capabilities: ["embeddings"] },
    { id: "chat-default" },
    { id: "off-chat", disabled: true },
    { id: "claude", capabilities: ["messages"] },
    { id: "groq/llama", capabilities: ["chat", "responses"] },
    { id: "groq/*", capabilities: ["chat"] },
  ];
  const allowed = ["embed-only", "off-chat", "chat-default", "claude"];
  assert.equal(snippetModel("curl", allowed, catalog), "chat-default");
  assert.equal(snippetModel("python", allowed, catalog), "chat-default");
  assert.equal(snippetModel("claude_code", allowed, catalog), "claude");
  // No alias the key names serves Responses.
  assert.equal(snippetModel("codex", allowed, catalog), "");
  // A key with "*" or a prefix takes the first catalog alias it covers
  // that serves the route, never a wildcard alias itself.
  assert.equal(snippetModel("codex", ["*"], catalog), "groq/llama");
  assert.equal(snippetModel("curl", ["groq/*"], catalog), "groq/llama");
  // Without a catalog to check against, no model is named.
  assert.equal(snippetModel("curl", ["chat-default"], []), "");
});

test("every snippet has the address, the key and the model", () => {
  for (const client of ["curl", "python", "claude_code", "codex"]) {
    const code = keySnippet(client, values);
    assert.match(code, /^export GATEWAY_KEY='gw_(0a){32}'\n/);
    assert.ok(code.includes("https://gateway.example.com"), client);
    assert.ok(code.includes("chat-default"), client);
    // The key appears once, where it is set.
    assert.equal(code.split(key).length, 2, client);
  }
  assert.equal(keySnippet("curl", { ...values, model: "" }), null);
  assert.equal(keySnippet("curl", { ...values, key: "x'y" }), null);
  assert.equal(keySnippet("curl", { ...values, model: 'a"b' }), null);
});

// The shell snippets parse in sh, bash and zsh; the Python program compiles.
test("the snippets are valid shell and Python", () => {
  const dir = mkdtempSync(join(tmpdir(), "m7gtw-snippets-"));
  try {
    for (const client of ["curl", "python", "claude_code", "codex"]) {
      const code = keySnippet(client, values);
      for (const shell of ["/bin/sh", "/bin/bash", "/bin/zsh"].filter(
        existsSync,
      )) {
        const parsed = spawnSync(shell, ["-n"], {
          input: code + "\n",
          encoding: "utf8",
        });
        assert.equal(parsed.status, 0, `${client} ${shell}: ${parsed.stderr}`);
      }
    }
    const python = keySnippet("python", values);
    const program = python.slice(
      python.indexOf("<<'EOF'\n") + 8,
      python.lastIndexOf("\nEOF"),
    );
    const file = join(dir, "first_call.py");
    writeFileSync(file, program + "\n");
    const compiled = spawnSync("python3", ["-m", "py_compile", file], {
      encoding: "utf8",
    });
    assert.equal(compiled.status, 0, compiled.stderr);
  } finally {
    rmSync(dir, { recursive: true });
  }
});

// The key is read from GATEWAY_KEY and never handed to curl in its
// arguments, which other users of the machine can read: a fake curl
// records its arguments and what it reads on stdin.
test("curl gets the key on stdin, never in its arguments", () => {
  const dir = mkdtempSync(join(tmpdir(), "m7gtw-curl-"));
  try {
    const bin = join(dir, "bin");
    mkdirSync(bin);
    const fake = join(bin, "curl");
    writeFileSync(
      fake,
      `#!/bin/sh\nprintf '%s\\n' "$*" > '${dir}/argv'\ncat > '${dir}/stdin'\n`,
    );
    chmodSync(fake, 0o755);
    for (const shell of ["/bin/sh", "/bin/bash", "/bin/zsh"].filter(
      existsSync,
    )) {
      const run = spawnSync(shell, ["-c", keySnippet("curl", values)], {
        env: { PATH: `${bin}:/usr/bin:/bin`, HOME: dir },
        encoding: "utf8",
      });
      assert.equal(run.status, 0, `${shell}: ${run.stderr}`);
      const argv = readFileSync(join(dir, "argv"), "utf8");
      assert.ok(!argv.includes(key), `${shell}: ${argv}`);
      assert.ok(
        argv.includes("https://gateway.example.com/v1/chat/completions"),
      );
      assert.match(
        readFileSync(join(dir, "stdin"), "utf8"),
        new RegExp(`Authorization: Bearer ${key}`),
      );
    }
  } finally {
    rmSync(dir, { recursive: true });
  }
});
