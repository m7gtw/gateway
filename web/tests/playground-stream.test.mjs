import { test } from "node:test";
import assert from "node:assert/strict";
import {
  sendPlaygroundChat,
  PlaygroundError,
  playgroundLimits,
} from "../src/playgroundClient.ts";
import { readPlaygroundStream } from "../src/playgroundStream.ts";
const encoder = new TextEncoder();
const input = () => ({
  key: "synthetic-gateway-key-only",
  model: "chat-default",
  messages: [{ role: "user", content: "Question" }],
  maxTokens: 32,
  requestID: "synthetic-stream",
  signal: new AbortController().signal,
  stream: true,
});
const chunk = (delta = {}, reason = null, extra = {}) => ({
  id: "synthetic-completion",
  object: "chat.completion.chunk",
  model: "synthetic-model",
  choices: [{ index: 0, delta, finish_reason: reason }],
  ...extra,
});
const event = (value, newline = "\n") =>
  `data: ${typeof value === "string" ? value : JSON.stringify(value)}${newline}${newline}`;
const valid = (reason = "stop", usage = true) =>
  event(chunk({ role: "assistant", content: "" })) +
  event(chunk({ content: "Olá 👋" })) +
  event(chunk({}, reason)) +
  (usage
    ? event(
        chunk({}, null, {
          choices: [],
          usage: { prompt_tokens: 0, completion_tokens: 3 },
        }),
      )
    : "") +
  event("[DONE]");
function response(text, split = 65536) {
  const bytes = typeof text === "string" ? encoder.encode(text) : text;
  let offset = 0;
  return new Response(
    new ReadableStream({
      pull(controller) {
        if (offset === bytes.length) return controller.close();
        const end = Math.min(bytes.length, offset + split);
        controller.enqueue(bytes.slice(offset, end));
        offset = end;
      },
    }),
    {
      headers: {
        "Content-Type": "text/event-stream; charset=utf-8",
        "X-Request-Id": "returned-stream-id",
      },
    },
  );
}

test("streaming explicitly requests the native profile, uses one cookie-free POST, decodes split UTF8 and reports only final usage", async () => {
  const progress = [];
  let calls = 0;
  const reply = await sendPlaygroundChat(
    { ...input(), onProgress: (text) => progress.push(text) },
    async (url, options) => {
      calls++;
      assert.equal(url, "/v1/chat/completions");
      assert.equal(options.credentials, "omit");
      assert.equal(options.redirect, "error");
      assert.equal(options.cache, "no-store");
      assert.equal(options.referrerPolicy, "no-referrer");
      const body = JSON.parse(options.body);
      assert.deepEqual(body.stream_options, { include_usage: true });
      assert.equal(body.stream, true);
      assert.equal(body.store, false);
      assert.equal(JSON.stringify(body).includes(input().key), false);
      return response(valid().replaceAll("\n", "\r\n"), 1);
    },
  );
  assert.equal(calls, 1);
  assert.deepEqual(progress, ["Olá 👋"]);
  assert.equal(reply.content, "Olá 👋");
  assert.equal(reply.inputTokens, 0);
  assert.equal(reply.outputTokens, 3);
  assert.equal(reply.completed, true);
  assert.equal(reply.requestID, "returned-stream-id");
});

test("SSE comments, multiline data, CR-only records, and missing usage are supported without inventing counts", async () => {
  const first = JSON.stringify(chunk({ content: "text" })).replace(
    ',"choices"',
    ',\rdata: "choices"',
  );
  const stream =
    `: heartbeat\r\revent: message\rdata: ${first}\r\r` +
    event(chunk({}, "stop"), "\r") +
    event("[DONE]", "\r");
  const result = await readPlaygroundStream(
    response(stream, 3),
    input().signal,
  );
  assert.equal(result.content, "text");
  assert.equal(result.inputTokens, undefined);
  assert.equal(result.outputTokens, undefined);
});

test("length and content filter endings remain explicitly incomplete", async () => {
  for (const reason of ["length", "content_filter"]) {
    const result = await readPlaygroundStream(
      response(valid(reason)),
      input().signal,
    );
    assert.equal(result.completed, false);
    assert.equal(result.finishReason, reason);
  }
});

test("truncation, tools, media, foreign choice, identity changes and error payloads fail sanitized", async () => {
  const bad = [
    event(chunk({ content: "partial" })),
    event(chunk({ content: "partial" })) + event("[DONE]"),
    valid().replace("data: [DONE]\n\n", "data: [DONE]"),
    event(
      chunk({
        tool_calls: [
          { id: "secret-tool", function: { name: "private-secret" } },
        ],
      }),
    ),
    event(chunk({ audio: { data: "private-secret" } })),
    event(chunk({ content: ["private-secret"] })),
    event(chunk({ reasoning_content: "private-secret" })),
    event(chunk({ content: "partial" }, "tool_calls")) + event("[DONE]"),
    event(
      chunk({ content: "partial" }, null, {
        choices: [{ index: 1, delta: { content: "private-secret" } }],
      }),
    ),
    event(chunk({ content: "partial" })) +
      event(chunk({}, "stop", { id: "different" })),
    event(chunk({ content: "partial" })) +
      event({ error: { message: "private-secret" } }),
    event(chunk({ content: "partial" })) +
      "event: error\ndata: private-secret\n\n",
    "data: {private-secret}\n\n",
    event(chunk({ content: "partial" })) +
      event(chunk({}, null, { choices: [], usage: { prompt_tokens: 9 } })),
    valid()
      .replace('"prompt_tokens":0', '"prompt_tokens":-5')
      .replace('"completion_tokens":3', '"completion_tokens":1.2')
      .replace(
        "data: [DONE]",
        event(chunk({}, null, { choices: [], usage: { prompt_tokens: 7 } })) +
          "data: [DONE]",
      ),
  ];
  for (const text of bad)
    await assert.rejects(
      () => readPlaygroundStream(response(text, 7), input().signal),
      (error) =>
        error instanceof PlaygroundError &&
        !error.message.includes("private-secret"),
    );
});

test("stream byte, line, event, event-count and text budgets stop the reader", async () => {
  const hugeLine = "x".repeat(playgroundLimits.streamLineCharacters + 1);
  const eventBudget =
    Array.from({ length: 4 }, () => `data: ${" ".repeat(40000)}\n`).join("") +
    "\n";
  const textBudget = event(chunk({ content: "x".repeat(32000) })).repeat(3);
  const countBudget = event(chunk({ role: "assistant", content: "" })).repeat(
    playgroundLimits.streamEvents + 1,
  );
  for (const body of [
    hugeLine,
    eventBudget,
    textBudget,
    countBudget,
    new Uint8Array(playgroundLimits.responseBytes + 1),
  ]) {
    let cancelled = false;
    const stream = new ReadableStream({
      start(controller) {
        controller.enqueue(
          typeof body === "string" ? encoder.encode(body) : body,
        );
      },
      cancel() {
        cancelled = true;
      },
    });
    await assert.rejects(
      () =>
        readPlaygroundStream(
          new Response(stream, {
            headers: { "Content-Type": "text/event-stream" },
          }),
          input().signal,
        ),
      PlaygroundError,
    );
    assert.equal(cancelled, true);
  }
});

test("abort during a blocked read cancels the producer and cannot deliver a late result", async () => {
  const controller = new AbortController();
  let cancelled = false;
  let progress = 0;
  const stream = new ReadableStream({
    start() {},
    cancel() {
      cancelled = true;
    },
  });
  const pending = readPlaygroundStream(
    new Response(stream, { headers: { "Content-Type": "text/event-stream" } }),
    controller.signal,
    () => progress++,
  );
  controller.abort();
  await assert.rejects(pending, { name: "AbortError" });
  assert.equal(cancelled, true);
  assert.equal(progress, 0);
});

test("malformed UTF8 and a success JSON response are not misrepresented as text streaming", async () => {
  for (const value of [
    response(new Uint8Array([0xc3, 0x28])),
    Response.json({ error: { message: "private-secret" } }),
  ])
    await assert.rejects(
      () => readPlaygroundStream(value, input().signal),
      (error) =>
        error instanceof PlaygroundError &&
        !error.message.includes("private-secret"),
    );
});
