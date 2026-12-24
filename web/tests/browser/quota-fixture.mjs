import { fixtures, openFold } from "./fixtures.mjs";
export const quotaFingerprint = "a".repeat(64);
export const quotaSettings = () => ({
  max_input_tokens: 2000000,
  max_items: 1024,
  max_tools: 128,
  max_content_parts: 128,
  max_output_tokens: 1000000,
  overrun_alert_tolerance_percent: 0,
  overrun_alert_dedupe_seconds: 0,
});
export const quotaCatalog = () => ({
  configuration_version: 4,
  quota_base_access: { adopt_write: true },
  rates_source: "console",
  settings: quotaSettings(),
  settings_source: "yaml",
  version: 7,
  base_fingerprint: quotaFingerprint,
  stored_base_fingerprint: quotaFingerprint,
  base_mismatch: false,
  connections: [
    {
      provider_id: "synthetic-openai",
      connection: "c".repeat(64),
      protocol: "openai",
      base_url: "https://provider.example/v1",
    },
  ],
  policies: [
    {
      id: "platform_limit",
      subject: "team",
      subject_id: fixtures.teams[0].id,
      tpm: 10000,
      budget_usd: "20.000001",
      budget_period: "day",
      disabled: false,
      source: "console",
    },
  ],
  rates: [
    {
      provider_id: "synthetic-openai",
      connection: "c".repeat(64),
      model: "text-synthetic",
      input_usd_per_million: "0.000001",
      output_usd_per_million: "2.500001",
      revision: "approved-r1",
    },
  ],
});
export const quotaStatus = () => ({
  observed_at: "2026-10-24T06:00:00Z",
  tpm_enabled: true,
  budget_enabled: true,
  items: [
    {
      id: "platform_limit",
      subject: "team",
      subject_id: fixtures.teams[0].id,
      tpm: 10000,
      tokens_used: 1500,
      tokens_remaining: 8500,
      minute_resets_at: "2026-10-24T06:01:00Z",
      budget_usd: "20.000001",
      budget_period: "day",
      committed_usd: "0.125000000001",
      remaining_usd: "19.875000000000",
      budget_resets_at: "2026-10-25T00:00:00Z",
    },
  ],
});
export const quotaLedger = () => ({
  limit: 100,
  offset: 0,
  items: [
    {
      id: "a".repeat(32),
      request_id: "synthetic-request-budget",
      trace_id: "c".repeat(32),
      key_id: fixtures.keys[0].id,
      team_id: fixtures.teams[0].id,
      model: "chat-synthetic",
      provider_id: "synthetic-openai",
      upstream_model: "text-synthetic",
      state: "unknown",
      budget_applied: true,
      reserved_tokens: 1500,
      reserved_usd: "0.125000000001",
      created_at: "2026-10-24T05:59:00Z",
    },
    {
      id: "b".repeat(32),
      request_id: "synthetic-request-tpm",
      trace_id: "d".repeat(32),
      key_id: fixtures.keys[0].id,
      team_id: fixtures.teams[0].id,
      model: "chat-tpm-only",
      provider_id: "synthetic-openai",
      upstream_model: "text-synthetic",
      state: "settled",
      budget_applied: false,
      reserved_tokens: 500,
      reserved_usd: "0",
      actual_usd: "0",
      input_tokens: 120,
      output_tokens: 5,
      created_at: "2026-10-24T05:58:00Z",
      settled_at: "2026-10-24T05:58:01Z",
    },
  ],
});
export async function setupQuotas(
  page,
  {
    role = "admin",
    flags = true,
    management = true,
    empty = false,
    error = false,
    unknown = false,
    conflict = false,
    baseMismatch = false,
    features = {},
    policies = null,
    children = null,
    statusItems = null,
    direct = false,
  } = {},
) {
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, features);
  config.admin_role = role;
  config.features.budget_limits = flags;
  config.features.tpm_limits = flags;
  config.features.quota_management = management;
  config.permissions = config.permissions.filter(
    (p) => !p.startsWith("quotas:"),
  );
  if (["admin", "viewer", "operator"].includes(role))
    config.permissions.push("quotas:read");
  if (role === "admin") config.permissions.push("quotas:manage");
  let catalog = quotaCatalog(),
    status = quotaStatus(),
    ledger = quotaLedger();
  if (empty) {
    catalog.policies = [];
    catalog.rates = [];
    status.items = [];
    ledger.items = [];
  }
  if (unknown) {
    delete status.items[0].tokens_used;
    delete status.items[0].tokens_remaining;
    delete status.items[0].committed_usd;
    delete status.items[0].remaining_usd;
  }
  if (policies) catalog.policies = policies;
  if (statusItems) status.items = statusItems;
  if (baseMismatch) {
    catalog.base_mismatch = true;
    catalog.stored_base_fingerprint = "b".repeat(64);
  }
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    const body = req.postData() ? JSON.parse(req.postData()) : null;
    requests.push({
      path,
      method: req.method(),
      body,
      csrf: req.headers()["x-csrf-token"],
    });
    if (path.startsWith("/quota") && req.method() !== "GET") {
      if (conflict) {
        catalog.version = 8;
        return route.fulfill({
          status: 409,
          json: { error: { message: "Quota version conflict" } },
        });
      }
      if (path === "/quota-policies/adopt-base") catalog.base_mismatch = false;
      else if (path === "/quota-settings") {
        if (req.method() === "DELETE") {
          catalog.settings = quotaSettings();
          catalog.settings_source = "yaml";
        } else {
          catalog.settings = { ...quotaSettings(), ...body.settings };
          catalog.settings_source = "console";
        }
      } else if (path === "/quota-rates") {
        if (req.method() === "DELETE") {
          catalog.rates = [];
          catalog.rates_source = "yaml";
        } else catalog.rates = body.rates;
      } else if (req.method() === "DELETE") catalog.policies = [];
      else catalog.policies = [{ ...body.policy, source: "console" }];
      catalog.version++;
      return route.fulfill({ status: 204 });
    }
    if (req.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Unrelated mutation blocked" } },
      });
    if (error && path.startsWith("/quota"))
      return route.fulfill({
        status: 503,
        json: { error: { message: "Synthetic quota storage unavailable" } },
      });
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : path === "/catalog/models"
                ? fixtures.catalog
                : path === "/pricing"
                  ? { items: [] }
                  : path === "/quota-policies"
                    ? catalog
                    : path === "/quota-policies/status"
                      ? status
                      : path === "/quota-policies/ledger"
                        ? ledger
                        : children && path.endsWith("/children")
                          ? children(path)
                          : { items: [] },
    });
  });
  await page.goto(direct ? "/ui/#/quotas" : "/ui/");
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  // Navigation mounts after asynchronous session/config loading. isVisible()
  // is an immediate probe and would otherwise mistake an unmounted toggle for
  // desktop layout, leaving the mobile sidebar outside the viewport.
  await page.locator(".app-shell .topbar").waitFor({ state: "attached" });
  if (!direct && (await toggle.isVisible())) await toggle.click();
  const menu = page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Budget & TPM", exact: true });
  if (
    !direct &&
    ["admin", "viewer", "operator"].includes(role) &&
    (flags || management)
  ) {
    await menu.click();
    if (await toggle.isVisible())
      await page.waitForFunction(
        () =>
          document.querySelector(".sidebar").getBoundingClientRect().right <= 0,
      );
  }
  return {
    requests,
    menu,
    advance: () => {
      catalog.version = 10;
      catalog.base_fingerprint = "d".repeat(64);
    },
  };
}

export function openQuotaFold(page, title) {
  return openFold(
    page.getByRole("tabpanel", { name: "Limits & reservations", exact: true }),
    title,
  );
}
