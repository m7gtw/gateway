// Fail once before a suite when one of its browsers cannot launch. The
// arguments name the engines a suite runs (chromium by default); Chromium
// takes PLAYWRIGHT_CHANNEL, as the suites do.
import { chromium, webkit } from "@playwright/test";
const engines = { chromium, webkit };
const names = process.argv.slice(2);
for (const name of names.length ? names : ["chromium"]) {
  const engine = engines[name];
  if (!engine) {
    console.error(`check-browser: unknown browser ${name}`);
    process.exit(2);
  }
  const browser = await engine.launch(
    name === "chromium"
      ? { channel: process.env.PLAYWRIGHT_CHANNEL || "chromium" }
      : {},
  );
  await browser.close();
}
