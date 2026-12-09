// Content Security Policy for the m7gtw.com pages, as far as analytics is
// concerned. The tracker and the collection API are first-party
// (`/_m7/` on the page's own origin), so analytics needs nothing beyond
// 'self': no analytics host, no inline script, no eval. The landing and the
// docs merge these sources into the full page policy; the test checks no
// other origin sneaks in.

export type Csp = Record<string, string[]>;

export const ANALYTICS_CSP: Readonly<Csp> = {
  "script-src": ["'self'"],
  "connect-src": ["'self'"],
};

/** The baseline page policy the landing pages start from. */
export const PAGE_CSP_BASELINE: Readonly<Csp> = {
  "default-src": ["'self'"],
  "script-src": ["'self'"],
  "style-src": ["'self'"],
  "img-src": ["'self'", "data:"],
  "font-src": ["'self'"],
  "connect-src": ["'self'"],
  "object-src": ["'none'"],
  "base-uri": ["'self'"],
  "form-action": ["'self'"],
  "frame-ancestors": ["'none'"],
};

/** Merges directive sources, keeping order and dropping duplicates. */
export function mergeCsp(...policies: Readonly<Csp>[]): Csp {
  const out: Csp = {};
  for (const policy of policies) {
    for (const [directive, sources] of Object.entries(policy)) {
      const list = (out[directive] ??= []);
      for (const s of sources) if (!list.includes(s)) list.push(s);
    }
  }
  return out;
}

/** Serializes a policy for a `Content-Security-Policy` header. */
export function serializeCsp(policy: Readonly<Csp>): string {
  return Object.entries(policy)
    .map(([d, s]) => `${d} ${s.join(" ")}`)
    .join("; ");
}
