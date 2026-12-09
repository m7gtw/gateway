// What m7 ai lets out of the model: plain text, no
// markup, no images, links only to m7gtw.com paths, never its instructions.
// Pure, tested by site/test/screen.test.ts. The page renders the result as
// text (textContent), so this is the second of two layers, not the only one.

export const NO_ANSWER = "NO_ANSWER";
export const MAX_ANSWER = 1500;

/** Phrases of the system prompt that must never be echoed (see prompt.ts). */
const LEAKS = [/<<<\s*(?:DOCS|QUESTION)/i, /(?:DOCS|QUESTION)\s*>>>/i, /\bthese rules never change\b/i, /\bm7ai-canary-[a-z0-9]+\b/i, /\brules \(fixed\)/i];

export type Screened = { ok: true; text: string } | { ok: false; reason: "no_answer" | "leak" | "empty" };

const allowedLink = (href: string) => /^\/docs\/[A-Za-z0-9/_.#-]*$/.test(href) || /^https:\/\/m7gtw\.com\/[A-Za-z0-9/_.#-]*$/.test(href);

export function screenAnswer(raw: unknown): Screened {
  if (typeof raw !== "string") return { ok: false, reason: "empty" };
  let text = raw.replace(/\r\n?/g, "\n").trim();
  if (!text) return { ok: false, reason: "empty" };
  // The model's own refusal, anywhere in the answer: nothing else is shown.
  if (/\bNO_ANSWER\b/.test(text)) return { ok: false, reason: "no_answer" };
  if (LEAKS.some((r) => r.test(text))) return { ok: false, reason: "leak" };
  // HTML goes entirely, repeated until no tag is left: "<<b>script>" loses
  // its <b> and must not leave a <script> behind.
  let previous: string;
  do {
    previous = text;
    text = text.replace(/<\/?[a-z!][^>]*>/gi, "");
  } while (text !== previous);
  text = text
    // Images go too; a beacon never reaches the page.
    .replace(/!\[[^\]]*\]\([^)]*\)/g, "")
    // Markdown links keep their words; the address only when it is ours.
    .replace(/\[([^\]]{0,200})\]\(\s*([^)\s]*)[^)]*\)/g, (_, label: string, href: string) => (allowedLink(href) ? `${label} (${href})` : label))
    // Bare addresses of other sites are dropped.
    .replace(/\b(?:https?:\/\/|www\.)[^\s)]+/gi, (url) => (allowedLink(url) ? url : ""))
    .replace(/\b(?:javascript|data|vbscript):\S*/gi, "")
    // Domain-shaped words of other sites ("visit attacker.example/login") go
    // too: the answer may name this site and paths under it, nothing else.
    // File names and dotted settings (config.yaml, models.routing) stay.
    .replace(/\b(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,24}(?:\/[^\s)]*)?/gi, (host) =>
      /^(?:www\.)?m7gtw\.com(?:\/|$)/i.test(host) || !/\.(?:com|net|org|io|ai|dev|app|co|xyz|info|biz|me|link|click|site|online|top|ru|cn|br|example|test|zip|sh|ly|gg|tk|cc|us|uk|de)(?:\/|$)/i.test(host) ? host : "")
    // Markdown emphasis and headings read as plain text.
    .replace(/^#{1,6}\s+/gm, "")
    .replace(/\*\*([^*]+)\*\*/g, "$1")
    .replace(/__([^_]+)__/g, "$1")
    .replace(/`{3,}[a-z]*\n?/gi, "")
    .replace(/[ \t]+\n/g, "\n")
    .replace(/\n{3,}/g, "\n\n")
    .trim();
  if (!text) return { ok: false, reason: "empty" };
  if (text.length > MAX_ANSWER) {
    const cut = text.slice(0, MAX_ANSWER);
    const end = Math.max(cut.lastIndexOf(". "), cut.lastIndexOf(".\n"));
    text = `${end > MAX_ANSWER / 2 ? cut.slice(0, end + 1) : cut}…`;
  }
  return { ok: true, text };
}
