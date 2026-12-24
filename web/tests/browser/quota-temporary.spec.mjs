import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { quotaCatalog, quotaLedger } from "./quota-fixture.mjs";
import { trustedParameterCatalog } from "../../src/parameterCatalog.ts";
async function open(
  page,
  { width = 1440, temp = true, write = true, code = 200 } = {},
) {
  await page.setViewportSize({ width, height: 1100 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    quota_management: true,
    budget_limits: true,
    tpm_limits: true,
    calendar_budget_periods: true,
    lifetime_budget_limits: true,
    temporary_budget_increases: temp,
  });
  config.permissions.push("quotas:read", "quotas:manage");
  config.infrastructure = { parameter_catalog: trustedParameterCatalog(17) };
  config.quota_policy_access = {
    calendar_write: true,
    lifetime_write: true,
    temporary_write: write,
  };
  const catalog = quotaCatalog();
  const p = {
    id: "temporary_limit",
    subject: "team",
    subject_id: fixtures.teams[0].id,
    budget_usd: "10",
    budget_period: "lifetime",
    temporary_budget_increase: {
      amount_usd: "2.000001",
      expires_at: "2035-01-01T00:00:00.123456789Z",
    },
  };
  catalog.policies = [{ ...p, source: "console" }];
  catalog.quota_base_access = { adopt_write: write };
  const writes = [],
    errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  const history = {
    items: [
      {
        id: "9007199254740993",
        policy_id: p.id,
        quota_version: 7,
        action: "quota.policy.upsert",
        source: "effective",
        actor: "bootstrap_admin",
        request_id: "synthetic-request",
        trace_id: "d".repeat(32),
        occurred_at: "2026-11-12T12:00:00Z",
        before_policy: null,
        after_policy: { ...p, disabled: false },
      },
    ],
    total: 1,
    limit: 25,
    offset: 0,
    truncated: false,
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const r = route.request(),
      u = new URL(r.url()),
      path = u.pathname.replace("/api/v1/admin", "");
    if (r.method() !== "GET") {
      writes.push(r.postDataJSON());
      return route.fulfill({
        status: code,
        json: code === 200 ? { version: 8 } : { error: { message: "Denied" } },
      });
    }
    const status = {
      schema_version: 4,
      version: catalog.version,
      base_fingerprint: catalog.base_fingerprint,
      observed_at: "2026-11-12T12:00:00Z",
      tpm_enabled: true,
      budget_enabled: true,
      calendar_budget_periods_enabled: true,
      lifetime_budget_limits_enabled: true,
      temporary_budget_increases_enabled: temp,
      items: [
        {
          ...p,
          budget_window_start: null,
          budget_resets_at: null,
          temporary_increase_applied: temp,
          temporary_increase_state: temp ? "active" : "staged",
          effective_budget_usd: temp ? "12.000001" : "10",
          committed_usd: "1",
          remaining_usd: temp ? "11.000001" : "9",
        },
      ],
    };
    const data =
      path === "/config"
        ? config
        : path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/quota-policies"
            ? catalog
            : path === "/quota-policies/status"
              ? status
              : path === "/quota-policies/temporary-increases/history"
                ? history
                : path === "/quota-policies/ledger"
                  ? quotaLedger()
                  : path === "/analytics"
                    ? fixtures.report
                    : { items: [], data: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/#/quotas");
  await page
    .getByRole("button", { name: "Manage temporary_limit", exact: true })
    .waitFor();
  return { writes, errors };
}
for (const width of [1440, 390])
  test(`temporary budget preserves absolute expiry and history at ${width}px`, async ({
    page,
  }, testInfo) => {
    const state = await open(page, { width });
    const history = page.locator(".quota-temporary-history");
    await expect(history).toHaveClass(/panel/);
    await expect(history.getByLabel("Policy ID", { exact: true })).toHaveCSS(
      "border-radius",
      `${await page.locator("html").evaluate((root) => parseFloat(getComputedStyle(root).fontSize))}px`,
    );
    await expect(history).toContainText("No temporary context recorded");
    await expect(history).toContainText("+US$2.000001");
    const usage = page.getByRole("region", { name: "Current quota usage" });
    await expect(usage).toContainText("Active at observation");
    await expect(usage).toContainText("12.000001");
    await page
      .getByRole("button", { name: "Manage temporary_limit", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Edit quota temporary_limit", exact: true })
      .click();
    const editor = formDialog(page, /^((New|Edit) quota policy)$/);
    await editor
      .getByText("Budget overrides, child limits and alerts", { exact: true })
      .click();
    await expect(
      editor.getByLabel("Expires at (UTC, RFC3339)", { exact: true }),
    ).toHaveValue("2035-01-01T00:00:00.123456789Z");
    // The per-child template fieldset shares this class and its geometry.
    await expect(editor.locator(".quota-temporary-editor")).toHaveCount(2);
    for (const name of ["Temporary budget increase", "Per-child template"]) {
      const group = editor.getByRole("group", { name, exact: true });
      await expect(group).toHaveClass("quota-temporary-editor");
      await expect(group).toHaveCSS("border-radius", "12px");
    }
    await editor.getByLabel("Budget USD", { exact: true }).fill("11");
    await editor.scrollIntoViewIfNeeded();
    await page.screenshot({
      path: testInfo.outputPath(`quota-temporary-${width}.png`),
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
    expect(state.writes[0].policy.temporary_budget_increase.expires_at).toBe(
      "2035-01-01T00:00:00.123456789Z",
    );
    expect(state.errors).toEqual([]);
    await history.scrollIntoViewIfNeeded();
    await page.screenshot({
      path: testInfo.outputPath(`quota-history-${width}.png`),
    });
  });
test("staged increase retains base headroom and denied write cannot rearm after cancel", async ({
  page,
}) => {
  const state = await open(page, { temp: false, code: 403 });
  await expect(
    page.getByRole("region", { name: "Current quota usage" }),
  ).toContainText("Staged · increase flag off");
  await page
    .getByRole("button", { name: "Manage temporary_limit", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota temporary_limit", exact: true })
    .click();
  let editor = formDialog(page, /^((New|Edit) quota policy)$/);
  await editor.getByLabel("Budget USD", { exact: true }).fill("11");
  await editor
    .getByRole("button", { name: "Save quota policy", exact: true })
    .click();
  await expect.poll(() => state.writes.length).toBe(1);
  // The denial discards the drafts and the loaded policies. The Edit button
  // was asserted disabled right after the write, which only caught the
  // in-flight state: on a slow runner the 403 was handled first and the
  // list was already gone. What must hold is that a refresh cannot
  // re-arm editing: the policy is listed again, with no Edit action.
  await expect(page.getByRole("alert")).toContainText(
    "Quota editing was denied; drafts were discarded.",
  );
  await expect(formDialog(page, /^((New|Edit) quota policy)$/)).toHaveCount(0);
  await page
    .getByRole("button", { name: "Refresh quotas", exact: true })
    .click();
  const policies = page.getByRole("region", { name: "Quota policies" });
  await expect(
    policies.getByRole("row").filter({ hasText: "temporary_limit" }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", {
      name: "Edit quota temporary_limit",
      exact: true,
    }),
  ).toHaveCount(0);
  expect(state.writes).toHaveLength(1);
  await expect(page.locator(".quota-temporary-history")).toContainText(
    "Effective policy",
  );
  expect(state.errors).toEqual([]);
});
