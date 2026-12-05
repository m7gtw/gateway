// Real loopback HTTP tests of the observability helpers.
import { test } from "node:test";
import assert from "node:assert/strict";
import { createServer } from "node:http";
import { inspect } from "node:util";
import { ObservabilityClient, GatewayError } from "../src/index.ts";

const TOKEN = "PRIVATE_SYNTHETIC_GATEWAY_KEY";
const TRACE = "4bf92f3577b34da6a3ce929d0e0e4736";

async function server(respond, fn) {
  const calls = [];
  const http = createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => {
      const call = { method: req.method, path: req.url, headers: req.headers, body: Buffer.concat(chunks) };
      calls.push(call);
      const [status, body] = respond(call);
      res.writeHead(status, { "Content-Type": "application/json" });
      res.end(JSON.stringify(body));
    });
  });
  await new Promise((r) => http.listen(0, "127.0.0.1", r));
  try {
    await fn("http://127.0.0.1:" + http.address().port, calls);
  } finally {
    await new Promise((r) => http.close(r));
  }
}

test("ingest, read, page and errors", async () => {
  await server((call) => {
    if (call.path.startsWith("/v1/traces?")) return [200, { data: [{ span_id: call.path.includes("cursor=c1") ? "s2" : "s1" }], has_more: !call.path.includes("cursor=c1"), next_cursor: "c1" }];
    if (call.path.startsWith("/v1/traces/")) return [200, { trace_id: TRACE, spans: [] }];
    if (call.path.startsWith("/v1/evaluators/")) return [403, { error: { code: "scope_forbidden", message: TOKEN } }];
    return [200, {}];
  }, async (base, calls) => {
    const c = new ObservabilityClient(base, TOKEN);
    await c.ingestSpans(new Uint8Array([0x0a, 0x00]));
    assert.equal(calls[0].headers["content-type"], "application/x-protobuf");
    await c.ingestSpans({ resourceSpans: [] });
    assert.equal(calls[1].headers["content-type"], "application/json");
    assert.equal((await c.getTrace(TRACE, ["core", "evaluations"])).trace_id, TRACE);
    assert.match(calls[2].path, /fields=core%2Cevaluations/);
    const spans = [];
    for await (const s of c.iterSpans({ q: "span.kind:app", limit: 1 })) spans.push(s.span_id);
    assert.deepEqual(spans, ["s1", "s2"]);
    await assert.rejects(c.getEvaluator("x"), (e) => e instanceof GatewayError && e.status === 403 && e.code === "scope_forbidden" && !String(e).includes(TOKEN));
    assert.throws(() => c.getTrace("nope"), TypeError);
    assert.ok(!inspect(c).includes(TOKEN));
  });
});

test("scores and evaluators", async () => {
  await server(() => [201, { ok: true }], async (base, calls) => {
    const c = new ObservabilityClient(base, TOKEN);
    await c.submitScore("helpfulness", { value: true, traceId: TRACE, spanId: "00f067aa0ba902b7" });
    assert.deepEqual(JSON.parse(calls[0].body), { name: "helpfulness", source: "api", value: 1, data_type: "boolean", trace_id: TRACE, span_id: "00f067aa0ba902b7" });
    await c.submitScore("judge", { value: 0.5, runItem: "run_1/i1" });
    assert.deepEqual(JSON.parse(calls[1].body).target, { type: "run_item", id: "run_1/i1" });
    await c.putEvaluator("has order", { rule: { type: "contains", value: "x" } });
    assert.equal(calls[2].method, "PUT");
    assert.equal(calls[2].path, "/v1/evaluators/has%20order");
    await c.publishEvaluator("has order", 2);
    assert.deepEqual(JSON.parse(calls[3].body), { version: 2 });
  });
});
