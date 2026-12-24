import { test, expect } from "./audited.mjs";
import { fixtures, openSettingsGroup } from "./fixtures.mjs";

// Fx_display: the display currency is chosen per user, and a stale
// rate is announced instead of converting.
async function open(page, { stale = false } = {}) {
  const config = structuredClone(fixtures.config);
  config.features.fx_display = true;
  config.admin_user_id = "usr_fx";
  const state = {
    default_display_currency: "USD",
    refresh_interval: "6h0m0s",
    stale_after: "96h0m0s",
    user_currency: "",
    organization_currency: "",
    organization_id: "org_default",
    display: stale
      ? {
          currency: "USD",
          status: "stale",
          chosen: "EUR",
          from: "user",
          rate_date: "2026-10-01",
          notice:
            "The latest exchange rate (2026-10-01) is too old; amounts are shown in USD",
        }
      : { currency: "USD", status: "usd", chosen: "USD", from: "gateway" },
    rates: {
      source: "ecb",
      rate_date: stale ? "2026-10-01" : "2026-11-17",
      fetched_at: "2026-11-17T15:00:00Z",
    },
    currencies: ["BRL", "EUR", "JPY", "USD"],
    ledger_currency: "USD",
  };
  const writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({
        path,
        body: req.postDataJSON(),
        csrf: req.headers()["x-csrf-token"],
      });
      state.user_currency = req.postDataJSON().currency;
      state.display = {
        currency: "EUR",
        status: "ok",
        per_usd: "0.91",
        rate_date: "2026-11-17",
        chosen: "EUR",
        from: "user",
      };
      return route.fulfill({
        json: { scope: "user", id: "usr_fx", currency: "EUR" },
      });
    }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/price-book"
              ? {
                  version: config.version,
                  source: "yaml",
                  prices: config.price_book,
                }
              : path === "/fx"
                ? state
                : { items: [] };
    await route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Settings & sources", exact: true })
    .click();
  await openSettingsGroup(page, "Cost attribution");
  return {
    panel: page.getByRole("region", { name: "Display currency" }),
    writes,
  };
}

for (const width of [1440, 390]) {
  test(`a user chooses a display currency and sees the rate date at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    const { panel, writes } = await open(page);
    await expect(panel.getByText("Latest rate: ECB 2026-11-17")).toBeVisible();
    await expect(
      panel.getByText("refresh every 6h0m0s and go stale after 96h0m0s"),
    ).toBeVisible();
    await panel.getByLabel("My display currency").selectOption("EUR");
    await expect(
      panel.getByText(/Showing EUR \(chosen EUR by user\)/),
    ).toBeVisible();
    expect(writes).toEqual([
      {
        path: "/fx/preference",
        body: { scope: "user", currency: "EUR" },
        csrf: "synthetic-csrf",
      },
    ]);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(0);
  });
}

test("a stale rate shows USD with a notice", async ({ page }) => {
  const { panel } = await open(page, { stale: true });
  await expect(
    panel.getByText(/too old; amounts are shown in USD/),
  ).toBeVisible();
  await expect(
    panel.getByText(/Showing USD \(chosen EUR by user\)/),
  ).toBeVisible();
});
