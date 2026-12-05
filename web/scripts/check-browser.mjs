// Fail once before the suite when its selected browser cannot launch.
import { chromium } from "@playwright/test";
const browser = await chromium.launch({
  channel: process.env.PLAYWRIGHT_CHANNEL || "chromium",
});
await browser.close();
