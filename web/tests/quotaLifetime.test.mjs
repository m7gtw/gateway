import test from "node:test";
import assert from "node:assert/strict";
import { trustedParameterCatalog } from "../src/parameterCatalog.ts";
import { readProviderPoolDefinition } from "../src/providerCredentials.ts";
import { rateDefinition } from "../src/ratePolicyState.ts";
import {
  calendarDefinition,
  lifetimeDefinition,
  quotaCalendarWritable,
  quotaAuthority,
  readQuotaStatus,
  quotaCalendarAccess,
  quotaLifetimeAccess,
} from "../src/QuotaCalendar.ts";
const fp = "a".repeat(64),
  at = "2026-11-12T12:00:30Z";
const policy = {
  id: "forever_limit",
  subject: "team",
  subject_id: "team_synthetic",
  budget_usd: "20.000001",
  budget_period: "lifetime",
};
const catalog = () => ({
  version: 7,
  base_fingerprint: fp,
  policies: [policy],
  rates: [],
});
const config = () => ({
  version: 4,
  admin_role: "admin",
  permissions: ["quotas:read", "quotas:manage"],
  features: {
    quota_management: true,
    budget_limits: true,
    tpm_limits: true,
    calendar_budget_periods: true,
    lifetime_budget_limits: true,
  },
  quota_policy_access: { calendar_write: true, lifetime_write: true },
  infrastructure: { parameter_catalog: trustedParameterCatalog(16) },
});
const status = () => ({
  schema_version: 3,
  version: 7,
  base_fingerprint: fp,
  observed_at: at,
  tpm_enabled: true,
  budget_enabled: true,
  calendar_budget_periods_enabled: true,
  lifetime_budget_limits_enabled: true,
  items: [
    {
      ...policy,
      budget_window_start: null,
      budget_resets_at: null,
      committed_usd: "0.125000000001",
      remaining_usd: "19.875000999999",
    },
  ],
});
test("V16 append leaves V15 calendar metadata finite and all previous editors functional", () => {
  assert.equal(trustedParameterCatalog().version, 12);
  assert.equal(trustedParameterCatalog(15).parameters.length, 103);
  assert.equal(trustedParameterCatalog(16).parameters.length, 104);
  assert.deepEqual(calendarDefinition(trustedParameterCatalog(16)).values, [
    "day",
    "week",
    "month",
    "quarter",
    "year",
  ]);
  assert.equal(lifetimeDefinition(trustedParameterCatalog(15)), null);
  assert.equal(lifetimeDefinition(trustedParameterCatalog(16)).reset, "never");
  assert.ok(readProviderPoolDefinition(trustedParameterCatalog(16)));
  assert.ok(rateDefinition(trustedParameterCatalog(16)));
  const bad = trustedParameterCatalog(16);
  bad.parameters.at(-1).reset = "year";
  assert.equal(lifetimeDefinition(bad), null);
  assert.equal(calendarDefinition(bad), null);
  assert.equal(readProviderPoolDefinition(bad), null);
});
test("negotiated capabilities are independent, closed and authority-sensitive", () => {
  assert.equal(quotaCalendarAccess({ calendar_write: true }, 15), true);
  assert.equal(quotaCalendarAccess({ calendar_write: true }, 16), false);
  assert.equal(quotaLifetimeAccess({ calendar_write: true }, 15), false);
  assert.equal(
    quotaCalendarAccess({ calendar_write: true, lifetime_write: true }, 15),
    false,
  );
  assert.equal(
    quotaLifetimeAccess({ calendar_write: true, lifetime_write: true }, 15),
    false,
  );
  const c = config();
  c.quota_policy_access.calendar_write = false;
  assert.equal(quotaCalendarWritable(c, policy), true);
  assert.equal(
    quotaCalendarWritable(c, { ...policy, budget_period: "quarter" }),
    false,
  );
  c.quota_policy_access = { calendar_write: true, lifetime_write: false };
  assert.equal(quotaCalendarWritable(c, policy), false);
  assert.equal(
    quotaCalendarWritable(c, { ...policy, budget_period: "quarter" }),
    true,
  );
  const before = quotaAuthority(c, "csrf");
  c.features.lifetime_budget_limits = false;
  assert.notEqual(quotaAuthority(c, "csrf"), before);
  for (const v of [
    undefined,
    {},
    null,
    { calendar_write: true, lifetime_write: "true" },
    { calendar_write: true, lifetime_write: true, extra: 1 },
  ]) {
    c.quota_policy_access = v;
    assert.equal(quotaCalendarWritable(c, policy), false);
  }
});
test("V3 requires explicit null lifetime dates and binds exact money/snapshot/flag; older versions never certify lifetime", () => {
  assert.ok(readQuotaStatus(status(), catalog(), config()));
  for (const mutate of [
    (v) => (v.schema_version = 2),
    (v) => delete v.lifetime_budget_limits_enabled,
    (v) => (v.lifetime_budget_limits_enabled = false),
    (v) => (v.items[0].budget_window_start = "1970-01-01T00:00:00Z"),
    (v) => (v.items[0].budget_resets_at = "9999-01-01T00:00:00Z"),
    (v) => delete v.items[0].budget_resets_at,
    (v) => v.version++,
    (v) => (v.items[0].remaining_usd = "0"),
    (v) => (v.items[0].soft_budget = "true"),
  ]) {
    const v = status();
    mutate(v);
    assert.equal(readQuotaStatus(v, catalog(), config()), null);
  }
  const unknown = status();
  delete unknown.items[0].committed_usd;
  delete unknown.items[0].remaining_usd;
  assert.equal(
    readQuotaStatus(unknown, catalog(), config()).items[0].remaining_usd,
    undefined,
  );
  const noMoney = {
    id: "tokens_only",
    subject: "team",
    subject_id: "team_synthetic",
    tpm: 10,
  };
  const c = catalog();
  c.policies = [noMoney];
  const raw = status();
  raw.items = [
    {
      ...noMoney,
      tokens_used: 2,
      tokens_remaining: 8,
      minute_resets_at: "2026-11-12T12:01:00Z",
      budget_window_start: null,
      budget_resets_at: null,
    },
  ];
  assert.ok(readQuotaStatus(raw, c, config()));
  raw.items[0].budget_resets_at = "1970-01-01T00:00:00Z";
  assert.equal(readQuotaStatus(raw, c, config()), null);
});
