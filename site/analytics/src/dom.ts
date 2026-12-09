// Page helpers that turn DOM activity into catalogued events. Each
// helper is opt-in: the page calls the ones it needs. Nothing here reads
// form fields, question text or anything typed by the visitor except the
// docs search term, which goes through normalizeSearchTerm().

import type { Analytics } from "./client.ts";
import { normalizeSearchTerm, type Quartile } from "./events.ts";

interface ElementLike {
  closest(selector: string): ElementLike | null;
  getAttribute(name: string): string | null;
}

interface EventTargetLike {
  addEventListener(type: string, listener: (event: { target: unknown }) => void, options?: unknown): void;
  removeEventListener(type: string, listener: (event: { target: unknown }) => void, options?: unknown): void;
}

const asElement = (target: unknown): ElementLike | null =>
  target && typeof (target as ElementLike).closest === "function" ? (target as ElementLike) : null;

const slug = (value: string | null): string | undefined => {
  const v = (value || "").trim().toLowerCase();
  return /^[a-z0-9][a-z0-9_.:/-]{0,59}$/.test(v) ? v : undefined;
};

/**
 * One delegated click listener for calls to action and outbound links:
 * `<a data-m7-cta="hero-quickstart" data-m7-location="hero">`; any link to a
 * host outside `siteHosts` reports `outbound_click` with that host only.
 */
export function bindClicks(root: EventTargetLike, analytics: Analytics, siteHosts: readonly string[], pageOrigin: string): () => void {
  const listener = (event: { target: unknown }) => {
    const el = asElement(event.target);
    if (!el) return;
    const cta = el.closest("[data-m7-cta]");
    const location = slug(cta?.getAttribute("data-m7-location") ?? null);
    const ctaId = slug(cta?.getAttribute("data-m7-cta") ?? null);
    if (ctaId) analytics.track("cta_click", location ? { cta: ctaId, location } : { cta: ctaId });
    const link = el.closest("a[href]");
    if (!link) return;
    let host: string;
    try {
      const url = new URL(link.getAttribute("href") || "", pageOrigin);
      if (url.protocol !== "http:" && url.protocol !== "https:") return;
      host = url.hostname.toLowerCase();
    } catch {
      return;
    }
    if (siteHosts.includes(host)) return;
    analytics.track("outbound_click", location ? { host, location } : { host });
  };
  root.addEventListener("click", listener, { capture: true, passive: true });
  return () => root.removeEventListener("click", listener, { capture: true });
}

/** Call from the 404 page. Reports the path only. */
export function trackNotFound(analytics: Analytics, pathname: string): boolean {
  const path = pathname.split(/[?#]/)[0].slice(0, 200) || "/";
  return analytics.track("not_found", { path });
}

/**
 * Debounced docs search reporting: call `update(term, results)` on every
 * keystroke; one event is sent once the term has settled for `delayMs`, and
 * the same settled term is not reported twice in a row.
 */
export function createSearchTracker(
  analytics: Analytics,
  timers: { setTimeout(fn: () => void, ms: number): unknown; clearTimeout(id: unknown): void },
  delayMs = 1200,
): { update(term: string, results: number): void; flush(): void } {
  let pending: { term: string; results: number } | null = null;
  let timer: unknown = null;
  let last = "";
  const flush = () => {
    if (timer !== null) timers.clearTimeout(timer);
    timer = null;
    if (!pending) return;
    const { term, results } = pending;
    pending = null;
    const raw = term.trim();
    if (raw.length < 2) return;
    const normalized = normalizeSearchTerm(raw);
    const key = (normalized ?? "") + "|" + raw.length;
    if (key === last) return;
    last = key;
    const props = { term_length: Math.min(raw.length, 1000), results: Math.max(0, Math.min(Math.round(results), 100000)) };
    analytics.track("docs_search", normalized ? { ...props, term: normalized } : props);
  };
  return {
    update(term, results) {
      pending = { term, results };
      if (timer !== null) timers.clearTimeout(timer);
      timer = timers.setTimeout(flush, delayMs);
    },
    flush,
  };
}

/** Delegated listener for copy buttons: `<button data-m7-copy data-m7-lang="yaml" data-m7-block="quickstart-config">`. */
export function bindCopyButtons(root: EventTargetLike, analytics: Analytics): () => void {
  const listener = (event: { target: unknown }) => {
    const button = asElement(event.target)?.closest("[data-m7-copy]");
    if (!button) return;
    const lang = slug(button.getAttribute("data-m7-lang"));
    const block = slug(button.getAttribute("data-m7-block"));
    analytics.track("code_copy", { ...(lang ? { lang } : {}), ...(block ? { block } : {}) });
  };
  root.addEventListener("click", listener, { passive: true });
  return () => root.removeEventListener("click", listener);
}

const QUARTILES: Quartile[] = [25, 50, 75, 100];

/** Reports each scroll quartile once per page. `measure` returns the scrolled fraction 0..1. */
export function bindScrollDepth(
  target: EventTargetLike,
  analytics: Analytics,
  measure: () => number,
  pageType?: string,
): () => void {
  const sent = new Set<Quartile>();
  const type = slug(pageType ?? null);
  const check = () => {
    const fraction = measure();
    for (const q of QUARTILES) {
      if (!sent.has(q) && fraction * 100 >= q - 0.5) {
        sent.add(q);
        analytics.track("scroll_depth", type ? { percent: q, page_type: type } : { percent: q });
      }
    }
    if (sent.size === QUARTILES.length) target.removeEventListener("scroll", check);
  };
  target.addEventListener("scroll", check, { passive: true });
  return () => target.removeEventListener("scroll", check);
}

/** Browser measure for bindScrollDepth. */
export function documentScrollFraction(doc: { documentElement: { scrollTop: number; scrollHeight: number; clientHeight: number } }): number {
  const { scrollTop, scrollHeight, clientHeight } = doc.documentElement;
  const room = scrollHeight - clientHeight;
  return room <= 0 ? 1 : Math.min(1, Math.max(0, scrollTop / room));
}

interface VideoLike extends EventTargetLike {
  currentTime: number;
  duration: number;
}

/** Reports play once and each quartile once for one video element. */
export function bindVideo(video: VideoLike, analytics: Analytics, id: string): () => void {
  const name = slug(id);
  if (!name) return () => {};
  let played = false;
  const sent = new Set<Quartile>();
  const onPlay = () => {
    if (played) return;
    played = true;
    analytics.track("video_play", { video: name });
  };
  const onTime = () => {
    if (!(video.duration > 0)) return;
    const pct = (video.currentTime / video.duration) * 100;
    for (const q of QUARTILES) {
      if (!sent.has(q) && pct >= (q === 100 ? 99 : q)) {
        sent.add(q);
        analytics.track("video_progress", { video: name, percent: q });
      }
    }
  };
  video.addEventListener("play", onPlay);
  video.addEventListener("timeupdate", onTime);
  video.addEventListener("ended", onTime);
  return () => {
    video.removeEventListener("play", onPlay);
    video.removeEventListener("timeupdate", onTime);
    video.removeEventListener("ended", onTime);
  };
}
