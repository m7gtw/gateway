import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { scrollPageTop } from "./page-scroll.mjs";
import { fixtures } from "./fixtures.mjs";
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
    throw Error("Synthetic config not found");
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
    lifeWrite = true,
    calendarWrite = true,
    lifeFlag = true,
    budget = true,
    malformed = false,
    statusVersion = 3,
    code = 200,
  } = {},
) {
  await page.setViewportSize({ width, height: 1100 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    budget_limits: budget,
    tpm_limits: true,
    quota_management: true,
    calendar_budget_periods: budget,
    lifetime_budget_limits: budget && lifeFlag,
  });
  config.permissions.push("quotas:read", "quotas:manage");
  config.infrastructure = { parameter_catalog: trustedParameterCatalog(16) };
  config.quota_policy_access = {
    calendar_write: calendarWrite,
    lifetime_write: lifeWrite,
  };
  const catalog = quotaCatalog();
  catalog.policies = [
    {
      id: "lifetime_limit",
      subject: "team",
      subject_id: fixtures.teams[0].id,
      budget_usd: "10.000001",
      budget_period: "lifetime",
      source: "console",
    },
    {
      id: "calendar_limit",
      subject: "team",
      subject_id: fixtures.teams[0].id,
      budget_usd: "20",
      budget_period: "month",
      source: "console",
    },
    {
      id: "token_limit",
      subject: "team",
      subject_id: fixtures.teams[0].id,
      tpm: 100,
      source: "yaml",
    },
  ];
  catalog.quota_base_access = { adopt_write: lifeWrite && calendarWrite };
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
    const observed = "2026-11-12T12:00:30Z",
      status = {
        schema_version: statusVersion,
        version: catalog.version,
        base_fingerprint: catalog.base_fingerprint,
        observed_at: observed,
        tpm_enabled: true,
        budget_enabled: budget,
        calendar_budget_periods_enabled: budget,
        lifetime_budget_limits_enabled: budget && lifeFlag,
        items: catalog.policies.map(({ source, ...p }) =>
          p.budget_period === "lifetime"
            ? {
                ...p,
                committed_usd: "1.000000000001",
                remaining_usd: "9.000000999999",
                budget_window_start: malformed ? "1970-01-01T00:00:00Z" : null,
                budget_resets_at: null,
              }
            : p.budget_period
              ? {
                  ...p,
                  committed_usd: "1",
                  remaining_usd: "19",
                  budget_window_start: "2026-11-01T00:00:00Z",
                  budget_resets_at: "2026-12-01T00:00:00Z",
                }
              : {
                  ...p,
                  tokens_used: 1,
                  tokens_remaining: 99,
                  minute_resets_at: "2026-11-12T12:01:00Z",
                  budget_window_start: null,
                  budget_resets_at: null,
                },
        ),
      };
    if (statusVersion === 2) delete status.lifetime_budget_limits_enabled;
    const alerts = [
      {
        id: "alert_lifetime",
        policy_id: "lifetime_limit",
        subject: "team",
        subject_id: fixtures.teams[0].id,
        dimension: "lifetime",
        window_start: "1970-01-01T00:00:00Z",
        threshold: 80,
        committed_usd: "8",
        budget_usd: "10",
        basis: "reservation",
        request_id: "synthetic-lifetime-request",
        trace_id: "d".repeat(32),
        created_at: observed,
      },
    ];
    const data =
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
                : path === "/quota-alerts"
                  ? { items: alerts }
                  : path === "/analytics"
                    ? fixtures.report
                    : { items: [], data: [] };
    return route.fulfill({ json: data }).catch(() => {});
  });
  await page.goto("/ui/#/quotas");
  await page
    .getByRole("button", { name: "Manage lifetime_limit", exact: true })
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
  test(`lifetime quota has no fabricated date and edits at ${width}px`, async ({
    page,
  }) => {
    const state = await open(page, { width });
    const usage = page.getByRole("region", { name: "Current quota usage" });
    await expect(usage).toContainText("nonresetting lifetime");
    await expect(usage).toContainText("Never resets");
    await expect(usage).toContainText("US$1.000000000001 / US$9.000000999999");
    await expect(usage).not.toContainText("1970");
    await expect(usage).toContainText("Dec 1, 2026");
    await page
      .getByRole("button", { name: "Manage lifetime_limit", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Edit quota lifetime_limit", exact: true })
      .click();
    const editor = formDialog(page, /^((New|Edit) quota policy)$/);
    await expect(
      editor.getByLabel("Budget period", { exact: true }),
    ).toHaveValue("lifetime");
    await editor.getByLabel("Budget USD", { exact: true }).fill("11.000001");
    await scrollPageTop(page);
    await page.screenshot({
      path: test.info().outputPath(`quota-lifetime-${width}.png`),
    });
    await usage.scrollIntoViewIfNeeded();
    await page.screenshot({
      path: test.info().outputPath(`quota-lifetime-usage-${width}.png`),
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
          id: "lifetime_limit",
          budget_period: "lifetime",
          budget_usd: "11.000001",
        },
      },
    });
    expect(
      state.queries.some(
        (q) =>
          q.path === "/config" && q.query === "?parameter_catalog_version=27",
      ),
    ).toBe(true);
    expect(
      state.queries.some(
        (q) =>
          q.path === "/quota-policies/status" &&
          q.query === "?status_version=3",
      ),
    ).toBe(true);
    expect(state.errors).toEqual([]);
  });
test("lifetime capability stays independent of calendar and status flags remain truthful", async ({
  page,
}) => {
  await open(page, { lifeWrite: false, lifeFlag: false });
  const usage = page.getByRole("region", { name: "Current quota usage" });
  await expect(usage).toContainText("lifetime budget enforcement is disabled");
  await page
    .getByRole("button", { name: "Manage lifetime_limit", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota lifetime_limit", exact: true })
    .click();
  const editor = formDialog(page, /^((New|Edit) quota policy)$/);
  await expect(editor).toContainText("read only");
  await expect(
    editor.getByRole("button", { name: "Save quota policy" }),
  ).toBeDisabled();
  await editor.getByRole("button", { name: "Cancel", exact: true }).click();
  await page
    .getByRole("button", { name: "Manage calendar_limit", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota calendar_limit", exact: true })
    .click();
  await expect(
    editor.getByRole("button", { name: "Save quota policy" }),
  ).toBeEnabled();
  await expect(
    editor.getByLabel("Budget period").locator('option[value="lifetime"]'),
  ).toHaveJSProperty("disabled", true);
});
test("V2 or a private bucket date cannot certify lifetime headroom", async ({
  page,
}) => {
  await open(page, { malformed: true });
  await expect(
    page.getByRole("region", { name: "Current quota usage" }),
  ).toContainText("Current usage unavailable");
  await expect(page.locator(".content > .quota-page")).not.toContainText(
    "1970",
  );
  await page.unrouteAll({ behavior: "wait" });
  await open(page, { statusVersion: 2 });
  await page.reload();
  await expect(
    page.getByRole("region", { name: "Current quota usage" }),
  ).toContainText("Current usage unavailable");
});
test("a late lifetime save cannot restore authority after its capability is revoked", async ({
  page,
}) => {
  const state = await open(page);
  await page
    .getByRole("button", { name: "Manage lifetime_limit", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota lifetime_limit", exact: true })
    .click();
  state.hold();
  await formDialog(page, /^((New|Edit) quota policy)$/)
    .getByRole("button", { name: "Save quota policy", exact: true })
    .click();
  await expect.poll(() => state.held()).toBe(true);
  await changeConfig(page, {
    quota_policy_access: { calendar_write: true, lifetime_write: false },
  });
  await expect(formDialog(page, /^((New|Edit) quota policy)$/)).toHaveCount(0);
  state.release();
  await page
    .getByRole("button", { name: "Manage lifetime_limit", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota lifetime_limit", exact: true })
    .click();
  await expect(
    formDialog(page, /^((New|Edit) quota policy)$/).getByRole("button", {
      name: "Save quota policy",
    }),
  ).toBeDisabled();
  expect(state.writes.length).toBe(1);
  expect(state.errors).toEqual([]);
});
test("lifetime alert presents real creation time and never the private counter anchor", async ({
  page,
}) => {
  await open(page);
  await page
    .getByRole("tab", { name: "Projects & alerts", exact: true })
    .click();
  const table = page.locator("section").filter({
    has: page.getByRole("heading", { name: "Budget alerts", exact: true }),
  });
  await expect(table).toContainText("Lifetime budget · never resets");
  await expect(table).toContainText("synthetic-lifetime-request");
  await expect(table).not.toContainText("1970");
});
