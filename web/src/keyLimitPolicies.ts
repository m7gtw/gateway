import { api, can, getConfig, type Config, type RatePolicy } from "./api";
import { exactDecimal } from "./format";
import { quotaCalendarWritable } from "./QuotaCalendar";
import { approvedQuotaDecimal, validQuotaCatalog } from "./QuotaHelpers";
import type { QuotaBudgetPeriod, QuotaCatalog } from "./QuotaTypes";
import { readVersionedRateStatus } from "./ratePolicyState";

export type KeyLimit =
  | { kind: "spending"; amount: string; period: QuotaBudgetPeriod }
  | { kind: "rate"; rpm: number };

export type OrganizationKeyLimits = {
  organization: { id: string };
  ceilings: {
    quota_policies: QuotaCatalog["policies"];
    rate_policies: RatePolicy[];
  };
  budgets?: {
    configuration_version: number;
    rate_policy_management: boolean;
    rate_policies: RatePolicy[];
    rate_read_only: string[];
  };
};

export function organizationRPMEditable(
  policy: Pick<
    RatePolicy,
    "id" | "rpm" | "max_concurrent" | "requests_per_window" | "mode"
  >,
  readOnly: string[],
) {
  return (
    !!policy.rpm &&
    !policy.max_concurrent &&
    !policy.requests_per_window &&
    policy.mode !== "observe" &&
    !readOnly.includes(policy.id)
  );
}

export function canCreateKeyBudget(config: Config | null) {
  return (
    !!config &&
    !!config.features.budget_limits &&
    !!config.features.quota_management &&
    can(config, "quotas:manage") &&
    ((config.admin_role === "admin" && can(config, "quotas:read")) ||
      !!config.admin_organization_id)
  );
}

export function canCreateKeyRate(config: Config | null) {
  return (
    !!config?.features.rate_limits &&
    !!config.features.rate_policy_management &&
    can(config, "rates:manage") &&
    (config.admin_organization_id
      ? can(config, "teams:read")
      : can(config, "config:read") &&
        (!config.features.rate_limit_observe_mode || can(config, "rates:read")))
  );
}

export function keyBudgetPeriods(config: Config): QuotaBudgetPeriod[] {
  const periods: QuotaBudgetPeriod[] = [
    "day",
    "week",
    "month",
    "quarter",
    "year",
    "lifetime",
  ];
  return periods.filter(
    (budget_period) =>
      (budget_period !== "lifetime" ||
        config.features.lifetime_budget_limits) &&
      (!["week", "quarter", "year"].includes(budget_period) ||
        config.features.calendar_budget_periods) &&
      quotaCalendarWritable(config, {
        id: "",
        subject: "key",
        subject_id: "",
        budget_period,
      }),
  );
}

export function keyBudgetAmountValid(amount: string) {
  return approvedQuotaDecimal(amount, 1_000_000n) && /[1-9]/.test(amount);
}

export async function saveKeyLimit(
  keyID: string,
  limit: KeyLimit,
  csrf: string,
  signal: AbortSignal,
  organizationID?: string,
) {
  const subject = { subject: "key", subject_id: keyID, disabled: false };
  const changed =
    "The policy ID is already in use. Review the policy before editing it.";
  if (limit.kind === "spending") {
    const id = `spend-${keyID}`;
    const catalog = await api<QuotaCatalog>("/quota-policies", { signal });
    if (
      !validQuotaCatalog(catalog) ||
      catalog.base_mismatch ||
      (catalog.organization_id || "") !== (organizationID || "")
    )
      throw new Error(
        "The quota catalog is unavailable or its YAML base needs review.",
      );
    const current = catalog.policies.find((p) => p.id === id);
    if (current) {
      if (
        current.source === "console" &&
        current.subject === subject.subject &&
        current.subject_id === keyID &&
        !current.disabled &&
        !current.soft_budget &&
        current.budget_period === limit.period &&
        exactDecimal(current.budget_usd || "") === exactDecimal(limit.amount) &&
        !current.temporary_budget_increase &&
        !current.tpm &&
        !current.tpd &&
        !current.alert_thresholds?.length &&
        !current.budget_fallbacks?.length &&
        !current.child &&
        !current.clients?.length
      )
        return;
      throw new Error(changed);
    }
    await api(
      `/quota-policies/${encodeURIComponent(id)}`,
      {
        method: "PUT",
        signal,
        body: JSON.stringify({
          version: catalog.version,
          base_fingerprint: catalog.base_fingerprint,
          policy: {
            id,
            ...subject,
            budget_usd: limit.amount,
            budget_period: limit.period,
          },
        }),
      },
      csrf,
    );
    return;
  }
  const id = `rpm-${keyID}`;
  const organizationView = organizationID
    ? await api<OrganizationKeyLimits>("/organization", { signal })
    : undefined;
  const organization =
    organizationView?.organization?.id === organizationID
      ? organizationView?.budgets
      : undefined;
  const config = organizationID ? undefined : await getConfig(signal);
  const version = organization?.configuration_version ?? config?.version;
  const policies = organization?.rate_policies ?? config?.rate_policies;
  if (
    !(
      organization?.rate_policy_management ||
      (config && canCreateKeyRate(config))
    ) ||
    !Number.isSafeInteger(version) ||
    !Array.isArray(policies)
  )
    throw new Error("The rate policy configuration is unavailable.");
  const current = policies.find((p) => p.id === id);
  if (current) {
    if (
      (organization
        ? Array.isArray(organization.rate_read_only) &&
          !organization.rate_read_only.includes(id)
        : current.source === "console" && !current.declared) &&
      !current.disabled &&
      current.subject === subject.subject &&
      current.subject_id === keyID &&
      current.rpm === limit.rpm &&
      !current.max_concurrent &&
      current.mode !== "observe"
    ) {
      if (
        !config?.features.rate_limit_observe_mode ||
        current.mode === "enforce"
      )
        return;
      const raw = await api<unknown>("/rate-policies/status?status_version=2", {
        signal,
      });
      const counter = readVersionedRateStatus(raw, config)?.items.get(id);
      if (counter && counter.wouldLimit === undefined) return;
    }
    throw new Error(changed);
  }
  await api(
    `/rate-policies/${encodeURIComponent(id)}`,
    {
      method: "PUT",
      signal,
      body: JSON.stringify({
        version,
        policy: { id, ...subject, rpm: limit.rpm },
      }),
    },
    csrf,
  );
}
