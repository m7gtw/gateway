import test from "node:test";
import assert from "node:assert/strict";
import { trustedParameterCatalog } from "../src/parameterCatalog.ts";
import {
  moneySubjectDefinition,
  moneySubjectError,
} from "../src/QuotaScopes.ts";
import {
  quotaCalendarAccess,
  quotaTemporaryAccess,
  quotaMoneyAccess,
  quotaCalendarWritable,
  quotaAuthority,
  readQuotaStatus,
} from "../src/QuotaCalendar.ts";
import { temporaryDefinition } from "../src/QuotaTemporary.ts";
import { readTemporaryHistory } from "../src/QuotaTemporaryHistory.ts";
import { readProviderPoolDefinition } from "../src/providerCredentials.ts";
import { rateDefinition } from "../src/ratePolicyState.ts";
const meta = () => trustedParameterCatalog(18),
  fp = "a".repeat(64),
  p = {
    id: "global_limit",
    subject: "global",
    subject_id: "gateway",
    budget_usd: "10",
    budget_period: "lifetime",
  };
const conf = () => ({
  version: 4,
  admin_role: "admin",
  permissions: ["quotas:read", "quotas:manage"],
  providers: [{ id: "openai" }],
  features: {
    budget_limits: true,
    tpm_limits: true,
    calendar_budget_periods: true,
    lifetime_budget_limits: true,
    temporary_budget_increases: true,
    global_budget_limits: true,
    provider_budget_limits: true,
  },
  quota_policy_access: {
    calendar_write: true,
    lifetime_write: true,
    temporary_write: true,
    global_write: true,
    provider_write: true,
  },
  infrastructure: { parameter_catalog: meta() },
});
test("V18 appends only the two money subjects and keeps every older editor accepted", () => {
  assert.equal(trustedParameterCatalog(17).parameters.length, 105);
  assert.equal(meta().parameters.length, 106);
  assert.equal(moneySubjectDefinition(trustedParameterCatalog(17)), null);
  assert.deepEqual(moneySubjectDefinition(meta()).values, [
    "global",
    "provider",
  ]);
  assert.ok(temporaryDefinition(meta()));
  assert.ok(readProviderPoolDefinition(meta()));
  assert.ok(rateDefinition(meta()));
  const bad = meta();
  bad.parameters.at(-1).money_only = false;
  assert.equal(moneySubjectDefinition(bad), null);
  assert.equal(temporaryDefinition(bad), null);
});
test("money-only domains, independent five capabilities and provider authority fail closed", () => {
  const c = conf(),
    d = moneySubjectDefinition(meta());
  assert.equal(moneySubjectError(p, d), "");
  assert.equal(
    moneySubjectError({ ...p, subject: "provider", subject_id: "openai" }, d, [
      "openai",
    ]),
    "",
  );
  for (const patch of [
    { subject_id: "other" },
    { tpm: 1 },
    { tpd: 1 },
    { tpm: NaN },
    { budget_usd: "0.0" },
    { budget_usd: "1000001" },
    { budget_usd: "10.0000001" },
  ])
    assert.ok(moneySubjectError({ ...p, ...patch }, d));
  assert.ok(
    moneySubjectError({ ...p, subject: "provider", subject_id: "missing" }, d, [
      "openai",
    ]),
  );
  assert.equal(quotaMoneyAccess(c.quota_policy_access, 17).global_write, false);
  assert.equal(quotaCalendarAccess(c.quota_policy_access, 17), false);
  assert.equal(quotaTemporaryAccess(c.quota_policy_access, 18), true);
  c.quota_policy_access.global_write = false;
  assert.equal(quotaCalendarWritable(c, p), false);
  assert.equal(
    quotaCalendarWritable(c, {
      ...p,
      subject: "provider",
      subject_id: "openai",
    }),
    true,
  );
  const before = quotaAuthority(c, "csrf");
  c.providers = [];
  assert.notEqual(quotaAuthority(c, "csrf"), before);
});
test("V5 binds scope flags and rejects unsupported earlier status even if legacy rows are omitted", () => {
  const c = conf(),
    catalog = { version: 2, base_fingerprint: fp, policies: [p], rates: [] },
    status = {
      schema_version: 5,
      version: 2,
      base_fingerprint: fp,
      observed_at: "2026-11-12T12:00:00Z",
      tpm_enabled: true,
      budget_enabled: true,
      calendar_budget_periods_enabled: true,
      lifetime_budget_limits_enabled: true,
      temporary_budget_increases_enabled: true,
      global_budget_limits_enabled: true,
      provider_budget_limits_enabled: true,
      items: [
        {
          ...p,
          budget_window_start: null,
          budget_resets_at: null,
          temporary_budget_increase: null,
          effective_budget_usd: "10",
          temporary_increase_applied: false,
          temporary_increase_state: "not_configured",
          committed_usd: "1",
          remaining_usd: "9",
        },
      ],
    };
  assert.ok(readQuotaStatus(status, catalog, c));
  for (const mutate of [
    (x) => (x.provider_budget_limits_enabled = false),
    (x) => delete x.global_budget_limits_enabled,
    (x) => (x.items[0].subject_id = "other"),
    (x) => (x.items[0].tpm = 1),
    (x) => (x.items[0].remaining_usd = "10"),
    (x) => {
      x.schema_version = 4;
      delete x.global_budget_limits_enabled;
      delete x.provider_budget_limits_enabled;
      x.items = [];
    },
  ]) {
    const x = structuredClone(status);
    mutate(x);
    assert.equal(readQuotaStatus(x, catalog, c), null);
  }
});
test("history knows new scopes only from full V18 metadata and preserves retired provider IDs", () => {
  const context = {
      ...p,
      subject: "provider",
      subject_id: "retired_provider",
      disabled: false,
      temporary_budget_increase: {
        amount_usd: "1",
        expires_at: "2035-01-01T00:00:00Z",
      },
    },
    row = {
      id: "9007199254740993",
      policy_id: p.id,
      quota_version: 2,
      action: "quota.policy.upsert",
      source: "effective",
      actor: "bootstrap_admin",
      request_id: "synthetic",
      trace_id: "",
      occurred_at: "2026-11-12T12:00:00Z",
      before_policy: null,
      after_policy: context,
    },
    page = { items: [row], total: 1, limit: 25, offset: 0, truncated: false };
  assert.ok(
    readTemporaryHistory(
      page,
      25,
      0,
      "",
      temporaryDefinition(meta()),
      moneySubjectDefinition(meta()),
    ),
  );
  assert.equal(
    readTemporaryHistory(page, 25, 0, "", temporaryDefinition(meta())),
    null,
  );
});
