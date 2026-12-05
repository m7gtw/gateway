import test from "node:test";
import assert from "node:assert/strict";
import { trustedParameterCatalog } from "../src/parameterCatalog.ts";
import {
  temporaryDefinition,
  quotaAbsoluteTime,
  temporaryIncreaseError,
  temporaryState,
} from "../src/QuotaTemporary.ts";
import { readTemporaryHistory } from "../src/QuotaTemporaryHistory.ts";
import {
  readQuotaStatus,
  quotaCalendarAccess,
  quotaTemporaryAccess,
} from "../src/QuotaCalendar.ts";
const definition = temporaryDefinition(trustedParameterCatalog(17)),
  fp = "a".repeat(64);
const p = {
  id: "temp_limit",
  subject: "team",
  subject_id: "team_synthetic",
  budget_usd: "10",
  budget_period: "lifetime",
  temporary_budget_increase: {
    amount_usd: "2.000001",
    expires_at: "2026-12-01T00:00:00.123456789Z",
  },
};
test("V17 append and independent capabilities preserve old metadata", () => {
  assert.ok(definition);
  assert.equal(trustedParameterCatalog(16).parameters.length, 104);
  assert.equal(trustedParameterCatalog(17).parameters.length, 105);
  assert.equal(temporaryDefinition(trustedParameterCatalog(16)), null);
  assert.equal(
    quotaTemporaryAccess(
      { calendar_write: true, lifetime_write: true, temporary_write: true },
      17,
    ),
    true,
  );
  assert.equal(
    quotaCalendarAccess(
      { calendar_write: true, lifetime_write: true, temporary_write: true },
      16,
    ),
    false,
  );
  assert.equal(
    quotaTemporaryAccess({ calendar_write: true, lifetime_write: true }, 17),
    false,
  );
});
test("absolute expiry and USD amounts preserve precision and state without workstation time", () => {
  assert.equal(
    quotaAbsoluteTime("2026-12-01T05:30:00.123456789+05:30").utc,
    p.temporary_budget_increase.expires_at,
  );
  for (const bad of [
    "2026-02-30T00:00:00Z",
    "2026-12-01T00:00",
    "0001-01-01T00:00:00+01:00",
    "9999-12-31T23:59:59-01:00",
  ])
    assert.equal(quotaAbsoluteTime(bad), null);
  assert.equal(temporaryIncreaseError(p, definition), "");
  assert.ok(
    temporaryIncreaseError({ ...p, budget_usd: "1000000" }, definition),
  );
  const at = "2026-12-01T00:00:00.123456788Z";
  assert.equal(
    temporaryState(p.temporary_budget_increase, "10", at, true, true).state,
    "active",
  );
  assert.equal(
    temporaryState(
      p.temporary_budget_increase,
      "10",
      p.temporary_budget_increase.expires_at,
      true,
      true,
    ).state,
    "expired",
  );
  assert.equal(
    temporaryState(p.temporary_budget_increase, "10", at, true, false).state,
    "staged",
  );
  assert.equal(
    temporaryState(p.temporary_budget_increase, "10", at, false, true).state,
    "budget_disabled",
  );
});
const row = () => ({
  id: "9007199254740993",
  policy_id: p.id,
  quota_version: 2,
  action: "quota.policy.upsert",
  source: "effective",
  actor: "bootstrap_admin",
  request_id: "synthetic-request",
  trace_id: "d".repeat(32),
  occurred_at: "2026-11-12T12:00:00Z",
  before_policy: null,
  after_policy: { ...p, disabled: false },
});
const page = () => ({
  items: [row()],
  total: 1,
  limit: 25,
  offset: 0,
  truncated: false,
});
test("actual five-field history DTO keeps opaque IDs, known noUSD context and unknown sides distinct", () => {
  assert.ok(readTemporaryHistory(page(), 25, 0, "", definition));
  const noMoney = page();
  noMoney.items[0].after_policy = {
    id: p.id,
    subject: "team",
    subject_id: "team_synthetic",
    budget_usd: "",
    budget_period: "",
    disabled: false,
    temporary_budget_increase: null,
  };
  assert.ok(readTemporaryHistory(noMoney, 25, 0, "", definition));
  for (const budget of ["0", "1000001"]) {
    const bad = page();
    bad.items[0].after_policy.temporary_budget_increase = null;
    bad.items[0].after_policy.budget_usd = budget;
    assert.equal(readTemporaryHistory(bad, 25, 0, "", definition), null);
  }
  for (const mutate of [
    (x) => delete x.total,
    (x) => (x.extra = true),
    (x) => (x.items[0].id = 9007199254740993),
    (x) => (x.items[0].after_policy.budget_period = ""),
    (x) => (x.items[0].source = "console"),
    (x) => (x.items[0].before_policy = {}),
  ]) {
    const x = page();
    mutate(x);
    assert.equal(readTemporaryHistory(x, 25, 0, "", definition), null);
  }
});
test("V4 financial status binds profile, DB-observed state, effective exact balance and flags", () => {
  const config = {
      features: {
        tpm_limits: true,
        budget_limits: true,
        calendar_budget_periods: true,
        lifetime_budget_limits: true,
        temporary_budget_increases: true,
      },
      infrastructure: { parameter_catalog: trustedParameterCatalog(17) },
    },
    catalog = { version: 2, base_fingerprint: fp, policies: [p], rates: [] },
    status = {
      schema_version: 4,
      version: 2,
      base_fingerprint: fp,
      observed_at: "2026-11-12T12:00:00Z",
      tpm_enabled: true,
      budget_enabled: true,
      calendar_budget_periods_enabled: true,
      lifetime_budget_limits_enabled: true,
      temporary_budget_increases_enabled: true,
      items: [
        {
          ...p,
          budget_window_start: null,
          budget_resets_at: null,
          effective_budget_usd: "12.000001",
          temporary_increase_applied: true,
          temporary_increase_state: "active",
          committed_usd: "1",
          remaining_usd: "11.000001",
        },
      ],
    };
  assert.ok(readQuotaStatus(status, catalog, config));
  for (const mutate of [
    (x) => (x.items[0].effective_budget_usd = "10"),
    (x) => (x.items[0].remaining_usd = "9"),
    (x) => (x.items[0].temporary_increase_applied = false),
    (x) => (x.items[0].temporary_increase_state = "expired"),
    (x) => delete x.items[0].temporary_budget_increase,
    (x) => (x.schema_version = 3),
  ]) {
    const x = structuredClone(status);
    mutate(x);
    assert.equal(readQuotaStatus(x, catalog, config), null);
  }
});
