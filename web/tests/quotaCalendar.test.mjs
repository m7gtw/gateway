import test from "node:test";
import assert from "node:assert/strict";
import { trustedParameterCatalog } from "../src/parameterCatalog.ts";
import { readProviderPoolDefinition } from "../src/providerCredentials.ts";
import { rateDefinition } from "../src/ratePolicyState.ts";
import {
  calendarDefinition,
  calendarWindow,
  quotaUTCTime,
  quotaCalendarWritable,
  quotaAuthority,
  quotaBaseWritable,
  readQuotaStatus,
} from "../src/QuotaCalendar.ts";
const fp = "a".repeat(64),
  at = "2024-02-29T12:00:30Z";
const config = () => ({
  version: 4,
  admin_role: "admin",
  admin_user_id: "actor",
  permissions: ["quotas:read", "quotas:manage"],
  features: {
    quota_management: true,
    budget_limits: true,
    tpm_limits: true,
    calendar_budget_periods: true,
  },
  quota_policy_access: { calendar_write: true },
  infrastructure: { parameter_catalog: trustedParameterCatalog(15) },
});
const policy = {
  id: "quarter",
  subject: "team",
  subject_id: "team_synthetic",
  budget_usd: "20.000001",
  budget_period: "quarter",
};
const catalog = () => ({
  configuration_version: 4,
  quota_base_access: { adopt_write: true },
  version: 7,
  base_fingerprint: fp,
  policies: [policy],
  rates: [],
});
const status = () => ({
  schema_version: 2,
  version: 7,
  base_fingerprint: fp,
  observed_at: at,
  tpm_enabled: true,
  budget_enabled: true,
  calendar_budget_periods_enabled: true,
  items: [
    {
      ...policy,
      committed_usd: "0.125000000001",
      remaining_usd: "19.875000999999",
      budget_window_start: "2024-01-01T00:00:00Z",
      budget_resets_at: "2024-04-01T00:00:00Z",
    },
  ],
});
test("V15 calendar metadata is closed and older pool/rate contracts keep working", () => {
  assert.equal(trustedParameterCatalog().version, 12);
  assert.ok(calendarDefinition(trustedParameterCatalog(15)));
  assert.equal(calendarDefinition(trustedParameterCatalog(14)), null);
  assert.ok(readProviderPoolDefinition(trustedParameterCatalog(15)));
  assert.ok(rateDefinition(trustedParameterCatalog(15)));
  const bad = trustedParameterCatalog(15);
  bad.parameters.at(-1).week_start = "sunday";
  assert.equal(calendarDefinition(bad), null);
  assert.equal(readProviderPoolDefinition(bad), null);
  assert.equal(rateDefinition(bad), null);
  const copied = calendarDefinition(trustedParameterCatalog(15));
  copied.quarter_start_months[0] = 2;
  assert.equal(
    calendarDefinition(trustedParameterCatalog(15)).quarter_start_months[0],
    1,
  );
});
test("calendar boundaries are UTC Monday/week and real leap/quarter/year boundaries", () => {
  for (const [period, start, end] of [
    ["day", "2024-02-29T00:00:00Z", "2024-03-01T00:00:00Z"],
    ["week", "2024-02-26T00:00:00Z", "2024-03-04T00:00:00Z"],
    ["month", "2024-02-01T00:00:00Z", "2024-03-01T00:00:00Z"],
    ["quarter", "2024-01-01T00:00:00Z", "2024-04-01T00:00:00Z"],
    ["year", "2024-01-01T00:00:00Z", "2025-01-01T00:00:00Z"],
  ])
    assert.deepEqual(calendarWindow(at, period), {
      start: Date.parse(start),
      end: Date.parse(end),
    });
  assert.deepEqual(calendarWindow("2024-12-31T23:59:59Z", "week"), {
    start: Date.parse("2024-12-30T00:00:00Z"),
    end: Date.parse("2025-01-06T00:00:00Z"),
  });
  assert.deepEqual(calendarWindow("2024-04-01T00:00:00Z", "quarter"), {
    start: Date.parse("2024-04-01T00:00:00Z"),
    end: Date.parse("2024-07-01T00:00:00Z"),
  });
  assert.equal(calendarWindow(at, "lifetime"), null);
  assert.equal(calendarWindow("not-date", "year"), null);
  assert.match(quotaUTCTime(at), /UTC/);
  assert.equal(quotaUTCTime(undefined), "Unavailable");
});
test("calendar writer/access projections are finite and stale authority cannot enable adoption", () => {
  const c = config();
  assert.equal(quotaCalendarWritable(c, policy), true);
  assert.equal(quotaBaseWritable(catalog(), c), true);
  const before = quotaAuthority(c, "csrf");
  c.features.calendar_budget_periods = false;
  assert.notEqual(quotaAuthority(c, "csrf"), before);
  assert.equal(quotaCalendarWritable(c, policy), true, "staging allowed");
  assert.notEqual(quotaAuthority(c, "other"), quotaAuthority(c, "csrf"));
  for (const access of [
    undefined,
    {},
    null,
    { calendar_write: true, extra: true },
    { calendar_write: "true" },
    { calendar_write: false },
  ]) {
    c.quota_policy_access = access;
    assert.equal(quotaCalendarWritable(c, policy), false);
    assert.equal(
      quotaCalendarWritable(c, { ...policy, budget_period: "month" }),
      true,
    );
  }
  for (const edit of [
    (v) => delete v.quota_base_access,
    (v) => v.configuration_version++,
    (v) => (v.quota_base_access = { adopt_write: true, extra: true }),
    (v) => (v.quota_base_access.adopt_write = false),
  ]) {
    const v = catalog();
    edit(v);
    assert.equal(quotaBaseWritable(v, config()), false);
  }
});
test("V2 quota status binds quota snapshot, flags, calendar boundaries and exact money without unknown→zero", () => {
  assert.ok(readQuotaStatus(status(), catalog(), config()));
  for (const mutate of [
    (v) => v.version++,
    (v) => (v.base_fingerprint = "b".repeat(64)),
    (v) => (v.items[0].subject_id = "foreign"),
    (v) => (v.items[0].budget_period = "month"),
    (v) => (v.items[0].budget_window_start = "2024-02-01T00:00:00Z"),
    (v) => (v.items[0].budget_resets_at = "2024-03-31T00:00:00Z"),
    (v) => (v.items[0].remaining_usd = "19.875000000000"),
    (v) => (v.items[0].committed_usd = 0),
    (v) => (v.items[0].private = "secret"),
    (v) => v.items.push(v.items[0]),
    (v) => (v.calendar_budget_periods_enabled = false),
    (v) => (v.items[0].subject = "end_user"),
  ]) {
    const v = status();
    mutate(v);
    assert.equal(readQuotaStatus(v, catalog(), config()), null);
  }
  const softCatalog = catalog();
  softCatalog.policies[0] = { ...policy, soft_budget: true };
  const soft = status();
  soft.items[0].soft_budget = true;
  assert.ok(readQuotaStatus(soft, softCatalog, config()));
  for (const bad of ["false", 1, null]) {
    soft.items[0].soft_budget = bad;
    assert.equal(readQuotaStatus(soft, softCatalog, config()), null);
  }
  const unknown = status();
  delete unknown.items[0].committed_usd;
  delete unknown.items[0].remaining_usd;
  const read = readQuotaStatus(unknown, catalog(), config());
  assert.ok(read);
  assert.equal(read.items[0].committed_usd, undefined);
  const legacy = {
    observed_at: at,
    tpm_enabled: true,
    budget_enabled: true,
    items: [{ ...policy, budget_period: "day" }],
  };
  const legacyCatalog = catalog();
  legacyCatalog.policies = [{ ...policy, budget_period: "day" }];
  assert.ok(readQuotaStatus(legacy, legacyCatalog, config()));
  assert.equal(readQuotaStatus(legacy, catalog(), config()), null);
  legacy.items[0].budget_period = "quarter";
  assert.equal(readQuotaStatus(legacy, catalog(), config()), null);
  const exhausted = status();
  exhausted.items[0].committed_usd = "21.000001";
  exhausted.items[0].remaining_usd = "0";
  assert.ok(readQuotaStatus(exhausted, catalog(), config()));
});
