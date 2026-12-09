// The event catalogue. Every custom event the m7gtw.com pages send is
// declared here with the exact properties it may carry. `track()` drops
// unknown properties and refuses an event whose required properties are
// missing or out of range, so a page cannot leak a field by accident.
//
// Never personal data: no question text, no form fields, no e-mail, no name.
// The maintainers' analytics notes are the reader version of this table.

export type Theme = "dark" | "light" | "system";
export type Quartile = 25 | 50 | 75 | 100;

export interface EventProps {
  /** A call to action was clicked (`data-m7-cta` on the element). */
  cta_click: { cta: string; location?: string };
  /** A link to another site was followed. Only the host is kept. */
  outbound_click: { host: string; location?: string };
  /** The 404 page was shown. Path only, no query. */
  not_found: { path: string };
  /** A docs search settled. The term is normalized and dropped when it looks personal. */
  docs_search: { term?: string; term_length: number; results: number };
  /** A code block was copied. */
  code_copy: { lang?: string; block?: string };
  /** The theme toggle changed. */
  theme_change: { theme: Theme; from?: Theme };
  /** A video started. */
  video_play: { video: string };
  /** A video passed a quartile (100 = finished). */
  video_progress: { video: string; percent: Quartile };
  /** The reader scrolled past a quartile of the page. */
  scroll_depth: { percent: Quartile; page_type?: string };
  /** The m7 ai widget was opened. */
  m7ai_open: { location?: string };
  /** m7 ai settled a question. Never the question or the answer text. */
  m7ai_result: { outcome: "answered" | "refused" | "limited" | "error"; latency_ms?: number };
  /** The contact form was submitted. Never its fields. */
  contact_submit: { outcome: "sent" | "error"; opt_in: boolean };
  /** The live demo started. */
  demo_start: { entry?: string };
  /** The demo agent finished one step. */
  demo_step: { step: string; index: number };
  /** The demo ended. */
  demo_finish: { outcome: "completed" | "abandoned" | "timeout" | "error"; steps: number };
  /** A blog post was read to its end. */
  post_read: { post: string };
  /** A feed link was followed. */
  feed_subscribe: { feed: "rss" | "atom" | "releases" };
  /** The visitor answered the consent banner. */
  consent_change: { choice: "granted" | "denied" };
  /**
   * Field Web Vitals of one page view, sent once when the page is first
   * hidden (vitals.ts). Times in ms, rounded to 100 ms (INP to 25 ms);
   * CLS to 0.01. A metric the browser cannot measure is left out.
   */
  web_vitals: {
    page_type: "landing" | "docs" | "blog" | "blog_post" | "legal";
    device_class: "mobile" | "desktop";
    connection?: "slow-2g" | "2g" | "3g" | "4g";
    lcp?: number;
    inp?: number;
    cls?: number;
    fcp?: number;
    ttfb?: number;
  };
}

export type EventName = keyof EventProps;

type PropSpec =
  | { type: "string"; max: number; pattern?: RegExp; values?: readonly string[]; required?: boolean }
  | { type: "number"; min: number; max: number; values?: readonly number[]; decimals?: number; required?: boolean }
  | { type: "boolean"; required?: boolean };

type EventSpec = Record<string, PropSpec>;

const ID = /^[a-z0-9][a-z0-9_.:/-]*$/;
const QUARTILES = [25, 50, 75, 100] as const;
const THEMES = ["dark", "light", "system"] as const;
const MS = { type: "number", min: 0, max: 60000 } as const;

export const EVENT_CATALOGUE: Record<EventName, EventSpec> = {
  cta_click: { cta: { type: "string", max: 60, pattern: ID, required: true }, location: { type: "string", max: 60, pattern: ID } },
  outbound_click: { host: { type: "string", max: 120, pattern: /^[a-z0-9.-]+$/, required: true }, location: { type: "string", max: 60, pattern: ID } },
  not_found: { path: { type: "string", max: 200, pattern: /^\/[^?#\s]*$/, required: true } },
  docs_search: {
    term: { type: "string", max: 64 },
    term_length: { type: "number", min: 0, max: 1000, required: true },
    results: { type: "number", min: 0, max: 100000, required: true },
  },
  code_copy: { lang: { type: "string", max: 30, pattern: ID }, block: { type: "string", max: 80, pattern: ID } },
  theme_change: { theme: { type: "string", max: 10, values: THEMES, required: true }, from: { type: "string", max: 10, values: THEMES } },
  video_play: { video: { type: "string", max: 60, pattern: ID, required: true } },
  video_progress: { video: { type: "string", max: 60, pattern: ID, required: true }, percent: { type: "number", min: 25, max: 100, values: QUARTILES, required: true } },
  scroll_depth: { percent: { type: "number", min: 25, max: 100, values: QUARTILES, required: true }, page_type: { type: "string", max: 30, pattern: ID } },
  m7ai_open: { location: { type: "string", max: 60, pattern: ID } },
  m7ai_result: {
    outcome: { type: "string", max: 10, values: ["answered", "refused", "limited", "error"], required: true },
    latency_ms: { type: "number", min: 0, max: 600000 },
  },
  contact_submit: { outcome: { type: "string", max: 10, values: ["sent", "error"], required: true }, opt_in: { type: "boolean", required: true } },
  demo_start: { entry: { type: "string", max: 60, pattern: ID } },
  demo_step: { step: { type: "string", max: 60, pattern: ID, required: true }, index: { type: "number", min: 0, max: 1000, required: true } },
  demo_finish: {
    outcome: { type: "string", max: 10, values: ["completed", "abandoned", "timeout", "error"], required: true },
    steps: { type: "number", min: 0, max: 1000, required: true },
  },
  post_read: { post: { type: "string", max: 120, pattern: ID, required: true } },
  feed_subscribe: { feed: { type: "string", max: 10, values: ["rss", "atom", "releases"], required: true } },
  consent_change: { choice: { type: "string", max: 10, values: ["granted", "denied"], required: true } },
  web_vitals: {
    page_type: { type: "string", max: 10, values: ["landing", "docs", "blog", "blog_post", "legal"], required: true },
    device_class: { type: "string", max: 10, values: ["mobile", "desktop"], required: true },
    connection: { type: "string", max: 10, values: ["slow-2g", "2g", "3g", "4g"] },
    lcp: MS,
    inp: MS,
    cls: { type: "number", min: 0, max: 10, decimals: 2 },
    fcp: MS,
    ttfb: MS,
  },
};

// A value that looks like personal data never leaves the page: e-mail
// addresses, phone-like or card-like digit runs, and long opaque tokens.
// Nine or more digits (single separators allowed) is a phone or card number;
// a date such as 2026-11-26 has eight and passes.
const PERSONAL = [/@/, /(?:\d[\s().-]?){9,}/, /[A-Za-z0-9]{32,}/];

/** True when a free-text value may carry personal data. */
export function looksPersonal(value: string): boolean {
  return PERSONAL.some((re) => re.test(value));
}

/**
 * Normalizes a docs search term for reporting: trimmed, lower case, inner
 * whitespace collapsed, capped at 64 characters. Returns undefined when the
 * term looks personal, so only its length is reported.
 */
export function normalizeSearchTerm(raw: string): string | undefined {
  const term = raw.normalize("NFKC").trim().toLowerCase().replace(/\s+/g, " ").slice(0, 64);
  if (term === "" || looksPersonal(term)) return undefined;
  return term;
}

export type Validated = { ok: true; data: Record<string, string | number | boolean> } | { ok: false; reason: string };

/** Checks one event against the catalogue and returns only its allowed properties. */
export function validateEvent(name: string, props: unknown): Validated {
  if (!Object.prototype.hasOwnProperty.call(EVENT_CATALOGUE, name)) return { ok: false, reason: "unknown event" };
  const spec = EVENT_CATALOGUE[name as EventName];
  const input = props && typeof props === "object" && !Array.isArray(props) ? (props as Record<string, unknown>) : {};
  const data: Record<string, string | number | boolean> = {};
  for (const [key, rule] of Object.entries(spec)) {
    const value = input[key];
    if (value === undefined || value === null) {
      if (rule.required) return { ok: false, reason: `missing ${key}` };
      continue;
    }
    if (rule.type === "string") {
      if (typeof value !== "string" || value.length === 0 || value.length > rule.max) return { ok: false, reason: `bad ${key}` };
      if (rule.values && !rule.values.includes(value)) return { ok: false, reason: `bad ${key}` };
      if (rule.pattern && !rule.pattern.test(value)) return { ok: false, reason: `bad ${key}` };
      if (!rule.values && looksPersonal(value)) return { ok: false, reason: `personal ${key}` };
      data[key] = value;
    } else if (rule.type === "number") {
      if (typeof value !== "number" || !Number.isFinite(value) || value < rule.min || value > rule.max) return { ok: false, reason: `bad ${key}` };
      if (rule.values && !rule.values.includes(value)) return { ok: false, reason: `bad ${key}` };
      const scale = 10 ** (rule.decimals ?? 0);
      data[key] = Math.round(value * scale) / scale;
    } else {
      if (typeof value !== "boolean") return { ok: false, reason: `bad ${key}` };
      data[key] = value;
    }
  }
  return { ok: true, data };
}
