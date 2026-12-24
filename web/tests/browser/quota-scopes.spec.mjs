import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { quotaCatalog, quotaLedger } from "./quota-fixture.mjs";
import { trustedParameterCatalog } from "../../src/parameterCatalog.ts";
async function open(
  page,
  { width = 1440, globalWrite = true, globalFlag = true } = {},
) {
  await page.setViewportSize({ width, height: 1100 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    quota_management: true,
    budget_limits: true,
    tpm_limits: true,
    calendar_budget_periods: true,
    lifetime_budget_limits: true,
    temporary_budget_increases: true,
    global_budget_limits: globalFlag,
    provider_budget_limits: true,
  });
  config.permissions.push("quotas:read", "quotas:manage");
  config.infrastructure = { parameter_catalog: trustedParameterCatalog(18) };
  config.quota_policy_access = {
    calendar_write: true,
    lifetime_write: true,
    temporary_write: true,
    global_write: globalWrite,
    provider_write: true,
  };
  const catalog = quotaCatalog(),
    providerID = config.providers[0].id,
    p = {
      id: "global_limit",
      subject: "global",
      subject_id: "gateway",
      budget_usd: "10",
      budget_period: "lifetime",
    };
  catalog.policies = [
    { ...p, source: "console" },
    {
      ...p,
      id: "provider_limit",
      subject: "provider",
      subject_id: providerID,
      source: "console",
    },
  ];
  catalog.quota_base_access = { adopt_write: globalWrite };
  const writes = [],
    errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      u = new URL(req.url()),
      path = u.pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push(req.postDataJSON());
      return route.fulfill({ json: { version: 8 } });
    }
    const status = {
      schema_version: 5,
      version: catalog.version,
      base_fingerprint: catalog.base_fingerprint,
      observed_at: "2026-11-12T12:00:00Z",
      tpm_enabled: true,
      budget_enabled: true,
      calendar_budget_periods_enabled: true,
      lifetime_budget_limits_enabled: true,
      temporary_budget_increases_enabled: true,
      global_budget_limits_enabled: globalFlag,
      provider_budget_limits_enabled: true,
      items: catalog.policies.map(({ source, ...v }) => ({
        ...v,
        temporary_budget_increase: null,
        effective_budget_usd: "10",
        temporary_increase_applied: false,
        temporary_increase_state: "not_configured",
        committed_usd: "1",
        remaining_usd: "9",
        budget_window_start: null,
        budget_resets_at: null,
      })),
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
                ? {
                    items: [],
                    total: 0,
                    limit: 25,
                    offset: 0,
                    truncated: false,
                  }
                : path === "/quota-policies/ledger"
                  ? quotaLedger()
                  : path === "/analytics"
                    ? fixtures.report
                    : { items: [], data: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/#/quotas");
  await page
    .getByRole("button", { name: "Manage provider_limit", exact: true })
    .waitFor();
  return { writes, errors, providerID };
}
for (const width of [1440, 390])
  test(`money scopes use fixed global identity and reviewed provider at ${width}px`, async ({
    page,
  }, testInfo) => {
    const state = await open(page, { width });
    await page
      .getByRole("button", { name: "Manage global_limit", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Edit quota global_limit", exact: true })
      .click();
    let editor = formDialog(page, /^((New|Edit) quota policy)$/);
    await expect(
      editor.getByRole("textbox", { name: "Subject ID", exact: true }),
    ).toHaveValue("gateway");
    await expect(
      editor.getByRole("textbox", { name: "Subject ID", exact: true }),
    ).toBeDisabled();
    await expect(
      editor.getByLabel("TPM ceiling", { exact: true }),
    ).toBeDisabled();
    await editor
      .getByRole("heading", { name: "Edit quota policy", exact: true })
      .scrollIntoViewIfNeeded();
    await page.screenshot({
      path: testInfo.outputPath(`global-identity-${width}.png`),
    });
    await editor.getByRole("button", { name: "Cancel", exact: true }).click();
    await page
      .getByRole("button", { name: "Manage provider_limit", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Edit quota provider_limit", exact: true })
      .click();
    editor = formDialog(page, /^((New|Edit) quota policy)$/);
    await expect(
      editor.getByRole("combobox", { name: "Subject ID", exact: true }),
    ).toHaveValue(state.providerID);
    await expect(
      editor
        .getByRole("combobox", { name: "Subject ID", exact: true })
        .locator("option"),
    ).toHaveCount(fixtures.config.providers.length + 1);
    await editor
      .getByRole("heading", { name: "Edit quota policy", exact: true })
      .scrollIntoViewIfNeeded();
    await page.screenshot({
      path: testInfo.outputPath(`provider-identity-${width}.png`),
    });
    await editor.getByLabel("Budget USD", { exact: true }).fill("11");
    await editor
      .getByRole("button", { name: "Save quota policy", exact: true })
      .click();
    await expect.poll(() => state.writes.length).toBe(1);
    expect(state.writes[0].policy).toMatchObject({
      subject: "provider",
      subject_id: state.providerID,
      budget_usd: "11",
    });
    expect(state.writes[0].policy).not.toHaveProperty("tpm");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    expect(state.errors).toEqual([]);
  });
test("global scope unavailable capability cannot block free provider and scopeOFF is visibly failclosed", async ({
  page,
}) => {
  await open(page, { globalWrite: false, globalFlag: false });
  await page
    .getByRole("button", { name: "Manage global_limit", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota global_limit", exact: true })
    .click();
  let editor = formDialog(page, /^((New|Edit) quota policy)$/);
  await expect(editor).toContainText("read only");
  await expect(
    editor.getByRole("button", { name: "Save quota policy", exact: true }),
  ).toBeDisabled();
  await editor.getByRole("button", { name: "Cancel", exact: true }).click();
  await page
    .getByRole("button", { name: "Manage provider_limit", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota provider_limit", exact: true })
    .click();
  editor = formDialog(page, /^((New|Edit) quota policy)$/);
  await expect(
    editor.getByRole("button", { name: "Save quota policy", exact: true }),
  ).toBeEnabled();
  await expect(
    page.getByRole("region", { name: "Current quota usage" }),
  ).toContainText("Admission blocked");
});
