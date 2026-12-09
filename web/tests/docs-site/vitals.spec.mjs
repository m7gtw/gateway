import { test, expect } from "../browser/audited.mjs";

// Lab vitals on the slow-phone profile of the frontend performance skill
// (skills/frontend-performance/SKILL.md, 2026-11-28): Chromium with the CPU
// slowed 4x, 1.6 Mbps down, 750 kbps up, 150 ms of round trip, a 390 x 844
// screen at DPR 3 with touch. Each page loads cold three times and the median
// must keep the skill's budgets: the landing LCP under 2.0 s and CLS under
// 0.05, a docs or blog page LCP under 2.5 s and CLS under 0.1, and on all no
// task over 250 ms and under 200 ms of total blocking time after the first
// paint. The report also carries each run's transfer in bytes.
// Five runs on 2026-11-28 (a 12-core Apple Silicon machine): the landing's median LCP 644-660
// ms, its longest task 103-119 ms (before the first paint), no blocking time;
// the Quickstart's median LCP 656-748 ms, longest task 0-54 ms; CLS 0 on both.
// The budgets leave room for a slower machine without hiding a real
// regression (a blocking script or a block that shows late fails).
// Also here: the regressions of the optimizations adopted with the gate.

const slowPhone = {
  viewport: { width: 390, height: 844 },
  deviceScaleFactor: 3,
  isMobile: true,
  hasTouch: true,
};

// Runs in the page before anything else: records what the vitals need.
function observe() {
  const v = (window.__vitals = {
    lcp: 0,
    lcpEl: "",
    cls: 0,
    shifts: [],
    long: [],
  });
  const watch = (type, fn) =>
    new PerformanceObserver((list) => list.getEntries().forEach(fn)).observe({
      type,
      buffered: true,
    });
  watch("largest-contentful-paint", (e) => {
    v.lcp = e.startTime;
    v.lcpEl = e.element
      ? `${e.element.tagName.toLowerCase()}.${e.element.className}`
      : "";
  });
  watch("layout-shift", (e) => {
    if (e.hadRecentInput) return;
    v.cls += e.value;
    for (const s of e.sources || [])
      if (s.node?.tagName)
        v.shifts.push(`${s.node.tagName.toLowerCase()}.${s.node.className}`);
  });
  watch("longtask", (e) =>
    v.long.push({ start: e.startTime, duration: e.duration }),
  );
}

async function coldLoad(browser, baseURL, path) {
  const context = await browser.newContext({ ...slowPhone, baseURL });
  const page = await context.newPage();
  await page.addInitScript(observe);
  const cdp = await context.newCDPSession(page);
  await cdp.send("Network.enable");
  // Bytes over the wire for the load, every resource counted.
  let transfer = 0;
  cdp.on("Network.loadingFinished", (e) => (transfer += e.encodedDataLength));
  await cdp.send("Network.setCacheDisabled", { cacheDisabled: true });
  await cdp.send("Network.emulateNetworkConditions", {
    offline: false,
    latency: 150,
    downloadThroughput: (1.6 * 1024 * 1024) / 8,
    uploadThroughput: (750 * 1024) / 8,
  });
  await cdp.send("Emulation.setCPUThrottlingRate", { rate: 4 });
  const response = await page.goto(path, { waitUntil: "load" });
  expect(response.status(), path).toBe(200);
  // At rest after the load: a block that shows late or a page that moves on
  // its own lands in this window.
  await page.waitForTimeout(3000);
  const result = await page.evaluate(() => {
    const v = window.__vitals;
    const fcp =
      performance.getEntriesByName("first-contentful-paint")[0]?.startTime ?? 0;
    return {
      lcp: Math.round(v.lcp),
      lcpEl: v.lcpEl,
      cls: Number(v.cls.toFixed(4)),
      shifts: [...new Set(v.shifts)],
      longest: Math.round(Math.max(0, ...v.long.map((l) => l.duration))),
      blocking: Math.round(
        v.long
          .filter((l) => l.start > fcp)
          .reduce((sum, l) => sum + Math.max(0, l.duration - 50), 0),
      ),
    };
  });
  await context.close();
  return { ...result, transfer };
}

const median = (runs, key) =>
  runs.map((r) => r[key]).sort((a, b) => a - b)[Math.floor(runs.length / 2)];

// The blog keeps the docs row: LCP under 2.5 s, CLS under 0.1.
for (const { path, lcp, cls } of [
  { path: "/", lcp: 2000, cls: 0.05 },
  { path: "/docs/start/quickstart/", lcp: 2500, cls: 0.1 },
  { path: "/blog/", lcp: 2500, cls: 0.1 },
  { path: "/blog/reindexing-only-what-changed/", lcp: 2500, cls: 0.1 },
])
  test(`${path} keeps the lab vitals budgets on a slow phone`, async ({
    browser,
    browserName,
  }, info) => {
    test.skip(
      browserName !== "chromium",
      "CPU and network throttling need Chromium's DevTools protocol",
    );
    test.setTimeout(120_000);
    const runs = [];
    for (let i = 0; i < 3; i++)
      runs.push(await coldLoad(browser, info.project.use.baseURL, path));
    const summary = JSON.stringify(runs);
    // The numbers, in the report: how far each run sits from its budget.
    info.annotations.push({ type: "vitals", description: summary });
    expect(median(runs, "lcp"), `LCP (ms) ${summary}`).toBeLessThan(lcp);
    expect(median(runs, "cls"), `CLS ${summary}`).toBeLessThan(cls);
    expect(
      median(runs, "longest"),
      `longest task (ms) ${summary}`,
    ).toBeLessThan(250);
    expect(
      median(runs, "blocking"),
      `total blocking time (ms) ${summary}`,
    ).toBeLessThan(200);
  });

// Speculation rules: hovering the Quickstart link fetches its page ahead of
// the click, as a prefetch, and the landing's CSP allows the rules.
test("the landing prefetches the Quickstart on hover", async ({
  browser,
  browserName,
}, info) => {
  test.skip(
    browserName !== "chromium",
    "speculation rules are a Chromium feature",
  );
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
    baseURL: info.project.use.baseURL,
  });
  const page = await context.newPage();
  const violations = [];
  page.on(
    "console",
    (m) =>
      /Content Security Policy|speculation/i.test(m.text()) &&
      violations.push(m.text()),
  );
  const prefetched = page.waitForRequest(
    (r) =>
      new URL(r.url()).pathname === "/docs/start/quickstart/" &&
      /prefetch/.test(r.headers()["sec-purpose"] || ""),
    { timeout: 10_000 },
  );
  await page.goto("/");
  await page.locator("[data-m7-cta=hero-quickstart]").hover();
  await prefetched;
  expect(violations).toEqual([]);
  await context.close();
});

// Docs images: their size, lazy loading and the WebP beside them.
test("a docs image has its size, loads lazily and offers a WebP", async ({
  page,
  request,
}) => {
  await page.goto("/docs/design/cards/");
  const img = page.locator("main picture img").first();
  await expect(img).toHaveAttribute("width", /^\d+$/);
  await expect(img).toHaveAttribute("height", /^\d+$/);
  await expect(img).toHaveAttribute("loading", "lazy");
  const webp = await page
    .locator("main picture source[type='image/webp']")
    .first()
    .getAttribute("srcset");
  const response = await request.get(webp);
  expect(response.status()).toBe(200);
  expect(response.headers()["content-type"]).toBe("image/webp");
});

// Back/forward cache: going back to the landing or a docs page restores it
// from memory, with no reload. Playwright starts Chromium with the cache off,
// so this test starts its own without that switch. An unload handler or a
// no-store header would fail it.
test("the landing, the docs and the blog come back from the back/forward cache", async ({
  playwright,
  browserName,
}, info) => {
  test.skip(
    browserName !== "chromium",
    "Playwright's WebKit keeps no page cache",
  );
  const browser = await playwright.chromium.launch({
    channel: info.project.use.channel,
    ignoreDefaultArgs: ["--disable-back-forward-cache"],
  });
  for (const [from, to] of [
    ["/", "/docs/"],
    ["/blog/", "/blog/reindexing-only-what-changed/"],
    ["/", "/docs/start/quickstart/"],
    ["/docs/", "/docs/start/quickstart/"],
  ]) {
    const context = await browser.newContext({
      baseURL: info.project.use.baseURL,
    });
    const page = await context.newPage();
    await page.goto(from);
    await page.evaluate(() => (window.__kept = true));
    await page.goto(to);
    // A page restored from the cache fires no load event.
    await page.goBack({ waitUntil: "commit" });
    await expect
      .poll(() => page.evaluate(() => window.__kept === true), {
        message: `${from} after ${to}`,
      })
      .toBe(true);
    await context.close();
  }
  await browser.close();
});
