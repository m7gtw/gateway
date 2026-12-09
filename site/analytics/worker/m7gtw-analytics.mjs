// m7gtw first-party analytics path.
//
// Runs on the route `m7gtw.com/_m7/*` and serves, from the site's own origin:
//
//   GET  /_m7/s.js           the Umami tracker (upstream /tracker.js)
//   POST /_m7/api/event      the collection API (upstream /api/event)
//   GET  /_m7/api/heartbeat  the uptime probe (upstream /api/heartbeat)
//
// Everything else under the prefix is 404 (the zone's custom rule refuses
// most of it at the edge first, on the raw and the normalized path). The upstream is
// the operator's self-hosted Umami behind a Cloudflare tunnel
// (`collect.m7gtw.com`, same zone). The Worker exists so the page loads
// analytics from its own origin: content blockers that match an analytics
// host do not drop it, and the page CSP needs nothing beyond 'self'.
//
// Why each rule is here:
// - Umami 3.4.0 takes `ip`, `userAgent`, `timestamp`, `browser`, `os` and
//   `device` from the event body in place of the request's own. They are
//   server-side collection fields; a visitor could forge location, device and
//   dates with them, so they are removed before the upstream.
// - Only the configured website IDs are accepted, so nobody can use this
//   origin as a free collector for another Umami website.
// - A subrequest to the same zone fills CF-Connecting-IP from `x-real-ip`.
//   The Worker sets it from the CF-Connecting-IP the edge recorded for the
//   visitor, which the client cannot choose. Umami uses the address only for
//   the country lookup and the session hash and never stores it.
// - Only the headers Umami needs are forwarded: no cookies, no Origin, no
//   client-supplied location headers.
// - When the analytics host is down the event is lost (the tracker ignores the
//   error) and the tracker is served from the edge cache when a copy exists.
//   The page never waits on any of this: the tracker loads async.

const DEFAULTS = {
  prefix: "/_m7",
  upstream: "https://collect.m7gtw.com",
  timeoutMs: 4000,
  origins: "https://m7gtw.com",
};
const STRIPPED_FIELDS = ["ip", "userAgent", "timestamp", "browser", "os", "device"];
const EVENT_TYPES = new Set(["event", "identify", "performance"]);
const MAX_BODY_BYTES = 16 * 1024;
const FORWARDED_HEADERS = ["content-type", "user-agent", "accept-language", "x-umami-cache"];
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
const SCRIPT_CACHE_SECONDS = 3600;
const SCRIPT_STALE_SECONDS = 7 * 24 * 3600;

const BASE_HEADERS = {
  "x-content-type-options": "nosniff",
  "referrer-policy": "strict-origin-when-cross-origin",
  "content-security-policy": "default-src 'none'; frame-ancestors 'none'",
  "cross-origin-resource-policy": "same-origin",
};

const NULL_BODY = new Set([101, 204, 205, 304]);

function respond(status, body, headers) {
  return new Response(NULL_BODY.has(status) ? null : body, {
    status,
    headers: { ...BASE_HEADERS, "cache-control": "no-store", ...(headers || {}) },
  });
}

/** Reads the settings from the Worker's environment, with safe defaults. */
function settings(env) {
  const e = env || {};
  const ids = String(e.WEBSITE_IDS || "")
    .split(",")
    .map((s) => s.trim().toLowerCase())
    .filter((s) => UUID.test(s));
  const prefix = String(e.PATH_PREFIX || DEFAULTS.prefix).replace(/\/+$/, "");
  const upstream = String(e.UPSTREAM_ORIGIN || DEFAULTS.upstream).replace(/\/+$/, "");
  const timeoutMs = Number(e.UPSTREAM_TIMEOUT_MS) > 0 ? Number(e.UPSTREAM_TIMEOUT_MS) : DEFAULTS.timeoutMs;
  // Browsers send Origin on every POST; a request without one is not from a
  // page and is bounded by the edge rate limit like any other.
  const origins = new Set(
    String(e.ALLOWED_ORIGINS || DEFAULTS.origins)
      .split(",")
      .map((o) => o.trim())
      .filter(Boolean),
  );
  return { ids: new Set(ids), prefix, upstream, timeoutMs, origins };
}

async function readLimited(request, limit) {
  if (!request.body) return "";
  const reader = request.body.getReader();
  const chunks = [];
  let size = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.byteLength;
    if (size > limit) {
      await reader.cancel();
      return null;
    }
    chunks.push(value);
  }
  const all = new Uint8Array(size);
  let at = 0;
  for (const c of chunks) {
    all.set(c, at);
    at += c.byteLength;
  }
  return new TextDecoder("utf-8", { fatal: true }).decode(all);
}

/**
 * Validates and cleans one collection body. Returns the body to forward or
 * null when it must be refused.
 */
function cleanEvent(body, ids) {
  if (!body || typeof body !== "object" || Array.isArray(body)) return null;
  if (!EVENT_TYPES.has(body.type)) return null;
  const payload = body.payload;
  if (!payload || typeof payload !== "object" || Array.isArray(payload)) return null;
  // Only website collection: links and pixels are not part of the site.
  if (payload.link !== undefined || payload.pixel !== undefined) return null;
  if (typeof payload.website !== "string" || !ids.has(payload.website.toLowerCase())) return null;
  const clean = { ...payload };
  for (const field of STRIPPED_FIELDS) delete clean[field];
  return { type: body.type, payload: clean };
}

async function upstreamFetch(s, path, init, upstream) {
  return upstream(s.upstream + path, { ...init, signal: AbortSignal.timeout(s.timeoutMs) });
}

async function serveScript(request, s, ctx, upstream) {
  const cache = typeof caches !== "undefined" ? caches.default : null;
  const cacheKey = new Request(new URL(request.url).origin + s.prefix + "/s.js", { method: "GET" });
  try {
    const res = await upstreamFetch(s, "/tracker.js", { method: "GET", cf: { cacheTtl: SCRIPT_CACHE_SECONDS } }, upstream);
    if (res.ok) {
      const body = await res.arrayBuffer();
      const headers = {
        "content-type": "application/javascript; charset=utf-8",
        "cache-control": `public, max-age=${SCRIPT_CACHE_SECONDS}, stale-if-error=${SCRIPT_STALE_SECONDS}`,
      };
      if (cache && ctx && typeof ctx.waitUntil === "function") {
        const copy = new Response(body, {
          headers: { ...BASE_HEADERS, ...headers, "cache-control": `public, max-age=${SCRIPT_STALE_SECONDS}` },
        });
        ctx.waitUntil(cache.put(cacheKey, copy));
      }
      return respond(200, request.method === "HEAD" ? null : body, headers);
    }
  } catch {
    // Upstream down or slow: fall through to the stale copy.
  }
  if (cache) {
    const stale = await cache.match(cacheKey);
    if (stale) {
      const body = await stale.arrayBuffer();
      return respond(200, request.method === "HEAD" ? null : body, {
        "content-type": "application/javascript; charset=utf-8",
        "cache-control": "public, max-age=300",
        "x-m7-stale": "1",
      });
    }
  }
  return respond(503, null, { "retry-after": "300" });
}

async function collect(request, s, upstream) {
  const declared = Number(request.headers.get("content-length") || "0");
  if (!(declared >= 0) || declared > MAX_BODY_BYTES) return respond(413, null);
  const type = (request.headers.get("content-type") || "").toLowerCase();
  // JSON only: a cross-site page cannot send it without a CORS preflight,
  // which this Worker never grants, so other sites cannot make their visitors
  // post events here. The tracker always sends application/json.
  if (!type.startsWith("application/json")) return respond(415, null);
  const origin = request.headers.get("origin");
  if (origin !== null && !s.origins.has(origin)) return respond(403, null);
  let raw;
  try {
    raw = await readLimited(request, MAX_BODY_BYTES);
  } catch {
    return respond(400, null);
  }
  if (raw === null) return respond(413, null);
  let parsed;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return respond(400, null);
  }
  const clean = cleanEvent(parsed, s.ids);
  if (!clean) return respond(400, null);

  const headers = new Headers();
  for (const name of FORWARDED_HEADERS) {
    const v = request.headers.get(name);
    if (v) headers.set(name, v);
  }
  headers.set("content-type", "application/json");
  const client = request.headers.get("cf-connecting-ip");
  if (client) headers.set("x-real-ip", client);
  try {
    const res = await upstreamFetch(s, "/api/event", { method: "POST", headers, body: JSON.stringify(clean) }, upstream);
    const out = await res.text();
    return respond(res.status, out, { "content-type": res.headers.get("content-type") || "application/json" });
  } catch {
    return respond(503, null);
  }
}

async function heartbeat(s, upstream) {
  try {
    const res = await upstreamFetch(s, "/api/heartbeat", { method: "GET" }, upstream);
    const out = await res.text();
    return respond(res.status, out, { "content-type": res.headers.get("content-type") || "application/json" });
  } catch {
    return respond(503, null);
  }
}

// Only the default handler is exported: the Workers runtime treats every
// export of the main module as an entrypoint and refuses other values. The
// tests drive it through fetch() with a stub upstream.
export default {
  async fetch(request, env, ctx, upstream = fetch) {
    const s = settings(env);
    const url = new URL(request.url);
    const path = url.pathname;
    if (!path.startsWith(s.prefix + "/")) return respond(404, null);
    const rest = path.slice(s.prefix.length);
    if (rest === "/s.js") {
      if (request.method !== "GET" && request.method !== "HEAD") return respond(405, null, { allow: "GET, HEAD" });
      return serveScript(request, s, ctx, upstream);
    }
    if (rest === "/api/event") {
      if (request.method !== "POST") return respond(405, null, { allow: "POST" });
      if (s.ids.size === 0) return respond(503, null);
      return collect(request, s, upstream);
    }
    if (rest === "/api/heartbeat") {
      if (request.method !== "GET" && request.method !== "HEAD") return respond(405, null, { allow: "GET, HEAD" });
      return heartbeat(s, upstream);
    }
    return respond(404, null);
  },
};
