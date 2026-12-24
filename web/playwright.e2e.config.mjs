import { defineConfig } from "@playwright/test";

const baseURL = process.env.GATEWAY_E2E_URL;
if (!baseURL) throw new Error("GATEWAY_E2E_URL is required");

export default defineConfig({
  testDir: "./tests/e2e",
  fullyParallel: false,
  workers: 1,
  retries: 0,
  reporter: "line",
  timeout: 20_000,
  expect: { timeout: 8_000 },
  projects: [
    {
      name: "chromium",
      use: {
        browserName: "chromium",
        viewport: { width: 1440, height: 900 },
        baseURL,
        trace: "retain-on-failure",
      },
    },
  ],
});
