import { test } from "node:test";
import assert from "node:assert/strict";
import { resolvePlaygroundCost } from "../src/playgroundCost.ts";
import { readPlaygroundStream } from "../src/playgroundStream.ts";

const base = {
  features: { usage_valuation: true, usage_analytics: true },
  canReadValuation: true,
  canReadRequests: true,
  requestID: "req-1",
  operation: "chat",
  model: "m",
  startedAt: Date.now(),
  streamed: true,
  delays: [0, 0],
};

test("in-band cost is known without a lookup", async () => {
  let fetched = 0;
  const r = await resolvePlaygroundCost({
    ...base,
    inBand: "0.5",
    signal: new AbortController().signal,
    fetcher: async () => {
      fetched++;
      return new Response("{}");
    },
  });
  assert.deepEqual(r, { state: "known", amountUSD: "0.5", source: "stream" });
  assert.equal(fetched, 0);
});

test("the direct lookup retries a missing record and reads one URL", async () => {
  const urls = [];
  const r = await resolvePlaygroundCost({
    ...base,
    signal: new AbortController().signal,
    fetcher: async (url) => {
      urls.push(url);
      return urls.length === 1
        ? new Response("", { status: 404 })
        : new Response(
            JSON.stringify({
              valuation: { state: "known", amount_usd: "0.0100" },
            }),
          );
    },
  });
  assert.deepEqual(r, {
    state: "known",
    amountUSD: "0.01",
    source: "valuation",
  });
  assert.deepEqual(urls, [
    "/api/v1/admin/requests/req-1",
    "/api/v1/admin/requests/req-1",
  ]);
});

test("the gateway estimate keeps its amount and basis", async () => {
  const result = await resolvePlaygroundCost({
    ...base,
    header: "0.00039",
    costState: "estimated",
    signal: new AbortController().signal,
    fetcher: async (url) => {
      assert.equal(url, "/api/v1/admin/requests/req-1");
      return Response.json({
        valuation: {
          state: "estimated",
          amount_usd: "0.0003900",
          basis: ["tokenizer_count"],
        },
      });
    },
  });
  assert.deepEqual(result, {
    state: "known",
    amountUSD: "0.00039",
    source: "header",
    estimated: true,
    basis: "tokenizer_count",
  });
});

test("details add the record's lines to a header amount; no logs:read falls back", async () => {
  const lines = [
    {
      attempt: 1,
      provider: "a",
      model: "m",
      outcome: "provider_error",
      status: 503,
      final: false,
      state: "known",
      amount_usd: "0",
    },
    {
      attempt: 2,
      provider: "a",
      model: "m",
      outcome: "answered",
      final: true,
      state: "unknown",
      reason: "price_unavailable",
    },
  ];
  const r = await resolvePlaygroundCost({
    ...base,
    header: "0.2",
    details: true,
    signal: new AbortController().signal,
    fetcher: async () =>
      new Response(
        JSON.stringify({
          valuation: { state: "known", amount_usd: "0.2", charge_lines: lines },
        }),
      ),
  });
  assert.equal(r.source, "header");
  assert.equal(r.lines.length, 2);
  assert.equal(r.lines[1].reason, "price_unavailable");
  assert.equal(r.lines[0].amountUSD, "0");
  let url = "";
  await resolvePlaygroundCost({
    ...base,
    canReadRequests: false,
    signal: new AbortController().signal,
    fetcher: async (u) => {
      url = u;
      return new Response(JSON.stringify({ items: [] }));
    },
  });
  assert.match(url, /^\/api\/v1\/admin\/valuation\?/);
});

test("the chat stream reader keeps the in-band cost of the usage chunk", async () => {
  const chunk = (o) =>
    `data: ${JSON.stringify({ id: "s", object: "chat.completion.chunk", model: "m", ...o })}\n\n`;
  const body =
    chunk({
      choices: [{ index: 0, delta: { content: "hi" }, finish_reason: "stop" }],
    }) +
    chunk({
      choices: [],
      usage: { prompt_tokens: 1, completion_tokens: 1 },
      gateway_cost_usd: "0.003",
    }) +
    "data: [DONE]\n\n";
  const r = await readPlaygroundStream(
    new Response(body, { headers: { "Content-Type": "text/event-stream" } }),
    new AbortController().signal,
  );
  assert.equal(r.costInBand, "0.003");
  const bad = body.replace('"0.003"', '"1e3"');
  const r2 = await readPlaygroundStream(
    new Response(bad, { headers: { "Content-Type": "text/event-stream" } }),
    new AbortController().signal,
  );
  assert.equal(r2.costInBand, undefined);
});
