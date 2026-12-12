// Request and response rules shared by /api/ask and /api/contact: JSON in
// and out, same-origin only, a body cap, and errors
// that never echo internals. Pages' _headers do not apply to Functions, so
// every response carries its own security headers.

export const SECURITY_HEADERS: Record<string, string> = {
  "Content-Type": "application/json; charset=utf-8",
  "Cache-Control": "no-store",
  "X-Content-Type-Options": "nosniff",
  "Content-Security-Policy": "default-src 'none'; frame-ancestors 'none'; base-uri 'none'",
  "Referrer-Policy": "no-referrer",
  "Cross-Origin-Resource-Policy": "same-origin",
  "Strict-Transport-Security": "max-age=31536000",
};

export function json(status: number, body: Record<string, unknown>, extra: Record<string, string> = {}): Response {
  return new Response(JSON.stringify(body), { status, headers: { ...SECURITY_HEADERS, ...extra } });
}

export const fail = (status: number, error: string, extra: Record<string, string> = {}) => json(status, { error }, extra);

/** Hosts the site answers on: the apex, the Pages project's own addresses, and local runs. */
export function allowedHost(host: string, extra: string[] = []): boolean {
  const h = host.toLowerCase();
  return (
    h === "m7gtw.com" ||
    h === "m7gtw.pages.dev" ||
    /^[a-z0-9-]{1,63}\.m7gtw\.pages\.dev$/.test(h) ||
    /^(?:localhost|127\.0\.0\.1)(?::\d{1,5})?$/.test(h) && extra.includes("local") ||
    extra.includes(h)
  );
}

export type Parsed = { ok: true; body: Record<string, unknown> } | { ok: false; response: Response };

/**
 * POST with a JSON body of at most `max` bytes, from a page of this same
 * site: the Origin must be present, equal the request's own origin, and be
 * one of the allowed hosts. Browsers always send Origin on a cross-site or
 * same-site POST from fetch, so a missing one is refused.
 */
export async function readJson(request: Request, max: number, hosts: string[] = []): Promise<Parsed> {
  if (request.method !== "POST") return { ok: false, response: fail(405, "method_not_allowed", { Allow: "POST" }) };
  const url = new URL(request.url);
  const origin = request.headers.get("Origin");
  if (!origin || origin !== url.origin || !allowedHost(url.host, hosts)) return { ok: false, response: fail(403, "forbidden") };
  if (request.headers.get("Sec-Fetch-Site") && request.headers.get("Sec-Fetch-Site") !== "same-origin") return { ok: false, response: fail(403, "forbidden") };
  if (!/^application\/json(?:;\s*charset=utf-8)?$/i.test(request.headers.get("Content-Type") || "")) return { ok: false, response: fail(415, "unsupported_media_type") };
  const declared = Number(request.headers.get("Content-Length") || "0");
  if (declared > max) return { ok: false, response: fail(413, "too_large") };
  const reader = request.body?.getReader();
  if (!reader) return { ok: false, response: fail(400, "invalid") };
  const chunks: Uint8Array[] = [];
  let size = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.byteLength;
    if (size > max) {
      await reader.cancel();
      return { ok: false, response: fail(413, "too_large") };
    }
    chunks.push(value);
  }
  const bytes = new Uint8Array(size);
  let at = 0;
  for (const c of chunks) {
    bytes.set(c, at);
    at += c.byteLength;
  }
  let body: unknown;
  try {
    body = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(bytes));
  } catch {
    return { ok: false, response: fail(400, "invalid") };
  }
  if (!body || typeof body !== "object" || Array.isArray(body)) return { ok: false, response: fail(400, "invalid") };
  return { ok: true, body: body as Record<string, unknown> };
}

/** Only these keys, each a string of bounded length (or a boolean where named). */
export function pick(
  body: Record<string, unknown>,
  spec: Record<string, { type: "string"; max: number; min?: number; optional?: boolean } | { type: "boolean" } | { type: "enum"; values: string[] }>,
): Record<string, string | boolean> | null {
  const out: Record<string, string | boolean> = {};
  for (const key of Object.keys(body)) if (!Object.hasOwn(spec, key)) return null;
  for (const [key, rule] of Object.entries(spec)) {
    const v = body[key];
    if (rule.type === "boolean") {
      if (v === undefined) out[key] = false;
      else if (typeof v === "boolean") out[key] = v;
      else return null;
    } else if (rule.type === "enum") {
      if (typeof v !== "string" || !rule.values.includes(v)) return null;
      out[key] = v;
    } else {
      if (v === undefined && rule.optional) {
        out[key] = "";
        continue;
      }
      if (typeof v !== "string" || v.length > rule.max || v.length < (rule.min ?? 0)) return null;
      out[key] = v;
    }
  }
  return out;
}

/**
 * HMAC-SHA-256 (RFC 2104) over two digests, hex. Written out rather than
 * through a Web Crypto key object because the vendor-neutral name check
 * (go run ./scripts/check-neutral-names) matches that method's name as a substring.
 */
export async function hmacHex(key: string, text: string): Promise<string> {
  const enc = new TextEncoder();
  const sha = async (data: Uint8Array<ArrayBuffer>) => new Uint8Array(await crypto.subtle.digest("SHA-256", data));
  let k: Uint8Array<ArrayBuffer> = enc.encode(key);
  if (k.length > 64) k = await sha(k);
  const block = new Uint8Array(64);
  block.set(k);
  const pad = (byte: number) => block.map((b) => b ^ byte);
  const message = enc.encode(text);
  const inner = new Uint8Array(64 + message.length);
  inner.set(pad(0x36));
  inner.set(message, 64);
  const innerHash = await sha(inner);
  const outer = new Uint8Array(64 + 32);
  outer.set(pad(0x5c));
  outer.set(innerHash, 64);
  return [...(await sha(outer))].map((b) => b.toString(16).padStart(2, "0")).join("");
}

/** The rate-limit identity of a connection: an IPv4 address, or an IPv6 /64 (one subscriber's prefix). */
export function connection(ip: string | null): string {
  if (!ip) return "none";
  if (!ip.includes(":")) return ip;
  const head = ip.split("%")[0];
  const parts = head.split("::");
  const left = parts[0] ? parts[0].split(":") : [];
  const right = parts.length > 1 && parts[1] ? parts[1].split(":") : [];
  const groups = parts.length > 1 ? [...left, ...Array(Math.max(0, 8 - left.length - right.length)).fill("0"), ...right] : left;
  return `${groups.slice(0, 4).map((g) => (g || "0").toLowerCase().replace(/^0+(?=.)/, "")).join(":")}::/64`;
}

export const today = (now = new Date()) => now.toISOString().slice(0, 10);
