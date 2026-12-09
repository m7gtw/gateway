import { test, expect } from "@playwright/test";

// The hosted docs' analytics wiring (the contract is in site/analytics).
// The client reports only on m7gtw.com, so this browser resolves m7gtw.com to
// the local Pages stand-in and the page is opened at http://m7gtw.com/docs/.
// The Worker's tracker (/_m7/s.js) is not part of the deploy directory; a
// stand-in served through the page's own origin records what the page sends.
const port = Number(process.env.DOCS_HOSTED_PORT || 4392);
test.use({
  launchOptions: {
    args: [
      `--host-resolver-rules=MAP m7gtw.com 127.0.0.1:${port}`,
      // Chrome for Testing on Linux also turns on HTTPS-First by itself:
      // with HttpsUpgrades off alone, http://m7gtw.com was still upgraded
      // and refused (net::ERR_BLOCKED_BY_CLIENT, found in the isolated
      // Linux runner).
      "--disable-features=HttpsUpgrades,HttpsFirstBalancedModeAutoEnable,HttpsFirstModeV2ForTypicallySecureUsers,HttpsFirstModeIncognito",
    ],
  },
});

const tracker = `window.__events = [];
window.umami = {
  track(name, data) { window.__events.push([name, data]); },
  identify() {},
};`;

async function open(page, path) {
  const loads = [];
  await page.route("**/_m7/**", (route) => {
    loads.push(route.request().url());
    return route.fulfill({
      status: 200,
      contentType: "text/javascript",
      body: tracker,
    });
  });
  const response = await page.goto(`http://m7gtw.com${path}`);
  const events = async (name) => {
    await expect
      .poll(() =>
        page.evaluate(
          (name) => (window.__events || []).filter(([n]) => n === name).length,
          name,
        ),
      )
      .toBeGreaterThan(0);
    return page.evaluate(
      (name) => (window.__events || []).filter(([n]) => n === name),
      name,
    );
  };
  return { response, loads, events };
}

test("the tracker loads after the page, and the docs events reach it", async ({
  page,
}) => {
  const { loads, events } = await open(page, "/docs/start/quickstart/");
  // Nothing is requested before the load event and its delay.
  expect(loads).toEqual([]);
  await expect.poll(() => loads.length).toBe(1);
  expect(loads[0]).toBe("http://m7gtw.com/_m7/s.js");

  await page
    .locator("header starlight-theme-select select")
    .selectOption("dark");
  expect(await events("theme_change")).toEqual([
    ["theme_change", { theme: "dark", from: "light" }],
  ]);

  await page.locator(".expressive-code").first().hover();
  await page.locator(".expressive-code .copy button").first().click();
  const [[, copy]] = await events("code_copy");
  expect(copy.block).toBe("quickstart-1");

  await page.getByRole("button", { name: "Search" }).first().click();
  await page.locator(".pagefind-ui__search-input").fill("guardrails");
  await expect(page.locator(".pagefind-ui__result").first()).toBeVisible();
  const [[, search]] = await events("docs_search");
  expect(search.term).toBe("guardrails");
  expect(search.results).toBeGreaterThan(0);
});

test("the 404 page reports its path", async ({ page }) => {
  const { response, events } = await open(page, "/docs/gone/page/");
  expect(response.status()).toBe(404);
  expect(await events("not_found")).toEqual([
    ["not_found", { path: "/docs/gone/page/" }],
  ]);
});

test("a call to action on the home page is reported", async ({ page }) => {
  const { events } = await open(page, "/docs/");
  await page.waitForFunction(() => window.umami);
  // The page stays put, so the event is read where it was recorded.
  await page.evaluate(() =>
    window.addEventListener("click", (event) => event.preventDefault()),
  );
  await page.getByRole("link", { name: "5-minute Quickstart" }).click();
  expect(await events("cta_click")).toEqual([
    ["cta_click", { cta: "docs-quickstart", location: "docs-home" }],
  ]);
});

test("off m7gtw.com nothing is requested", async ({ page, baseURL }) => {
  const loads = [];
  await page.route("**/_m7/**", (route) => {
    loads.push(route.request().url());
    return route.abort();
  });
  await page.goto(`${baseURL}/docs/start/quickstart/`);
  await page.waitForTimeout(2500);
  expect(loads).toEqual([]);
});
