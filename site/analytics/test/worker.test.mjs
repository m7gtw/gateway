// Worker tests: unit cases through fetch() with a stub upstream, and a
// loopback integration where the Worker runs behind a Node HTTP server and
// talks to a fake Umami over real HTTP. No network beyond 127.0.0.1.
import assert from "node:assert/strict";
import { createServer } from "node:http";
import { once } from "node:events";
import test from "node:test";
import worker from "../worker/m7gtw-analytics.mjs";

const SITE = "90b9000e-b1c2-4822-ad49-e57f5a13f3d3";
const OTHER = "11111111-2222-4333-8444-555555555555";
const ENV = { WEBSITE_IDS: SITE, UPSTREAM_ORIGIN: "https://collect.example.test" };
const ORIGIN = "https://m7gtw.com";

function stub(handler) {
  const calls = [];
  const fn = async (url, init) => {
    const call = { url: String(url), init, headers: new Headers(init?.headers || {}), body: init?.body };
    calls.push(call);
    return handler ? handler(call) : new Response('{"ok":true}', { status: 200, headers: { "content-type": "application/json" } });
  };
  fn.calls = calls;
  return fn;
}

function event(payload, extra = {}) {
  return { type: "event", payload: { website: SITE, url: "/", hostname: "m7gtw.com", ...payload }, ...extra };
}

function post(body, headers = {}) {
  const text = typeof body === "string" ? body : JSON.stringify(body);
  return new Request(ORIGIN + "/_m7/api/event", {
    method: "POST",
    headers: { "content-type": "application/json", ...headers },
    body: text,
  });
}

test("paths outside the prefix and unknown paths under it are 404", async () => {
  const up = stub();
  for (const p of ["/", "/_m7", "/_m7/", "/_m7/script.js", "/_m7/api/send", "/_m7/api/event/x", "/_m7x/s.js"]) {
    const res = await worker.fetch(new Request(ORIGIN + p), ENV, {}, up);
    assert.equal(res.status, 404, p);
  }
  assert.equal(up.calls.length, 0);
});

test("the tracker is served from the upstream with long cache and nosniff", async () => {
  const up = stub(() => new Response("/*tracker*/", { status: 200 }));
  const res = await worker.fetch(new Request(ORIGIN + "/_m7/s.js"), ENV, {}, up);
  assert.equal(res.status, 200);
  assert.equal(await res.text(), "/*tracker*/");
  assert.equal(up.calls[0].url, "https://collect.example.test/tracker.js");
  assert.match(res.headers.get("content-type"), /^application\/javascript/);
  assert.match(res.headers.get("cache-control"), /max-age=3600/);
  assert.equal(res.headers.get("x-content-type-options"), "nosniff");
});

test("the tracker answers 503 when the upstream is down and no copy is cached", async () => {
  const up = stub(() => {
    throw new TypeError("connect refused");
  });
  const res = await worker.fetch(new Request(ORIGIN + "/_m7/s.js"), ENV, {}, up);
  assert.equal(res.status, 503);
  const bad = stub(() => new Response("bad gateway", { status: 502 }));
  assert.equal((await worker.fetch(new Request(ORIGIN + "/_m7/s.js"), ENV, {}, bad)).status, 503);
});

test("server-side collection fields are stripped before the upstream", async () => {
  const up = stub();
  const body = event({ ip: "203.0.113.9", userAgent: "x", timestamp: 1, browser: "b", os: "o", device: "d", name: "cta_click", data: { cta: "hero" } });
  const res = await worker.fetch(post(body), ENV, {}, up);
  assert.equal(res.status, 200);
  const sent = JSON.parse(up.calls[0].body);
  for (const f of ["ip", "userAgent", "timestamp", "browser", "os", "device"]) assert.equal(f in sent.payload, false, f);
  assert.equal(sent.payload.name, "cta_click");
  assert.deepEqual(sent.payload.data, { cta: "hero" });
  assert.equal(up.calls[0].url, "https://collect.example.test/api/event");
});

test("only the needed headers are forwarded and x-real-ip comes from the edge", async () => {
  const up = stub();
  await worker.fetch(
    post(event({}), {
      "cf-connecting-ip": "198.51.100.7",
      "x-real-ip": "10.0.0.1",
      "x-forwarded-for": "10.0.0.2",
      cookie: "a=b",
      origin: "https://m7gtw.com",
      "cf-ipcountry": "XX",
      "user-agent": "Mozilla/5.0 test",
      "x-umami-cache": "tok",
    }),
    ENV,
    {},
    up,
  );
  const h = up.calls[0].headers;
  assert.equal(h.get("x-real-ip"), "198.51.100.7");
  assert.equal(h.get("user-agent"), "Mozilla/5.0 test");
  assert.equal(h.get("x-umami-cache"), "tok");
  for (const n of ["cookie", "origin", "x-forwarded-for", "cf-ipcountry", "cf-connecting-ip"]) assert.equal(h.get(n), null, n);
});

test("without an edge address no x-real-ip is invented", async () => {
  const up = stub();
  await worker.fetch(post(event({}), { "x-real-ip": "10.0.0.1" }), ENV, {}, up);
  assert.equal(up.calls[0].headers.get("x-real-ip"), null);
});

test("other websites, links, pixels and unknown types are refused", async () => {
  const up = stub();
  const bad = [
    event({ website: OTHER }),
    { type: "event", payload: { link: SITE } },
    event({ pixel: SITE }),
    event({}, { type: "unknown" }),
    { type: "event" },
    { type: "event", payload: [] },
    [],
    "null",
    { type: "event", payload: { url: "/" } },
  ];
  for (const b of bad) {
    const res = await worker.fetch(post(b), ENV, {}, up);
    assert.equal(res.status, 400, JSON.stringify(b));
  }
  assert.equal(up.calls.length, 0);
});

test("identify and performance bodies pass; website IDs compare case-insensitively", async () => {
  const up = stub();
  assert.equal((await worker.fetch(post({ type: "identify", payload: { website: SITE, data: { contact_ref: "c_x" } } }), ENV, {}, up)).status, 200);
  assert.equal((await worker.fetch(post({ type: "performance", payload: { website: SITE.toUpperCase(), lcp: 1 } }), ENV, {}, up)).status, 200);
  assert.equal(up.calls.length, 2);
});

test("a web_vitals event passes with its data intact", async () => {
  const up = stub();
  const data = { page_type: "docs", device_class: "mobile", connection: "4g", lcp: 1300, inp: 225, cls: 0.03, fcp: 600, ttfb: 300 };
  const res = await worker.fetch(post({ type: "event", payload: { website: SITE, url: "/docs/", name: "web_vitals", data } }), ENV, {}, up);
  assert.equal(res.status, 200);
  assert.deepEqual(JSON.parse(up.calls[0].init.body).payload.data, data);
});

test("size, encoding and method limits", async () => {
  const up = stub();
  const big = JSON.stringify(event({ data: { pad: "x".repeat(17 * 1024) } }));
  assert.equal((await worker.fetch(post(big), ENV, {}, up)).status, 413);
  // A body larger than the cap without a usable content-length is cut while streaming.
  const stream = new ReadableStream({
    start(c) {
      for (let i = 0; i < 20; i++) c.enqueue(new TextEncoder().encode("x".repeat(1024)));
      c.close();
    },
  });
  const chunked = new Request(ORIGIN + "/_m7/api/event", { method: "POST", headers: { "content-type": "application/json" }, body: stream, duplex: "half" });
  assert.equal((await worker.fetch(chunked, ENV, {}, up)).status, 413);
  assert.equal((await worker.fetch(post("{not json"), ENV, {}, up)).status, 400);
  assert.equal((await worker.fetch(post(event({}), { "content-type": "application/x-www-form-urlencoded" }), ENV, {}, up)).status, 415);
  const invalidUtf8 = new Request(ORIGIN + "/_m7/api/event", { method: "POST", headers: { "content-type": "application/json" }, body: new Uint8Array([0xff, 0xfe]) });
  assert.equal((await worker.fetch(invalidUtf8, ENV, {}, up)).status, 400);
  assert.equal((await worker.fetch(new Request(ORIGIN + "/_m7/api/event"), ENV, {}, up)).status, 405);
  assert.equal((await worker.fetch(new Request(ORIGIN + "/_m7/s.js", { method: "POST", body: "x" }), ENV, {}, up)).status, 405);
  assert.equal((await worker.fetch(new Request(ORIGIN + "/_m7/api/heartbeat", { method: "DELETE" }), ENV, {}, up)).status, 405);
  assert.equal(up.calls.length, 0);
});

test("text/plain bodies and foreign origins are refused; the site origin passes", async () => {
  const up = stub();
  assert.equal((await worker.fetch(post(event({}), { "content-type": "text/plain" }), ENV, {}, up)).status, 415);
  assert.equal((await worker.fetch(post(event({}), { origin: "https://evil.test" }), ENV, {}, up)).status, 403);
  assert.equal((await worker.fetch(post(event({}), { origin: "https://m7gtw.com" }), ENV, {}, up)).status, 200);
  assert.equal((await worker.fetch(post(event({}), { origin: "https://preview.test" }), { ...ENV, ALLOWED_ORIGINS: "https://m7gtw.com, https://preview.test" }, {}, up)).status, 200);
  assert.equal(up.calls.length, 2);
});

test("the tracker falls back to the edge cache copy when the upstream is down", async () => {
  const store = new Map();
  globalThis.caches = {
    default: {
      put: async (req, res) => store.set(req.url, await res.arrayBuffer()),
      match: async (req) => (store.has(req.url) ? new Response(store.get(req.url)) : undefined),
    },
  };
  try {
    const waits = [];
    const ctx = { waitUntil: (p) => waits.push(p) };
    const ok = stub(() => new Response("/*v1*/", { status: 200 }));
    assert.equal((await worker.fetch(new Request(ORIGIN + "/_m7/s.js"), ENV, ctx, ok)).status, 200);
    await Promise.all(waits);
    const down = stub(() => {
      throw new TypeError("down");
    });
    const res = await worker.fetch(new Request(ORIGIN + "/_m7/s.js"), ENV, ctx, down);
    assert.equal(res.status, 200);
    assert.equal(await res.text(), "/*v1*/");
    assert.equal(res.headers.get("x-m7-stale"), "1");
  } finally {
    delete globalThis.caches;
  }
});

test("collection is closed when no website ID is configured", async () => {
  const up = stub();
  for (const env of [{}, { WEBSITE_IDS: "not-a-uuid" }]) {
    assert.equal((await worker.fetch(post(event({})), env, {}, up)).status, 503);
  }
  assert.equal(up.calls.length, 0);
});

test("upstream failures are 503 and never echo internals", async () => {
  const up = stub(() => {
    throw new Error("secret internal detail");
  });
  const res = await worker.fetch(post(event({})), ENV, {}, up);
  assert.equal(res.status, 503);
  assert.equal(await res.text(), "");
  const hb = await worker.fetch(new Request(ORIGIN + "/_m7/api/heartbeat"), ENV, {}, up);
  assert.equal(hb.status, 503);
});

test("the heartbeat is passed through without caching", async () => {
  const up = stub();
  const res = await worker.fetch(new Request(ORIGIN + "/_m7/api/heartbeat"), ENV, {}, up);
  assert.equal(res.status, 200);
  assert.equal(await res.text(), '{"ok":true}');
  assert.equal(res.headers.get("cache-control"), "no-store");
  assert.equal(up.calls[0].url, "https://collect.example.test/api/heartbeat");
});

// --- Loopback integration -------------------------------------------------

async function listen(handler) {
  const server = createServer(handler);
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  return { server, origin: `http://127.0.0.1:${server.address().port}` };
}

async function readBody(req) {
  const chunks = [];
  for await (const c of req) chunks.push(c);
  return Buffer.concat(chunks).toString("utf8");
}

test("integration: Worker behind HTTP, fake Umami over HTTP", async (t) => {
  const received = [];
  let hang = false;
  const umami = await listen(async (req, res) => {
    if (hang) return; // never answers: the Worker must time out
    if (req.url === "/tracker.js") {
      res.writeHead(200, { "content-type": "application/javascript" });
      return res.end("window.__tracker=1");
    }
    if (req.url === "/api/heartbeat") {
      res.writeHead(200, { "content-type": "application/json" });
      return res.end('{"ok":true}');
    }
    if (req.url === "/api/event" && req.method === "POST") {
      received.push({ headers: req.headers, body: JSON.parse(await readBody(req)) });
      res.writeHead(200, { "content-type": "application/json" });
      return res.end('{"cache":"c","sessionId":"s","visitId":"v"}');
    }
    res.writeHead(404);
    res.end();
  });
  const env = { WEBSITE_IDS: SITE, UPSTREAM_ORIGIN: umami.origin, UPSTREAM_TIMEOUT_MS: "300" };
  const edge = await listen(async (req, res) => {
    const body = req.method === "GET" || req.method === "HEAD" ? undefined : await readBody(req);
    const headers = new Headers();
    for (const [k, v] of Object.entries(req.headers)) if (typeof v === "string") headers.set(k, v);
    headers.set("cf-connecting-ip", "198.51.100.20");
    const out = await worker.fetch(new Request(ORIGIN + req.url, { method: req.method, headers, body }), env, {});
    res.writeHead(out.status, Object.fromEntries(out.headers));
    res.end(Buffer.from(await out.arrayBuffer()));
  });
  t.after(() => {
    umami.server.closeAllConnections();
    edge.server.closeAllConnections();
    umami.server.close();
    edge.server.close();
  });

  const script = await fetch(edge.origin + "/_m7/s.js");
  assert.equal(script.status, 200);
  assert.equal(await script.text(), "window.__tracker=1");

  const sent = await fetch(edge.origin + "/_m7/api/event", {
    method: "POST",
    headers: { "content-type": "application/json", "x-real-ip": "10.9.9.9" },
    body: JSON.stringify(event({ name: "docs_search", data: { term_length: 4 }, ip: "1.2.3.4" })),
  });
  assert.equal(sent.status, 200);
  assert.deepEqual(await sent.json(), { cache: "c", sessionId: "s", visitId: "v" });
  assert.equal(received.length, 1);
  assert.equal(received[0].headers["x-real-ip"], "198.51.100.20");
  assert.equal("ip" in received[0].body.payload, false);

  const refused = await fetch(edge.origin + "/_m7/api/event", {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(event({ website: OTHER })),
  });
  assert.equal(refused.status, 400);
  assert.equal(received.length, 1);

  assert.equal((await fetch(edge.origin + "/_m7/api/heartbeat")).status, 200);

  hang = true;
  const started = Date.now();
  const down = await fetch(edge.origin + "/_m7/api/event", {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(event({})),
  });
  assert.equal(down.status, 503);
  assert.ok(Date.now() - started < 3000, "the Worker gives up on a hung upstream");
  assert.equal((await fetch(edge.origin + "/_m7/s.js")).status, 503);
});
