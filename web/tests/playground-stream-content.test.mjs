import { test } from "node:test";
import assert from "node:assert/strict";
import { readPlaygroundStream } from "../src/playgroundStream.ts";
import { checkStructured } from "../src/playgroundStructured.ts";
import { pcm16ToWav } from "../src/playgroundAudio.ts";

function sse(chunks) {
  const text =
    chunks
      .map(
        (c) =>
          `data: ${JSON.stringify({ id: "s", object: "chat.completion.chunk", model: "m", ...c })}\n\n`,
      )
      .join("") + "data: [DONE]\n\n";
  return new Response(text, {
    headers: { "Content-Type": "text/event-stream" },
  });
}
const usage = {
  choices: [],
  usage: { prompt_tokens: 1, completion_tokens: 1 },
};
const toolChunks = [
  {
    choices: [
      {
        index: 0,
        delta: {
          tool_calls: [
            {
              index: 0,
              id: "c1",
              type: "function",
              function: { name: "f", arguments: "{" },
            },
          ],
        },
        finish_reason: null,
      },
    ],
  },
  {
    choices: [
      {
        index: 0,
        delta: { tool_calls: [{ index: 0, function: { arguments: "}" } }] },
        finish_reason: "tool_calls",
      },
    ],
  },
  usage,
];

test("streamed tool calls are assembled only when tools are allowed", async () => {
  const signal = new AbortController().signal;
  const r = await readPlaygroundStream(sse(toolChunks), signal, () => {}, {
    tools: true,
  });
  assert.deepEqual(r.toolCalls, [{ id: "c1", name: "f", arguments: "{}" }]);
  assert.equal(r.finishReason, "tool_calls");
  assert.equal(r.completed, true);
  await assert.rejects(readPlaygroundStream(sse(toolChunks), signal));
});

test("a tool call index that skips ahead or renames is refused", async () => {
  const bad = structuredClone(toolChunks);
  bad[1].choices[0].delta.tool_calls[0].index = 2;
  await assert.rejects(
    readPlaygroundStream(sse(bad), new AbortController().signal, () => {}, {
      tools: true,
    }),
  );
  const renamed = structuredClone(toolChunks);
  renamed[1].choices[0].delta.tool_calls[0].function.name = "g";
  await assert.rejects(
    readPlaygroundStream(sse(renamed), new AbortController().signal, () => {}, {
      tools: true,
    }),
  );
});

test("streamed audio keeps its PCM bytes and transcript", async () => {
  const data = Buffer.from([1, 2, 3, 4]).toString("base64");
  const r = await readPlaygroundStream(
    sse([
      {
        choices: [
          {
            index: 0,
            delta: { audio: { transcript: "hi", data } },
            finish_reason: "stop",
          },
        ],
      },
      usage,
    ]),
    new AbortController().signal,
    () => {},
    { audio: true },
  );
  assert.equal(r.content, "hi");
  assert.deepEqual([...r.audio.pcm16], [1, 2, 3, 4]);
  const wav = pcm16ToWav(r.audio.pcm16);
  assert.equal(new TextDecoder().decode(wav.slice(0, 4)), "RIFF");
  assert.equal(wav.byteLength, 48);
});

test("structured output: valid, mismatch, invalid, and not requested", () => {
  const schema = {
    type: "json_schema",
    json_schema: {
      schema: {
        type: "object",
        required: ["a"],
        properties: { a: { type: "integer" }, b: { enum: ["x"] } },
      },
    },
  };
  assert.equal(checkStructured('{"a":1}', schema).state, "valid");
  assert.match(checkStructured('{"a":1.5}', schema).reason, /a is number/);
  assert.match(checkStructured("{}", schema).reason, /a is missing/);
  assert.match(
    checkStructured('{"a":1,"b":"y"}', schema).reason,
    /b is not one/,
  );
  assert.equal(checkStructured("nope", schema).state, "invalid");
  assert.equal(
    checkStructured("[]", { type: "json_object" }).state,
    "mismatch",
  );
  assert.equal(checkStructured("{}", undefined), null);
});
