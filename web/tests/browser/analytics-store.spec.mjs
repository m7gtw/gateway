import { test, expect } from "./audited.mjs";
import { fixtures, openFold } from "./fixtures.mjs";

// All data is synthetic. The analytics store status (engine clickhouse).
const adminStatus = {
  configured: true,
  engine: "clickhouse",
  state: "current",
  purposes: { analytics: true, request_logs: false },
  max_lag_seconds: 300,
  lag_seconds: 4.2,
  reachable: true,
  copy: {
    enabled: true,
    reset_pending: false,
    cursor: 9120,
    pending_rows: 12,
    pending_rows_capped: false,
    open_gaps: 1,
    pending_changes: 3,
    copied_total: 9108,
    resets: 1,
  },
  settings: {
    configured: true,
    database: "gateway",
    tls_mode: "verify_full",
    copy: {
      batch_size: 5000,
      interval: "10s",
      gap_grace: "2m0s",
      max_lag: "5m0s",
    },
  },
};

async function open(
  page,
  {
    width = 1440,
    status,
    flags = true,
    role = "admin",
    report = fixtures.report,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.analytics_store_usage = flags;
  config.admin_role = role;
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const u = new URL(route.request().url());
    const path = u.pathname.replace("/api/v1/admin", "");
    calls.push(path);
    await route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics-store"
              ? status
              : path === "/analytics"
                ? report
                : path === "/teams"
                  ? { data: fixtures.teams }
                  : { items: [], has_more: false, next_offset: 0 },
    });
  });
  await page.goto("/ui/#/analytics");
  await page.locator(".app-shell").waitFor();
  return calls;
}

for (const width of [1440, 390])
  test(`Analytics store shows state, lag and backlog at ${width}px`, async ({
    page,
  }) => {
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    await open(page, { width, status: adminStatus });
    await openFold(page, "Analytics storage and coverage");
    const panel = page.getByRole("region", { name: "Analytics store" });
    await expect(
      panel.getByRole("heading", { name: "Analytics store · clickhouse" }),
    ).toBeVisible();
    await expect(panel).toContainText("Current · lag 4 s");
    await expect(panel).toContainText("reads use PostgreSQL past 5 min");
    await expect(panel).toContainText("Usage analyticsclickhouse");
    await expect(panel).toContainText("Request logsPostgreSQL");
    await expect(panel).toContainText("12 events · 3 changes · 1 open gaps");
    await expect(panel).toContainText("gateway · TLS verify_full");
    await expect(panel).toContainText("Up to 5,000 events per pass");
    await expect(panel).toContainText("a pause of 10s once caught up");
    const box = await panel.boundingBox();
    expect(box.width).toBeLessThanOrEqual(width);
    expect(errors).toEqual([]);
  });

test("Analytics store: behind and unreachable say reads use PostgreSQL", async ({
  page,
}) => {
  await open(page, {
    status: {
      ...adminStatus,
      state: "unreachable",
      reachable: false,
      error_class: "unreachable",
      lag_seconds: 900,
    },
  });
  await openFold(page, "Analytics storage and coverage");
  const panel = page.getByRole("region", { name: "Analytics store" });
  await expect(panel).toContainText(
    "Unreachable (reads use PostgreSQL) · lag 15 min",
  );
  await expect(panel.getByRole("status")).toHaveText("unreachable");
});

test("Analytics store: a team-scoped role sees no deployment counts", async ({
  page,
}) => {
  const {
    copy: _copy,
    settings: _settings,
    reachable: _r,
    ...scoped
  } = adminStatus;
  await open(page, { status: scoped, role: "team_viewer" });
  await openFold(page, "Analytics storage and coverage");
  const panel = page.getByRole("region", { name: "Analytics store" });
  await expect(panel).toContainText("Current · lag 4 s");
  await expect(panel).not.toContainText("Waiting to copy");
  await expect(panel).not.toContainText("Database");
});

// During a rolling upgrade a replica older than answers without engine
// (and a partial answer may lack purposes): the panel still renders.
test("Analytics store renders an answer without engine or purposes", async ({
  page,
}) => {
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  const { engine: _engine, purposes: _purposes, ...older } = adminStatus;
  await open(page, { status: older });
  await openFold(page, "Analytics storage and coverage");
  const panel = page.getByRole("region", { name: "Analytics store" });
  await expect(
    panel.getByRole("heading", { name: "Analytics store", exact: true }),
  ).toBeVisible();
  await expect(panel).toContainText("Usage analyticsPostgreSQL");
  expect(errors).toEqual([]);
});

test("Analytics store is absent with both purposes off", async ({ page }) => {
  const calls = await open(page, { status: adminStatus, flags: false });
  await expect(
    page.getByRole("heading", { name: "Usage", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Analytics store" }),
  ).toHaveCount(0);
  expect(calls).not.toContain("/analytics-store");
});

test("the Usage view names the store that answered", async ({ page }) => {
  await open(page, {
    status: adminStatus,
    report: {
      ...fixtures.report,
      read_store: { source: "clickhouse", lag_seconds: 2.4 },
    },
  });
  await expect(page.locator(".read-source")).toHaveText(
    "Answered by ClickHouse · copy lag 2 s",
  );
});

test("the Usage view says why PostgreSQL answered", async ({ page }) => {
  await open(page, {
    status: { ...adminStatus, state: "behind", lag_seconds: 900 },
    report: {
      ...fixtures.report,
      read_store: {
        source: "postgresql",
        fallback_reason: "behind",
        lag_seconds: 900,
      },
    },
  });
  await expect(page.locator(".read-source")).toHaveText(
    "Answered by PostgreSQL · the copy is behind",
  );
});

test("the Usage view shows no store note with the purposes off", async ({
  page,
}) => {
  await open(page, { status: adminStatus, flags: false });
  await expect(
    page.getByRole("heading", { name: "Usage", exact: true }),
  ).toBeVisible();
  await expect(page.locator(".read-source")).toHaveCount(0);
});

test("the request log names the store that answered", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.analytics_store_request_logs = true;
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
            : path === "/analytics-store"
              ? adminStatus
              : path === "/analytics"
                ? fixtures.report
                : path === "/logs"
                  ? {
                      items: [],
                      has_more: false,
                      next_offset: 0,
                      read_store: {
                        source: "postgresql",
                        fallback_reason: "unsupported_filter",
                      },
                    }
                  : path === "/teams"
                    ? { data: fixtures.teams }
                    : { items: [], has_more: false, next_offset: 0 },
    });
  });
  await page.goto("/ui/#/analytics");
  await page.locator(".app-shell").waitFor();
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  await page.getByRole("button", { name: "Logs", exact: true }).click();
  await expect(page.locator(".log-pagination .read-source")).toHaveText(
    "Answered by PostgreSQL · a filter only PostgreSQL answers",
  );
});
