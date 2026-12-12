import { readFileSync } from "node:fs";
import { test, expect } from "../browser/audited.mjs";
import { auditLayout } from "../browser/layout-probe.mjs";

// The hosted documentation site as Cloudflare Pages serves it, from the
// deploy directory site/dist/ with its _headers and _redirects
// (playwright.docs.config.mjs).
// Every test ends with the suite's layout audit (audited.mjs): the page it
// left open, at 1440, 1280 and 390 px, in the light and the dark theme.

const roles = JSON.parse(
  readFileSync(new URL("../../../design-tokens/tokens.json", import.meta.url)),
).color.roles;
const rgb = (hex) => {
  const n = parseInt(hex.slice(1, 7), 16);
  return `rgb(${n >> 16}, ${(n >> 8) & 255}, ${n & 255})`;
};
const background = { light: rgb(roles.bg.light), dark: rgb(roles.bg.dark) };

// Anything the page policy refused, and any script error, fails the test.
function watch(page) {
  const problems = [];
  page.on("console", (message) => {
    if (/Content Security Policy|Refused to/i.test(message.text()))
      problems.push(message.text());
  });
  page.on("pageerror", (error) => problems.push(error.message));
  return problems;
}

const pages = [
  "/docs/",
  "/docs/start/quickstart/",
  "/docs/api/models/",
  "/docs/api/schemas/m/",
  "/docs/benchmarks/reproduction/",
];

// One test per page and theme, so each has its own time and its own audit
// at the end (of that page, at the three widths in both themes). They were
// one test per theme and width that walked the five pages and ended on the
// last, the benchmark page, the longest of the site: the audit after it, six
// passes over that one page, took 21 s on two CPUs beside the test's own
// 7 s, and ran past the fixture's 60 s on the CI runners (2026-12-12: "Fixture
// layoutAudit timeout of 60000ms exceeded during teardown", all four tests
// on one branch). A page that grows now slows only its own tests, the page
// that is slow is named by the test that fails, and the four other pages
// get the audit at the end too. On the same two CPUs the benchmark page's
// test takes 3 s and the audit after it about 8 s; the ten tests take 49 s
// one at a time, where the four took 72 s one at a time and 55 s two at a
// time.
for (const path of pages)
  for (const theme of ["light", "dark"])
    test(`${path} renders whole in the ${theme} theme at 1440 and 390 px`, async ({
      page,
    }) => {
      const problems = watch(page);
      await page.addInitScript(
        (value) => window.localStorage.setItem("starlight-theme", value),
        theme,
      );
      for (const width of [1440, 390]) {
        await page.setViewportSize({ width, height: 900 });
        const response = await page.goto(path);
        expect(response.status(), `${width}px`).toBe(200);
        await expect(page.locator("html")).toHaveAttribute("data-theme", theme);
        expect(
          await page.evaluate(
            () => getComputedStyle(document.body).backgroundColor,
          ),
          `${width}px`,
        ).toBe(background[theme]);
        await expect(page.locator("h1")).toHaveCount(1);
        expect(await auditLayout(page), `${width}px`).toEqual([]);
      }
      expect(problems).toEqual([]);
    });

test("a fresh reader gets light, and the toggle switches and keeps the theme", async ({
  page,
}) => {
  const problems = watch(page);
  await page.emulateMedia({ colorScheme: "dark" });
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/docs/start/quickstart/");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  const picker = page.locator("header starlight-theme-select select");
  await picker.selectOption("dark");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  expect(
    await page.evaluate(() => getComputedStyle(document.body).backgroundColor),
  ).toBe(background.dark);
  await page.reload();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await page
    .locator("header starlight-theme-select select")
    .selectOption("auto");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await page.emulateMedia({ colorScheme: "light" });
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  expect(problems).toEqual([]);
});

test("the toggle works from the phone menu", async ({ page }) => {
  const problems = watch(page);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/docs/features/guardrails/");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  await page.getByRole("button", { name: "Menu" }).click();
  await page
    .locator("#starlight__sidebar starlight-theme-select select")
    .selectOption("dark");
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  await page.getByRole("button", { name: "Menu" }).click();
  expect(problems).toEqual([]);
});

test("Pages headers, the landing page at the root and the 404 page", async ({
  page,
  request,
}) => {
  const root = await request.get("/", { maxRedirects: 0 });
  expect(root.status()).toBe(200);
  expect(root.headers()["content-security-policy"]).toContain(
    "frame-src https://challenges.cloudflare.com",
  );
  const html = await request.get("/docs/start/quickstart/");
  const headers = html.headers();
  expect(headers["content-security-policy"]).toContain(
    "frame-ancestors 'none'",
  );
  expect(headers["content-security-policy"]).toContain("connect-src 'self'");
  expect(headers["strict-transport-security"]).toBe("max-age=31536000");
  expect(headers["x-content-type-options"]).toBe("nosniff");
  expect(headers["cache-control"]).toBe("public, max-age=0, must-revalidate");
  const asset = (await html.text()).match(/\/docs\/_astro\/[^"]+\.css/)[0];
  expect((await request.get(asset)).headers()["cache-control"]).toBe(
    "public, max-age=31536000, immutable",
  );
  expect((await request.get("/llms.txt")).headers()["content-type"]).toBe(
    "text/plain; charset=utf-8",
  );
  expect((await request.get("/_m7/s.js")).status()).toBe(404);

  const problems = watch(page);
  const missing = await page.goto("/docs/no-such-page/");
  expect(missing.status()).toBe(404);
  await expect(page.locator("h1")).toHaveText("Page not found");
  await expect(page.locator('meta[name="robots"]')).toHaveAttribute(
    "content",
    "noindex",
  );
  expect(problems).toEqual([]);
});

// On a phone the theme button sits beside the menu button, inside the header
// pill, and so does the menu button.
test("the phone header has a theme button beside the menu, both inside the pill", async ({
  page,
}) => {
  await page.setViewportSize({ width: 393, height: 852 });
  await page.goto("/docs/start/quickstart/");
  const pill = await page.locator("header.header").boundingBox();
  const menu = await page.locator(".sl-menu-button").boundingBox();
  const theme = page.locator("[data-m7-docs-theme]");
  const button = await theme.boundingBox();
  expect(menu.x + menu.width).toBeLessThanOrEqual(pill.x + pill.width - 4);
  expect(button.x + button.width).toBeLessThanOrEqual(menu.x);
  await theme.click();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "dark");
  expect(
    await page.evaluate(() => localStorage.getItem("starlight-theme")),
  ).toBe("dark");
});
