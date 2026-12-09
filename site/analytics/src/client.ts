// First-party analytics client for the m7gtw.com pages.
//
// It loads the Umami tracker from the site's own origin (`/_m7/s.js`, served
// by the m7gtw-analytics Worker) after the page has loaded, never blocking
// rendering, and sends typed events from the catalogue in events.ts. When
// the tracker cannot load (the analytics host offline, a blocker, no network) events
// are dropped silently and the page keeps working.
//
// Privacy, in order of precedence:
// 1. Do Not Track or Global Privacy Control on: nothing loads, nothing sends.
// 2. Every visit is anonymous and cookieless (Umami stores no IP).
// 3. Only with consent (consent.ts) is a random visitor ID sent, so returning
//    visits can be linked.
// 4. A contact who ticks the form's opt-in links this visit to an opaque
//    contact reference (identifyContact); never the e-mail or the name.
// URLs and referrers lose every query parameter except UTM and `ref`.

import { resolveConfig, type AnalyticsConfig } from "./config.ts";
import { createConsentStore, VISITOR_KEY, type ConsentStore, type StorageLike } from "./consent.ts";
import { validateEvent, type EventName, type EventProps } from "./events.ts";

/** The part of the Umami tracker API the client uses. */
export interface UmamiApi {
  track(name: string, data?: Record<string, unknown>): unknown;
  identify(idOrData: string | Record<string, unknown>, data?: Record<string, unknown>): unknown;
}

export interface ScriptLike {
  async: boolean;
  defer: boolean;
  src: string;
  setAttribute(name: string, value: string): void;
  addEventListener(type: "load" | "error", listener: () => void): void;
}

export interface DocumentLike {
  readyState: string;
  createElement(tag: "script"): ScriptLike;
  head: { appendChild(node: ScriptLike): unknown } | null;
}

export interface WindowLike {
  location: { hostname: string; origin: string; pathname: string };
  navigator: { doNotTrack?: string | null; globalPrivacyControl?: boolean };
  doNotTrack?: string | null;
  umami?: UmamiApi;
  addEventListener(type: "load", listener: () => void, options?: { once?: boolean }): void;
  setTimeout(fn: () => void, ms: number): unknown;
  [key: string]: unknown;
}

export interface AnalyticsEnv {
  window: WindowLike;
  document: DocumentLike;
  storage: StorageLike | null;
  random: (bytes: Uint8Array<ArrayBuffer>) => Uint8Array<ArrayBuffer>;
}

export type Status = "idle" | "loading" | "ready" | "failed" | "off";

export interface Analytics {
  /** Requests the tracker once, after the load event and the configured delay. */
  start(): void;
  /** Sends a catalogued event; returns false when it was refused or dropped. */
  track<N extends EventName>(name: N, props: EventProps[N]): boolean;
  /** Links this visit to an opaque contact reference (form opt-in only). */
  identifyContact(ref: string): boolean;
  readonly consent: ConsentStore;
  status(): Status;
  /** False when nothing may be sent here (Do Not Track, GPC, a foreign host). */
  active(): boolean;
}

export const BEFORE_SEND = "__m7AnalyticsBeforeSend";
/** Opaque contact reference minted by the contact Worker: "c_" and 22 base-62 characters. */
export const CONTACT_REF = /^c_[A-Za-z0-9]{22}$/;

/** True when the browser asks not to be tracked (DNT or GPC). */
export function privacySignal(win: Pick<WindowLike, "navigator" | "doNotTrack">): boolean {
  const dnt = win.doNotTrack ?? win.navigator.doNotTrack;
  return dnt === "1" || dnt === "yes" || win.navigator.globalPrivacyControl === true;
}

/** Keeps only the allowed query parameters of a URL or path; drops the fragment's query-like parts. */
export function scrubUrl(value: string | undefined, kept: readonly string[], base: string): string | undefined {
  if (!value) return value;
  let url: URL;
  try {
    url = new URL(value, base);
  } catch {
    return undefined;
  }
  const params = new URLSearchParams();
  for (const name of kept) {
    const v = url.searchParams.get(name);
    if (v !== null) params.set(name, v.slice(0, 100));
  }
  url.search = params.toString();
  url.username = "";
  url.password = "";
  // A fragment can carry tokens (OAuth implicit flows, shared links); keep it
  // only when it is a plain anchor.
  if (url.hash && !/^#[A-Za-z0-9_-]{1,80}$/.test(url.hash)) url.hash = "";
  const sameOrigin = url.origin === new URL(base).origin;
  return sameOrigin && !/^https?:/.test(value) ? url.pathname + url.search + url.hash : url.toString();
}

export function createAnalytics(env: AnalyticsEnv, overrides: Partial<AnalyticsConfig> = {}): Analytics {
  const config = resolveConfig(overrides);
  const { window: win, document: doc } = env;
  const consent = createConsentStore(env.storage, env.random);
  const queue: Array<() => void> = [];
  let status: Status = "idle";

  const allowedHost = config.domains.includes(win.location.hostname);
  const off = () => !allowedHost || privacySignal(win);
  // A visitor who granted the ID and later turned on Do Not Track or GPC
  // cannot reach the banner any more (it stays hidden), so the stored ID is
  // deleted here instead of lingering unused.
  if (privacySignal(win) && env.storage) {
    try {
      env.storage.removeItem(VISITOR_KEY);
    } catch {
      // Blocked storage: nothing was stored either.
    }
  }

  // The tracker calls this before every request: the last line of defence
  // for what leaves the page.
  win[BEFORE_SEND] = (type: string, payload: Record<string, unknown>) => {
    if (off()) return false;
    const base = win.location.origin;
    const out: Record<string, unknown> = { ...payload };
    // The tracker keeps the distinct ID it was given for the rest of the page;
    // consent is read again here so a decline stops it at once.
    const vid = consent.visitorId();
    if (vid) out.id = vid;
    else delete out.id;
    // Named events obey the catalogue even when sent around track() (a stray
    // window.umami.track call or a data-umami-event attribute).
    if (type === "event" && typeof payload.name === "string") {
      const checked = validateEvent(payload.name, payload.data);
      if (!checked.ok) return false;
      out.data = checked.data;
    } else if (type === "event") {
      delete out.data;
    }
    out.url = scrubUrl(payload.url as string | undefined, config.keptQueryParams, base);
    out.referrer = scrubUrl(payload.referrer as string | undefined, [], base);
    if (type === "identify") {
      const data = payload.data as Record<string, unknown> | undefined;
      const ref = data && typeof data.contact_ref === "string" && CONTACT_REF.test(data.contact_ref) ? data.contact_ref : undefined;
      out.data = ref ? { contact_ref: ref } : undefined;
      if (!out.data && !out.id) return false;
    }
    return out;
  };

  const run = (fn: () => void) => {
    if (status === "ready") {
      try {
        fn();
      } catch {
        // A tracker error never reaches the page.
      }
    } else if (status === "idle" || status === "loading") {
      if (queue.length < config.queueLimit) queue.push(fn);
    }
  };

  const inject = () => {
    if (status !== "idle") return;
    if (off()) {
      status = "off";
      return;
    }
    status = "loading";
    const script = doc.createElement("script");
    script.async = true;
    script.defer = true;
    script.setAttribute("data-website-id", config.websiteId);
    script.setAttribute("data-host-url", win.location.origin + config.pathPrefix);
    script.setAttribute("data-domains", config.domains.join(","));
    script.setAttribute("data-do-not-track", "true");
    script.setAttribute("data-before-send", BEFORE_SEND);
    // No `data-performance`: the tracker's own Web Vitals report fires 10 s
    // after load (missing a later INP or shift) and carries neither the page
    // type nor the device class; vitals.ts reports them instead.
    const vid = consent.visitorId();
    if (vid) script.setAttribute("data-distinct-id", vid);
    script.addEventListener("load", () => {
      if (!win.umami) {
        status = "failed";
        queue.length = 0;
        return;
      }
      status = "ready";
      for (const fn of queue.splice(0)) run(fn);
    });
    script.addEventListener("error", () => {
      status = "failed";
      queue.length = 0;
    });
    script.src = win.location.origin + config.pathPrefix + "/s.js";
    doc.head?.appendChild(script);
  };

  consent.subscribe((state) => {
    if (state === "granted") {
      const vid = consent.visitorId();
      if (vid) run(() => win.umami?.identify(vid));
    }
  });

  return {
    consent,
    status: () => status,
    active: () => !off(),
    start() {
      if (status !== "idle") return;
      const later = () => win.setTimeout(inject, config.loadDelayMs);
      if (doc.readyState === "complete") later();
      else win.addEventListener("load", later, { once: true });
    },
    track(name, props) {
      if (off() || status === "failed" || status === "off") return false;
      const checked = validateEvent(name, props);
      if (!checked.ok) return false;
      run(() => win.umami?.track(name, checked.data));
      return true;
    },
    identifyContact(ref) {
      if (off() || !CONTACT_REF.test(ref) || status === "failed" || status === "off") return false;
      run(() => win.umami?.identify({ contact_ref: ref }));
      return true;
    },
  };
}

/** Builds the browser environment; call from page code only. */
export function browserEnv(): AnalyticsEnv {
  const g = globalThis as unknown as { window: WindowLike; document: DocumentLike; localStorage?: StorageLike; crypto: Crypto };
  let storage: StorageLike | null = null;
  try {
    storage = g.localStorage ?? null;
  } catch {
    storage = null;
  }
  return { window: g.window, document: g.document, storage, random: (b) => g.crypto.getRandomValues(b) };
}
