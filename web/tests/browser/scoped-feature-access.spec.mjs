import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
const allDenied = [
  "analytics_comparison",
  "analytics_status_breakdown",
  "analytics_export",
  "request_log_columns",
  "request_log_status_code",
  "request_log_export",
  "request_log_live_tail",
];
async function setup(
  page,
  {
    denied = allDenied,
    missing = false,
    global = false,
    legacy = false,
    hold = false,
    entry = "/ui/",
  } = {},
) {
  const config = structuredClone(fixtures.config);
  Object.assign(config, {
    admin_role: global ? "admin" : "team_viewer",
    admin_user_id: global ? "admin" : "scoped",
    viewer_team_ids: [fixtures.teams[0].id],
    permissions: [
      "session:read",
      "config:read",
      "analytics:read",
      "logs:read",
      "models:read",
    ],
    can_manage: global,
  });
  Object.assign(config.features, {
    feature_plan_entitlements: !legacy,
    request_log_live_tail: true,
    usage_valuation: false,
    cost_optimization: false,
  });
  config.feature_access = Object.fromEntries(
    Object.keys(config.features).map((id) => [id, !denied.includes(id)]),
  );
  if (missing) delete config.feature_access;
  let enter, release, heldDone;
  const entered = new Promise((resolve) => (enter = resolve)),
    waiting = new Promise((resolve) => (release = resolve)),
    done = new Promise((resolve) => (heldDone = resolve));
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      url = new URL(req.url()),
      path = url.pathname.replace("/api/v1/admin", "");
    requests.push(path);
    if (req.method() !== "GET") return route.fulfill({ status: 405, json: {} });
    if (path === "/analytics") {
      if (hold) {
        enter();
        await waiting;
      }
      const report = structuredClone(fixtures.report);
      report.from = url.searchParams.get("from") || report.from;
      report.to = url.searchParams.get("to") || report.to;
      report.previous_summary = { ...report.summary, requests: 1 };
      report.by_status = [{ name: "200", requests: 10 }];
      try {
        await route.fulfill({ json: report });
      } catch {
      } finally {
        heldDone();
      }
      return;
    }
    if (path === "/logs")
      return route.fulfill({
        json: { items: [fixtures.event], has_more: false, next_offset: 0 },
      });
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/teams"
              ? { data: fixtures.teams }
              : { items: [] },
    });
  });
  await page.goto(entry);
  await page.locator(".app-shell").waitFor();
  return { config, requests, entered, release, done };
}
async function select(page, name) {
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name, exact: true })
    .click();
  if (await nav.isVisible())
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
}
for (const width of [1440, 390])
  test(`scoped plan hides ungranted analytics and log presentation at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const state = await setup(page);
    await select(page, "Usage");
    await expect(
      page.getByRole("heading", { name: "Usage", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByText("Persisted requests", { exact: true }),
    ).toBeVisible();
    await expect(page.getByRole("button", { name: /Export/ })).toHaveCount(0);
    await expect(page.getByText(/compared with preceding/)).toHaveCount(0);
    await page.getByRole("tab", { name: "Performance", exact: true }).click();
    await expect(
      page.getByRole("region", { name: "HTTP response distribution" }),
    ).toHaveCount(0);
    await select(page, "Logs");
    await expect(
      page.getByRole("heading", { name: "Request logs", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByLabel("HTTP status code", { exact: true }),
    ).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: "Live tail", exact: true }),
    ).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: "Export CSV", exact: true }),
    ).toHaveCount(0);
    await expect(page.getByText(/^Columns ·/)).toHaveCount(0);
    await expect
      .poll(() =>
        page.evaluate(() => document.documentElement.scrollWidth <= innerWidth),
      )
      .toBe(true);
    await page.screenshot({
      path: `test-results/scoped-feature-access-${width}.png`,
      fullPage: true,
    });
    expect(state.config.features.request_log_export).toBe(true);
  });
test("denied main features hide navigation and prevent their report requests", async ({
  page,
}) => {
  const state = await setup(page, {
    denied: ["usage_analytics", "request_logs"],
  });
  await expect(
    page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Usage", exact: true }),
  ).toHaveCount(0);
  await expect(
    page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Logs", exact: true }),
  ).toHaveCount(0);
  expect(state.requests).not.toContain("/analytics");
  expect(state.requests).not.toContain("/logs");
});
test("missing scoped metadata fails closed before analytics fetch", async ({
  page,
}) => {
  const state = await setup(page, {
    missing: true,
    entry: "/ui/#/analytics",
  });
  await expect(
    page.getByText("This page is outside your console permissions", {
      exact: true,
    }),
  ).toBeVisible();
  expect(state.requests).not.toContain("/analytics");
});
for (const kind of ["global", "legacy"])
  test(`${kind} preserves operational-only presentation`, async ({ page }) => {
    await setup(page, { [kind]: true });
    await select(page, "Logs");
    await expect(
      page.getByRole("button", { name: "Export CSV", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("button", { name: "Live tail", exact: true }),
    ).toBeVisible();
  });
test("a late analytics reply cannot return after scoped feature access is revoked", async ({
  page,
}) => {
  const state = await setup(page, { denied: [], hold: true });
  await state.entered;
  try {
    await page.evaluate(() => {
      const node = document.querySelector(".content");
      let fiber =
        node[Object.keys(node).find((key) => key.startsWith("__reactFiber$"))];
      while (fiber) {
        let hook = fiber.memoizedState;
        while (hook && typeof hook === "object") {
          const c = hook.memoizedState;
          if (c?.feature_access && hook.queue?.dispatch) {
            hook.queue.dispatch({
              ...c,
              feature_access: { ...c.feature_access, usage_analytics: false },
            });
            return;
          }
          hook = hook.next;
        }
        fiber = fiber.return;
      }
      throw Error("Synthetic config missing");
    });
    await expect(
      page.getByRole("heading", { name: "Usage", exact: true }),
    ).toHaveCount(0);
    state.release();
    await state.done;
    await expect(
      page.getByRole("heading", { name: "Usage", exact: true }),
    ).toHaveCount(0);
    await expect(
      page
        .locator(".sidebar nav")
        .getByRole("button", { name: "Usage", exact: true }),
    ).toHaveCount(0);
  } finally {
    state.release();
  }
});

test("request journey closes on scoped revocation and cannot reappear on regrant", async ({
  page,
}) => {
  await setup(page);
  await select(page, "Logs");
  await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
  await expect(
    page.getByRole("heading", { name: "Request details", exact: true }),
  ).toBeVisible();
  const replace = async (allowed) =>
    page.evaluate((allowed) => {
      const node = document.querySelector(".content");
      let fiber =
        node[Object.keys(node).find((key) => key.startsWith("__reactFiber$"))];
      while (fiber) {
        let hook = fiber.memoizedState;
        while (hook && typeof hook === "object") {
          const c = hook.memoizedState;
          if (c?.feature_access && hook.queue?.dispatch) {
            hook.queue.dispatch({
              ...c,
              feature_access: { ...c.feature_access, request_logs: allowed },
            });
            return;
          }
          hook = hook.next;
        }
        fiber = fiber.return;
      }
      throw Error("Synthetic config missing");
    }, allowed);
  await replace(false);
  await expect(
    page.getByRole("heading", { name: "Request details", exact: true }),
  ).toHaveCount(0);
  await replace(true);
  await expect(
    page.getByRole("heading", { name: "Request details", exact: true }),
  ).toHaveCount(0);
});
