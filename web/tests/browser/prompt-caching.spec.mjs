import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Usage › Prompt caching shows the hit rate per group, flags low and
// falling ones and prices missed savings per model.
const view = {
  group_by: "model",
  rules: {
    low_hit_rate: 0.2,
    regression_points: 0.2,
    min_prompt_tokens: 10000,
  },
  summary: {
    prompt_tokens: 180847,
    cache_read_tokens: 142647,
    cache_write_tokens: 0,
    uncached_prompt_tokens: 38200,
    hit_rate: 0.7888,
    measured_requests: 11,
    requests: 11,
    groups: 2,
    flagged: 1,
    regressions: 0,
    missed_savings_usd: 0.011399,
    missed_unpriced_tokens: 0,
  },
  groups: [
    {
      group: "chat-41mini",
      prompt_tokens: 37922,
      uncached_prompt_tokens: 37922,
      hit_rate: 0,
      delta_points: null,
      low: true,
      regression: false,
      new: false,
      flagged: true,
      missed_savings_usd: 0.011377,
    },
    {
      group: "chat-default",
      prompt_tokens: 37845,
      uncached_prompt_tokens: 213,
      hit_rate: 0.9944,
      delta_points: null,
      low: false,
      regression: false,
      new: false,
      flagged: false,
      missed_savings_usd: 0.000016,
    },
  ],
  note: "hit_rate is cache reads over the whole prompt.",
};

test("the prompt caching tab flags a low group and filters to flagged", async ({
  page,
}) => {
  const config = structuredClone(fixtures.config);
  config.features.usage_analytics = true;
  config.features.cost_optimization = true;
  const asked = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (path === "/prompt-cache") asked.push(url.searchParams);
    const data =
      path === "/prompt-cache"
        ? view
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
  await page.getByRole("tab", { name: "Prompt caching" }).click();
  const panel = page.getByRole("region", { name: "Prompt caching" });
  await expect(panel.getByLabel("Hit rate", { exact: true })).toHaveText(
    "78.9% hit rate",
  );
  const rows = panel.getByLabel("Prompt caching by group").locator("tbody tr");
  await expect(rows).toHaveCount(2);
  await expect(rows.first()).toContainText("Low");
  await expect(rows.first()).toContainText("$0.0114");
  await panel.getByLabel("Flagged only").check();
  await expect(rows).toHaveCount(1);
  await panel.getByLabel("Group by").selectOption("key_id");
  await expect.poll(() => asked.at(-1)?.get("group_by")).toBe("key_id");
  await panel.getByLabel("Low hit rate under (%)").fill("50");
  await expect.poll(() => asked.at(-1)?.get("low_hit_rate")).toBe("0.5");
  expect(
    await page.evaluate(
      () => document.documentElement.scrollWidth <= innerWidth,
    ),
  ).toBe(true);
});
