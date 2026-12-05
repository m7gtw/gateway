// Console load on the slow-phone profile of the frontend performance skill
// Chromium with the CPU slowed 4x,
// 1.6 Mbps down, 750 kbps up, 150 ms of round trip, 390 x 844 at DPR 3 with
// touch. Three cold loads of /ui/ (cache disabled), then three repeat visits
// in a context that keeps its HTTP cache, each reporting first and largest
// contentful paint, bytes over the wire for the document and in all, the
// document's Content-Encoding and status, and the total blocking time after
// the first paint (long tasks over 50 ms) with the longest task of the load.
//
// It measures; it does not gate (the byte budget in the web build does):
//
//   python3 scripts/with-console-preview.py -- node scripts/console-load-vitals.mjs
//
// The wrapper starts the real Go renderer on loopback and sets
// PLAYWRIGHT_TEST_BASE_URL. Pass --runs N to change the number of loads.
import { chromium } from "@playwright/test";

const base = process.env.PLAYWRIGHT_TEST_BASE_URL;
if (!base) throw new Error("run through scripts/with-console-preview.py");
const at = process.argv.indexOf("--runs");
const runs = at > 0 ? Number(process.argv[at + 1]) : 3;

const slowPhone = {
  viewport: { width: 390, height: 844 },
  deviceScaleFactor: 3,
  isMobile: true,
  hasTouch: true,
};

function observe() {
  const v = (window.__vitals = { lcp: 0, long: [] });
  const watch = (type, fn) =>
    new PerformanceObserver((list) => list.getEntries().forEach(fn)).observe({
      type,
      buffered: true,
    });
  watch("largest-contentful-paint", (e) => (v.lcp = e.startTime));
  watch("longtask", (e) =>
    v.long.push({ start: e.startTime, duration: e.duration }),
  );
}

async function load(context, cold) {
  const page = await context.newPage();
  await page.addInitScript(observe);
  const cdp = await context.newCDPSession(page);
  await cdp.send("Network.enable");
  let transfer = 0;
  let documentId = "";
  let documentBytes = 0;
  let encoding = "identity";
  let status = 0;
  cdp.on("Network.responseReceived", (e) => {
    if (e.type !== "Document") return;
    documentId = e.requestId;
    status = e.response.status;
    const headers = Object.fromEntries(
      Object.entries(e.response.headers).map(([k, v]) => [k.toLowerCase(), v]),
    );
    encoding = headers["content-encoding"] || "identity";
  });
  cdp.on("Network.loadingFinished", (e) => {
    transfer += e.encodedDataLength;
    if (e.requestId === documentId) documentBytes = e.encodedDataLength;
  });
  await cdp.send("Network.setCacheDisabled", { cacheDisabled: cold });
  await cdp.send("Network.emulateNetworkConditions", {
    offline: false,
    latency: 150,
    downloadThroughput: (1.6 * 1024 * 1024) / 8,
    uploadThroughput: (750 * 1024) / 8,
  });
  await cdp.send("Emulation.setCPUThrottlingRate", { rate: 4 });
  await page.goto("/ui/", { waitUntil: "load", timeout: 120_000 });
  await page.waitForTimeout(3000);
  const result = await page.evaluate(() => {
    const v = window.__vitals;
    const fcp =
      performance.getEntriesByName("first-contentful-paint")[0]?.startTime ?? 0;
    return {
      fcp: Math.round(fcp),
      lcp: Math.round(v.lcp),
      longest: Math.round(Math.max(0, ...v.long.map((l) => l.duration))),
      blocking: Math.round(
        v.long
          .filter((l) => l.start > fcp)
          .reduce((sum, l) => sum + Math.max(0, l.duration - 50), 0),
      ),
    };
  });
  await page.close();
  return { ...result, status, encoding, documentBytes, transfer };
}

const median = (rows, key) =>
  rows.map((r) => r[key]).sort((a, b) => a - b)[Math.floor(rows.length / 2)];

const browser = await chromium.launch();
const report = { cold: [], repeat: [] };
for (let i = 0; i < runs; i++) {
  const context = await browser.newContext({ ...slowPhone, baseURL: base });
  report.cold.push(await load(context, true));
  await context.close();
}
// A repeat visit: the first load fills the cache, the next ones reuse it.
const warm = await browser.newContext({ ...slowPhone, baseURL: base });
await load(warm, false);
for (let i = 0; i < runs; i++) report.repeat.push(await load(warm, false));
await warm.close();
await browser.close();
for (const kind of ["cold", "repeat"]) {
  const rows = report[kind];
  report[`${kind}_median`] = Object.fromEntries(
    ["fcp", "lcp", "longest", "blocking", "documentBytes", "transfer"].map((k) => [
      k,
      median(rows, k),
    ]),
  );
}
console.log(JSON.stringify(report, null, 2));
