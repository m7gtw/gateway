// POST /api/contact: the contact form. Schema, honeypot, the
// per-connection and daily limits, Turnstile, then one parameterised insert
// into D1. With the opt-in ticked it mints the opaque analytics reference of
// the analytics contract (site/analytics/contract/contact-analytics.sql) and
// returns it. The notification e-mail is sent only when Email Sending is
// configured (EMAIL_SENDING_TOKEN, EMAIL_ACCOUNT_ID, CONTACT_NOTIFY_FROM);
// otherwise the message stays stored and is read from D1.
import { type Env, hostsOf, limitOf } from "./env.ts";
import { allowedHost, connection, fail, hmacHex, json, pick, readJson, today } from "./http.ts";
import { count, hit, maybeSweep } from "./store.ts";
import { verifyTurnstile } from "./turnstile.ts";
import type { Context } from "./ask.ts";

export const PER_HOUR = 3;
export const PER_DAY = 10;
const EMAIL = /^[A-Za-z0-9!#$%&'*+\/=?^_`{|}~.-]{1,64}@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$/;
const CONTROL = /[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f-\u009f\u2028\u2029\u202a-\u202e\u2066-\u2069]/;
const BASE62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz";

/** "c_" and 22 base-62 characters from the platform's random source (about 131 bits). */
export function contactRef(random: (b: Uint8Array<ArrayBuffer>) => Uint8Array<ArrayBuffer> = (b) => crypto.getRandomValues(b)): string {
  let out = "c_";
  while (out.length < 24) {
    for (const byte of random(new Uint8Array(32))) {
      if (byte < 248 && out.length < 24) out += BASE62[byte % 62];
    }
  }
  return out;
}

export interface Message {
  name: string;
  email: string;
  message: string;
  lang: string;
  opt_in: boolean;
}

export function validate(input: Record<string, string | boolean>): Message | null {
  const name = String(input.name).trim();
  const email = String(input.email).trim();
  const message = String(input.message).replace(/\r\n?/g, "\n").trim();
  if (!name || name.length > 100 || /[\r\n]/.test(name) || CONTROL.test(name)) return null;
  if (email.length > 254 || !EMAIL.test(email)) return null;
  if (message.length < 10 || message.length > 4000 || CONTROL.test(message)) return null;
  return { name, email, message, lang: String(input.lang), opt_in: input.opt_in === true };
}

/** The notification, as plain text: nothing from the visitor becomes markup or a header. */
export function notification(m: Message, id: number): { subject: string; text: string } {
  const one = (s: string) => s.replace(/[\r\n\t]+/g, " ").slice(0, 100);
  return {
    subject: `m7gtw.com contact #${id} from ${one(m.name)}`,
    text: [`Message #${id} from the m7gtw.com contact form (${m.lang}).`, "", `Name: ${one(m.name)}`, `E-mail: ${one(m.email)}`, "", m.message, "", "Stored in the D1 database m7gtw-site, table contact_submission."].join("\n"),
  };
}

export async function notify(env: Env, m: Message, id: number, fetcher: typeof fetch = fetch): Promise<"sent" | "failed" | "off"> {
  if (!env.EMAIL_SENDING_TOKEN || !env.EMAIL_ACCOUNT_ID || !env.CONTACT_NOTIFY_FROM) return "off";
  const { subject, text } = notification(m, id);
  try {
    const res = await fetcher(`https://api.cloudflare.com/client/v4/accounts/${encodeURIComponent(env.EMAIL_ACCOUNT_ID)}/email/sending/send`, {
      method: "POST",
      headers: { Authorization: `Bearer ${env.EMAIL_SENDING_TOKEN}`, "Content-Type": "application/json" },
      // Reply-To has its own field: the API refuses it inside "headers"
      // (E_HEADER_USE_API_FIELD), which left every notification failed.
      body: JSON.stringify({ from: env.CONTACT_NOTIFY_FROM, to: env.CONTACT_NOTIFY_TO || "contact@m7gtw.com", subject, text, reply_to: m.email }),
    });
    const data = (await res.json().catch(() => ({}))) as { success?: boolean; errors?: { code?: number; message?: string }[] };
    if (res.ok && data.success) return "sent";
    // The API's own code and message (never the message or the sender's
    // address), so a failed notification names its cause in the Pages logs.
    const e = data.errors?.[0];
    console.error(JSON.stringify({ event: "contact_notify_failed", status: res.status, code: e?.code, error: e?.message }));
    return "failed";
  } catch {
    return "failed";
  }
}

export async function handleContact({ request, env, waitUntil }: Context, fetcher: typeof fetch = fetch): Promise<Response> {
  const hosts = hostsOf(env);
  const parsed = await readJson(request, 8192, hosts);
  if (!parsed.ok) return parsed.response;
  const input = pick(parsed.body, {
    name: { type: "string", max: 200 },
    email: { type: "string", max: 300 },
    message: { type: "string", max: 4200 },
    website: { type: "string", max: 200, optional: true },
    opt_in: { type: "boolean" },
    lang: { type: "enum", values: ["en", "pt-BR"] },
    token: { type: "string", max: 2048 },
  });
  if (!input) return fail(400, "invalid");
  const message = validate(input);
  if (!message) return fail(400, "invalid");
  // A filled honeypot is a bot: answer as if stored, store nothing.
  if (input.website) return json(200, { ok: true });
  if (!env.IP_HASH_KEY || !env.TURNSTILE_SECRET) return fail(503, "unavailable");
  const now = Math.floor(Date.now() / 1000);
  const day = today();
  const ip = request.headers.get("CF-Connecting-IP");
  // Turnstile tokens are long; anything shorter is refused before a write.
  if (String(input.token).length < 20) return fail(403, "challenge");
  const who = (await hmacHex(env.IP_HASH_KEY, `${day}:${connection(ip)}`)).slice(0, 32);
  try {
    maybeSweep(env.DB, now, waitUntil);
    const [hour, daily] = await Promise.all([
      hit(env.DB, `contact:1h:${who}:${Math.floor(now / 3600)}`, now + 7200),
      hit(env.DB, `contact:1d:${who}:${day}`, now + 86400),
    ]);
    if (hour > PER_HOUR || daily > PER_DAY) return fail(429, "rate_limited", { "Retry-After": "3600" });
    const human = await verifyTurnstile(env.TURNSTILE_SECRET, input.token as string, "contact", ip, (h) => allowedHost(h, hosts), hosts.includes("local"), fetcher);
    if (!human) return fail(403, "challenge");
    if ((await count(env.DB, day, "contact")) > limitOf(env.CONTACT_DAILY_LIMIT, 100)) return fail(429, "rate_limited");
    const ref = message.opt_in ? contactRef() : null;
    const row = await env.DB.prepare(
      "INSERT INTO contact_submission (created_at, lang, name, email, message, analytics_opt_in, analytics_ref) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7) RETURNING id",
    )
      .bind(new Date().toISOString(), message.lang, message.name, message.email, message.message, message.opt_in ? 1 : 0, ref)
      .first<{ id: number }>();
    const id = row?.id ?? 0;
    waitUntil(
      notify(env, message, id, fetcher).then((state) =>
        state === "off" ? undefined : env.DB.prepare("UPDATE contact_submission SET notified = ?1 WHERE id = ?2").bind(state, id).run(),
      ).catch(() => undefined),
    );
    return json(200, ref ? { ok: true, ref } : { ok: true });
  } catch {
    return fail(500, "error");
  }
}
