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

export default defineConfig({
  testDir: "./tests/docs-site",
  fullyParallel: true,
  workers: 2,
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
