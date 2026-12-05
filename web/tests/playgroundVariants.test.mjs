import assert from "node:assert/strict";
import test from "node:test";
import {
  experimentLink,
  parsePlaygroundHash,
  playgroundLink,
  promptDeclaration,
  renderRevision,
  requestVariables,
} from "../src/playgroundPrompts.ts";
import { optionHeaders } from "../src/playgroundOptionsWire.ts";

// Prompt variants in the Playground.

test("a variant declares its revision, and only the declaration passes", () => {
  const h = promptDeclaration("support", 2);
  assert.deepEqual(h, {
    "X-Gateway-Prompt-Id": "support",
    "X-Gateway-Prompt-Revision": "2",
  });
  assert.deepEqual(optionHeaders({ ...h, Authorization: "Bearer x" }), h);
  assert.deepEqual(promptDeclaration("bad id", 2), {});
  assert.deepEqual(promptDeclaration("support", 0), {});
});

test("the experiment and reopen links round-trip", () => {
  const e = experimentLink("support", 2, "team-a", "public");
  const q = new URLSearchParams(e.slice("#/evals?".length));
  assert.equal(q.get("tab"), "experiments");
  assert.equal(q.get("prompt_revision"), "2");
  assert.equal(q.get("model"), "public");
  const link = playgroundLink("support", 3, "req-1");
  assert.deepEqual(parsePlaygroundHash(link), {
    prompt: "support",
    revision: 3,
    request: "req-1",
  });
  for (const bad of [
    "#/playground?prompt=support&revision=0&request=r",
    "#/playground?prompt=support&revision=101&request=r",
    "#/playground?prompt=sup port&revision=1&request=r",
    "#/playground?prompt=support&revision=1&request=a%20b",
    "#/prompts?id=support",
  ])
    assert.equal(parsePlaygroundHash(bad), null, bad);
});

const answer = (status, data) => async () => ({ status, data });

test("a session render explains each refusal and checks the shape", async () => {
  const signal = new AbortController().signal;
  const ok = await renderRevision(
    answer(200, {
      team: "t",
      revision: 2,
      content_hash: "h",
      messages: [{ role: "user", content: "Q: hi" }],
    }),
    "support",
    2,
    {},
    signal,
  );
  assert.equal(ok.team, "t");
  assert.equal(ok.messages[0].content, "Q: hi");
  await assert.rejects(
    renderRevision(answer(404, null), "support", 2, {}, signal),
    /not one your console role may read/,
  );
  await assert.rejects(
    renderRevision(answer(422, null), "support", 2, {}, signal),
    /do not match/,
  );
  await assert.rejects(
    renderRevision(
      answer(200, { messages: [{ role: "tool", content: "x" }] }),
      "support",
      2,
      {},
      signal,
    ),
    /unsupported shape/,
  );
});

test("request variables keep only strings and say what is missing", async () => {
  const signal = new AbortController().signal;
  const v = await requestVariables(
    answer(200, {
      revision: 1,
      team: "t",
      variables: { question: "hi", n: 3 },
      missing: "",
    }),
    "support",
    "req-1",
    signal,
  );
  assert.deepEqual(v.variables, { question: "hi" });
  await assert.rejects(
    requestVariables(answer(403, null), "support", "req-1", signal),
    /sent content view/,
  );
  await assert.rejects(
    requestVariables(answer(200, {}), "support", "bad id", signal),
    /names no prompt request/,
  );
});
