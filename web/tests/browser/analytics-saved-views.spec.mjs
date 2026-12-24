import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Saved analytics views. All identities and data are synthetic. The fixture keeps saved
// views in memory with the server's compare-and-set and sharing answers.
const rows = [
  {
    name: "alpha-chat",
    requests: 25,
    errors: 1,
    input_tokens: 100,
    output_tokens: 25,
    token_reports: 20,
    average_latency_ms: 140,
    p95_latency_ms: 210,
  },
  {
    name: "beta-reasoning",
    requests: 10,
    errors: 5,
    input_tokens: 1000,
    output_tokens: 500,
    token_reports: 10,
    average_latency_ms: 700,
    p95_latency_ms: 900,
  },
];
const team = fixtures.teams[0].id;
function report(query) {
  return {
    ...structuredClone(fixtures.report),
    from: query.from,
    to: query.to,
    by_model: structuredClone(rows),
    by_provider: [{ ...rows[0], name: "provider-synthetic" }],
  };
}
let counter = 0;
const newID = () =>
  "av_" +
  String(++counter)
    .padStart(24, "0")
    .replace(/[^0-9a-f]/g, "0");

async function mock(page, { role = "admin", enabled = true, seed = [] } = {}) {
  const config = structuredClone(fixtures.config);
  config.features.analytics_saved_views = enabled;
  config.features.usage_valuation = false;
  if (role !== "admin") {
    config.admin_role = role;
    config.admin_user_id = "user_synthetic_reader";
    config.viewer_team_ids = [team];
    config.permissions = [
      "analytics:read",
      "analytics_views:save",
      "config:read",
      "session:read",
      "logs:read",
    ];
  } else config.permissions.push("analytics_views:save");
  const views = new Map(seed.map((v) => [v.id, structuredClone(v)]));
  const requests = [];
  const state = { conflictNext: false };
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      url = new URL(request.url());
    const path = url.pathname.replace("/api/v1/admin", ""),
      query = Object.fromEntries(url.searchParams),
      method = request.method();
    const body =
      method === "POST" || method === "PUT" ? request.postDataJSON() : null;
    requests.push({
      path,
      query,
      method,
      body,
      csrf: request.headers()["x-csrf-token"],
    });
    const id = path.split("/")[3];
    if (path === "/analytics/views" && method === "GET") {
      const items = [...views.values()];
      return route.fulfill({
        json: {
          items,
          truncated: false,
          own_count: items.filter((v) => v.own).length,
          own_limit: 50,
          total_limit: 10000,
        },
      });
    }
    if (path === "/analytics/views" && method === "POST") {
      const v = {
        id: newID(),
        name: body.name,
        description: body.description || "",
        owner: config.admin_user_id,
        own: true,
        team: body.team || null,
        share_effective: !!body.team,
        definition: body.definition,
        version: 1,
        created_at: "2026-11-14T10:00:00Z",
        updated_at: "2026-11-14T10:00:00Z",
        can_edit: true,
        can_delete: true,
      };
      views.set(v.id, v);
      return route.fulfill({ status: 201, json: v });
    }
    if (path.startsWith("/analytics/views/") && method === "GET") {
      const v = views.get(id);
      return v
        ? route.fulfill({ json: v })
        : route.fulfill({
            status: 404,
            json: { error: { message: "Analytics view not found" } },
          });
    }
    if (path.startsWith("/analytics/views/") && method === "PUT") {
      const v = views.get(id);
      if (state.conflictNext || !v || v.version !== body.version) {
        state.conflictNext = false;
        if (v) v.version += 1;
        return route.fulfill({
          status: 409,
          json: {
            error: {
              code: "version_conflict",
              message: "The view changed; reload it before saving",
            },
          },
        });
      }
      Object.assign(v, {
        name: body.name,
        description: body.description || "",
        team: body.team || null,
        share_effective: !!body.team,
        definition: body.definition,
        version: v.version + 1,
      });
      return route.fulfill({ json: v });
    }
    if (path.startsWith("/analytics/views/") && method === "DELETE") {
      views.delete(id);
      return route.fulfill({ status: 204, body: "" });
    }
    if (method !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Read-only synthetic fixture" } },
      });
    if (path === "/analytics") return route.fulfill({ json: report(query) });
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/logs"
              ? { items: [], has_more: false, next_offset: 0 }
              : path === "/teams"
                ? { data: fixtures.teams }
                : { items: [], data: [] },
    });
  });
  await page.goto("/ui/");
  return { requests, views, state };
}
async function openUsage(page) {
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
  await expect(
    page.getByRole("heading", { name: "Usage", exact: true }),
  ).toBeVisible();
}
const sharedView = {
  id: "av_" + "b".repeat(24),
  name: "Platform weekly",
  description: "Shared by the platform lead",
  owner: "user_synthetic_lead",
  own: false,
  team,
  share_effective: true,
  definition: {
    schema: 1,
    filters: { range: "7d", model: "beta-reasoning" },
    widgets: [
      {
        title: "Error rate over time",
        measure: "error_rate",
        group_by: "time",
        chart: "line",
      },
      {
        title: "Providers by requests",
        measure: "requests",
        group_by: "provider",
        chart: "table",
        limit: 5,
      },
    ],
  },
  version: 3,
  created_at: "2026-11-10T10:00:00Z",
  updated_at: "2026-11-12T10:00:00Z",
  can_edit: false,
  can_delete: false,
};

test("save the applied filters as a shared dashboard, reopen and delete it", async ({
  page,
}) => {
  const { requests } = await mock(page);
  await openUsage(page);
  await page
    .locator("summary")
    .getByText("Saved views", { exact: true })
    .click();
  const panel = page.getByRole("region", { name: "Saved views", exact: true });
  await expect(panel).toBeVisible();
  await panel.getByRole("button", { name: "Save as new view" }).click();
  const form = page.getByRole("form", {
    name: "Save the current filters as a view",
  });
  await form.getByLabel("Name").fill("Model tokens");
  await form.getByLabel("Share with team").fill(team);
  await form.getByLabel("Widget 2 measure").selectOption("tokens");
  await form.getByRole("button", { name: "Add widget" }).click();
  await expect(form.getByLabel("Widget 3 chart")).toHaveValue("table");
  await form.getByRole("button", { name: "Save view" }).click();
  await expect
    .poll(() =>
      requests.some(
        (r) => r.method === "POST" && r.path === "/analytics/views",
      ),
    )
    .toBe(true);
  const post = requests.find(
    (r) => r.method === "POST" && r.path === "/analytics/views",
  );
  expect(post.csrf).toBe("synthetic-csrf");
  expect(post.body).toMatchObject({
    name: "Model tokens",
    team,
    definition: {
      schema: 1,
      filters: { range: "24h" },
      widgets: [
        { group_by: "time", chart: "line" },
        { measure: "tokens", group_by: "model", chart: "bar", limit: 10 },
        { group_by: "provider", chart: "table" },
      ],
    },
  });
  await expect(panel.getByRole("status").first()).toContainText(
    `shared read-only with team ${team}`,
  );
  const dashboard = page.getByLabel("Model tokens dashboard");
  await expect(
    dashboard.getByRole("region", { name: "Requests over time" }),
  ).toBeVisible();
  const bars = dashboard.getByRole("region", {
    name: "Top models by requests",
  });
  // Ranked by the widget measure (tokens): beta-reasoning first.
  await expect(bars.locator("li").first()).toContainText("beta-reasoning");
  await expect(bars.locator("li").first()).toContainText("1.5K");
  // Drill-down focuses the analytics filter on the group.
  await bars.getByRole("button", { name: "Focus model alpha-chat" }).click();
  await expect
    .poll(
      () => requests.filter((r) => r.path === "/analytics").at(-1)?.query.model,
    )
    .toBe("alpha-chat");
  page.once("dialog", (d) => d.accept());
  await panel.getByRole("button", { name: "Delete" }).click();
  await expect(panel.getByText("View deleted.")).toBeVisible();
  const del = requests.find((r) => r.method === "DELETE");
  expect(del.query.version).toBe("1");
  await expect(dashboard).toHaveCount(0);
});

test("a team reader opens a share read-only and its filters drive the reader's own query", async ({
  page,
}) => {
  const { requests } = await mock(page, {
    role: "team_viewer",
    seed: [sharedView],
  });
  await openUsage(page);
  await page
    .locator("summary")
    .getByText("Saved views", { exact: true })
    .click();
  const panel = page.getByRole("region", { name: "Saved views", exact: true });
  await panel.getByLabel("Saved view").selectOption(sharedView.id);
  await panel.getByRole("button", { name: "Open view" }).click();
  await expect(
    panel.getByText(`Shared by user_synthetic_lead with team ${team}`),
  ).toBeVisible();
  await expect(panel.getByRole("button", { name: "Edit view" })).toHaveCount(0);
  await expect(panel.getByRole("button", { name: "Delete" })).toHaveCount(0);
  // The report is requested again with the view's filters and the reader's
  // own team scope; no data travels with the view.
  await expect
    .poll(
      () => requests.filter((r) => r.path === "/analytics").at(-1)?.query.model,
    )
    .toBe("beta-reasoning");
  expect(
    requests.filter((r) => r.path === "/analytics").at(-1).query.team,
  ).toBe(team);
  const dashboard = page.getByLabel("Platform weekly dashboard");
  await expect(
    dashboard.getByRole("region", { name: "Error rate over time" }),
  ).toBeVisible();
  await expect(
    dashboard
      .getByRole("region", { name: "Providers by requests" })
      .getByRole("table"),
  ).toContainText("provider-synthetic");
});

test("a stale save shows the conflict and reloads the current version", async ({
  page,
}) => {
  const own = {
    ...sharedView,
    id: "av_" + "c".repeat(24),
    name: "Mine",
    own: true,
    owner: fixtures.config.admin_user_id,
    can_edit: true,
    can_delete: true,
    version: 1,
    team: null,
    share_effective: false,
  };
  const { state, requests } = await mock(page, { seed: [own] });
  await openUsage(page);
  await page
    .locator("summary")
    .getByText("Saved views", { exact: true })
    .click();
  const panel = page.getByRole("region", { name: "Saved views", exact: true });
  await panel.getByLabel("Saved view").selectOption(own.id);
  await panel.getByRole("button", { name: "Open view" }).click();
  await panel.getByRole("button", { name: "Edit view" }).click();
  state.conflictNext = true;
  const form = page.getByRole("form", { name: "Edit view" });
  await form.getByLabel("Name").fill("Mine renamed");
  await form.getByRole("button", { name: "Save changes" }).click();
  await expect(panel.getByRole("alert")).toContainText(
    "changed or was removed elsewhere",
  );
  await panel.getByRole("button", { name: "Reload view" }).click();
  await expect(panel.getByRole("alert")).toHaveCount(0);
  await expect(panel.getByText(/version 2/)).toBeVisible();
  await panel.getByRole("button", { name: "Edit view" }).click();
  await page
    .getByRole("form", { name: "Edit view" })
    .getByRole("button", { name: "Save changes" })
    .click();
  await expect(panel.getByText("View updated.")).toBeVisible();
  expect(requests.filter((r) => r.method === "PUT").at(-1).body.version).toBe(
    2,
  );
});

test("the panel is absent while the flag is off", async ({ page }) => {
  const { requests } = await mock(page, { enabled: false });
  await openUsage(page);
  await expect(
    page.getByRole("region", { name: "Model comparison" }),
  ).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Saved views", exact: true }),
  ).toHaveCount(0);
  expect(requests.some((r) => r.path.startsWith("/analytics/views"))).toBe(
    false,
  );
});

for (const width of [1440, 390])
  test(`saved view editor and dashboard fit without document overflow at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await mock(page, {
      seed: [
        {
          ...sharedView,
          own: true,
          can_edit: true,
          can_delete: true,
          owner: fixtures.config.admin_user_id,
          share_effective: false,
        },
      ],
    });
    await openUsage(page);
    await page
      .locator("summary")
      .getByText("Saved views", { exact: true })
      .click();
    const panel = page.getByRole("region", {
      name: "Saved views",
      exact: true,
    });
    await panel.getByLabel("Saved view").selectOption(sharedView.id);
    await panel.getByRole("button", { name: "Open view" }).click();
    await expect(panel.getByText(/not visible to team/)).toBeVisible();
    await expect(page.getByLabel("Platform weekly dashboard")).toBeVisible();
    await panel.getByRole("button", { name: "Edit view" }).click();
    await expect(page.getByRole("form", { name: "Edit view" })).toBeVisible();
    const overflow = await page.evaluate(
      () =>
        document.documentElement.scrollWidth -
        document.documentElement.clientWidth,
    );
    expect(overflow).toBeLessThanOrEqual(0);
    await page.screenshot({
      path: test.info().outputPath(`saved-views-${width}.png`),
      fullPage: true,
    });
  });
