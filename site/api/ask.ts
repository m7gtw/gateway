// POST /api/ask: m7 ai. In order, and each step stops the request:
// body and schema, the per-connection limits, the daily ceiling, Turnstile,
// the input screen, lexical retrieval (no excerpt, no model call), the model
// (Workers AI, no tools), the output screen. Questions and answers are never
// stored; a refusal is logged with its reason and a keyed hash only.
import { type Env, hostsOf, limitOf } from "./env.ts";
import { allowedHost, connection, fail, hmacHex, json, pick, readJson, today } from "./http.ts";
import { modelText, SYSTEM, userMessage } from "./prompt.ts";
import { screenAnswer } from "./answer.ts";
import { isSmallTalk, matchExpression, normalize, screenQuestion, searchTerms } from "./screen.ts";
import { count, hit, logRefusal, maybeSweep, overview, retrieve, setUsage, usage } from "./store.ts";
import { verifyTurnstile } from "./turnstile.ts";

export const MODEL = "@cf/openai/gpt-oss-20b";
export const PER_10_MIN = 6;
export const PER_DAY = 40;

export interface Context {
  request: Request;
  env: Env;
  waitUntil(p: Promise<unknown>): void;
}

export async function handleAsk({ request, env, waitUntil }: Context, fetcher: typeof fetch = fetch): Promise<Response> {
  const hosts = hostsOf(env);
  const parsed = await readJson(request, 2048, hosts);
  if (!parsed.ok) return parsed.response;
  const input = pick(parsed.body, { q: { type: "string", max: 600, min: 1 }, lang: { type: "enum", values: ["en", "pt-BR"] }, token: { type: "string", max: 2048 } });
  if (!input) return fail(400, "invalid");
  if (!env.IP_HASH_KEY || !env.TURNSTILE_SECRET) return fail(503, "unavailable");
  const lang = input.lang as "en" | "pt-BR";
  const now = Math.floor(Date.now() / 1000);
  const day = today();
  const ip = request.headers.get("CF-Connecting-IP");
  // Turnstile tokens are long; anything shorter is refused before a write.
  if (String(input.token).length < 20) return fail(403, "challenge");
  const who = (await hmacHex(env.IP_HASH_KEY, `${day}:${connection(ip)}`)).slice(0, 32);
  const limit = limitOf(env.ASK_DAILY_LIMIT, 120);
  try {
    maybeSweep(env.DB, now, waitUntil);
    const [shortWindow, dayWindow] = await Promise.all([
      hit(env.DB, `ask:10m:${who}:${Math.floor(now / 600)}`, now + 1200),
      hit(env.DB, `ask:1d:${who}:${day}`, now + 86400),
    ]);
    if (shortWindow > PER_10_MIN || dayWindow > PER_DAY) return fail(429, "rate_limited", { "Retry-After": "600" });
    if ((await usage(env.DB, day, "ask_model")) >= limit) return fail(429, "daily_limit");

    const local = hosts.includes("local");
    const human = await verifyTurnstile(env.TURNSTILE_SECRET, input.token as string, "ask", ip, (h) => allowedHost(h, hosts), local, fetcher);
    if (!human) return fail(403, "challenge");

    const refuse = async (reason: string) => {
      const hash = await hmacHex(env.IP_HASH_KEY!, `q:${normalize(String(input.q))}`);
      await Promise.all([logRefusal(env.DB, day, reason, hash), count(env.DB, day, "ask_refused")]);
      return fail(422, reason === "too_long" ? "too_long" : reason.startsWith("off_topic") ? "off_topic" : "refused");
    };

    const screened = screenQuestion(input.q);
    if (!screened.ok) return refuse(screened.reason);
    // A greeting or "what can you do" is answered from the overview page,
    // so the reply says what m7 ai can help with; it still goes through the
    // same model rules and answer screen.
    const smallTalk = isSmallTalk(screened.text);
    const match = smallTalk ? null : matchExpression(searchTerms(screened.text));
    if (!smallTalk && !match) return refuse("off_topic");
    const excerpts = smallTalk ? await overview(env.DB) : await retrieve(env.DB, match!, 4);
    if (!excerpts.length) return refuse("off_topic");

    // The model call is reserved before it runs, so concurrent questions
    // cannot pass the ceiling together.
    if ((await count(env.DB, day, "ask_model")) > limit) return fail(429, "daily_limit");
    let result: unknown;
    try {
      result = await env.AI.run(MODEL, {
        messages: [
          { role: "system", content: SYSTEM },
          { role: "user", content: userMessage(screened.text, lang, excerpts, smallTalk) },
        ],
        max_tokens: 900,
        temperature: 0.2,
      });
    } catch (e) {
      // Out of the free allocation: no charge, no retry, back tomorrow.
      const message = e instanceof Error ? e.message : String(e);
      if (/4006|daily free allocation|neurons/i.test(message)) {
        await setUsage(env.DB, day, "ask_model", limit);
        return fail(429, "daily_limit");
      }
      await count(env.DB, day, "ask_error");
      return fail(502, "error");
    }
    const answer = screenAnswer(modelText(result));
    if (!answer.ok) return refuse(answer.reason === "no_answer" ? "off_topic_model" : answer.reason === "leak" ? "leak" : "empty_answer");
    await count(env.DB, day, "ask_answered");
    const sources = smallTalk ? [] : [...new Set(excerpts.map((e) => e.path))].filter((p) => /^\/docs\/[a-z0-9/_.-]*$/.test(p)).slice(0, 3);
    return json(200, { answer: answer.text, sources });
  } catch {
    return fail(500, "error");
  }
}
