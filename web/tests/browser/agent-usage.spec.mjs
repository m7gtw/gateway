import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// The agents page (agent_insights): usage over time, recent
// agents, rankings, the agent panel by version and the comparison of two
// versions, at 1440 and 390 px with an overflow probe per container.

const team = fixtures.teams[0].id;
const at = (h) =>
  new Date(Date.parse("2026-11-26T10:00:00Z") + h * 3600000).toISOString();
const fig = (agent, extra = {}) => ({
  team_id: team,
  agent,
  requests: 3,
  errors: 0,
  spans: 12,
  versions: 2,
  p95_duration_us: 820000,
  tokens: 315,
  cost_state: "known",
  cost_usd: "0.000052",
  first_at: at(0),
  last_at: at(2),
  ...extra,
});
const agents = [
  fig("planner"),
  fig("writer-agent-with-a-long-declared-name-0123456789", {
    cost_state: "partial",
    versions: 1,
    errors: 1,
  }),
  fig("cheap", { cost_state: "unknown", cost_usd: undefined, versions: 1 }),
];
const versions = [
  {
    ...fig("planner", { version: "v-bbbb2222", requests: 1 }),
    declared: false,
    models: ["chat-default"],
    instructions_hashes: ["b"],
    tools_hashes: ["tb"],
    tools: ["fetch", "search"],
    tools_shown: true,
  },
  {
    ...fig("planner", { version: "v-aaaa1111", requests: 2 }),
    declared: false,
    models: ["chat-default"],
    instructions_hashes: ["a"],
    tools_hashes: ["ta"],
    tools: ["search"],
    tools_shown: true,
  },
];

async function setup(page, { width, flag = true } = {}) {
  await page.setViewportSize({ width, height: 900 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    span_store: true,
    trace_explorer: true,
    request_logs: true,
    usage_analytics: true,
    agent_insights: flag,
    session_explorer: true,
    session_tracking: true,
  });
  config.permissions = [...new Set([...config.permissions, "logs:read"])];
  const calls = { usage: [], compare: [] };
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/agent-usage") {
      calls.usage.push(Object.fromEntries(url.searchParams));
      return route.fulfill({
        json: {
          agents,
          series: [
            {
              team_id: team,
              agent: "planner",
              points: [0, 1, 2].map((h) => ({
                at: at(h),
                requests: h + 1,
                errors: 0,
              })),
            },
            {
              agent: "(other agents)",
              folded: true,
              points: [{ at: at(1), requests: 2, errors: 1 }],
            },
          ],
          most_expensive: agents,
          highest_latency: agents,
          valuation_shown: true,
          step_seconds: 3600,
          from: at(-21),
          to: at(3),
        },
      });
    }
    if (path === "/agent-usage/planner")
      return route.fulfill({ json: { agent: "planner", versions } });
    if (path === "/agent-usage/planner/compare") {
      calls.compare.push(Object.fromEntries(url.searchParams));
      return route.fulfill({
        json: {
          a: versions[1],
          b: versions[0],
          models_changed: false,
          instructions_changed: true,
          tools_changed: true,
          tools_shown: true,
          tools_added: ["fetch"],
          tools_removed: [],
          instructions_shown: true,
          instructions_a: "Plan carefully, version A",
          instructions_b: "Plan carefully, version B ".repeat(30),
        },
      });
    }
    return route.fulfill({ json: { data: [], items: [] } });
  });
  return calls;
}

async function overflow(page, selectors) {
  return page.evaluate((list) => {
    const out = {
      page: document.documentElement.scrollWidth - window.innerWidth,
    };
    for (const sel of list) {
      const el = document.querySelector(sel);
      if (!el) {
        out[sel] = "missing";
        continue;
      }
      const r = el.getBoundingClientRect();
      out[sel] = Math.max(
        0,
        Math.round(r.right - window.innerWidth),
        Math.round(-r.left),
      );
    }
    return out;
  }, selectors);
}

test("the flag off hides the page", async ({ page }) => {
  await setup(page, { width: 1440, flag: false });
  await page.goto("/ui/#/analytics");
  await expect(
    page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Usage", exact: true }),
  ).toBeVisible();
  await expect(
    page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Agent usage", exact: true }),
  ).toHaveCount(0);
});

for (const width of [1440, 390]) {
  test(`agents page at ${width}px`, async ({ page }) => {
    const calls = await setup(page, { width });
    await page.goto("/ui/#/agent_usage");
    const table = page.getByRole("table", { name: "Agents" });
    await expect(table.locator(".traces-tr:not(.traces-th)")).toHaveCount(3);
    expect(
      Date.parse(calls.usage[0].to) - Date.parse(calls.usage[0].from),
    ).toBe(86400000);
    await expect(table.getByText("≥ US$0.000052")).toBeVisible();
    await expect(table.getByText("Unknown")).toBeVisible();
    await expect(table.getByText("33.3% errors")).toBeVisible();
    await page.getByText("Usage trend and rankings", { exact: true }).click();
    await expect(
      page.getByRole("region", { name: "Most expensive agents" }),
    ).toBeVisible();
    await expect(
      page.getByRole("region", { name: "Highest latency agents" }),
    ).toBeVisible();
    await expect(
      page.getByRole("img", { name: "Requests per agent over time" }),
    ).toBeVisible();
    // One column per step of the range, empty ones too.
    await expect(page.locator(".agents-bar")).toHaveCount(24);
    await expect(page.locator(".agents-chart")).toHaveText("");
    for (const [name, value] of Object.entries(
      await overflow(page, [
        ".agents-page",
        ".agents-chart",
        ".traces-table-wrap",
        ".agents-rankings",
      ]),
    ))
      expect(value, `overflow of ${name}`).toBeLessThanOrEqual(1);
    await table.getByRole("button", { name: "planner", exact: true }).click();
    const panel = page.getByRole("complementary", { name: "Agent planner" });
    await expect(
      panel
        .getByRole("list", { name: "Versions" })
        .getByText("v-aaaa1111", { exact: true }),
    ).toBeVisible();
    await expect(
      panel.getByRole("link", { name: "View spans" }),
    ).toHaveAttribute("href", /scope=spans.*agent%3Aplanner/);
    await expect(
      panel.getByRole("link", { name: "View sessions" }),
    ).toHaveAttribute("href", /scope=sessions/);
    await panel.getByRole("button", { name: "Compare" }).click();
    await expect(panel.getByText("Added fetch; removed none")).toBeVisible();
    await expect(panel.getByLabel("First version's instructions")).toHaveText(
      "Plan carefully, version A",
    );
    expect(calls.compare[0].a).toBe("v-aaaa1111");
    expect(calls.compare[0].b).toBe("v-bbbb2222");
    for (const [name, value] of Object.entries(
      await overflow(page, [".agents-panel", ".agents-diff"]),
    ))
      expect(value, `overflow of ${name}`).toBeLessThanOrEqual(1);
  });
}
