import { test } from "node:test";
import assert from "node:assert/strict";
import {
  defaultItemID,
  evalItemBody,
  itemIDPattern,
  placeholderIn,
  sessionMessages,
} from "../src/playgroundSaveBodies.ts";

test("session messages keep text turns and count what is left out", () => {
  const r = sessionMessages(
    " Sys ",
    [
      { role: "user", content: "look", image: "data:image/png;base64,AA==" },
      {
        role: "assistant",
        content: "",
        toolCalls: [{ id: "c", name: "f", arguments: "{}" }],
      },
      { role: "tool", content: "r", toolCallID: "c" },
      { role: "assistant", content: "done" },
    ],
    "next",
  );
  assert.deepEqual(r.messages, [
    { role: "system", content: "Sys" },
    { role: "user", content: "look" },
    { role: "assistant", content: "done" },
    { role: "user", content: "next" },
  ]);
  assert.equal(r.skipped, 3);
});

test("eval item: input up to the last user turn, expected = later answer", () => {
  const m = [
    { role: "user", content: "q" },
    { role: "assistant", content: "a" },
  ];
  assert.deepEqual(evalItemBody(m, "x"), {
    input: { messages: [{ role: "user", content: "q" }] },
    expected_output: { content: "a" },
    metadata: { source: "playground", model: "x" },
  });
  const open = [...m, { role: "user", content: "q2" }];
  assert.equal(evalItemBody(open, "x").expected_output, undefined);
  assert.equal(evalItemBody(open, "x").input.messages.length, 3);
});

test("placeholders and item IDs", () => {
  assert.equal(
    placeholderIn([{ role: "user", content: "hi {{ name }}" }]),
    true,
  );
  assert.equal(placeholderIn([{ role: "user", content: "{ x }" }]), false);
  assert.match(defaultItemID(new Date("2026-11-16T12:30:00Z")), itemIDPattern);
  assert.equal(
    defaultItemID(new Date("2026-11-16T12:30:00Z"), "abcd1234"),
    "playground-20261116123000-abcd1234",
  );
});
