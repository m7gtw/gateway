import { test, expect } from "@playwright/test";

// Field Web Vitals (site/analytics/src/vitals.ts): every page view of the
// landing, the docs and the blog sends one `web_vitals` event when it is
// first hidden, with plausible rounded values, and the page policy holds.
// Runs in Chromium and, on the iPhone profiles, in WebKit.
//
// The client reports only on m7gtw.com, so requests to http://m7gtw.com are
// answered by the local Pages stand-in (route.fetch keeps its headers, the
// CSP included). The Worker's tracker is replaced by a stand-in that does
// what the real one does with an event: runs the page's before-send hook and
// posts the result to /_m7/api/event with a keepalive request. Chromium does
// not show a request made while a page unloads to the test, so the stand-in
// also writes each payload to the origin's storage, where the next page of
// the same origin reads it back.
const tracker = `window.umami = {
  track(name, data) {
    const hook = window.__m7AnalyticsBeforeSend;
    const payload = hook("event", { website: "w", url: location.pathname, name, data });
    if (!payload) return;
    const sent = JSON.parse(localStorage.getItem("__m7sent") || "[]");
    localStorage.setItem("__m7sent", JSON.stringify([...sent, payload]));
    fetch("/_m7/api/event", {
      method: "POST",
      keepalive: true,
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ type: "event", payload }),
    });
  },
  identify() {},
};`;

async function site(page, baseURL) {
  const violations = [];
  page.on("console", (m) => {
    if (/Content Security Policy|Refused to/i.test(m.text()))
      violations.push(m.text());
  });
  await page.context().route("http://m7gtw.com/**", async (route) => {
    const url = new URL(route.request().url());
    if (url.pathname === "/_m7/s.js")
      return route.fulfill({
        status: 200,
        contentType: "text/javascript",
        body: tracker,
      });
    if (url.pathname === "/_m7/api/event")
      return route.fulfill({
        status: 200,
        contentType: "application/json",
        body: "{}",
      });
    // The test hides and leaves pages, which cancels subresource requests in
    // flight; fulfilling one of those throws "Fetch response has been
    // disposed" (seen once under a loaded gate). A cancelled request needs no
    // answer, and the event assertions below still decide the test.
    try {
      const response = await route.fetch({
        url: baseURL + url.pathname + url.search,
      });
      await route.fulfill({ response });
    } catch (error) {
      if (
        !/disposed|closed|Target page, context or browser has been closed/i.test(
          String(error),
        )
      )
        throw error;
    }
  });
  // Every page records CSP violations, which the console may not show.
  await page.addInitScript(() => {
    window.__csp = [];
    document.addEventListener("securitypolicyviolation", (e) =>
      window.__csp.push(`${e.violatedDirective} ${e.blockedURI}`),
    );
  });
  // What the pages of this origin sent so far.
  const sent = () =>
    page
      .evaluate(() => JSON.parse(localStorage.getItem("__m7sent") || "[]"))
      .catch(() => []);
  return { sent, violations };
}

const vitals = (events) => events.filter((e) => e?.name === "web_vitals");

const pages = [
  ["/", "landing"],
  ["/docs/start/quickstart/", "docs"],
  ["/blog/", "blog"],
  ["/blog/a-performance-budget-for-every-surface/", "blog_post"],
];

for (const [path, type] of pages) {
  test(`${type}: one web_vitals event per page view, sent when it is hidden`, async ({
    page,
    baseURL,
    browserName,
  }) => {
    const { sent, violations } = await site(page, baseURL);
    // The browser hands an interaction to PerformanceObserver only after
    // the frame that follows it is presented; a page hidden before that
    // has no INP to report, which is right (the interaction was never
    // measured: leaving at once after the click sends none most of the
    // time). So the test waits until an observer like the page's own (same
    // entry types and threshold) holds the interaction, and the page's
    // observer then has it too, delivered or pending; the time it waits
    // after that is not what makes the INP arrive. (The one INP this spec
    // saw missing on a loaded runner was the tracker's: a click measured
    // at 0 ms was dropped, a defect fixed in vitals.ts.)
    await page.addInitScript(() => {
      window.__interactions = 0;
      for (const [type, extra] of [
        ["event", { durationThreshold: 40 }],
        ["first-input", {}],
      ])
        if (PerformanceObserver.supportedEntryTypes?.includes(type))
          new PerformanceObserver((list) => {
            for (const e of list.getEntries())
              if (e.interactionId) window.__interactions++;
          }).observe({ type, buffered: true, ...extra });
    });
    await page.goto(`http://m7gtw.com${path}`);
    // The tracker arrives 1.5 s after load; nothing is sent while the page
    // is in view.
    await page.waitForFunction(() => window.umami);
    await page.mouse.click(5, 300);
    if (browserName === "chromium")
      await page.waitForFunction(() => window.__interactions > 0);
    await page.waitForTimeout(300);
    expect(vitals(await sent())).toEqual([]);
    expect(await page.evaluate(() => window.__csp)).toEqual([]);

    // Leaving hides the page: exactly one report, for this page.
    await page.goto(`http://m7gtw.com/terms/`);
    const reports = vitals(await sent());
    expect(reports.length).toBe(1);
    const [report] = reports;
    expect(report.url).toBe(path);
    const d = report.data;
    expect(d.page_type).toBe(type);
    const viewport = page.viewportSize();
    expect(d.device_class).toBe(viewport.width <= 760 ? "mobile" : "desktop");
    // Only catalogued fields, rounded into their steps.
    const allowed = [
      "page_type",
      "device_class",
      "connection",
      "lcp",
      "inp",
      "cls",
      "fcp",
      "ttfb",
    ];
    expect(Object.keys(d).filter((k) => !allowed.includes(k))).toEqual([]);
    for (const k of ["lcp", "fcp", "ttfb"])
      if (d[k] !== undefined) {
        expect(d[k] % 100, k).toBe(0);
        expect(d[k], k).toBeLessThan(10000);
      }
    // The landing's CLS was 1.0 here on a busy runner (four daily runs in
    // five on 2026-12-12) while its background was on screen before the
    // page had all arrived; the cause is fixed in the page (landing.css) and
    // has its own test, on any machine, in vitals.spec.mjs.
    // Chromium measures all five. WebKit has no layout-shift entries and
    // leaves CLS out instead of sending a false 0; and a response this test
    // fulfils has responseStart 0 there (a real one does not), so TTFB is
    // left out too.
    expect(d.fcp).toBeGreaterThanOrEqual(0);
    expect(d.lcp).toBeGreaterThanOrEqual(d.fcp);
    if (browserName === "chromium") {
      expect(d.ttfb).toBeLessThanOrEqual(d.fcp);
      expect(d.cls).toBeLessThan(0.1);
      expect(d.inp).toBeLessThan(1000);
      expect(d.inp % 25).toBe(0);
    } else {
      expect(d.cls).toBeUndefined();
    }
    expect(violations).toEqual([]);
  });
}

test("a tab switched away and back reports once, at the first hide", async ({
  page,
  baseURL,
}) => {
  const { sent } = await site(page, baseURL);
  await page.goto("http://m7gtw.com/docs/");
  await page.waitForFunction(() => window.umami);
  const hide = (state) =>
    page.evaluate((state) => {
      Object.defineProperty(document, "visibilityState", {
        configurable: true,
        get: () => state,
      });
      document.dispatchEvent(new Event("visibilitychange"));
    }, state);
  await hide("hidden");
  await hide("visible");
  await hide("hidden");
  await page.goto("http://m7gtw.com/terms/");
  expect(vitals(await sent()).map((e) => e.url)).toEqual(["/docs/"]);
});

test("under Global Privacy Control no vitals leave the page", async ({
  page,
  baseURL,
}) => {
  const { sent } = await site(page, baseURL);
  await page.addInitScript(() =>
    Object.defineProperty(navigator, "globalPrivacyControl", {
      get: () => true,
    }),
  );
  await page.goto("http://m7gtw.com/");
  await page.waitForTimeout(2200);
  await page.goto("http://m7gtw.com/terms/");
  expect(await sent()).toEqual([]);
});
