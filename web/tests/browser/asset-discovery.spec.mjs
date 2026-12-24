import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

const fakeKey = "synthetic-asset-discovery-key-browser";

async function open(page, { width = 1440, enabled = true } = {}) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.mcp_registry = true;
  config.features.asset_discovery = enabled;
  config.mcp_servers = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    await route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : path === "/teams"
                ? { data: fixtures.teams }
                : { items: [], has_more: false, next_offset: 0 },
    });
  });
  await page.goto("/ui/");
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await nav.isVisible()) await nav.click();
  await page.getByRole("button", { name: "MCP registry", exact: true }).click();
}

for (const width of [1440, 390])
  test(`asset discovery lists what the key may use and pages with the cursor at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const requests = [];
    await page.route("**/v1/assets?**", async (route) => {
      const u = new URL(route.request().url());
      requests.push({
        params: Object.fromEntries(u.searchParams),
        headers: route.request().headers(),
      });
      const second = u.searchParams.get("cursor") === "next-1";
      await route.fulfill({
        json: second
          ? {
              data: [
                {
                  kind: "skill",
                  id: "forecast-skill",
                  name: "Forecast",
                  owner: "team:platform",
                  source: "registry",
                  version: "revision 2",
                  lifecycle: "published",
                  ref: "/v1/skill-marketplace/marketplace.json",
                },
              ],
              total: 2,
              counts: { tool: 1, skill: 1 },
            }
          : {
              data: [
                {
                  kind: "tool",
                  id: "weather/forecast",
                  name: "forecast",
                  description: "Weather <b>forecast</b>",
                  owner: "operator",
                  source: "boot",
                  lifecycle: "granted",
                  ref: "/v1/mcp/servers/weather/tools/call",
                },
              ],
              total: 2,
              counts: { tool: 1, skill: 1 },
              next_cursor: "next-1",
            },
      });
    });
    await open(page, { width });
    await page
      .locator("details.feature-group > summary")
      .filter({ hasText: /^Asset discovery$/ })
      .click();
    const panel = page.getByRole("region", { name: "Private asset discovery" });
    await panel.getByLabel("Discovery inference key").fill(fakeKey);
    await panel.getByLabel("Asset search").fill("forecast");
    await panel.getByLabel("Asset kind").selectOption("tool");
    await panel.getByRole("button", { name: "Discover assets" }).click();
    const table = panel.getByRole("table", { name: "Asset discovery results" });
    await expect(table).toContainText("weather/forecast");
    await expect(panel).toContainText("2 results · Tool: 1 · Skill: 1");
    await expect(panel.locator("b")).toHaveCount(0);
    await panel.getByRole("button", { name: "More results" }).click();
    await expect(table).toContainText("forecast-skill");
    expect(requests[0].params).toEqual({ q: "forecast", kind: "tool" });
    expect(requests[1].params.cursor).toBe("next-1");
    expect(requests[0].headers.authorization).toBe(`Bearer ${fakeKey}`);
    expect(requests[0].headers.cookie).toBeUndefined();
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    expect(errors).toEqual([]);
  });

test("asset discovery is hidden when the flag is off", async ({ page }) => {
  await open(page, { enabled: false });
  await expect(
    page.getByRole("region", {
      name: "Private asset discovery",
      includeHidden: true,
    }),
  ).toHaveCount(0);
});
