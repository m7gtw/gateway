// The m7 ai panel: asks /api/ask with a fresh Turnstile token and
// shows the answer as plain text. Nothing the server returns is parsed as
// HTML: answers go through textContent, and only source paths under /docs/
// become links.
import type { Analytics } from "../../../analytics/src/index.ts";
import { COPY } from "../copy";
import { challenge, type Challenge } from "./turnstile";

// The language the model answers in; the panel itself is in English.
type ReplyLang = "en" | "pt-BR";
const panel = document.getElementById("m7ai-panel") as HTMLElement;
const launcher = document.querySelector<HTMLButtonElement>("[data-m7ai-open]")!;
const log = panel.querySelector<HTMLElement>("[data-m7ai-log]")!;
const form = panel.querySelector<HTMLFormElement>("[data-m7ai-form]")!;
const input = form.querySelector<HTMLInputElement>("input[name=q]")!;
const slot = panel.querySelector<HTMLElement>("[data-m7ai-challenge]")!;
// Dims the page behind the open panel and closes it on a tap outside.
const scrim = document.querySelector<HTMLElement>("[data-m7ai-scrim]");
let analytics: Analytics | null = null;
let check: Promise<Challenge> | null = null;
let busy = false;

export function prepare() {
  check ??= challenge(slot, "ask").catch((e) => {
    check = null;
    throw e;
  });
  return check;
}

export function open(a: Analytics, focus: boolean) {
  analytics = a;
  if (panel.hidden) a.track("m7ai_open", { location: focus ? "launcher" : "section" });
  panel.hidden = false;
  if (scrim) scrim.hidden = false;
  document.documentElement.classList.add("c-ask-open");
  launcher.setAttribute("aria-expanded", "true");
  void prepare().catch(() => undefined);
  if (focus) input.focus();
}

export function close() {
  panel.hidden = true;
  if (scrim) scrim.hidden = true;
  document.documentElement.classList.remove("c-ask-open");
  launcher.setAttribute("aria-expanded", "false");
  launcher.focus();
}

panel.querySelector("[data-m7ai-close]")?.addEventListener("click", close);
scrim?.addEventListener("click", close);
panel.addEventListener("keydown", (e) => {
  if (e.key === "Escape") close();
});
form.addEventListener("submit", (e) => {
  e.preventDefault();
  const q = input.value.trim();
  if (!q) return;
  input.value = "";
  ask(q);
});

const bubble = (cls: string, text: string) => {
  const el = document.createElement("div");
  el.className = cls;
  el.textContent = text;
  log.appendChild(el);
  log.scrollTop = log.scrollHeight;
  return el;
};

function answer(el: HTMLElement, text: string, sources: string[]) {
  el.textContent = "";
  for (const para of text.split(/\n{2,}/)) {
    const p = document.createElement("p");
    p.textContent = para.trim();
    if (p.textContent) el.appendChild(p);
  }
  const paths = sources.filter((s) => /^\/docs\/[a-z0-9/_.-]*$/.test(s)).slice(0, 3);
  if (paths.length) {
    const box = document.createElement("div");
    box.className = "c-ask-src";
    box.textContent = `${COPY.ask.sources} `;
    paths.forEach((path, i) => {
      const a = document.createElement("a");
      a.className = "c-m c-src-link";
      a.href = path;
      a.textContent = pageName(path);
      box.appendChild(a);
      if (i < paths.length - 1) box.appendChild(document.createTextNode(" "));
    });
    el.appendChild(box);
  }
  log.scrollTop = log.scrollHeight;
}

// Link text names the page, never shows the path: the last path segment,
// with the acronyms the docs use kept upper case.
const ACRONYMS = new Set(["api", "tpm", "rpm", "mcp", "oidc", "jwt", "sso", "otlp", "llm", "llms", "ui", "pii", "rbac", "sdk", "faq", "cli", "http", "tls", "mfa", "scim", "saml", "ip", "ai", "slo", "gpu", "aws", "gcp", "gke", "eks"]);
function pageName(path: string): string {
  const slug = path.split("#")[0].split("/").filter(Boolean).pop() ?? "docs";
  const words = slug.split(/[-_]/).map((w) => (ACRONYMS.has(w) ? w.toUpperCase() : w));
  const text = words.join(" ");
  return text.charAt(0).toUpperCase() + text.slice(1);
}

// Portuguese marks or words: the visitor wrote in Portuguese, so the model
// answers in Portuguese; anything else is answered in English.
const PT = /[ãõçáéíóúâêô]|\b(o que|como|qual|quais|você|voce|não|nao|tá|ta aí|é|posso|preciso|quero|onde|quando|por que|obrigad[oa])\b/i;
export function replyLang(q: string): ReplyLang {
  return PT.test(q) ? "pt-BR" : "en";
}

export async function ask(q: string) {
  const qlang = replyLang(q);
  const t = COPY.ask;
  if (busy) return;
  bubble("c-qb", q);
  const reply = bubble("c-ab c-pending", t.thinking);
  if (q.length > 300) {
    reply.classList.remove("c-pending");
    reply.textContent = t.errors.long;
    return;
  }
  busy = true;
  const started = performance.now();
  let outcome: "answered" | "refused" | "limited" | "error" = "error";
  try {
    const c = await prepare();
    const token = await c.token();
    if (!token) {
      reply.textContent = t.errors.challenge;
      return;
    }
    const res = await fetch("/api/ask", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ q, lang: qlang, token }),
    });
    const data = (await res.json().catch(() => ({}))) as { answer?: string; sources?: string[]; error?: string };
    if (res.ok && typeof data.answer === "string") {
      outcome = "answered";
      answer(reply, data.answer, Array.isArray(data.sources) ? data.sources : []);
    } else if (data.error === "refused" || data.error === "off_topic") {
      outcome = "refused";
      reply.textContent = t.errors.refused;
    } else if (data.error === "rate_limited") {
      outcome = "limited";
      reply.textContent = t.errors.limited;
    } else if (data.error === "daily_limit") {
      outcome = "limited";
      reply.textContent = t.errors.tomorrow;
    } else if (data.error === "challenge") {
      reply.textContent = t.errors.challenge;
    } else if (data.error === "too_long") {
      outcome = "refused";
      reply.textContent = t.errors.long;
    } else {
      reply.textContent = t.errors.error;
    }
  } catch {
    reply.textContent = t.errors.error;
  } finally {
    busy = false;
    reply.classList.remove("c-pending");
    analytics?.track("m7ai_result", { outcome, latency_ms: Math.min(600000, Math.round(performance.now() - started)) });
  }
}
