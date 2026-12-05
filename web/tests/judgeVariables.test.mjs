import { test } from "node:test";
import assert from "node:assert/strict";
import {
  customVariables,
  pathError,
  previewValue,
  promptVariables,
  resolvePath,
  syncVariables,
} from "../src/judgeVariables.ts";

test("prompt variables and the ones that need a mapping", () => {
  const prompt = "Q {{question}} A {{output}} ref {{ expected }} {{question}}";
  assert.deepEqual(promptVariables(prompt), ["expected", "output", "question"]);
  assert.deepEqual(customVariables(prompt), ["question"]);
  // {{tools}} is built in (the request's offered tools).
  assert.deepEqual(customVariables("{{tools}} {{output}} {{topic}}"), [
    "topic",
  ]);
});

test("sync keeps used mappings, drops stale ones and seeds new ones", () => {
  const next = syncVariables("{{a}} {{b}} {{output}}", {
    a: { from: "input", path: "$.x" },
    gone: { from: "metadata" },
  });
  assert.deepEqual(next, {
    a: { from: "input", path: "$.x" },
    b: { from: "metadata", path: "$.b" },
  });
});

test("paths follow the server subset", () => {
  for (const ok of ["", "$", "$.messages[-1].content", "$['meta data'].k[2]"])
    assert.equal(pathError(ok), "", ok);
  for (const bad of ["messages", "$..all", "$[?(@.a)]", "$.a b"])
    assert.notEqual(pathError(bad), "", bad);
  const doc = {
    messages: [
      { role: "system", content: "be brief" },
      { role: "user", content: "capital?" },
    ],
  };
  assert.equal(resolvePath(doc, "$.messages[-1].content"), "capital?");
  assert.equal(resolvePath(doc, "$.messages[5]"), undefined);
  assert.equal(resolvePath(doc, "$.messages.role"), undefined);
  assert.equal(
    previewValue(resolvePath(doc, "$.messages[0]")),
    '{"role":"system","content":"be brief"}',
  );
  assert.equal(previewValue(undefined), "");
});

test("paths read own properties only, never the prototype chain", () => {
  const doc = JSON.parse('{"a":{"b":1}}');
  assert.equal(resolvePath(doc, "$.a.b"), 1);
  for (const path of [
    "$.__proto__",
    "$.constructor",
    "$.a.toString",
    "$['__proto__']",
  ])
    assert.equal(resolvePath(doc, path), undefined, path);
});
