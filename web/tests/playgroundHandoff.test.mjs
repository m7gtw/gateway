import { test } from "node:test";
import assert from "node:assert/strict";
import { handoffFromMessages } from "../src/playgroundHandoff.ts";

test("a capture becomes system, history and the last user turn", () => {
  const h = handoffFromMessages(
    [
      { role: "system", content: "Be brief." },
      { role: "user", content: "Hi" },
      { role: "assistant", content: "Hello!" },
      { role: "tool", content: "ignored" },
      {
        role: "user",
        content: [
          { type: "text", text: "Capital of Italy?" },
          { type: "image_url", image_url: { url: "x" } },
        ],
      },
    ],
    "gpt-4o-mini",
    "req-1",
  );
  assert.deepEqual(h, {
    model: "gpt-4o-mini",
    system: "Be brief.",
    messages: [
      { role: "user", content: "Hi" },
      { role: "assistant", content: "Hello!" },
    ],
    prompt: "Capital of Italy?",
    source: "req-1",
  });
});

test("a dataset item input with messages is read too, and empty input is refused", () => {
  assert.equal(
    handoffFromMessages(
      { messages: [{ role: "user", content: "Q" }] },
      "m",
      "s",
    ).prompt,
    "Q",
  );
  assert.equal(handoffFromMessages([], "m", "s"), null);
  assert.equal(handoffFromMessages("plain text", "m", "s"), null);
  assert.equal(
    handoffFromMessages([{ role: "system", content: "only" }], "m", "s"),
    null,
  );
  // A conversation ending on the assistant keeps it as history.
  const h = handoffFromMessages(
    [
      { role: "user", content: "a" },
      { role: "assistant", content: "b" },
    ],
    "m",
    "s",
  );
  assert.equal(h.prompt, "");
  assert.equal(h.messages.length, 2);
});

// Browser lifecycle regressions use only synthetic capture data. Session/access
// generations are object identities, including reactivation of the same user.
import {
  openInPlayground,
  takePlaygroundHandoff,
  setPlaygroundHandoffOwner,
  revokePlaygroundHandoffOwner,
} from "../src/playgroundHandoff.ts";

function browser() {
  const data = new Map();
  const writes = [];
  globalThis.sessionStorage = {
    getItem: (k) => data.get(k) ?? null,
    setItem: (k, v) => {
      writes.push([k, v]);
      data.set(k, v);
    },
    removeItem: (k) => data.delete(k),
  };
  globalThis.window = { location: { hash: "#/evals" } };
  setPlaygroundHandoffOwner(null);
  return { data, writes };
}
const payload = () => ({
  model: "chat-default",
  system: "Synthetic system",
  messages: [{ role: "assistant", content: "Synthetic history" }],
  prompt: "Synthetic question",
  source: "synthetic-request",
});
const owner = () => ({ generation: Symbol("synthetic-session-access") });

test("current identity consumes a copied handoff exactly once, without storage writes", () => {
  const b = browser();
  const a = owner();
  setPlaygroundHandoffOwner(a);
  const h = payload();
  assert.equal(openInPlayground(h, a), true);
  h.messages[0].content = "Changed after enqueue";
  assert.equal(window.location.hash, "#/playground");
  assert.deepEqual(takePlaygroundHandoff(a), payload());
  assert.equal(takePlaygroundHandoff(a), null);
  assert.deepEqual(b.writes, []);
});

test("logout rejects an old async capture before navigation and clears pending content", () => {
  browser();
  const a = owner();
  setPlaygroundHandoffOwner(a);
  assert.equal(openInPlayground(payload(), a), true);
  setPlaygroundHandoffOwner(null);
  window.location.hash = "#/evals";
  assert.equal(openInPlayground(payload(), a), false);
  assert.equal(window.location.hash, "#/evals");
  assert.equal(takePlaygroundHandoff(a), null);
});

test("another identity or a renewed same-user session cannot revive old content", () => {
  browser();
  const a = owner();
  const b = owner();
  setPlaygroundHandoffOwner(a);
  openInPlayground(payload(), a);
  setPlaygroundHandoffOwner(b);
  assert.equal(takePlaygroundHandoff(b), null);
  assert.equal(openInPlayground(payload(), a), false);
  assert.equal(openInPlayground(payload(), b), true);
  revokePlaygroundHandoffOwner(a); // Late cleanup cannot revoke the new session.
  assert.deepEqual(takePlaygroundHandoff(b), payload());
});

test("access loss and reactivation require a fresh owner even with identical grants", () => {
  browser();
  const before = owner();
  setPlaygroundHandoffOwner(before);
  openInPlayground(payload(), before);
  setPlaygroundHandoffOwner(null);
  const after = owner();
  setPlaygroundHandoffOwner(after);
  assert.equal(openInPlayground(payload(), before), false);
  assert.equal(takePlaygroundHandoff(after), null);
  assert.equal(openInPlayground(payload(), after), true);
  assert.deepEqual(takePlaygroundHandoff(after), payload());
});

test("blocked browser storage cannot break a valid memory-only transfer", () => {
  browser();
  const a = owner();
  globalThis.sessionStorage = {
    removeItem() {
      throw new Error("denied");
    },
  };
  setPlaygroundHandoffOwner(a);
  assert.equal(openInPlayground(payload(), a), true);
  assert.deepEqual(takePlaygroundHandoff(a), payload());
  setPlaygroundHandoffOwner(null);
});
