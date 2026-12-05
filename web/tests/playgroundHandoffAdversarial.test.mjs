import test from "node:test";
import assert from "node:assert/strict";
import {
  openInPlayground,
  takePlaygroundHandoff,
  setPlaygroundHandoffOwner,
} from "../src/playgroundHandoff.ts";

function setup() {
  globalThis.sessionStorage = { removeItem() {} };
  globalThis.window = { location: { hash: "#/evals" } };
  setPlaygroundHandoffOwner(null);
}
const payload = (prompt) => ({
  model: "synthetic",
  source: "independent",
  system: "synthetic system",
  prompt,
  messages: [],
});

test("a late capture from a revoked session cannot overwrite the new session's pending transfer", async () => {
  setup();
  const old = { generation: Symbol("old") };
  const current = { generation: Symbol("current") };
  setPlaygroundHandoffOwner(old);
  let release;
  const gate = new Promise((resolve) => (release = resolve));
  const late = gate.then(() => openInPlayground(payload("old"), old));
  setPlaygroundHandoffOwner(current);
  assert.equal(openInPlayground(payload("current"), current), true);
  release();
  assert.equal(await late, false);
  assert.deepEqual(takePlaygroundHandoff(current), payload("current"));
  assert.equal(takePlaygroundHandoff(current), null);
});

test("failed navigation discards an otherwise authorized payload", () => {
  setup();
  const owner = { generation: Symbol("current") };
  setPlaygroundHandoffOwner(owner);
  globalThis.window = {
    location: {
      set hash(_) {
        throw new Error("synthetic navigation failure");
      },
    },
  };
  assert.equal(openInPlayground(payload("do not retain"), owner), false);
  assert.equal(takePlaygroundHandoff(owner), null);
  setPlaygroundHandoffOwner(null);
});
