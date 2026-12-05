// Real loopback HTTP tests; no provider, database or owner credentials.
import { test } from "node:test";
import assert from "node:assert/strict";
import { createServer } from "node:http";
import { inspect } from "node:util";
import {
  PromptClient,
  PromptError,
  PromptProtocolError,
  PromptTransportError,
} from "../src/index.ts";

const TOKEN = "PRIVATE_SYNTHETIC_GATEWAY_KEY";
const DIGEST = "a".repeat(64);
const value = (rendered = false, revision = 1) => {
  const out = { id: "support", revision, content_hash: DIGEST, messages: [{ role: "user", content: "Hello {{input}}" }] };
  if (!rendered) Object.assign(out, { schema_profile: "flat_strings_v1", variables: { input: { required: true, min_length: 1, max_length: 8192 } } });
  return out;
};
const ok = (body) => [200, { "Content-Type": "application/json" }, body];

async function server(respond, fn) {
  const calls = [];
  const http = createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => {
      const call = { method: req.method, path: req.url, headers: req.headers, body: Buffer.concat(chunks).toString() };
      calls.push(call);
      const [status, headers, body] = respond(call);
      const raw = typeof body === "string" ? body : JSON.stringify(body);
      res.writeHead(status, headers);
      res.end(raw);
    });
  });
  await new Promise((r) => http.listen(0, "127.0.0.1", r));
  try {
    await fn("http://127.0.0.1:" + http.address().port, calls);
  } finally {
    await new Promise((r) => http.close(r));
  }
}

test("get, render and literal variables with request and trace IDs", async () => {
  await server(
    (call) => {
      if (call.path.endsWith("/render")) {
        const body = JSON.parse(call.body);
        const out = value(true);
        out.messages[0].content = body.variables.input;
        return ok(out);
      }
      return ok(value());
    },
    async (url, calls) => {
      const client = new PromptClient(url, TOKEN);
      const published = await client.get("support", { revision: 1 });
      const trace = "00-" + "a".repeat(32) + "-" + "b".repeat(16) + "-01";
      const rendered = await client.render("support", { input: "{{other}} λ" }, { revision: 1, requestId: "client-123", traceparent: trace });
      assert.equal(published.revision, 1);
      assert.equal(published.schemaProfile, "flat_strings_v1");
      assert.equal(published.variables.input.maxLength, 8192);
      assert.deepEqual(rendered.asMessages(), [{ role: "user", content: "{{other}} λ" }]);
      assert.equal(calls[0].path, "/v1/prompts/support?revision=1");
      assert.equal(calls[1].headers["x-request-id"], "client-123");
      assert.equal(calls[1].headers.traceparent, trace);
      assert.equal(calls[1].headers.authorization, "Bearer " + TOKEN);
      assert.throws(() => { rendered.messages[0].content = "x"; }, TypeError);
      assert.ok(!inspect(client).includes(TOKEN) && !String(client).includes(TOKEN));
    },
  );
});

test("typed publication is frozen and renderJson is explicit", async () => {
  const typed = { ...value(), schema_profile: "json_schema_v1", input_schema: { type: "object", properties: { count: { type: "integer" } }, required: ["count"], additionalProperties: false } };
  delete typed.variables;
  await server(
    (call) => (call.path.endsWith("/render") ? ok(value(true)) : ok(typed)),
    async (url, calls) => {
      const client = new PromptClient(url, TOKEN);
      const published = await client.get("support");
      assert.equal(published.schemaProfile, "json_schema_v1");
      assert.equal("variables" in published, false);
      assert.throws(() => { published.inputSchema.type = "array"; }, TypeError);
      await client.renderJson("support", { count: 3, nested: { list: [1, true, null] } });
      assert.equal(JSON.parse(calls.at(-1).body).variables.count, 3);
      assert.throws(() => client.renderJson("support", { count: 2 ** 60 }), TypeError);
      assert.throws(() => client.renderJson("support", { deep: [[[[[[1]]]]]] }), TypeError);
      assert.equal(calls.length, 2);
    },
  );
});

test("__proto__ names stay data and lengths count code points", async () => {
  const published = value();
  published.variables = JSON.parse('{"__proto__":{"required":true,"min_length":1,"max_length":2,"enum":["😀😀"]}}');
  await server(
    (call) => (call.path.endsWith("/render") ? ok(value(true)) : ok(published)),
    async (url, calls) => {
      const client = new PromptClient(url, TOKEN);
      const got = await client.get("support");
      assert.deepEqual(Object.keys(got.variables), ["__proto__"]);
      assert.equal(Object.getPrototypeOf(got.variables), Object.prototype);
      assert.equal(got.variables["__proto__"].enum[0], "😀😀");
      await client.render("support", { input: "😀".repeat(8192) });
      assert.equal(calls.length, 2);
    },
  );
});

test("constructor refuses unsafe origins, keys and budgets", () => {
  for (const url of ["ftp://x", "https://user:pw@x", "https://x/?q", "https://x/#f", "http://example.com", "relative", "https://x/ y"])
    assert.throws(() => new PromptClient(url, TOKEN), TypeError, url);
  assert.ok(new PromptClient("http://example.com", TOKEN, { allowInsecureHttp: true }));
  assert.ok(new PromptClient("http://localhost:1", TOKEN));
  assert.ok(new PromptClient("http://[::1]:1", TOKEN));
  for (const timeoutMs of [0, -1, Infinity, 300001]) assert.throws(() => new PromptClient("https://x", TOKEN, { timeoutMs }), RangeError);
  for (const maxResponseBytes of [0, 16 * 1024 * 1024 + 1, 1.5]) assert.throws(() => new PromptClient("https://x", TOKEN, { maxResponseBytes }), RangeError);
  for (const key of ["", "with space", "é"]) assert.throws(() => new PromptClient("https://x", key), TypeError);
});

test("bad inputs never send", async () => {
  await server(
    () => ok(value()),
    async (url, calls) => {
      const client = new PromptClient(url, TOKEN);
      await assert.rejects(client.get("../admin"), TypeError);
      await assert.rejects(client.get("support", { revision: 0 }), RangeError);
      await assert.rejects(client.get("support", { requestId: "bad id" }), TypeError);
      await assert.rejects(client.get("support", { traceparent: "00-" + "0".repeat(32) + "-" + "b".repeat(16) + "-01" }), TypeError);
      assert.throws(() => client.render("support", { "bad-name": "x" }), TypeError);
      assert.throws(() => client.render("support", { input: 3 }), TypeError);
      const big = Object.fromEntries(Array.from({ length: 40 }, (_, i) => ["v" + i, "a".repeat(8192)]));
      await assert.rejects(client.render("support", big), RangeError);
      assert.equal(calls.length, 0);
    },
  );
});

test("redirects are not followed and errors keep only safe fields", async () => {
  await server(
    (call) =>
      call.path.includes("redirect")
        ? [307, { Location: "http://127.0.0.1:1/PRIVATE" }, ""]
        : call.path.includes("known")
          ? [409, { "Content-Type": "application/json", "X-Request-Id": "request-123" }, { error: { code: "prompt_revision_conflict", message: "PRIVATE detail" } }]
          : [503, { "X-Request-Id": "has " + TOKEN }, "PRIVATE body " + TOKEN],
    async (url, calls) => {
      const client = new PromptClient(url, TOKEN);
      await assert.rejects(client.get("redirect"), (e) => e instanceof PromptError && e.status === 307 && !String(e).includes("PRIVATE"));
      assert.equal(calls.length, 1);
      await assert.rejects(client.get("known"), (e) => e instanceof PromptError && e.code === "prompt_revision_conflict" && e.requestId === "request-123" && !e.message.includes("PRIVATE"));
      await assert.rejects(client.get("other"), (e) => e instanceof PromptError && e.status === 503 && e.code === "gateway_error" && e.requestId === null && !inspect(e).includes(TOKEN));
    },
  );
});

test("response shape, revision, size and duplicates fail closed", async () => {
  const cases = [
    JSON.stringify({ ...value(), extra: 1 }),
    JSON.stringify({ ...value(), id: "other" }),
    JSON.stringify(value(false, 2)),
    JSON.stringify({ ...value(), content_hash: "x" }),
    '{"id":"support","id":"support","revision":1,"content_hash":"' + DIGEST + '","messages":[],"schema_profile":"flat_strings_v1","variables":{}}',
    JSON.stringify({ ...value(), messages: [{ role: "tool", content: "x" }] }),
    JSON.stringify({ ...value(), messages: [{ role: "user", content: "bad \u0007" }] }),
    JSON.stringify({ ...value(), schema_profile: "future_v9" }),
    "not json PRIVATE",
  ];
  for (const raw of cases)
    await server(
      () => [200, { "Content-Type": "application/json" }, raw],
      async (url) => {
        await assert.rejects(new PromptClient(url, TOKEN).get("support", { revision: 1 }), (e) => e instanceof PromptProtocolError && e.cause === undefined && !String(e).includes("PRIVATE"));
      },
    );
  await server(
    () => [200, { "Content-Type": "text/plain" }, value()],
    async (url) => {
      await assert.rejects(new PromptClient(url, TOKEN).get("support"), PromptProtocolError);
    },
  );
  await server(
    () => ok(value()),
    async (url) => {
      await assert.rejects(new PromptClient(url, TOKEN, { maxResponseBytes: 64 }).get("support"), PromptProtocolError);
    },
  );
});

test("fixed base prefix and sanitized transport errors", async () => {
  await server(
    () => ok(value()),
    async (url, calls) => {
      await new PromptClient(url + "/gateway/", TOKEN).get("support");
      assert.equal(calls[0].path, "/gateway/v1/prompts/support");
    },
  );
  await assert.rejects(new PromptClient("http://127.0.0.1:1/PRIVATE", TOKEN, { timeoutMs: 2000 }).get("support"), (e) => e instanceof PromptTransportError && e.cause === undefined && !String(e).includes("PRIVATE"));
});

// Prompt_labels: the label travels in the query or the body,
// and the answer must name the label it resolved.
test("get and render by label", async () => {
  await server(
    (call) => {
      if (call.path.endsWith("/render")) return ok({ ...value(true, 3), label: JSON.parse(call.body).label });
      return ok({ ...value(false, 3), label: "staging" });
    },
    async (url, calls) => {
      const client = new PromptClient(url, TOKEN);
      assert.equal((await client.get("support", { label: "staging" })).revision, 3);
      assert.equal((await client.render("support", { input: "x" }, { label: "production" })).revision, 3);
      assert.equal(calls[0].path, "/v1/prompts/support?label=staging");
      assert.deepEqual(JSON.parse(calls[1].body), { variables: { input: "x" }, label: "production" });
      await assert.rejects(client.get("support", { label: "canary" }), PromptProtocolError);
      await assert.rejects(client.get("support", { label: "Prod uction" }), TypeError);
    },
  );
  await server(
    () => ok(value()),
    async (url) => {
      await assert.rejects(new PromptClient(url, TOKEN).get("support", { label: "staging" }), PromptProtocolError);
    },
  );
});
