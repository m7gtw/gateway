import { test, expect } from "./audited.mjs";
import { fixtures, navigateRail } from "./fixtures.mjs";
import { playgroundCatalogFixture } from "./playground-helpers.mjs";
import {
  auditLayout,
  auditViewports,
  eachTab,
  everything,
  picture,
  routeFixtures,
} from "./layout-probe.mjs";

// Every page of the rail and every tab of each page, in the
// dark and the light theme, at 1440, 1280 and 390 px, with the audit a reader
// would run by eye: no horizontal scroll, no text cut off or running out of
// its box, nothing drawn over its neighbour, no control out of reach, and no
// text too faint for the ground it sits on. The login is audited too.
//
// The rail is walked twice: with the requests the fixtures do not know
// refused, which shows each page's error or empty state, and with them left
// unanswered, which shows its loading state. layout-audit.spec.mjs walks the
// main screens full of data.

// A step that cannot be taken fails at once, not at the end of the walk.
test.use({ actionTimeout: 10_000 });

const theme = (page, choice) =>
  page.addInitScript(
    (value) => window.localStorage.setItem("starlight-theme", value),
    choice,
  );

// The summary an empty period gets from the analytics API, latencies included.
const emptySummary = {
  requests: 0,
  success: 0,
  errors: 0,
  average_latency_ms: 0,
  p95_latency_ms: 0,
  input_tokens: 0,
  output_tokens: 0,
  token_reports: 0,
  calls: 0,
};
const emptyCatalogFixtures = {
  ...fixtures,
  keys: [],
  events: [],
  report: {
    ...Object.fromEntries(
      Object.entries(fixtures.report).map(([key, value]) => [
        key,
        Array.isArray(value) ? [] : value,
      ]),
    ),
    summary: emptySummary,
    previous_summary: emptySummary,
  },
};

for (const state of ["refused", "loading", "empty catalog"])
  for (const choice of ["dark", "light"])
    for (const { width, height } of auditViewports) {
      // A fresh installation adds one desktop walk to the existing matrix.
      const emptyCatalog = state === "empty catalog";
      if (emptyCatalog && (width !== 1280 || choice !== "light")) continue;
      test(`every rail page and tab holds its layout and contrast, ${state} requests, ${choice} at ${width}px`, async ({
        page,
      }, testInfo) => {
        test.setTimeout(600_000);
        await page.setViewportSize({ width, height });
        await theme(page, choice);
        const config = everything(fixtures);
        if (emptyCatalog) {
          config.providers = [];
          config.models = [];
          config.keys = [];
        }
        await routeFixtures(
          page,
          emptyCatalog ? emptyCatalogFixtures : fixtures,
          { config, pending: state === "loading" },
        );
        if (emptyCatalog) {
          await page.route("**/api/v1/admin/playground/catalog*", (route) =>
            route.fulfill({ json: playgroundCatalogFixture(config) }),
          );
        }
        await page.goto("/ui/");
        await expect(page.locator(".content h1").first()).toBeVisible();
        await expect(page.locator("html")).toHaveAttribute(
          "data-theme",
          choice,
        );
        // The page's own requests settle before the audit measures it. A
        // request left unanswered never does, so that walk waits for the
        // page to draw instead.
        const drawn = () =>
          state === "loading"
            ? page.waitForTimeout(150)
            : page.waitForLoadState("networkidle");
        const rail = page.locator(".sidebar nav");
        const labels = await rail
          .locator(".nav-item:not([aria-haspopup])")
          .filter({ hasNotText: /^And more…$/ })
          .evaluateAll((items) => items.map((item) => item.textContent.trim()));
        // The fixtures' own flags alone show fifteen entries.
        expect(labels.length).toBeGreaterThan(25);
        const findings = {};
        const audit = async (name) => {
          // A page that failed to render would pass any layout audit.
          await expect(
            page.getByText(/This page failed to render/),
          ).toHaveCount(0);
          const found = await auditLayout(page);
          if (!found.length) return;
          findings[name] = found;
          await picture(page, testInfo, name);
        };
        for (const label of labels) {
          await navigateRail(page, label);
          await drawn();
          if (emptyCatalog) {
            if (label === "Providers") {
              await expect(
                page.getByText("No providers configured"),
              ).toBeVisible();
              await expect(
                page.getByRole("button", { name: "Add provider", exact: true }),
              ).toBeVisible();
            } else if (
              ["Home", "Model catalog", "Playground"].includes(label)
            ) {
              await expect(
                page.getByRole("link", { name: "Add a provider", exact: true }),
              ).toHaveAttribute("href", "#/providers");
              if (label === "Playground") {
                await expect(
                  page.locator(".playground-page > .playground-status"),
                ).toContainText("No model aliases configured");
                const { top, bottom } = await page.evaluate(() => {
                  const chat = document
                    .querySelector(".playground-chat")
                    .getBoundingClientRect();
                  const trace = document
                    .querySelector(".playground-inspector")
                    .getBoundingClientRect();
                  return {
                    top: Math.abs(chat.top - trace.top),
                    bottom: Math.abs(chat.bottom - trace.bottom),
                  };
                });
                expect(top).toBeLessThanOrEqual(2);
                expect(bottom).toBeLessThanOrEqual(2);
              }
            }
          }
          await audit(label);
          // Every tab of the page, and the tabs a tab reveals.
          await eachTab(page, (trail) => audit(`${label} / ${trail}`), drawn);
        }
        if (width < 851)
          await page.getByRole("button", { name: "Open navigation" }).click();
        await rail
          .getByRole("button", { name: "And more…", exact: true })
          .click();
        await expect(
          page.getByRole("dialog", { name: "And more…" }),
        ).toBeVisible();
        await audit("And more…");
        await page.keyboard.press("Escape");
        expect(findings, JSON.stringify(findings)).toEqual({});
        await page.unrouteAll({ behavior: "ignoreErrors" });
      });
    }

for (const choice of ["dark", "light"])
  for (const { width, height } of auditViewports) {
    test(`the login holds its layout and contrast, ${choice} at ${width}px`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height });
      await theme(page, choice);
      await routeFixtures(page, fixtures, { login: true });
      await page.goto("/ui/");
      await expect(page.locator(".login-card h1")).toBeVisible();
      await expect(page.locator("html")).toHaveAttribute("data-theme", choice);
      expect(await auditLayout(page)).toEqual([]);
      // The card is whole inside the window.
      const card = await page.locator(".login-card").boundingBox();
      expect(card.x).toBeGreaterThanOrEqual(0);
      expect(card.x + card.width).toBeLessThanOrEqual(width);
    });
  }

// What opens over a page is audited too: the request drawer, the key row's
// Manage menu (on the last row, where a clipped list would cut it off), and
// the theme menu. Each must be whole inside the window.
for (const choice of ["dark", "light"])
  for (const { width, height } of auditViewports)
    test(`drawers and menus hold their layout and contrast, ${choice} at ${width}px`, async ({
      page,
    }) => {
      await page.setViewportSize({ width, height });
      await theme(page, choice);
      await routeFixtures(page, fixtures);
      const inside = async (locator) => {
        const box = await locator.boundingBox();
        expect(box.x).toBeGreaterThanOrEqual(0);
        expect(box.y).toBeGreaterThanOrEqual(0);
        expect(box.x + box.width).toBeLessThanOrEqual(width);
        expect(box.y + box.height).toBeLessThanOrEqual(height);
      };
      const audit = async () => expect(await auditLayout(page)).toEqual([]);
      // The last key row: its menu has no room below inside the list.
      await page.goto("/ui/#/keys");
      const rows = page.locator(".identity-list .identity-row");
      await expect(rows).toHaveCount(fixtures.keys.length);
      const last = rows.last();
      await last.getByRole("button", { name: /^Manage / }).click();
      const menu = page.getByRole("group", { name: /^Manage / });
      await expect(menu).toBeVisible();
      await inside(menu);
      // Every action can be reached: the last one is on top at its centre.
      const action = menu.getByRole("button").last();
      const hit = await action.evaluate((el) => {
        const r = el.getBoundingClientRect();
        const at = document.elementFromPoint(
          r.x + r.width / 2,
          r.y + r.height / 2,
        );
        return el === at || el.contains(at);
      });
      expect(hit).toBe(true);
      await audit();
      await page.keyboard.press("Escape");
      await expect(menu).toBeHidden();
      // The theme menu.
      await page.getByRole("button", { name: /^Theme: / }).click();
      const themes = page.getByRole("menu", { name: "Theme" });
      await inside(themes);
      await audit();
      await page.keyboard.press("Escape");
      // The request drawer.
      await page.goto("/ui/#/logs");
      await expect(page.locator(".content h1")).toHaveAccessibleName(
        "Request logs",
      );
      await page.locator("tbody tr").first().click();
      const drawer = page.locator(".drawer");
      await expect(drawer).toBeVisible();
      await inside(drawer);
      await audit();
    });
