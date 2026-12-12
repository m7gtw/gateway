import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// What the chat answer cache saved, on the Usage view (cache_hit_savings).
// All names and amounts are synthetic.
const metrics =
  "cache_hits,saved_cost_usd,saved_cost_hits,saved_input_tokens,saved_output_tokens,saved_latency_ms,saved_latency_hits";
function savingsTable(query) {
  const group = query.group_by;
  const names =
    group === "team"
      ? [fixtures.teams[0].id, "team-synthetic-b"]
      : group === "key_id"
        ? ["key-synthetic-a", "key-synthetic-b"]
        : ["alpha-chat", "beta-chat"];
  return {
    query: {},
    columns: [group, ...metrics.split(",")],
    rows: [
      [names[0], 12, "0.004216", 9, 22080, 3744, 25680, 9],
      [names[1], 3, null, 0, null, null, null, 0],
    ],
    total_groups: 2,
    truncated: false,
    source: "usage_events",
    currency: "USD",
  };
}
async function mock(page, { on = true, status = 200 } = {}) {
  const config = structuredClone(fixtures.config);
  config.features.cache_hit_savings = on;
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    const query = Object.fromEntries(url.searchParams);
    requests.push({ path, query });
    if (path === "/analytics/query") {
      if (query.metrics !== metrics)
        return route.fulfill({
          json: {
            query: {},
            columns: [],
            rows: [],
            total_groups: 0,
            truncated: false,
            source: "usage_events",
          },
        });
      if (status !== 200)
        return route.fulfill({
          status,
          json: {
            error: { code: "entitlement_forbidden", message: "synthetic" },
          },
        });
      return route.fulfill({ json: savingsTable(query) });
    }
    if (path === "/analytics")
      return route.fulfill({
        json: {
          ...structuredClone(fixtures.report),
          from: query.from,
          to: query.to,
        },
      });
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/logs"
              ? { items: [], has_more: false, next_offset: 0 }
              : { items: [], data: [] },
    });
  });
  await page.goto("/ui/");
  return requests;
}
async function usage(page) {
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Usage", exact: true })
    .click();
  if (await toggle.isVisible())
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  await page.getByRole("tab", { name: "Usage", exact: true }).click();
}
const savingQueries = (requests) =>
  requests.filter(
    (r) => r.path === "/analytics/query" && r.query.metrics === metrics,
  );

for (const width of [1440, 390])
  test(`usage shows what cache hits saved by alias, team and key at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    const requests = await mock(page);
    await usage(page);
    const panel = page.getByRole("region", { name: "Cache savings" });
    await expect(panel.locator("tbody tr")).toHaveCount(2);
    const known = panel.locator("tbody tr").first();
    await expect(known).toContainText("alpha-chat");
    await expect(known).toContainText("12");
    await expect(known).toContainText("US$0.004216");
    await expect(known.locator("td").nth(2)).toContainText("3 unknown");
    await expect(known.locator("td").nth(4)).toContainText("3 unknown");
    await expect(known).toContainText("25,824");
    await expect(known).toContainText("25.7 s");
    // A group whose hits recorded no saving says so, never zero.
    const unknown = panel.locator("tbody tr").nth(1);
    await expect(unknown).toContainText("beta-chat");
    await expect(unknown.locator("td").nth(2)).toHaveText("Unknown");
    await expect(unknown.locator("td").nth(3)).toHaveText("Unknown");
    await expect(unknown.locator("td").nth(4)).toHaveText("Unknown");
    await expect(panel).toContainText("Not an estimate, and not spend.");
    expect(savingQueries(requests)[0].query).toMatchObject({
      group_by: "model",
      operation: "chat",
      order_by: "cache_hits",
      limit: "50",
    });
    await panel.getByLabel("Savings grouping").selectOption("team");
    await expect(panel.locator("thead")).toContainText("Team");
    await expect(panel.locator("tbody tr").first()).toContainText(
      fixtures.teams[0].id,
    );
    expect(savingQueries(requests).at(-1).query.group_by).toBe("team");
    await panel.getByLabel("Savings grouping").selectOption("key_id");
    await expect(panel.locator("thead")).toContainText("Key");
    await expect(panel.locator("tbody tr").first()).toContainText(
      "key-synthetic-a",
    );
    expect(savingQueries(requests).at(-1).query.group_by).toBe("key_id");
    // The table scrolls inside its own box; the page never scrolls sideways.
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true);
  });

test("usage hides cache savings without the flag and asks nothing", async ({
  page,
}) => {
  const requests = await mock(page, { on: false });
  await usage(page);
  await expect(
    page.getByRole("tab", { name: "Usage", exact: true }),
  ).toHaveAttribute("aria-selected", "true");
  await expect(page.getByRole("region", { name: "Cache savings" })).toHaveCount(
    0,
  );
  expect(savingQueries(requests)).toHaveLength(0);
});

test("usage says when cache savings are not available for the reader's teams", async ({
  page,
}) => {
  await mock(page, { status: 403 });
  await usage(page);
  const panel = page.getByRole("region", { name: "Cache savings" });
  await expect(panel.getByRole("alert")).toHaveText(
    "Cache savings are not available for your teams.",
  );
  await expect(panel.locator("table")).toHaveCount(0);
});
