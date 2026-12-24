import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { scrollPageTop } from "./page-scroll.mjs";
import { fixtures, openFold, revealHelp } from "./fixtures.mjs";
import { quotaCatalog, quotaLedger } from "./quota-fixture.mjs";
import { trustedParameterCatalog } from "../../src/parameterCatalog.ts";
async function changeConfig(page, patch) {
  await page.evaluate((patch) => {
    const node = document.querySelector(".content"),
      name = Object.keys(node).find((k) => k.startsWith("__reactFiber$"));
    let fiber = node[name];
    while (fiber) {
      let hook = fiber.memoizedState;
      while (hook && typeof hook === "object") {
        const value = hook.memoizedState;
        if (
          value?.features?.quota_management !== undefined &&
          value?.permissions &&
          hook.queue?.dispatch
        ) {
          hook.queue.dispatch({
            ...value,
            ...patch,
            features: { ...value.features, ...patch.features },
          });
          return;
        }
        hook = hook.next;
      }
      fiber = fiber.return;
    }
    throw Error("Synthetic Config state not found");
  }, patch);
  await page.evaluate(
    () =>
      new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))),
  );
}
async function open(
  page,
  {
    width = 1440,
    viewer = false,
    calendarWrite = true,
    flag = true,
    badStatus = false,
    code = 200,
    budgetEnabled = true,
  } = {},
) {
  await page.setViewportSize({ width, height: 1100 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    quota_management: true,
    budget_limits: budgetEnabled,
    tpm_limits: true,
    calendar_budget_periods: flag,
  });
  config.permissions.push("quotas:read", "quotas:manage");
  config.quota_policy_access = { calendar_write: calendarWrite };
  config.infrastructure = { parameter_catalog: trustedParameterCatalog(15) };
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (p) => !p.endsWith(":manage"),
    );
  }
  const catalog = quotaCatalog();
  catalog.quota_base_access = { adopt_write: calendarWrite && !viewer };
  catalog.policies = ["week", "quarter", "year", "month"].map((period) => ({
    id: `budget_${period}`,
    subject: "team",
    subject_id: fixtures.teams[0].id,
    budget_usd: "20.000001",
    budget_period: period,
    source: "console",
    disabled: false,
  }));
  const boundaries = {
    week: ["2024-02-26T00:00:00Z", "2024-03-04T00:00:00Z"],
    quarter: ["2024-01-01T00:00:00Z", "2024-04-01T00:00:00Z"],
    year: ["2024-01-01T00:00:00Z", "2025-01-01T00:00:00Z"],
    month: ["2024-02-01T00:00:00Z", "2024-03-01T00:00:00Z"],
  };
  const writes = [],
    queries = [],
    errors = [];
  let hold = false,
    held = null;
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const r = route.request(),
      u = new URL(r.url()),
      path = u.pathname.replace("/api/v1/admin", "");
    queries.push({ path, query: u.search });
    if (r.method() !== "GET") {
      writes.push({
        path,
        method: r.method(),
        body: r.postDataJSON(),
        csrf: r.headers()["x-csrf-token"],
      });
      if (hold) {
        hold = false;
        await new Promise((resolve) => (held = resolve));
      }
      return route
        .fulfill({
          status: code,
          json:
            code === 200
              ? { version: catalog.version + 1 }
              : {
                  error: {
                    message: code === 409 ? "Quota version conflict" : "Denied",
                  },
                },
        })
        .catch(() => {});
    }
    const status = {
      schema_version: 2,
      version: catalog.version + (badStatus ? 1 : 0),
      base_fingerprint: catalog.base_fingerprint,
      observed_at: "2024-02-29T12:00:30Z",
      tpm_enabled: true,
      budget_enabled: budgetEnabled,
      calendar_budget_periods_enabled: flag,
      items: catalog.policies.map(({ source, disabled, ...p }) => ({
        ...p,
        committed_usd: "0.125000000001",
        remaining_usd: "19.875000999999",
        budget_window_start: boundaries[p.budget_period][0],
        budget_resets_at: boundaries[p.budget_period][1],
      })),
    };
    return route
      .fulfill({
        json:
          path === "/config"
            ? config
            : path === "/session"
              ? { csrf_token: "synthetic-csrf" }
              : path === "/quota-policies"
                ? catalog
                : path === "/quota-policies/status"
                  ? status
                  : path === "/quota-policies/ledger"
                    ? quotaLedger()
                    : path === "/analytics"
                      ? fixtures.report
                      : { data: [], items: [] },
      })
      .catch(() => {});
  });
  if (new URL(page.url()).hash === "#/quotas") await page.reload();
  else await page.goto("/ui/#/quotas");
  await page
    .getByRole("heading", { name: "Budget & TPM", exact: true })
    .waitFor();
  await page
    .getByRole("button", { name: "Manage budget_quarter", exact: true })
    .waitFor();
  return {
    config,
    catalog,
    writes,
    queries,
    errors,
    hold: () => (hold = true),
    held: () => !!held,
    release: () => held?.(),
  };
}
for (const width of [1440, 390])
  test(`calendar quota editor and exact UTC reset at ${width}px`, async ({
    page,
  }) => {
    const state = await open(page, { width });
    const usage = page.getByRole("region", { name: "Current quota usage" });
    await expect(usage).toContainText("UTC calendar week (Monday)");
    await expect(usage).toContainText("UTC calendar quarter");
    await expect(usage).toContainText("UTC calendar year");
    await expect(usage).toContainText("Apr 1, 2024");
    await expect(usage).toContainText("Jan 1, 2025");
    await expect(usage).toContainText("US$0.125000000001 / US$19.875000999999");
    await expect(
      page.getByRole("region", { name: "Quota reservations ledger" }),
    ).toContainText("unknown");
    await page
      .getByRole("button", { name: "Manage budget_quarter", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Edit quota budget_quarter", exact: true })
      .click();
    const editor = formDialog(page, /^((New|Edit) quota policy)$/);
    await expect(
      editor.getByLabel("Budget period", { exact: true }),
    ).toHaveValue("quarter");
    await editor
      .getByLabel("Budget period", { exact: true })
      .selectOption("year");
    await editor.getByLabel("Budget USD", { exact: true }).fill("21.000001");
    await scrollPageTop(page);
    await page.screenshot({
      path: test.info().outputPath(`quota-calendar-${width}.png`),
    });
    await usage.scrollIntoViewIfNeeded();
    await page.screenshot({
      path: test.info().outputPath(`quota-calendar-usage-${width}.png`),
    });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await editor
      .getByRole("button", { name: "Save quota policy", exact: true })
      .click();
    await expect.poll(() => state.writes.length).toBe(1);
    expect(state.writes[0]).toMatchObject({
      csrf: "synthetic-csrf",
      body: {
        version: 7,
        base_fingerprint: state.catalog.base_fingerprint,
        policy: {
          id: "budget_quarter",
          budget_period: "year",
          budget_usd: "21.000001",
        },
      },
    });
    expect(
      state.queries.some(
        (q) =>
          q.path === "/quota-policies/status" &&
          q.query === "?status_version=2",
      ),
    ).toBe(true);
    expect(
      state.queries.some(
        (q) =>
          q.path === "/config" && q.query === "?parameter_catalog_version=27",
      ),
    ).toBe(true);
    expect(state.errors).toEqual([]);
  });
test("calendar readonly keeps legacy month editable and stale V2 counts unknown", async ({
  page,
}) => {
  const state = await open(page, {
    calendarWrite: false,
    flag: false,
    badStatus: true,
  });
  await openFold(page, "Enforcement status");
  await expect(
    await revealHelp(
      page.getByLabel("Quota enforcement state"),
      /fails closed/,
    ),
  ).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Current quota usage" }),
  ).toContainText("Current usage unavailable");
  await page
    .getByRole("button", { name: "Manage budget_quarter", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota budget_quarter", exact: true })
    .click();
  const editor = formDialog(page, /^((New|Edit) quota policy)$/);
  await expect(editor).toContainText("read only");
  await expect(
    editor.getByRole("button", { name: "Save quota policy" }),
  ).toBeDisabled();
  await editor.getByRole("button", { name: "Cancel", exact: true }).click();
  await page
    .getByRole("button", { name: "Manage budget_month", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota budget_month", exact: true })
    .click();
  await expect(
    editor.getByRole("button", { name: "Save quota policy" }),
  ).toBeEnabled();
  expect(state.writes).toEqual([]);
});
test("calendar conflict preserves original CAS and denied writes discard authority", async ({
  page,
}) => {
  const state = await open(page, { code: 409 });
  await page
    .getByRole("button", { name: "Manage budget_quarter", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota budget_quarter", exact: true })
    .click();
  const editor = formDialog(page, /^((New|Edit) quota policy)$/);
  state.catalog.version++;
  await editor
    .getByRole("button", { name: "Save quota policy", exact: true })
    .click();
  await expect(editor.getByRole("alert")).toContainText(
    "Quota version conflict",
  );
  await expect(editor).toContainText("Reviewed version 7");
  expect(state.writes[0].body.version).toBe(7);
  await page.unrouteAll({ behavior: "wait" });
  const denied = await open(page, { code: 403 });
  await page
    .getByRole("button", { name: "Manage budget_week", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota budget_week", exact: true })
    .click();
  await formDialog(page, /^((New|Edit) quota policy)$/)
    .getByRole("button", { name: "Save quota policy", exact: true })
    .click();
  await expect(formDialog(page, /^((New|Edit) quota policy)$/)).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Add quota policy", exact: true }),
  ).toHaveCount(0);
  await expect(page.getByRole("alert")).toContainText("drafts were discarded");
  expect(denied.writes.length).toBe(1);
  await page.evaluate(() => {
    location.hash = "/providers";
  });
  await page.getByRole("heading", { name: "Providers", exact: true }).waitFor();
  await page.evaluate(() => {
    location.hash = "/quotas";
  });
  await page
    .getByRole("heading", { name: "Budget & TPM", exact: true })
    .waitFor();
  await expect(
    page.getByRole("button", { name: "Add quota policy", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Edit quota budget_week", exact: true }),
  ).toHaveCount(0);
});
test("late calendar save cannot republish after role and CSRF authority change", async ({
  page,
}) => {
  const state = await open(page);
  await page
    .getByRole("button", { name: "Manage budget_week", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota budget_week", exact: true })
    .click();
  state.hold();
  await formDialog(page, /^((New|Edit) quota policy)$/)
    .getByRole("button", { name: "Save quota policy", exact: true })
    .click();
  await expect.poll(() => state.held()).toBe(true);
  await changeConfig(page, {
    admin_role: "viewer",
    permissions: ["quotas:read"],
    can_manage: false,
    quota_policy_access: { calendar_write: false },
  });
  await expect(formDialog(page, /^((New|Edit) quota policy)$/)).toHaveCount(0);
  state.release();
  await expect(
    page.getByRole("button", { name: "Add quota policy", exact: true }),
  ).toHaveCount(0);
  expect(state.writes.length).toBe(1);
  expect(state.errors).toEqual([]);
});

test("calendar status distinguishes blocked allowance from nonenforced historical money", async ({
  page,
}) => {
  await open(page, { flag: false });
  let usage = page.getByRole("region", { name: "Current quota usage" });
  await expect(usage).toContainText("Admission blocked");
  await expect(usage).toContainText(
    "Observed balance does not permit admission",
  );
  await page.unrouteAll({ behavior: "wait" });
  await open(page, { flag: false, budgetEnabled: false });
  await page.reload();
  usage = page.getByRole("region", { name: "Current quota usage" });
  await expect(usage).toContainText("Historical USD committed / remaining");
  await expect(usage).toContainText(
    "Remaining balance is not an active allowance",
  );
  await expect(usage).not.toContainText("Admission blocked");
});
