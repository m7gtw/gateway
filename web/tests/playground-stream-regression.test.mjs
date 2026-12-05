import { test } from "node:test";
import assert from "node:assert/strict";
import { readPlaygroundStream } from "../src/playgroundStream.ts";
import {
  sendPlaygroundChat,
  PlaygroundError,
} from "../src/playgroundClient.ts";

// Protocol cases: synthetic bytes only, no provider credentials/network.
const encoder = new TextEncoder();
const part = (delta, finish_reason = null, extra = {}) => ({
  id: "review-completion",
  object: "chat.completion.chunk",
  model: "review-model",
  choices: [{ index: 0, delta, finish_reason }],
  ...extra,
});
const event = (value) =>
  `data: ${typeof value === "string" ? value : JSON.stringify(value)}\r\n\r\n`;
const body = (...parts) => parts.map(event).join("");
const signal = () => new AbortController().signal;
function response(bytes, cuts = []) {
  const source = typeof bytes === "string" ? encoder.encode(bytes) : bytes;
  let offset = 0;
  const boundaries = [...cuts, source.length];
  return new Response(
    new ReadableStream({
      pull(controller) {
        while (boundaries.length && boundaries[0] <= offset) boundaries.shift();
        if (!boundaries.length) return controller.close();
        const end = boundaries.shift();
        controller.enqueue(source.slice(offset, end));
        offset = end;
      },
    }),
    { headers: { "Content-Type": "text/event-stream; charset=UTF-8" } },
  );
}
const valid = body(
  part({ content: "São Paulo 👩🏽‍💻 e café" }),
  part({}, "stop"),
  "[DONE]",
);

test("SSE: every possible byte split preserves Unicode and CRLF framing", async () => {
  const bytes = encoder.encode(valid);
  for (let cut = 1; cut < bytes.length; cut++) {
    const updates = [];
    const value = await readPlaygroundStream(
      response(bytes, [cut]),
      signal(),
      (text) => updates.push(text),
    );
    assert.equal(value.content, "São Paulo 👩🏽‍💻 e café", `split ${cut}`);
    assert.equal(value.completed, true);
    assert.equal(value.inputTokens, undefined);
    assert.equal(value.outputTokens, undefined);
    assert.deepEqual(updates, [value.content]);
  }
});

test("SSE: terminal ordering, single choice and stable identity reject false completion", async () => {
  const unsafe = [
    body(part({ content: "partial" }), "[DONE]"),
    body(part({ content: "partial" }), part({}, "stop")),
    body(
      part({ content: "partial" }),
      part({}, "stop"),
      part({ content: "must-not-save" }),
      "[DONE]",
    ),
    body(
      part({ content: "partial" }),
      part({}, "stop"),
      part({}, "stop"),
      "[DONE]",
    ),
    body(
      part({ content: "partial" }),
      part({}, "stop", { model: "changed" }),
      "[DONE]",
    ),
    body(
      part({ content: "partial" }, null, {
        choices: [
          { index: 0, delta: { content: "one" } },
          { index: 1, delta: { content: "two" } },
        ],
      }),
      part({}, "stop"),
      "[DONE]",
    ),
    body(
      part({ content: "partial" }, null, {
        error: { message: "PRIVATE_DIAGNOSTIC" },
      }),
      part({}, "stop"),
      "[DONE]",
    ),
    body(
      part({ content: "partial" }),
      part({}, "stop"),
      { ...part({}), choices: [], usage: { prompt_tokens: 1 } },
      { ...part({}), choices: [], usage: { prompt_tokens: 2 } },
      "[DONE]",
    ),
    body(
      part({ content: "text", refusal: "refusal" }),
      part({}, "stop"),
      "[DONE]",
    ),
    body(
      part({ content: "text" }),
      part({ refusal: "refusal" }),
      part({}, "stop"),
      "[DONE]",
    ),
  ];
  for (const payload of unsafe)
    await assert.rejects(
      () => readPlaygroundStream(response(payload), signal()),
      (error) =>
        error instanceof PlaygroundError &&
        !error.message.includes("PRIVATE_DIAGNOSTIC"),
    );
});

test("SSE: absent or invalid token reports stay unknown, reported zero is real", async () => {
  for (const [counts, expected] of [
    [{}, [undefined, undefined]],
    [{ prompt_tokens: null, completion_tokens: "7" }, [undefined, undefined]],
    [
      { prompt_tokens: -1, completion_tokens: Number.MAX_SAFE_INTEGER + 1 },
      [undefined, undefined],
    ],
    [{ prompt_tokens: 0, completion_tokens: 0 }, [0, 0]],
    [{ prompt_tokens: 1.2, completion_tokens: 7 }, [undefined, 7]],
  ]) {
    const value = await readPlaygroundStream(
      response(
        body(
          part({ content: "answer" }),
          part({}, "stop"),
          { ...part({}), choices: [], usage: counts },
          "[DONE]",
        ),
      ),
      signal(),
    );
    assert.deepEqual([value.inputTokens, value.outputTokens], expected);
  }
});

test("SSE: malformed trailing UTF8 and unterminated final frame never finalize", async () => {
  const incomplete = body(part({ content: "answer" }), part({}, "stop"));
  const bytes = encoder.encode(incomplete);
  const malformed = new Uint8Array(bytes.length + 1);
  malformed.set(bytes);
  malformed[bytes.length] = 0xc3;
  for (const payload of [
    malformed,
    incomplete + "data: [DONE]\r\n",
    incomplete + "data: [DONE]",
  ])
    await assert.rejects(
      () => readPlaygroundStream(response(payload), signal()),
      PlaygroundError,
    );
});

test("SSE: HTTP denial cancels diagnostics and never invokes progress or retries", async () => {
  let calls = 0,
    progress = 0,
    cancelled = 0;
  await assert.rejects(
    () =>
      sendPlaygroundChat(
        {
          key: "synthetic-review-key",
          model: "review",
          messages: [{ role: "user", content: "Synthetic question" }],
          maxTokens: 32,
          requestID: "synthetic-review",
          signal: signal(),
          stream: true,
          onProgress: () => progress++,
        },
        async (url, options) => {
          calls++;
          assert.equal(url, "/v1/chat/completions");
          assert.equal(options.credentials, "omit");
          assert.equal(options.redirect, "error");
          assert.equal(options.referrerPolicy, "no-referrer");
          assert.equal(options.cache, "no-store");
          return new Response(
            new ReadableStream({
              cancel() {
                cancelled++;
              },
            }),
            { status: 403, headers: { "Content-Type": "text/event-stream" } },
          );
        },
      ),
    (error) =>
      error instanceof PlaygroundError && /does not allow/.test(error.message),
  );
  assert.deepEqual(
    { calls, progress, cancelled },
    { calls: 1, progress: 0, cancelled: 1 },
  );
});

test("SSE: an aborted signal prevents even the first HTTP send", async () => {
  const controller = new AbortController();
  controller.abort();
  let calls = 0;
  await assert.rejects(
    () =>
      sendPlaygroundChat(
        {
          key: "synthetic-review-key",
          model: "review",
          messages: [{ role: "user", content: "Synthetic question" }],
          maxTokens: 32,
          requestID: "synthetic-review",
          signal: controller.signal,
          stream: true,
        },
        async () => {
          calls++;
          return response(valid);
        },
      ),
    { name: "AbortError" },
  );
  assert.equal(calls, 0);
});
