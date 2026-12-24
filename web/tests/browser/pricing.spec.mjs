import { test, expect } from "./audited.mjs";
import {
  expectInsightPresentation,
  insightPresentation,
} from "./visualChecks.mjs";
import { openFold, fixtures } from "./fixtures.mjs";

async function openPricing(page, unavailable = false, adjustments = undefined) {
  const config = structuredClone(fixtures.config);
  config.features.automatic_price_catalog = true;
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      await route.fulfill({
        status: 405,
        json: { error: { message: "Fixtures reject writes" } },
      });
      return;
    }
    if (path === "/pricing") {
      if (unavailable) {
        await route.fulfill({
          status: 503,
          json: { error: { message: "Unavailable" } },
        });
        return;
      }
      await route.fulfill({
        json: {
          generated_at: "2026-10-23T20:00:00Z",
          currency: "USD",
          unit: "per_million_text_tokens",
          adjustments,
          items: [
            {
              alias: "chat-default",
              provider_id: "official",
              model_id: "model-test",
              status: "available",
              source: "cost_map",
              source_url: "https://example.com/pricing",
              fetched_at: "2026-10-23T19:59:00Z",
              stale: false,
              input_per_million: "0.15",
              output_per_million: "0.6",
              manual_fallback: false,
              parameters: ["temperature"],
              metadata_source: "cost_map",
              metadata_source_url: "https://example.com/model-metadata",
              metadata_fetched_at: "2026-10-23T19:59:00Z",
              metadata_stale: true,
              published_pricing: { input_cost_per_token: "0.00000015" },
            },
            {
              alias: "d3-flash",
              provider_id: "vllm_sr",
              model_id: "vllm-sr/d3-flash",
              status: "available",
              source: "provider_docs",
              source_url: "https://decision.vllm-sr.ai/",
              confidence: "provider_published",
              stale: false,
              input_per_million: "0",
              output_per_million: "0",
              manual_fallback: false,
            },
            {
              alias: "unpriced-test",
              provider_id: "custom",
              model_id: "private",
              status: "unknown",
              reason: "no_verified_catalog_source",
              stale: false,
              manual_fallback: false,
            },
          ],
        },
      });
      return;
    }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/catalog/models"
              ? fixtures.catalog
              : path === "/keys"
                ? { data: fixtures.keys }
                : path === "/teams"
                  ? { data: fixtures.teams }
                  : path === "/users"
                    ? { data: fixtures.users }
                    : { items: [], has_more: false, next_offset: 0 };
    await route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await nav.isVisible()) await nav.click();
  await page
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  if (await nav.isVisible()) {
    await expect(nav).toHaveAttribute("aria-expanded", "false");
    await expect
      .poll(async () =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  }
  await openFold(
    page.locator("details.catalog-fold"),
    "Automatic model pricing",
  );
  return page.getByRole("region", { name: "Automatic model pricing" });
}

test("automatic pricing shows source and unknown, filtering never represents missing rates as free", async ({
  page,
}) => {
  const panel = await openPricing(page);
  await expect(
    panel.getByText("$0.15 input · $0.6 output / 1M text tokens", {
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    panel.getByText("Price unknown · no verified catalog source", {
      exact: true,
    }),
  ).toBeVisible();
  await panel.getByLabel("Price availability").selectOption("unknown");
  await expect(panel.getByText("unpriced-test", { exact: true })).toBeVisible();
  await expect(panel.getByText("chat-default", { exact: true })).toHaveCount(0);
  await panel.getByLabel("Price availability").selectOption("available");
  await expect(
    panel.getByText("Published source", { exact: true }).first(),
  ).toHaveAttribute("href", "https://example.com/pricing");
  // A free API is priced from the provider's own page, and says so.
  const free = panel.locator(".insight-row").filter({ hasText: "d3-flash" });
  await expect(free).toContainText(
    "Free API, per the provider's own page · Published by the provider",
  );
  await expect(free.getByText("Published source")).toHaveAttribute(
    "href",
    "https://decision.vllm-sr.ai/",
  );
  await panel
    .getByText("Published parameters & rates", { exact: true })
    .click();
  await expect(panel.getByText("temperature", { exact: true })).toBeVisible();
  await expect(
    panel.getByText("Metadata source: cost_map", { exact: false }),
  ).toContainText("Stale snapshot");
  await expect(
    panel.getByText("Metadata source link", { exact: true }),
  ).toHaveAttribute("href", "https://example.com/model-metadata");
});

test("automatic pricing failure is explicit and does not fabricate zero rates", async ({
  page,
}) => {
  const panel = await openPricing(page, true);
  await expect(panel.getByRole("alert")).toContainText("Pricing unavailable");
  await expect(panel.getByText("$0 input", { exact: false })).toHaveCount(0);
});

for (const width of [1440, 632, 390]) {
  test(`pricing keeps styled actions, title and section spacing at ${width}px`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const panel = await openPricing(page);
    await expect(
      panel.getByRole("heading", {
        name: "Automatic model pricing",
        exact: true,
      }),
    ).toBeVisible();
    await expectInsightPresentation(panel);
    await panel.screenshot({ path: testInfo.outputPath("pricing-panel.png") });
    // Inverse: restore the native button and touching sections from the report.
    await panel.evaluate((el) => {
      el.querySelector("header > button").removeAttribute("class");
      el.style.marginTop = "0";
    });
    const broken = await insightPresentation(panel);
    expect(broken.native).toBe(true);
    expect(broken.radius).toBeLessThan(8);
    expect(broken.previousGap).toBeLessThan(20);
  });
}

// The pricing panel states the discounts and margins applied to
// valued usage, and says nothing when there are none.
test("pricing shows provider discounts and margins", async ({ page }) => {
  const panel = await openPricing(page, false, {
    discounts: { openai: 0.1 },
    margins: { global: { percent: 0.2 }, anthropic: { fixed_usd: 0.001 } },
  });
  await expect(panel.getByLabel("Cost adjustments")).toHaveText(
    /10% off openai · 20% margin on every provider · US\$ 0.001 per request on anthropic: the discount first, then the margin/,
  );
});

test("pricing without adjustments has no adjustment line", async ({ page }) => {
  const panel = await openPricing(page);
  await expect(panel.getByLabel("Cost adjustments")).toHaveCount(0);
});
