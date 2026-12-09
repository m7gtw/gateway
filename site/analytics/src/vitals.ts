// Field Web Vitals: LCP, INP, CLS, FCP and TTFB of a real visit,
// measured with the browser's own PerformanceObserver (the web-vitals
// library's method, written here so the page carries no dependency) and
// reported once per page view as the catalogued `web_vitals` event.
//
// Why it works the way it does:
// - One report, at the first moment the page is hidden (`visibilitychange`
//   to hidden, or `pagehide` where that never fires). On a phone, hiding is
//   the last reliable signal: an unload may never run. Interactions after a
//   visitor comes back to the tab are not counted; that keeps it to one event
//   per page view.
// - It goes through `analytics.track`, so it obeys everything every event
//   obeys: nothing under Do Not Track or GPC or off m7gtw.com, anonymous
//   unless the visitor granted the ID, the catalogue's validation, and the
//   tracker's `keepalive` request (which, like sendBeacon, outlives the page).
// - Values are rounded into coarse steps (100 ms, 25 ms for INP, 0.01 for
//   CLS) so Umami's property report reads as a histogram from which the 75th
//   percentile can be counted, and no value is precise enough to tell one
//   visitor's device apart.
// - A page that loads hidden (a background tab) is not reported: its paint
//   times measure the tab, not the page.
// - Only the viewport width decides the device class (the site's own phone
//   breakpoint, 760 px); the user agent is never read.

import type { Analytics } from "./client.ts";
import type { EventProps } from "./events.ts";

/** Share of page views measured; 1 reports every view while traffic is small. */
export const VITALS_SAMPLE_RATE = 1;
/** Widest viewport counted as `mobile`: the site's phone breakpoint. */
export const MOBILE_MAX_WIDTH = 760;

export type PageType = EventProps["web_vitals"]["page_type"];

interface EntryLike {
  name?: string;
  startTime: number;
  duration?: number;
  value?: number;
  hadRecentInput?: boolean;
  interactionId?: number;
  responseStart?: number;
  activationStart?: number;
}

interface ObserverLike {
  observe(options: Record<string, unknown>): void;
  takeRecords?(): EntryLike[];
}

export interface VitalsEnv {
  innerWidth: number;
  navigator: { connection?: { effectiveType?: string } };
  document: { visibilityState: string; addEventListener(type: "visibilitychange", fn: () => void): void };
  addEventListener(type: "pagehide", fn: () => void): void;
  performance?: { getEntriesByType(type: string): EntryLike[] };
  PerformanceObserver?: {
    new (cb: (list: { getEntries(): EntryLike[] }) => void): ObserverLike;
    readonly supportedEntryTypes?: readonly string[];
  };
}

export interface VitalsOptions {
  pageType: PageType;
  /** 0 to 1; defaults to VITALS_SAMPLE_RATE. */
  sampleRate?: number;
  random?: () => number;
}

const CONNECTIONS = ["slow-2g", "2g", "3g", "4g"];
const step = (ms: number, size: number, max: number) => Math.min(max, Math.round(Math.max(0, ms) / size) * size);

/**
 * Observes the page and sends one `web_vitals` event when it is first hidden.
 * Returns false when nothing is measured (sampled out, analytics off, no
 * PerformanceObserver, or the page loaded hidden).
 */
export function bindWebVitals(env: VitalsEnv, analytics: Analytics, opts: VitalsOptions): boolean {
  const rate = opts.sampleRate ?? VITALS_SAMPLE_RATE;
  const PO = env.PerformanceObserver;
  if (!PO || !analytics.active() || env.document.visibilityState === "hidden") return false;
  if (!((opts.random ?? Math.random)() < rate)) return false;

  let activation = 0;
  let ttfb: number | undefined;
  let fcp: number | undefined;
  let lcp: number | undefined;
  // CLS: the largest session window (shifts under 1 s apart, 5 s at most).
  let cls = 0;
  let windowValue = 0;
  let windowFirst = 0;
  let windowLast = 0;
  // INP: the longest event per interaction, then about the 98th percentile.
  const interactions = new Map<number, number>();
  const observers: Array<[ObserverLike, (e: EntryLike) => void]> = [];

  // An entry type this browser does not support leaves its metric out
  // (observe() only warns about it, so the list is checked first): WebKit
  // without layout-shift reports no CLS rather than a false 0.
  const supported = PO.supportedEntryTypes || [];
  const watch = (type: string, each: (e: EntryLike) => void, extra: Record<string, unknown> = {}) => {
    if (!supported.includes(type)) return false;
    try {
      const o = new PO((list) => list.getEntries().forEach(each));
      o.observe({ type, buffered: true, ...extra });
      observers.push([o, each]);
      return true;
    } catch {
      return false;
    }
  };
  const navigation = (e: EntryLike) => {
    activation = e.activationStart || 0;
    if (e.responseStart && e.responseStart > 0) ttfb = Math.max(0, e.responseStart - activation);
  };
  // WebKit does not observe "navigation" entries; it lists them.
  if (!watch("navigation", navigation)) {
    try {
      env.performance?.getEntriesByType("navigation").forEach(navigation);
    } catch {
      // No navigation timing: TTFB is left out.
    }
  }
  watch("paint", (e) => {
    if (e.name === "first-contentful-paint") fcp = Math.max(0, e.startTime - activation);
  });
  watch("largest-contentful-paint", (e) => {
    lcp = Math.max(0, e.startTime - activation);
  });
  const shifts = watch("layout-shift", (e) => {
    if (e.hadRecentInput || !e.value) return;
    if (windowValue && e.startTime - windowLast < 1000 && e.startTime - windowFirst < 5000) windowValue += e.value;
    else {
      windowValue = e.value;
      windowFirst = e.startTime;
    }
    windowLast = e.startTime;
    if (windowValue > cls) cls = windowValue;
  });
  // An interaction the browser measured at 0 ms (a first-input entry of a
  // click that painted nothing, seen in Chromium) still counts, as 0.
  const onEvent = (e: EntryLike) => {
    if (!e.interactionId) return;
    const duration = e.duration || 0;
    const prev = interactions.get(e.interactionId);
    if (prev === undefined || duration > prev) interactions.set(e.interactionId, duration);
  };
  watch("event", onEvent, { durationThreshold: 40 });
  watch("first-input", onEvent);

  let sent = false;
  const report = () => {
    if (sent) return;
    sent = true;
    for (const [o, each] of observers) {
      try {
        // Entries an observer holds but has not delivered yet (the last
        // interaction, typically) count too.
        o.takeRecords?.().forEach(each);
      } catch {
        // Nothing pending.
      }
    }
    const data: EventProps["web_vitals"] = {
      page_type: opts.pageType,
      device_class: env.innerWidth <= MOBILE_MAX_WIDTH ? "mobile" : "desktop",
    };
    const net = env.navigator.connection?.effectiveType;
    if (net && CONNECTIONS.includes(net)) data.connection = net as EventProps["web_vitals"]["connection"];
    if (lcp !== undefined) data.lcp = step(lcp, 100, 60000);
    if (fcp !== undefined) data.fcp = step(fcp, 100, 60000);
    if (ttfb !== undefined) data.ttfb = step(ttfb, 100, 60000);
    if (interactions.size) {
      const sorted = [...interactions.values()].sort((a, b) => b - a);
      data.inp = step(sorted[Math.min(sorted.length - 1, Math.floor(sorted.length / 50))], 25, 60000);
    }
    // Where layout-shift is observed, 0 is a real, stable page.
    if (shifts) data.cls = Math.min(10, Math.round(cls * 100) / 100);
    if (data.lcp === undefined && data.fcp === undefined && data.ttfb === undefined) return;
    analytics.track("web_vitals", data);
  };
  env.document.addEventListener("visibilitychange", () => {
    if (env.document.visibilityState === "hidden") report();
  });
  env.addEventListener("pagehide", report);
  return true;
}
