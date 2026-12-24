import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Usage › Savings sums the three drivers and ranks the keys.
const bucket = (requests, tokens, saved, unpriced = 0) => ({
  requests,
  tokens,
  saved_usd: saved,
  unpriced_rows: unpriced,
});

async function selectSavingsTeam(page) {
  const form = page.getByRole("form", {
    name: "Analytics filters",
    exact: true,
  });
  const toggle = form.getByRole("button", { name: /^(Show|Hide) filters$/ });
  if ((await toggle.getAttribute("aria-expanded")) === "false")
    await toggle.click();
  await form.getByLabel("Team", { exact: true }).fill(fixtures.teams[0].id);
  await form
    .getByRole("button", { name: "Apply analytics filters", exact: true })
    .click();
}

async function openSavings(page, { truncated } = {}) {
  const config = structuredClone(fixtures.config);
  config.features.usage_analytics = true;
  config.features.cost_optimization = true;
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    const data =
      path === "/savings"
        ? {
            total: {
              key_id: "",
              total_saved_usd: 0.4,
              gateway_cache: bucket(3, 900, 0.4),
              prompt_caching: bucket(0, 0, 0),
              auto_router: bucket(0, 0, 0),
              note: "Estimates at the current automatic price.",
            },
            keys: [
              {
                key_id: "vk_top",
                total_saved_usd: 0.4,
                gateway_cache: bucket(3, 900, 0.4),
                prompt_caching: bucket(0, 0, 0),
                auto_router: bucket(0, 0, 0),
              },
            ],
            team: "",
            ...(truncated === undefined ? {} : { truncated }),
          }
        : path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : { items: [], data: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/#/analytics");
  await page.locator(".app-shell").waitFor();
  await page.getByRole("tab", { name: "Savings" }).click();
  await selectSavingsTeam(page);
  const panel = page.getByRole("region", { name: "Cost optimization" });
  await expect(
    panel.getByLabel("Keys that saved most").locator("tbody tr"),
  ).toHaveCount(1);
  return panel;
}

// truncated: a storage bound cut the ranking, so the panel says it shows the
// top keys only instead of presenting a partial report as complete.
test("a truncated report says the ranking shows the top keys only", async ({
  page,
}) => {
  const panel = await openSavings(page, { truncated: true });
  await expect(panel.getByRole("note")).toContainText(
    "Showing the top keys only",
  );
});

test("a complete report has no truncation note", async ({ page }) => {
  for (const truncated of [false, undefined]) {
    const panel = await openSavings(page, { truncated });
    await expect(panel).not.toContainText("Showing the top keys only");
    await page.unrouteAll();
  }
});

test("savings tab shows the drivers and the keys that saved most", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.usage_analytics = true;
  config.features.cost_optimization = true;
  const asked = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (path === "/savings") {
      asked.push(Object.fromEntries(url.searchParams));
      return route.fulfill({
        json: {
          total: {
            key_id: "",
            total_saved_usd: 1.5,
            gateway_cache: bucket(10, 5000, 1.2),
            prompt_caching: bucket(4, 3200, 0, 4),
            auto_router: bucket(6, 9000, 0.3),
            note: "Estimates at the current automatic price.",
          },
          keys: [
            {
              key_id: "vk_a",
              total_saved_usd: 1.0,
              gateway_cache: bucket(8, 4000, 0.9),
              prompt_caching: bucket(0, 0, 0),
              auto_router: bucket(2, 100, 0.1),
            },
            {
              key_id: "vk_b",
              total_saved_usd: 0.5,
              gateway_cache: bucket(2, 1000, 0.3),
              prompt_caching: bucket(0, 0, 0),
              auto_router: bucket(4, 200, 0.2),
            },
          ],
        },
      });
    }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : { items: [], data: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/#/analytics");
  await page.locator(".app-shell").waitFor();
  await page.getByRole("tab", { name: "Savings" }).click();
  await selectSavingsTeam(page);
  const panel = page.getByRole("region", { name: "Cost optimization" });
  await expect(panel.getByLabel("Total saved")).toHaveText("$1.50 saved");
  const drivers = panel.getByLabel("Savings by driver");
  await expect(drivers).toContainText("Gateway cache$1.20");
  await expect(drivers).toContainText("4 without a price");
  const rows = panel.getByLabel("Keys that saved most").locator("tbody tr");
  await expect(rows).toHaveCount(2);
  await expect(rows.first()).toContainText("vk_a$1.00$0.90$0.10");
  expect(asked[0].from).toBe(fixtures.report.from);
  expect(asked[0].to).toBe(fixtures.report.to);
});

test("no savings tab without the flag", async ({ page }) => {
  const config = structuredClone(fixtures.config);
  config.features.usage_analytics = true;
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : { items: [], data: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/#/analytics");
  await page.locator(".app-shell").waitFor();
  await expect(page.getByRole("tab", { name: "Usage" })).toBeVisible();
  await expect(page.getByRole("tab", { name: "Savings" })).toHaveCount(0);
});
