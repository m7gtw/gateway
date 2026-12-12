import { defineConfig, devices } from "@playwright/test";

// The m7gtw.com site (the docs and the landing pages), checked as Cloudflare
// Pages will serve it: docs-site/scripts/serve-hosted.mjs serves the deploy
// directory site/dist/ with its _headers and _redirects applied (the /api/
// Functions are not served here). Build it first with scripts/build-site.sh;
// then
//   npm --prefix web run test:docs-hosted
// The console suite (playwright.config.ts) needs the preview wrapper; this one
// needs only the static server.
const port = Number(process.env.DOCS_HOSTED_PORT || 4392);

// Playwright matches the project, filename and full test title. Delivery
// covers site contracts, privacy and a mobile interaction on both WebKit
// devices. An edited spec runs in full in every project that owns it.
const policy = process.env.CI_SITE_POLICY
  ? JSON.parse(process.env.CI_SITE_POLICY)
  : undefined;
const deliveryChecks = [
  "blog\\.spec\\.mjs", "analytics\\.spec\\.mjs", "Pages headers",
  "redirect to the English pages", "under Global Privacy Control",
  "steps fold on a phone",
];
for (const path of policy?.site_specs ?? []) {
  const name = path.split("/").at(-1);
  deliveryChecks.push(name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"));
}

export default defineConfig({
  testDir: "./tests/docs-site",
  ...(policy && !policy.extended && !policy.prose && { grep: new RegExp(deliveryChecks.join("|")) }),
  fullyParallel: true,
  // One worker: these specs measure the page with the CPU the browser gets,
  // a browser is several processes and the CI runners have two to four CPUs.
  // The lab vitals slow the page's thread four times, so every millisecond
  // it waits for a CPU counts four: alone on one CPU the landing's longest
  // task was 0 to 93 ms and no page blocked; beside a second test it was 79
  // to 217 ms and the Quickstart blocked for up to 204 ms (the daily run of
  // 2026-12-12 saw 291 ms against 250, and 209 ms against 200). Two WebKit
  // phones on the landing at once ran past their timeouts as well: six of
  // the suite's 114 tests failed on two CPUs with two workers, none with
  // one. The suite is split by --shard instead (eight jobs in the daily
  // run); whole, on two CPUs, it takes 15.3 minutes with one worker and
  // 11.0 with two.
  workers: 1,
  timeout: 60_000,
  reporter: "list",
  outputDir: "test-results/docs-site",
  use: {
    baseURL: `http://127.0.0.1:${port}`,
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
  },
  // The phone checks (tests/docs-site/mobile.spec.mjs) also run in WebKit on
  // two iPhones, a common one and the largest (2026-11-28).
  // The field Web Vitals report (field-vitals.spec.mjs) runs there too.
  projects: [
    {
      name: "chromium",
      use: {
        browserName: "chromium",
        channel: process.env.PLAYWRIGHT_CHANNEL || "chromium",
      },
    },
    ...["iPhone 14 Pro", "iPhone 17 Pro Max"].map((name) => {
      const { defaultBrowserType, ...device } = devices[name];
      return {
        name: `webkit ${name}`,
        testMatch: /(mobile|field-vitals)\.spec\.mjs$/,
        use: { ...device, browserName: defaultBrowserType },
      };
    }),
  ],
  webServer: {
    command: `node ../docs-site/scripts/serve-hosted.mjs --port ${port} --dir ../site/dist`,
    url: `http://127.0.0.1:${port}/docs/`,
    reuseExistingServer: false,
    timeout: 30_000,
  },
});
