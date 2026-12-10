import { defineConfig } from "@playwright/test";

// The wrapper owns this private state path and verifies teardown afterward.
const statePath = process.env.CONSOLE_PREVIEW_STATE_FILE;
const baseURL = process.env.PLAYWRIGHT_TEST_BASE_URL;
if (!statePath || !baseURL)
  throw new Error("Use npm run test:browser for an owned preview");

export default defineConfig({
  testDir: "./tests/browser",
  fullyParallel: true,
  // Two by default; the public CI's release jobs set PLAYWRIGHT_WORKERS to
  // the runner's four vCPUs, which with five shards ends the suite within
  // about 12 minutes per job instead of 19 with two workers and six shards.
  workers: Number(process.env.PLAYWRIGHT_WORKERS) || 2,
  timeout: 30_000,
  // In the public CI a failed test runs once more: passing then, it is
  // reported "flaky" (list and HTML report) and the job passes, so a timing
  // flake no longer fails the release gate but stays visible to fix in a
  // batch. The isolated runner keeps no retry: a flake fails it.
  retries: process.env.GITHUB_ACTIONS ? 1 : 0,
  // GitHub Actions also writes the HTML report (traces, screenshots and the
  // error context of each failure), uploaded when the job fails.
  reporter: process.env.GITHUB_ACTIONS
    ? [["list"], ["html", { open: "never", outputFolder: "playwright-report" }]]
    : "list",
  use: {
    baseURL,
    browserName: "chromium",
    channel: process.env.PLAYWRIGHT_CHANNEL || "chromium",
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
    // Filter panels open collapsed and remember the user's choice.
    // The suite starts with them open; filter-panel.spec covers the collapsed default.
    storageState: statePath,
  },
});
