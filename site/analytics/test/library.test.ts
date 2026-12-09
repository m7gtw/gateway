// Client library tests: node --test runs this file with type
// stripping. A small fake DOM stands in for the browser; the real tracker is
// replaced by a recording `umami` object injected on script load.
import assert from "node:assert/strict";
import { randomFillSync } from "node:crypto";
import test from "node:test";
import {
  ANALYTICS_CSP,
  BEFORE_SEND,
  BANNER_TEXT,
  CONSENT_KEY,
  CONSENT_VERSION,
  PAGE_CSP_BASELINE,
  VISITOR_KEY,
  bindClicks,
  bindCopyButtons,
  bindScrollDepth,
  bindVideo,
  createAnalytics,
  createConsentStore,
  createSearchTracker,
  documentScrollFraction,
  looksPersonal,
  mergeCsp,
  mountConsentBanner,
  normalizeSearchTerm,
  privacySignal,
  resolveConfig,
  scrubUrl,
  serializeCsp,
  trackNotFound,
  validateEvent,
  bindWebVitals,
  VITALS_SAMPLE_RATE,
  type AnalyticsEnv,
  type VitalsEnv,
} from "../src/index.ts";

const random = (b: Uint8Array) => randomFillSync(b);

function memoryStorage(throwing = false) {
  const map = new Map<string, string>();
  return {
    map,
    getItem(k: string) {
      if (throwing) throw new Error("blocked");
      return map.has(k) ? (map.get(k) as string) : null;
    },
    setItem(k: string, v: string) {
      if (throwing) throw new Error("blocked");
      map.set(k, v);
    },
    removeItem(k: string) {
      if (throwing) throw new Error("blocked");
      map.delete(k);
    },
  };
}

type Listener = () => void;

function fakeEnv(opts: { host?: string; dnt?: string; gpc?: boolean; storage?: ReturnType<typeof memoryStorage> | null; ready?: string } = {}) {
  const calls: Array<[string, unknown, unknown?]> = [];
  const scripts: Array<{ attrs: Record<string, string>; src: string; async: boolean; fire(type: "load" | "error"): void }> = [];
  const timers: Array<() => void> = [];
  const loadListeners: Listener[] = [];
  const host = opts.host ?? "m7gtw.com";
  const win: Record<string, unknown> & AnalyticsEnv["window"] = {
    location: { hostname: host, origin: `https://${host}`, pathname: "/" },
    navigator: { doNotTrack: opts.dnt ?? null, globalPrivacyControl: opts.gpc ?? false },
    addEventListener: (_t: string, l: Listener) => loadListeners.push(l),
    setTimeout: (fn: () => void) => timers.push(fn),
  };
  const doc = {
    readyState: opts.ready ?? "complete",
    head: {
      appendChild(node: unknown) {
        scripts.push(node as (typeof scripts)[number]);
      },
    },
    createElement() {
      const listeners: Record<string, Listener[]> = {};
      const s = {
        attrs: {} as Record<string, string>,
        src: "",
        async: false,
        defer: false,
        setAttribute(n: string, v: string) {
          this.attrs[n] = v;
        },
        addEventListener(t: string, l: Listener) {
          (listeners[t] ??= []).push(l);
        },
        fire(t: "load" | "error") {
          if (t === "load") {
            win.umami = {
              track: (n: string, d?: unknown) => calls.push(["track", n, d]),
              identify: (a: unknown, b?: unknown) => calls.push(["identify", a, b]),
            };
          }
          for (const l of listeners[t] ?? []) l();
        },
      };
      return s;
    },
  };
  const storage = opts.storage === undefined ? memoryStorage() : opts.storage;
  const env: AnalyticsEnv = { window: win, document: doc as unknown as AnalyticsEnv["document"], storage, random };
  return { env, win, calls, scripts, timers, loadListeners, storage };
}

test("config: defaults carry the m7gtw.com website and refuse bad overrides", () => {
  const c = resolveConfig();
  assert.equal(c.websiteId, "90b9000e-b1c2-4822-ad49-e57f5a13f3d3");
  assert.equal(c.pathPrefix, "/_m7");
  assert.throws(() => resolveConfig({ websiteId: "x" }));
  assert.throws(() => resolveConfig({ pathPrefix: "https://evil.test" }));
});

test("the tracker loads async from the first-party path after load, with privacy attributes", () => {
  const f = fakeEnv({ ready: "loading" });
  const a = createAnalytics(f.env);
  a.start();
  assert.equal(f.scripts.length, 0, "nothing before the load event");
  f.loadListeners.forEach((l) => l());
  assert.equal(f.scripts.length, 0, "nothing before the delay");
  f.timers.forEach((t) => t());
  assert.equal(f.scripts.length, 1);
  const s = f.scripts[0];
  assert.equal(s.src, "https://m7gtw.com/_m7/s.js");
  assert.equal(s.async, true);
  assert.equal(s.attrs["data-website-id"], "90b9000e-b1c2-4822-ad49-e57f5a13f3d3");
  assert.equal(s.attrs["data-host-url"], "https://m7gtw.com/_m7");
  assert.equal(s.attrs["data-do-not-track"], "true");
  assert.equal(s.attrs["data-before-send"], BEFORE_SEND);
  assert.equal(s.attrs["data-distinct-id"], undefined, "anonymous without consent");
  a.start();
  f.timers.forEach((t) => t());
  assert.equal(f.scripts.length, 1, "start is idempotent");
});

test("events queue until the tracker is ready, then flush in order", () => {
  const f = fakeEnv();
  const a = createAnalytics(f.env);
  a.start();
  assert.equal(a.track("cta_click", { cta: "hero-quickstart", location: "hero" }), true);
  assert.equal(a.track("theme_change", { theme: "light", from: "dark" }), true);
  f.timers.forEach((t) => t());
  assert.equal(f.calls.length, 0);
  f.scripts[0].fire("load");
  assert.equal(a.status(), "ready");
  assert.deepEqual(f.calls, [
    ["track", "cta_click", { cta: "hero-quickstart", location: "hero" }],
    ["track", "theme_change", { theme: "light", from: "dark" }],
  ]);
});

test("a tracker that fails to load drops events and never throws", () => {
  const f = fakeEnv();
  const a = createAnalytics(f.env);
  a.start();
  a.track("m7ai_open", {});
  f.timers.forEach((t) => t());
  f.scripts[0].fire("error");
  assert.equal(a.status(), "failed");
  assert.equal(a.track("m7ai_open", {}), false);
  assert.equal(f.calls.length, 0);
});

test("the queue is bounded", () => {
  const f = fakeEnv();
  const a = createAnalytics(f.env, { queueLimit: 3 });
  for (let i = 0; i < 10; i++) a.track("demo_step", { step: "open-logs", index: i });
  a.start();
  f.timers.forEach((t) => t());
  f.scripts[0].fire("load");
  assert.equal(f.calls.length, 3);
});

test("Do Not Track, Global Privacy Control and foreign hosts switch everything off", () => {
  for (const opts of [{ dnt: "1" }, { gpc: true }, { host: "preview.pages.dev" }, { host: "localhost" }]) {
    const f = fakeEnv(opts);
    const a = createAnalytics(f.env);
    a.start();
    f.timers.forEach((t) => t());
    assert.equal(f.scripts.length, 0, JSON.stringify(opts));
    assert.equal(a.track("cta_click", { cta: "x" }), false);
    assert.equal(a.status(), "off");
  }
  assert.equal(privacySignal({ navigator: { doNotTrack: "0" } }), false);
  assert.equal(privacySignal({ navigator: {}, doNotTrack: "yes" }), true);
});

test("the catalogue refuses unknown events, bad values and personal-looking text; drops extra fields", () => {
  assert.deepEqual(validateEvent("cta_click", { cta: "hero", email: "a@b.c" }), { ok: true, data: { cta: "hero" } });
  assert.equal(validateEvent("nope", {}).ok, false);
  assert.equal(validateEvent("cta_click", {}).ok, false);
  assert.equal(validateEvent("cta_click", { cta: "Hero CTA" }).ok, false);
  assert.equal(validateEvent("scroll_depth", { percent: 30 }).ok, false);
  assert.equal(validateEvent("contact_submit", { outcome: "sent", opt_in: "yes" }).ok, false);
  assert.equal(validateEvent("not_found", { path: "/docs/x?token=1" }).ok, false);
  assert.equal(validateEvent("not_found", { path: "/user/joe@example.com" }).ok, false);
  assert.equal(validateEvent("not_found", { path: "/blog/2026-11-26-release" }).ok, true);
  assert.equal(validateEvent("docs_search", { term_length: 3, results: Infinity }).ok, false);
  assert.deepEqual(validateEvent("m7ai_result", { outcome: "refused", latency_ms: 812.6, question: "secret" }), {
    ok: true,
    data: { outcome: "refused", latency_ms: 813 },
  });
  assert.equal(looksPersonal("call +55 11 91234-5678"), true);
  assert.equal(looksPersonal("4111 1111 1111 1111"), true);
  assert.equal(looksPersonal("quickstart helm"), false);
});

test("search terms are normalized, debounced, deduplicated and dropped when personal", () => {
  const f = fakeEnv();
  const a = createAnalytics(f.env);
  a.start();
  f.timers.forEach((t) => t());
  f.scripts[0].fire("load");
  const pending: Array<() => void> = [];
  const s = createSearchTracker(a, { setTimeout: (fn) => pending.push(fn), clearTimeout: () => {} }, 10);
  s.update("He", 3);
  s.update("  Helm   Values ", 7);
  s.flush();
  s.update("  Helm   Values ", 7);
  s.flush();
  s.update("me@example.com", 0);
  s.flush();
  s.update("x", 0);
  s.flush();
  assert.equal(normalizeSearchTerm("  ÀB  c "), "àb c");
  assert.deepEqual(
    f.calls.map((c) => c[2]),
    [
      { term: "helm values", term_length: 13, results: 7 },
      { term_length: 14, results: 0 },
    ],
  );
});

test("consent: unset by default, granting creates a stable ID, declining deletes it", () => {
  const st = memoryStorage();
  const c = createConsentStore(st, random, () => "2026-11-26");
  assert.equal(c.state(), "unset");
  assert.equal(c.visitorId(), undefined);
  const id = c.set("granted");
  assert.match(id as string, /^v_[A-Za-z0-9]{22}$/);
  assert.equal(c.visitorId(), id);
  assert.deepEqual(JSON.parse(st.map.get(CONSENT_KEY) as string), { v: CONSENT_VERSION, choice: "granted", at: "2026-11-26" });
  assert.equal(c.set("granted"), id, "the ID survives a repeated grant");
  c.set("denied");
  assert.equal(st.map.has(VISITOR_KEY), false);
  assert.equal(c.visitorId(), undefined);
  st.map.set(CONSENT_KEY, JSON.stringify({ v: CONSENT_VERSION - 1, choice: "granted" }));
  assert.equal(c.state(), "unset", "an older consent version asks again");
  st.map.set(CONSENT_KEY, "{broken");
  assert.equal(c.state(), "unset");
});

test("consent: blocked storage never throws and keeps the visit anonymous", () => {
  const c = createConsentStore(memoryStorage(true), random);
  assert.equal(c.state(), "unset");
  assert.doesNotThrow(() => c.set("granted"));
  assert.equal(c.visitorId(), undefined);
  const none = createConsentStore(null, random);
  none.set("denied");
  assert.equal(none.state(), "denied");
});

test("with consent the visitor ID goes on the tracker; granting mid-page identifies", () => {
  const st = memoryStorage();
  createConsentStore(st, random).set("granted");
  const f = fakeEnv({ storage: st });
  createAnalytics(f.env).start();
  f.timers.forEach((t) => t());
  assert.match(f.scripts[0].attrs["data-distinct-id"], /^v_/);

  const g = fakeEnv();
  const a = createAnalytics(g.env);
  a.start();
  g.timers.forEach((t) => t());
  g.scripts[0].fire("load");
  const id = a.consent.set("granted");
  assert.deepEqual(g.calls, [["identify", id, undefined]]);
});

test("identifyContact accepts only the opaque reference shape", () => {
  const f = fakeEnv();
  const a = createAnalytics(f.env);
  a.start();
  f.timers.forEach((t) => t());
  f.scripts[0].fire("load");
  assert.equal(a.identifyContact("joe@example.com"), false);
  assert.equal(a.identifyContact("c_short"), false);
  assert.equal(a.identifyContact("c_AbCdEfGhIjKlMnOpQrStUv"), true);
  assert.deepEqual(f.calls, [["identify", { contact_ref: "c_AbCdEfGhIjKlMnOpQrStUv" }, undefined]]);
});

test("before-send scrubs query strings, credentials and token fragments; filters identify data", () => {
  const f = fakeEnv();
  createAnalytics(f.env);
  const hook = f.win[BEFORE_SEND] as (t: string, p: Record<string, unknown>) => Record<string, unknown> | false;
  const out = hook("event", {
    url: "https://m7gtw.com/docs/quickstart?utm_source=x&email=a%40b.c&ref=hn#install",
    referrer: "https://news.example/item?id=42&session=abc",
  }) as Record<string, unknown>;
  assert.equal(out.url, "https://m7gtw.com/docs/quickstart?utm_source=x&ref=hn#install");
  assert.equal(out.referrer, "https://news.example/item");
  assert.equal(scrubUrl("/a?b=1#access_token=xyz&t=1", [], "https://m7gtw.com"), "/a");
  assert.equal(scrubUrl("https://u:p@m7gtw.com/a", [], "https://m7gtw.com"), "https://m7gtw.com/a");
  const id = hook("identify", { data: { contact_ref: "c_AbCdEfGhIjKlMnOpQrStUv", email: "a@b.c" } }) as Record<string, unknown>;
  assert.deepEqual(id.data, { contact_ref: "c_AbCdEfGhIjKlMnOpQrStUv" });
  assert.equal(hook("identify", { data: { email: "a@b.c" } }), false);
  const dnt = fakeEnv({ dnt: "1" });
  createAnalytics(dnt.env);
  assert.equal((dnt.win[BEFORE_SEND] as (t: string, p: object) => unknown)("event", {}), false);
});

// --- DOM helpers ---------------------------------------------------------

function fakeElement(attrs: Record<string, string>, parent: ReturnType<typeof fakeElement> | null = null, tag = "a") {
  const el = {
    tag,
    attrs,
    parent,
    getAttribute: (n: string) => (n in attrs ? attrs[n] : null),
    closest(sel: string): typeof el | null {
      const m = sel.match(/^(a)?\[([a-z0-9-]+)\]$/);
      if (!m) return null;
      let cur: typeof el | null = el;
      while (cur) {
        if ((!m[1] || cur.tag === "a") && m[2] in cur.attrs) return cur;
        cur = cur.parent;
      }
      return null;
    },
  };
  return el;
}

function fakeTarget() {
  const listeners: Record<string, Array<(e: { target: unknown }) => void>> = {};
  return {
    listeners,
    addEventListener: (t: string, l: (e: { target: unknown }) => void) => (listeners[t] ??= []).push(l),
    removeEventListener: (t: string, l: (e: { target: unknown }) => void) => {
      listeners[t] = (listeners[t] ?? []).filter((x) => x !== l);
    },
    emit(t: string, target: unknown = null) {
      for (const l of [...(listeners[t] ?? [])]) l({ target });
    },
  };
}

function readyAnalytics(opts: Parameters<typeof fakeEnv>[0] = {}) {
  const f = fakeEnv(opts);
  const a = createAnalytics(f.env);
  a.start();
  f.timers.forEach((t) => t());
  f.scripts[0]?.fire("load");
  return { a, calls: f.calls };
}

test("clicks: CTAs by data attribute, outbound links by host only", () => {
  const { a, calls } = readyAnalytics();
  const root = fakeTarget();
  bindClicks(root, a, ["m7gtw.com", "www.m7gtw.com"], "https://m7gtw.com");
  const cta = fakeElement({ "data-m7-cta": "hero-contact", "data-m7-location": "hero", href: "/contact" });
  root.emit("click", fakeElement({}, cta, "span"));
  root.emit("click", fakeElement({ href: "https://github.com/some/repo?token=1" }));
  root.emit("click", fakeElement({ href: "https://www.m7gtw.com/docs" }));
  root.emit("click", fakeElement({ href: "mailto:contact@m7gtw.com" }));
  assert.deepEqual(
    calls.map((c) => [c[1], c[2]]),
    [
      ["cta_click", { cta: "hero-contact", location: "hero" }],
      ["outbound_click", { host: "github.com" }],
    ],
  );
});

test("copy buttons, 404, scroll quartiles and video quartiles", () => {
  const { a, calls } = readyAnalytics();
  const root = fakeTarget();
  bindCopyButtons(root, a);
  root.emit("click", fakeElement({ "data-m7-copy": "", "data-m7-lang": "yaml", "data-m7-block": "quickstart-config" }, null, "button"));
  trackNotFound(a, "/docs/missing?x=1");
  const win = fakeTarget();
  let fraction = 0.3;
  bindScrollDepth(win, a, () => fraction, "docs");
  win.emit("scroll");
  win.emit("scroll");
  fraction = 1;
  win.emit("scroll");
  assert.equal((win.listeners.scroll ?? []).length, 0, "listener removed after 100%");
  const video = Object.assign(fakeTarget(), { currentTime: 0, duration: 100 });
  bindVideo(video, a, "intro");
  video.emit("play");
  video.emit("play");
  video.currentTime = 60;
  video.emit("timeupdate");
  video.currentTime = 100;
  video.emit("ended");
  assert.deepEqual(
    calls.map((c) => [c[1], c[2]]),
    [
      ["code_copy", { lang: "yaml", block: "quickstart-config" }],
      ["not_found", { path: "/docs/missing" }],
      ["scroll_depth", { percent: 25, page_type: "docs" }],
      ["scroll_depth", { percent: 50, page_type: "docs" }],
      ["scroll_depth", { percent: 75, page_type: "docs" }],
      ["scroll_depth", { percent: 100, page_type: "docs" }],
      ["video_play", { video: "intro" }],
      ["video_progress", { video: "intro", percent: 25 }],
      ["video_progress", { video: "intro", percent: 50 }],
      ["video_progress", { video: "intro", percent: 75 }],
      ["video_progress", { video: "intro", percent: 100 }],
    ],
  );
  assert.equal(documentScrollFraction({ documentElement: { scrollTop: 0, scrollHeight: 500, clientHeight: 800 } }), 1);
});

// --- Banner --------------------------------------------------------------

function fakeDocument() {
  type N = {
    tag: string;
    className: string;
    textContent: string | null;
    attrs: Record<string, string>;
    children: N[];
    removed: boolean;
    clicks: Array<() => void>;
    setAttribute(n: string, v: string): void;
    appendChild(c: N): void;
    addEventListener(t: string, l: () => void): void;
    remove(): void;
  };
  const make = (tag: string): N => ({
    tag,
    className: "",
    textContent: null,
    attrs: {},
    children: [],
    removed: false,
    clicks: [],
    setAttribute(n, v) {
      this.attrs[n] = v;
    },
    appendChild(c) {
      this.children.push(c);
    },
    addEventListener(_t, l) {
      this.clicks.push(l);
    },
    remove() {
      this.removed = true;
    },
  });
  const body = make("body");
  return { doc: { createElement: make, body }, body };
}

const walk = (n: { children: unknown[] }, out: unknown[] = []): unknown[] => {
  for (const c of n.children as Array<{ children: unknown[] }>) {
    out.push(c);
    walk(c, out);
  }
  return out;
};

test("banner: equal buttons, records the choice and disappears", () => {
  const { a, calls } = readyAnalytics();
  const { doc, body } = fakeDocument();
  const el = mountConsentBanner(doc, a, { privacyHref: "/privacy" });
  assert.ok(el);
  const nodes = walk(body) as Array<{ tag: string; className: string; textContent: string; attrs: Record<string, string>; clicks: Array<() => void> }>;
  const buttons = nodes.filter((n) => n.tag === "button");
  assert.equal(buttons.length, 2);
  assert.equal(buttons[0].className, buttons[1].className, "same component for accept and decline");
  assert.deepEqual(
    buttons.map((b) => b.textContent),
    [BANNER_TEXT.decline, BANNER_TEXT.allow],
  );
  assert.ok(nodes.some((n) => n.tag === "a" && n.attrs.href === "/privacy"));
  buttons[0].clicks[0]();
  assert.equal(a.consent.state(), "denied");
  assert.equal((el as unknown as { removed: boolean }).removed, true);
  assert.deepEqual(calls.at(-1), ["track", "consent_change", { choice: "denied" }]);
  assert.equal(mountConsentBanner(doc, a, { privacyHref: "/privacy" }), null, "not shown again once answered");
  assert.ok(mountConsentBanner(doc, a, { privacyHref: "/privacy", force: true }), "the privacy page can reopen it");
});

test("CSP: analytics needs only 'self'", () => {
  for (const sources of Object.values(ANALYTICS_CSP)) assert.deepEqual(sources, ["'self'"]);
  const merged = mergeCsp(PAGE_CSP_BASELINE, ANALYTICS_CSP);
  const header = serializeCsp(merged);
  assert.doesNotMatch(header, /https?:|unsafe-inline|unsafe-eval|\*/);
  assert.match(header, /connect-src 'self'/);
  assert.match(header, /frame-ancestors 'none'/);
});

test("before-send follows consent live and enforces the catalogue around track()", () => {
  const f = fakeEnv();
  const a = createAnalytics(f.env);
  const hook = f.win[BEFORE_SEND] as (t: string, p: Record<string, unknown>) => Record<string, unknown> | false;
  const vid = a.consent.set("granted");
  assert.equal((hook("event", { url: "/", id: "stale" }) as Record<string, unknown>).id, vid);
  a.consent.set("denied");
  const after = hook("event", { url: "/", id: vid }) as Record<string, unknown>;
  assert.equal("id" in after, false, "a decline stops the ID on the very next payload");
  assert.equal(hook("event", { url: "/", name: "signup", data: { email: "a@b.c" } }), false, "uncatalogued event");
  assert.deepEqual((hook("event", { url: "/", name: "cta_click", data: { cta: "hero", email: "a@b.c" } }) as Record<string, unknown>).data, { cta: "hero" });
  assert.equal("data" in (hook("event", { url: "/", data: { x: 1 } }) as Record<string, unknown>), false, "page views carry no data");
  assert.equal(hook("identify", { data: {} }), false, "identify with neither ID nor reference");
});

test("the tracker's own Web Vitals report stays off: vitals.ts sends them", () => {
  const f = fakeEnv();
  createAnalytics(f.env).start();
  f.timers.forEach((t) => t());
  assert.equal("data-performance" in f.scripts[0].attrs, false);
});

// A PerformanceObserver stand-in: each observer is told its entry type, and
// the test delivers entries by type.
function fakeVitals(opts: { width?: number; hidden?: boolean; types?: string[]; net?: string } = {}) {
  const observers: Array<{ type: string; cb: (l: { getEntries(): unknown[] }) => void; pending: unknown[] }> = [];
  const listeners: Record<string, Array<() => void>> = {};
  const doc = {
    visibilityState: opts.hidden ? "hidden" : "visible",
    addEventListener: (t: string, fn: () => void) => (listeners[t] ??= []).push(fn),
  };
  class PO {
    static supportedEntryTypes = opts.types ?? ["navigation", "paint", "largest-contentful-paint", "layout-shift", "event", "first-input"];
    cb: (l: { getEntries(): unknown[] }) => void;
    rec?: (typeof observers)[number];
    constructor(cb: (l: { getEntries(): unknown[] }) => void) {
      this.cb = cb;
    }
    observe(o: { type: string }) {
      this.rec = { type: o.type, cb: this.cb, pending: [] };
      observers.push(this.rec);
    }
    takeRecords() {
      return this.rec ? this.rec.pending.splice(0) : [];
    }
  }
  const env = {
    innerWidth: opts.width ?? 390,
    navigator: opts.net ? { connection: { effectiveType: opts.net } } : {},
    document: doc,
    addEventListener: (t: string, fn: () => void) => (listeners[t] ??= []).push(fn),
    PerformanceObserver: PO,
  };
  const deliver = (type: string, ...entries: unknown[]) => observers.filter((o) => o.type === type).forEach((o) => o.cb({ getEntries: () => entries }));
  const hold = (type: string, ...entries: unknown[]) => observers.filter((o) => o.type === type).forEach((o) => o.pending.push(...entries));
  const hide = () => {
    doc.visibilityState = "hidden";
    (listeners.visibilitychange ?? []).forEach((l) => l());
    (listeners.pagehide ?? []).forEach((l) => l());
  };
  return { env: env as unknown as VitalsEnv, deliver, hold, hide, observers };
}

test("web vitals: one event per page view when it is first hidden, with rounded values", () => {
  const { a, calls } = readyAnalytics();
  const v = fakeVitals({ width: 390, net: "4g" });
  assert.equal(bindWebVitals(v.env, a, { pageType: "landing", random: () => 0.5 }), true);
  v.deliver("navigation", { startTime: 0, responseStart: 312, activationStart: 0 });
  v.deliver("paint", { name: "first-paint", startTime: 500 }, { name: "first-contentful-paint", startTime: 649 });
  v.deliver("largest-contentful-paint", { startTime: 700 }, { startTime: 1260 });
  // Two shifts in one window (0.03), a lone later one (0.02), one after input.
  v.deliver("layout-shift", { startTime: 1000, value: 0.01 }, { startTime: 1500, value: 0.02 }, { startTime: 9000, value: 0.02 }, { startTime: 9500, value: 0.5, hadRecentInput: true });
  v.deliver("event", { interactionId: 7, startTime: 2000, duration: 48 }, { interactionId: 7, startTime: 2000, duration: 120 }, { startTime: 2100, duration: 900 });
  v.hold("event", { interactionId: 8, startTime: 3000, duration: 230 });
  v.hide();
  v.hide();
  assert.deepEqual(calls, [
    ["track", "web_vitals", { page_type: "landing", device_class: "mobile", connection: "4g", lcp: 1300, inp: 225, cls: 0.03, fcp: 600, ttfb: 300 }],
  ]);
});

test("web vitals: an interaction measured at 0 ms is an INP of 0, not a missing one", () => {
  // Chromium reported a click on the docs sidebar as a first-input entry
  // with an interaction ID and a duration of 0, and no event entry; the
  // report left INP out (the release gate's site browser specs, on a
  // loaded runner).
  const { a, calls } = readyAnalytics();
  const v = fakeVitals({ width: 1440 });
  bindWebVitals(v.env, a, { pageType: "docs" });
  v.deliver("paint", { name: "first-contentful-paint", startTime: 180 });
  v.deliver("first-input", { name: "pointerdown", interactionId: 3867, startTime: 1877, duration: 0 });
  v.hide();
  assert.deepEqual(calls, [["track", "web_vitals", { page_type: "docs", device_class: "desktop", inp: 0, cls: 0, fcp: 200 }]]);
});

test("web vitals: desktop, no INP without an interaction, no CLS where it cannot be observed, TTFB from the listed navigation", () => {
  const { a, calls } = readyAnalytics();
  const v = fakeVitals({ width: 1440, types: ["paint", "largest-contentful-paint"] });
  (v.env as { performance?: unknown }).performance = { getEntriesByType: (t: string) => (t === "navigation" ? [{ startTime: 0, responseStart: 40 }] : []) };
  bindWebVitals(v.env, a, { pageType: "docs" });
  v.deliver("largest-contentful-paint", { startTime: 420 });
  v.hide();
  assert.deepEqual(calls, [["track", "web_vitals", { page_type: "docs", device_class: "desktop", lcp: 400, ttfb: 0 }]]);
});

test("web vitals: sampled out, off, loaded hidden or without the API, nothing is measured", () => {
  const { a } = readyAnalytics();
  assert.equal(bindWebVitals(fakeVitals().env, a, { pageType: "blog", sampleRate: 0.25, random: () => 0.25 }), false);
  assert.equal(bindWebVitals(fakeVitals().env, a, { pageType: "blog", sampleRate: 0 }), false);
  assert.equal(bindWebVitals(fakeVitals({ hidden: true }).env, a, { pageType: "blog" }), false);
  const bare = fakeVitals();
  delete (bare.env as { PerformanceObserver?: unknown }).PerformanceObserver;
  assert.equal(bindWebVitals(bare.env, a, { pageType: "blog" }), false);
  const dnt = readyAnalytics({ dnt: "1" });
  const v = fakeVitals();
  assert.equal(bindWebVitals(v.env, dnt.a, { pageType: "blog_post" }), false);
  assert.equal(v.observers.length, 0, "under Do Not Track nothing is even observed");
  assert.equal(VITALS_SAMPLE_RATE, 1);
});

test("web vitals: the catalogue refuses what the page must never send", () => {
  const ok = validateEvent("web_vitals", { page_type: "blog_post", device_class: "mobile", cls: 0.126, lcp: 1234.6, ua: "Mozilla/5.0", url: "/x" });
  assert.deepEqual(ok, { ok: true, data: { page_type: "blog_post", device_class: "mobile", lcp: 1235, cls: 0.13 } });
  assert.equal(validateEvent("web_vitals", { device_class: "mobile", lcp: 1 }).ok, false, "page type is required");
  assert.equal(validateEvent("web_vitals", { page_type: "admin", device_class: "mobile" }).ok, false);
  assert.equal(validateEvent("web_vitals", { page_type: "docs", device_class: "tablet" }).ok, false);
  assert.equal(validateEvent("web_vitals", { page_type: "docs", device_class: "mobile", connection: "wifi" }).ok, false);
  assert.equal(validateEvent("web_vitals", { page_type: "docs", device_class: "mobile", lcp: -1 }).ok, false);
  assert.equal(validateEvent("web_vitals", { page_type: "docs", device_class: "mobile", lcp: 60001 }).ok, false);
  assert.equal(validateEvent("web_vitals", { page_type: "docs", device_class: "mobile", cls: 11 }).ok, false);
  assert.equal(validateEvent("web_vitals", { page_type: "docs", device_class: "mobile", inp: "200" }).ok, false);
});

test("the banner is not shown under Do Not Track", () => {
  const f = fakeEnv({ dnt: "1" });
  const a = createAnalytics(f.env);
  const { doc } = fakeDocument();
  assert.equal(mountConsentBanner(doc, a, { privacyHref: "/privacy", force: true }), null);
  assert.equal(a.active(), false);
});

test("turning on Do Not Track deletes a previously granted visitor ID", () => {
  const st = memoryStorage();
  createConsentStore(st, random).set("granted");
  assert.equal(st.map.has(VISITOR_KEY), true);
  createAnalytics(fakeEnv({ dnt: "1", storage: st }).env);
  assert.equal(st.map.has(VISITOR_KEY), false);
});
