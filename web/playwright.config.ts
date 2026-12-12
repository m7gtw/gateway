import { existsSync } from "node:fs";
import { resolve } from "node:path";
import { defineConfig } from "@playwright/test";

// The wrapper owns this private state path and verifies teardown afterward.
const statePath = process.env.CONSOLE_PREVIEW_STATE_FILE;
const baseURL = process.env.PLAYWRIGHT_TEST_BASE_URL;
if (!statePath || !baseURL)
  throw new Error("Use npm run test:browser for an owned preview");

// The complete inventory still runs on push. Delivery exercises the critical
// operator journeys and every browser spec modified by the change.
const policy = process.env.CI_CONSOLE_POLICY
  ? JSON.parse(process.env.CI_CONSOLE_POLICY)
  : undefined;
const journeys = [
  "console",
  "token-login",
  "native-mfa",
  "key-policy",
  "provider-auth",
  "quotas",
  "quota-finance",
  "routing",
  "guardrails",
  "request-log-columns",
].map((name) => `web/tests/browser/${name}.spec.mjs`);
const selected: string[] | undefined =
  policy && !policy.extended
    ? [...new Set<string>([...journeys, ...policy.changed_specs])]
    : undefined;
for (const spec of selected ?? []) {
  if (
    !spec.startsWith("web/tests/browser/") ||
    !existsSync(resolve("..", spec))
  )
    throw new Error(`Missing delivery browser spec: ${spec}`);
}

export default defineConfig({
  testDir: "./tests/browser",
  ...(selected && { testMatch: selected.map((spec) => resolve("..", spec)) }),
  fullyParallel: true,
  // Two: on the CI's 4-vCPU runner four workers made a shard slower (24
  // minutes against 19) and timed tests out; the release jobs shard instead.
  workers: 2,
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
    // The hosted run captures the retried execution and screenshots each failure.
    trace: process.env.GITHUB_ACTIONS ? "on-first-retry" : "retain-on-failure",
    screenshot: "only-on-failure",
    // Filter panels open collapsed and remember the user's choice.
    // The suite starts with them open; filter-panel.spec covers the collapsed default.
    storageState: statePath,
  },
});
