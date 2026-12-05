import { test } from "node:test";
import assert from "node:assert/strict";
import {
  PlaygroundError,
  playgroundLimits,
  sendPlaygroundChat,
} from "../src/playgroundClient.ts";
const input = () => ({
  key: "synthetic-gateway-key-only",
  model: "chat-default",
  messages: [{ role: "user", content: "short synthetic question" }],
  maxTokens: 32,
  requestID: "playground-test-one",
  signal: new AbortController().signal,
});
const answer = (extra = {}) => ({
  model: "reported-model",
  choices: [{ message: { role: "assistant", content: "synthetic answer" } }],
  ...extra,
});

test("playground uses only same-origin gateway with explicit key and no cookies/storage", async () => {
  let calls = 0;
  const reply = await sendPlaygroundChat(input(), async (url, options) => {
    calls++;
    assert.equal(url, "/v1/chat/completions");
    assert.equal(options.credentials, "omit");
    assert.equal(options.cache, "no-store");
    assert.equal(options.redirect, "error");
    assert.equal(
      options.headers.Authorization,
      "Bearer synthetic-gateway-key-only",
    );
    const body = JSON.parse(options.body);
    assert.deepEqual(body.messages, input().messages);
    assert.equal(body.model, "chat-default");
    assert.equal(body.stream, false);
    assert.equal(body.store, false);
    assert.equal(JSON.stringify(body).includes(input().key), false);
    return Response.json(
      answer({ usage: { prompt_tokens: 0, completion_tokens: 3 } }),
      {
        headers: {
          "X-Request-Id": "returned-id",
          traceparent:
            "00-11111111111111111111111111111111-2222222222222222-01",
        },
      },
    );
  });
  assert.equal(calls, 1);
  assert.equal(reply.content, "synthetic answer");
  assert.equal(reply.inputTokens, 0);
  assert.equal(reply.outputTokens, 3);
  assert.equal(reply.requestID, "returned-id");
  assert.equal(reply.traceID, "11111111111111111111111111111111");
});
test("malformed requests and message limits do not initiate inference", async () => {
  let calls = 0;
  const fetcher = async () => {
    calls++;
    return Response.json(answer());
  };
  for (const change of [
    { key: "short" },
    { key: "synthetic-key\r\nInjected: 1" },
    { model: " " },
    { maxTokens: 0 },
    { maxTokens: 513 },
    { maxTokens: 16.5 },
    { messages: [] },
    { messages: [{ role: "user", content: " " }] },
    {
      messages: [
        {
          role: "user",
          content: "x".repeat(playgroundLimits.promptCharacters + 1),
        },
      ],
    },
    {
      messages: Array.from({ length: 21 }, () => ({
        role: "user",
        content: "test",
      })),
    },
  ])
    await assert.rejects(
      () => sendPlaygroundChat({ ...input(), ...change }, fetcher),
      PlaygroundError,
    );
  assert.equal(calls, 0);
});
test("error payload and headers never become displayed diagnostics", async () => {
  for (const status of [400, 401, 403, 404, 429, 500, 503]) {
    const response = Response.json(
      { error: { message: "provider-secret-must-not-show" } },
      { status, headers: { "X-Secret": "hidden-diagnostic-header" } },
    );
    await assert.rejects(
      () => sendPlaygroundChat(input(), async () => response),
      (error) =>
        error instanceof PlaygroundError &&
        !error.message.includes("provider-secret") &&
        !error.message.includes("hidden-diagnostic"),
    );
    assert.equal(response.bodyUsed, true);
  }
});
test("missing, negative or unsafe usage does not become a zero measurement", async () => {
  for (const usage of [
    undefined,
    { prompt_tokens: -1, completion_tokens: 0.5 },
    { prompt_tokens: Number.MAX_SAFE_INTEGER + 1 },
  ]) {
    const result = await sendPlaygroundChat(input(), async () =>
      Response.json(answer({ usage })),
    );
    assert.equal(result.inputTokens, undefined);
    assert.equal(result.outputTokens, undefined);
  }
});
test("oversized and malformed responses are bounded and rejected", async () => {
  let cancelled = false;
  const oversized = new Response(
    new ReadableStream({
      start(controller) {
        controller.enqueue(new Uint8Array(playgroundLimits.responseBytes + 1));
      },
      cancel() {
        cancelled = true;
      },
    }),
    { headers: { "Content-Type": "application/json" } },
  );
  await assert.rejects(
    () => sendPlaygroundChat(input(), async () => oversized),
    /display limit/,
  );
  assert.equal(cancelled, true);
  for (const response of [
    new Response("private invalid JSON", {
      headers: { "Content-Type": "application/json" },
    }),
    Response.json(null),
    Response.json({ choices: [] }),
    new Response("<script>private</script>", {
      headers: { "Content-Type": "text/html" },
    }),
  ])
    await assert.rejects(
      () => sendPlaygroundChat(input(), async () => response),
      (error) =>
        error instanceof PlaygroundError && !error.message.includes("private"),
    );
});
test("abort is passed to fetch and no second request is attempted", async () => {
  const controller = new AbortController();
  controller.abort();
  let calls = 0;
  await assert.rejects(
    () =>
      sendPlaygroundChat(
        { ...input(), signal: controller.signal },
        async (_url, options) => {
          calls++;
          assert.equal(options.signal, controller.signal);
          throw new DOMException("cancelled", "AbortError");
        },
      ),
    { name: "AbortError" },
  );
  assert.equal(calls, 0);
});

test("image turns become content parts and are bounded", async () => {
  const { wireMessages, imageBytes, playgroundImageMaxBytes } = await import(
    "../src/playgroundClient.ts"
  );
  const uri = "data:image/png;base64,iVBORw0KGgo=";
  assert.deepEqual(
    wireMessages([{ role: "user", content: "hi", image: uri }]),
    [
      {
        role: "user",
        content: [
          { type: "text", text: "hi" },
          { type: "image_url", image_url: { url: uri } },
        ],
      },
    ],
  );
  assert.deepEqual(wireMessages([{ role: "user", content: "hi" }]), [
    { role: "user", content: "hi" },
  ]);
  assert.ok(
    imageBytes("data:image/png;base64," + "A".repeat(4 * 200000)) >
      playgroundImageMaxBytes,
  );
});
test("system prompt and temperature are optional, validated and sent only when set", async () => {
  const bodies = [];
  const fetcher = async (_url, options) => {
    bodies.push(JSON.parse(options.body));
    return Response.json(answer());
  };
  await sendPlaygroundChat(input(), fetcher);
  assert.equal("temperature" in bodies[0], false);
  assert.equal(bodies[0].messages[0].role, "user");
  await sendPlaygroundChat(
    { ...input(), system: "  Be brief.  ", temperature: 0 },
    fetcher,
  );
  assert.equal(bodies[1].temperature, 0);
  assert.deepEqual(bodies[1].messages[0], {
    role: "system",
    content: "Be brief.",
  });
  // Whitespace does not become an empty system message.
  await sendPlaygroundChat(
    { ...input(), system: "   ", temperature: null },
    fetcher,
  );
  assert.equal(bodies[2].messages[0].role, "user");
  assert.equal("temperature" in bodies[2], false);
  for (const temperature of [-0.1, 2.1, Number.NaN, Infinity])
    await assert.rejects(
      sendPlaygroundChat({ ...input(), temperature }, fetcher),
      PlaygroundError,
    );
  await assert.rejects(
    sendPlaygroundChat(
      { ...input(), system: "x".repeat(playgroundLimits.promptCharacters + 1) },
      fetcher,
    ),
    PlaygroundError,
  );
  assert.equal(bodies.length, 3);
});
