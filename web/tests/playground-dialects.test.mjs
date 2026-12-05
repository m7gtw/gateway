import { test } from "node:test";
import assert from "node:assert/strict";
import {
  dialectBody,
  dialectParameterError,
  messagesInput,
  parseMessagesAnswer,
  parseResponsesAnswer,
  responsesInput,
} from "../src/playgroundDialects.ts";

const turns = [
  {
    role: "user",
    content: "Look",
    image: "data:image/png;base64,iVBORw0KGgo=",
  },
  {
    role: "assistant",
    content: "",
    toolCalls: [{ id: "c1", name: "f", arguments: '{"x":1}' }],
  },
  { role: "tool", content: "r1", toolCallID: "c1" },
];

test("responses input items carry images, calls and outputs", () => {
  assert.deepEqual(responsesInput(turns), [
    {
      role: "user",
      content: [
        { type: "input_text", text: "Look" },
        {
          type: "input_image",
          image_url: "data:image/png;base64,iVBORw0KGgo=",
        },
      ],
    },
    { type: "function_call", call_id: "c1", name: "f", arguments: '{"x":1}' },
    { type: "function_call_output", call_id: "c1", output: "r1" },
  ]);
});

test("messages turns carry base64 images, tool_use and one tool_result turn", () => {
  const two = [
    turns[0],
    {
      role: "assistant",
      content: "ok",
      toolCalls: [
        { id: "c1", name: "f", arguments: "{}" },
        { id: "c2", name: "f", arguments: "not json" },
      ],
    },
    { role: "tool", content: "a", toolCallID: "c1" },
    { role: "tool", content: "b", toolCallID: "c2" },
  ];
  const out = messagesInput(two);
  assert.equal(out[0].content[1].source.media_type, "image/png");
  assert.equal(out[0].content[1].source.data, "iVBORw0KGgo=");
  assert.deepEqual(out[1].content, [
    { type: "text", text: "ok" },
    { type: "tool_use", id: "c1", name: "f", input: {} },
    { type: "tool_use", id: "c2", name: "f", input: {} },
  ]);
  assert.equal(out.length, 3);
  assert.deepEqual(
    out[2].content.map((b) => b.tool_use_id),
    ["c1", "c2"],
  );
});

test("dialect bodies map parameters and refuse those they lack", () => {
  const body = dialectBody("responses", {
    model: "m",
    messages: [{ role: "user", content: "hi" }],
    maxTokens: 64,
    parameters: {
      top_p: 0.5,
      reasoning_effort: "low",
      response_format: {
        type: "json_schema",
        json_schema: { name: "a", schema: { type: "object" }, strict: true },
      },
    },
  });
  assert.deepEqual(body.reasoning, { effort: "low" });
  assert.deepEqual(body.text, {
    format: {
      type: "json_schema",
      name: "a",
      schema: { type: "object" },
      strict: true,
    },
  });
  const messages = dialectBody("messages", {
    model: "m",
    messages: [{ role: "user", content: "hi" }],
    maxTokens: 64,
    parameters: { stop: ["END"] },
  });
  assert.deepEqual(messages.stop_sequences, ["END"]);
  assert.equal(messages.max_tokens, 64);
  assert.match(
    dialectParameterError("responses", { stop: ["x"] }),
    /Stop sequences/,
  );
  assert.equal(dialectParameterError("chat", { seed: 1 }), "");
});

test("answers parse text, calls, usage and finish", () => {
  const r = parseResponsesAnswer(
    {
      status: "incomplete",
      incomplete_details: { reason: "max_output_tokens" },
      output: [
        { type: "message", content: [{ type: "output_text", text: "par" }] },
      ],
      usage: { input_tokens: 3, output_tokens: 1 },
    },
    false,
  );
  assert.equal(r.finishReason, "length");
  assert.equal(r.inputTokens, 3);
  assert.throws(() =>
    parseResponsesAnswer(
      {
        status: "completed",
        output: [
          { type: "function_call", call_id: "c", name: "f", arguments: "{}" },
        ],
      },
      false,
    ),
  );
  const m = parseMessagesAnswer(
    {
      content: [
        { type: "tool_use", id: "toolu_1", name: "f", input: { a: 1 } },
      ],
      stop_reason: "tool_use",
      usage: { input_tokens: 2, output_tokens: 5 },
    },
    true,
  );
  assert.deepEqual(m.toolCalls, [
    { id: "toolu_1", name: "f", arguments: '{"a":1}' },
  ]);
  assert.equal(m.finishReason, "tool_calls");
  assert.throws(() =>
    parseMessagesAnswer({ content: [], stop_reason: "end_turn" }, false),
  );
});

test("responses reasoning items come back with the tool results", () => {
  const parsed = parseResponsesAnswer(
    {
      status: "completed",
      output: [
        {
          type: "reasoning",
          id: "rs_1",
          encrypted_content: "abc",
          summary: [],
        },
        { type: "function_call", call_id: "c1", name: "f", arguments: "{}" },
      ],
    },
    true,
  );
  assert.equal(parsed.replay.length, 1);
  const items = responsesInput([
    { role: "user", content: "go" },
    {
      role: "assistant",
      content: "",
      toolCalls: parsed.toolCalls,
      replay: parsed.replay,
    },
    { role: "tool", content: "r", toolCallID: "c1" },
  ]);
  assert.deepEqual(
    items.map((i) => i.type ?? i.role),
    ["user", "reasoning", "function_call", "function_call_output"],
  );
  const body = dialectBody("responses", {
    model: "m",
    messages: [{ role: "user", content: "x" }],
    maxTokens: 16,
    parameters: { reasoning_effort: "low" },
  });
  assert.deepEqual(body.include, ["reasoning.encrypted_content"]);
});
