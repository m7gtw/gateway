import type { ReactNode } from "react";
import {
  can,
  type Config,
  type ManagedKey,
  type RatePolicy,
  type Team,
} from "./api";
import { Help } from "./Help";
import { dashboardUSD, formatUSD } from "./format";
import {
  budgetPeriodLabel,
  quotaCalendarWritable,
  quotaUTCTime,
} from "./QuotaCalendar";
import { quotaDecimal, validQuotaCatalog } from "./QuotaHelpers";
import { quotaUSDUnits } from "./QuotaTemporary";
import type {
  QuotaCatalog,
  QuotaChildStatus,
  QuotaPolicy,
  QuotaStatus,
} from "./QuotaTypes";
import {
  policyEnforced,
  policyWritable,
  readVersionedRateStatus,
} from "./ratePolicyState";
import { useKeyLookup } from "./keyOwnership";
import {
  organizationRPMEditable,
  type OrganizationKeyLimits,
} from "./keyLimitPolicies";

type Row = {
  id: string;
  scope: string;
  scopeDetail?: string;
  subjectID: string;
  href?: string;
  usage: ReactNode[];
  sharedBudget?: { period: string; remaining?: string; units: bigint | null };
  sharedRate?: { window: string; remaining: number };
};

const scopeLabels: Record<string, string> = {
  tenant: "Organization",
  end_user: "End user",
  key_model: "Key + model",
};
const scopeLabel = (subject: string) =>
  scopeLabels[subject] || subject.charAt(0).toUpperCase() + subject.slice(1);

function usd(value: string) {
  return (
    <span title={formatUSD(value)}>{dashboardUSD(Number(value)).text}</span>
  );
}

function count(remaining: number | undefined, limit: number, units: string) {
  return remaining === undefined
    ? `${limit.toLocaleString()} ${units} · remaining unavailable`
    : `${remaining.toLocaleString()} of ${limit.toLocaleString()} ${units} left`;
}

const perWindow: Record<string, string> = {
  "1m": "minute",
  "1h": "hour",
  "1d": "day",
};

export function KeyLimits({
  record,
  config,
  team,
  scope,
}: {
  record: ManagedKey;
  config: Config;
  team?: Team;
  scope: string;
}) {
  const global =
    !config.admin_organization_id &&
    ["admin", "viewer", "operator"].includes(config.admin_role);
  const quotaOn = !!(
    config.features.budget_limits || config.features.tpm_limits
  );
  const quotas =
    quotaOn &&
    ((global && can(config, "quotas:read")) ||
      (!!config.admin_organization_id && can(config, "quotas:manage")));
  const rates =
    (can(config, "rates:read") ||
      (!!config.admin_organization_id && can(config, "rates:manage"))) &&
    !!(config.features.rate_limits || config.features.concurrency_limits);
  const organizationView = useKeyLookup<OrganizationKeyLimits>(
    (quotas || rates) &&
      config.admin_organization_id &&
      can(config, "teams:read")
      ? "/organization"
      : "",
    scope,
  )?.data;
  const organization =
    organizationView?.organization?.id === config.admin_organization_id
      ? organizationView
      : undefined;
  const catalogLookup = useKeyLookup<QuotaCatalog>(
    quotas ? "/quota-policies" : "",
    scope,
  );
  const statusLookup = useKeyLookup<QuotaStatus>(
    quotas && global ? "/quota-policies/status?status_version=5" : "",
    scope,
  );
  const rateConfigLookup = useKeyLookup<Config>(
    rates && global && can(config, "config:read")
      ? "/config?parameter_catalog_version=27"
      : "",
    scope,
  );
  const latestConfig = rateConfigLookup?.data;
  const rateConfig =
    global && can(config, "config:read")
      ? latestConfig &&
        latestConfig.admin_role === config.admin_role &&
        latestConfig.admin_user_id === config.admin_user_id &&
        latestConfig.admin_organization_id === config.admin_organization_id &&
        can(latestConfig, "rates:read")
        ? latestConfig
        : undefined
      : config;
  const rateLookup = useKeyLookup<unknown>(
    rates && global && rateConfig
      ? "/rate-policies/status?status_version=2"
      : "",
    `${scope}:${rateConfig?.version}`,
  );
  const teamLookup = useKeyLookup<{ items?: Team[]; data?: Team[] }>(
    (quotas || rates) &&
      config.features.organizations &&
      !team &&
      record.team &&
      can(config, "teams:read")
      ? config.features.identity_inventory
        ? `/teams/page?team_id=${encodeURIComponent(record.team)}&limit=1`
        : "/teams"
      : "",
    scope,
  );
  if (!quotas && !rates) return null;

  const tenant =
    team?.organization_id ||
    config.admin_organization_id ||
    (teamLookup?.data?.items || teamLookup?.data?.data || []).find(
      (item) => item.id === record.team,
    )?.organization_id;
  const entries = (record.allowed_models || []).flatMap((entry) => {
    if (!entry.startsWith("group:")) return [entry];
    if (!config.features.access_groups) return [];
    return (
      (config.access_groups || []).find(
        (group) => group.id === entry.slice("group:".length) && !group.disabled,
      )?.models || []
    );
  });
  const modelAllowed = (id: string) =>
    entries.some(
      (entry) =>
        entry === id ||
        entry === "*" ||
        (entry.endsWith("/*") &&
          id.startsWith(entry.slice(0, -1)) &&
          id.length >= entry.length &&
          !id.slice(entry.length - 1).includes("..")),
    );
  const allowedModels = (config.models || []).filter(
    (m) => !m.disabled && modelAllowed(m.id),
  );
  const reachableModels = allowedModels.map((m) => m.alias_of || m.id);
  const modelName = (id: string) => {
    const targets =
      (config.models || []).find((m) => m.id === id)?.targets || [];
    const names = [
      ...new Set(targets.map((t) => t.model).filter((model) => model !== "*")),
    ];
    return names.length > 2
      ? `${names.slice(0, 2).join(", ")} +${names.length - 2} more`
      : names.join(", ") || id;
  };
  const subjects: Record<string, string | undefined> = {
    key: record.id,
    team: record.team,
    user: record.owner?.kind === "user" ? record.owner.id : undefined,
    project: record.project_id && `${record.team}/${record.project_id}`,
    organization: record.organization_id,
    tenant,
    global: "gateway",
    end_user: record.team,
    membership:
      record.owner?.kind === "user"
        ? `${record.owner.id}/${record.team}`
        : undefined,
  };
  const matches = (subject: string, id: string) => {
    if (!id) return false;
    if (subject === "model")
      return modelAllowed(id) || reachableModels.includes(id);
    if (subject === "provider")
      return (config.models || []).some(
        (m) =>
          !m.disabled &&
          reachableModels.includes(m.id) &&
          m.targets?.some((t) => t.provider === id),
      );
    return subjects[subject] === id;
  };
  const scopeDetail = (subject: string, id: string) =>
    subject === "model"
      ? modelName(id)
      : subject === "provider"
        ? id
        : subject === "end_user"
          ? "Per declared end user"
          : undefined;

  const catalog =
    (catalogLookup?.data?.organization_id || "") ===
    (config.admin_organization_id || "")
      ? catalogLookup?.data
      : undefined;
  const policies =
    catalog && validQuotaCatalog(catalog)
      ? [
          ...catalog.policies,
          ...(organization?.ceilings?.quota_policies || []).map(
            (p): QuotaPolicy => ({
              ...p,
              subject: "tenant",
              subject_id: tenant || "",
            }),
          ),
        ]
      : null;
  const observed = statusLookup?.data;
  // V5 binds the counters to the quota catalog and includes the expanded
  // subject/client rows. An ID alone does not identify one of those counters.
  const status =
    catalog &&
    !catalog.base_mismatch &&
    observed?.schema_version === 5 &&
    observed.version === catalog.version &&
    observed.base_fingerprint === catalog.base_fingerprint &&
    Number.isFinite(Date.parse(observed.observed_at)) &&
    observed.budget_enabled === !!config.features.budget_limits &&
    observed.tpm_enabled === !!config.features.tpm_limits &&
    observed.calendar_budget_periods_enabled ===
      !!config.features.calendar_budget_periods &&
    observed.lifetime_budget_limits_enabled ===
      !!config.features.lifetime_budget_limits &&
    observed.temporary_budget_increases_enabled ===
      !!config.features.temporary_budget_increases &&
    observed.global_budget_limits_enabled ===
      !!config.features.global_budget_limits &&
    observed.provider_budget_limits_enabled ===
      !!config.features.provider_budget_limits &&
    Array.isArray(observed.items)
      ? observed
      : undefined;
  const counters = new Map(
    (status?.items || []).map((item) => [
      JSON.stringify([
        item.id,
        item.subject,
        item.subject_id,
        item.client || "",
      ]),
      item,
    ]),
  );
  const quotaLink = (p: QuotaPolicy) => {
    if (
      !config.features.quota_management ||
      !can(config, "quotas:manage") ||
      !quotaCalendarWritable(config, p)
    )
      return undefined;
    if (global && config.admin_role === "admin")
      return `#/quotas?policy=${encodeURIComponent(p.id)}`;
    if (organization && p.subject !== "tenant" && p.source !== "yaml")
      return `#/my_organization?policy=${encodeURIComponent(`quota:${p.id}`)}`;
  };
  const rows: Row[] = [];
  for (const p of policies || []) {
    if (
      p.disabled ||
      (p.subject === "end_user" && !config.features.end_user_budgets)
    )
      continue;
    const policySubjects =
      p.subject === "subjects"
        ? p.subjects || []
        : [{ subject: p.subject, id: p.subject_id }];
    const hasBudget = !!(p.budget_usd && config.features.budget_limits);
    const hasTPM = !!(p.tpm && config.features.tpm_limits);
    const hasTPD = !!(p.tpd && config.features.tpd_limits);
    const child = p.child;
    for (const { subject, id } of policySubjects) {
      if (!matches(subject, id)) continue;
      for (const client of p.clients?.length ? p.clients : [""]) {
        if (!hasBudget && !hasTPM && !hasTPD) break;
        const current = counters.get(
          JSON.stringify([p.id, subject, id, client]),
        );
        const period = budgetPeriodLabel(p.budget_period);
        const budgetReady =
          (subject !== "global" || config.features.global_budget_limits) &&
          (subject !== "provider" || config.features.provider_budget_limits) &&
          (p.budget_period !== "lifetime" ||
            config.features.lifetime_budget_limits) &&
          (!["week", "quarter", "year"].includes(p.budget_period || "") ||
            config.features.calendar_budget_periods) &&
          (!client || config.features.ai_tool_budgets);
        const remaining =
          budgetReady &&
          current?.budget_usd === p.budget_usd &&
          current?.budget_period === p.budget_period &&
          quotaDecimal(current?.remaining_usd)
            ? current.remaining_usd
            : undefined;
        const usage: Row["usage"] = [];
        if (hasBudget)
          usage.push(
            <span
              title={
                current?.budget_resets_at
                  ? `Resets ${quotaUTCTime(current.budget_resets_at)}`
                  : undefined
              }
            >
              {remaining === undefined ? (
                "USD remaining unavailable"
              ) : (
                <>{usd(remaining)} left</>
              )}
              {" · "}
              {period}
              {p.soft_budget && " · alert only"}
            </span>,
          );
        if (hasTPM)
          usage.push(
            count(current?.tokens_remaining, p.tpm!, "tokens this minute"),
          );
        if (hasTPD)
          usage.push(
            count(current?.tokens_day_remaining, p.tpd!, "tokens today"),
          );
        rows.push({
          id: p.id,
          subjectID: id,
          scope: scopeLabel(subject),
          scopeDetail: [scopeDetail(subject, id), client]
            .filter(Boolean)
            .join(" · "),
          href: quotaLink(p),
          usage,
          sharedBudget:
            hasBudget &&
            !p.soft_budget &&
            !client &&
            !["model", "provider", "end_user"].includes(subject)
              ? { period, remaining, units: quotaUSDUnits(remaining) }
              : undefined,
        });
      }
      if (child) {
        const childID = subjects[child.selector];
        if (
          childID &&
          ((config.features.budget_limits && child.budget_usd) ||
            (config.features.tpm_limits && child.tpm) ||
            (config.features.tpd_limits && child.tpd))
        )
          rows.push({
            id: p.id,
            subjectID: childID,
            scope: scopeLabel(subject),
            scopeDetail: `Per ${child.selector}`,
            href: quotaLink(p),
            usage: [
              <ChildBalance
                config={config}
                policy={p}
                childID={childID}
                scope={scope}
                readable={global}
              />,
            ],
          });
      }
    }
  }

  const rateStatus =
    rateLookup?.data && rateConfig
      ? readVersionedRateStatus(rateLookup.data, rateConfig)
      : null;
  const ratePolicies = global
    ? rateConfig?.rate_policies || []
    : [
        ...(organization?.budgets?.rate_policies || []),
        ...(organization?.ceilings?.rate_policies || []).map(
          (p): RatePolicy => ({
            ...p,
            subject: "tenant",
            subject_id: tenant || "",
          }),
        ),
      ];
  for (const p of rates ? ratePolicies : []) {
    if (p.disabled || !rateConfig || !policyEnforced(rateConfig, p)) continue;
    if (
      p.subject === "key_model"
        ? p.subject_id !== record.id ||
          !p.model_id ||
          !matches("model", p.model_id)
        : !matches(p.subject, p.subject_id)
    )
      continue;
    if (p.subject === "end_user" && !rateConfig.features.end_user_rate_limits)
      continue;
    const counter = rateStatus?.items.get(p.id);
    const concurrent = rateStatus?.concurrency?.items.find(
      (item) => item.id === p.id,
    );
    const observedOnly =
      p.mode === "observe" || counter?.wouldLimit !== undefined;
    const requestLimit =
      rateConfig.features.rate_limits && (p.requests_per_window || p.rpm);
    const usage: Row["usage"] = [];
    if (requestLimit) {
      const units = `requests this ${perWindow[p.window || "1m"]}`;
      usage.push(
        observedOnly
          ? `${counter?.used ?? "Usage unavailable"} · ${requestLimit.toLocaleString()} ${units} · observe only`
          : count(counter?.remaining, requestLimit, units),
      );
    }
    if (p.max_concurrent && rateConfig.features.concurrency_limits) {
      const remaining = concurrent
        ? Math.max(0, concurrent.max_concurrent - concurrent.in_flight)
        : undefined;
      usage.push(
        count(
          remaining,
          p.max_concurrent,
          "concurrent requests on this replica",
        ),
      );
    }
    const globalModeKnown =
      !rateConfig.features.rate_limit_observe_mode ||
      p.mode ||
      counter ||
      !(p.rpm || p.requests_per_window);
    const orgRates = organization?.budgets;
    const editableOrgRate =
      orgRates?.rate_policy_management &&
      p.subject !== "tenant" &&
      can(config, "rates:manage") &&
      organizationRPMEditable(p, orgRates.rate_read_only);
    rows.push({
      id: p.id,
      subjectID: p.subject_id,
      scope: scopeLabel(p.subject),
      scopeDetail: p.model_id
        ? modelName(p.model_id)
        : scopeDetail(p.subject, p.subject_id),
      href:
        global && globalModeKnown
          ? rateLink(config, p)
          : editableOrgRate
            ? `#/my_organization?policy=${encodeURIComponent(`rate:${p.id}`)}`
            : undefined,
      usage,
      sharedRate:
        counter &&
        !observedOnly &&
        ["key", "team", "tenant"].includes(p.subject)
          ? { window: counter.window, remaining: counter.remaining }
          : undefined,
    });
  }
  const tightestRates = new Map<string, number>();
  for (const { sharedRate } of rows) {
    if (sharedRate)
      tightestRates.set(
        sharedRate.window,
        Math.min(
          sharedRate.remaining,
          tightestRates.get(sharedRate.window) ?? Infinity,
        ),
      );
  }

  const budgets = rows.flatMap((row) =>
    row.sharedBudget ? [{ row, ...row.sharedBudget }] : [],
  );
  const binding = budgets.every((b) => b.units !== null)
    ? budgets.reduce<(typeof budgets)[number] | undefined>(
        (smallest, budget) =>
          !smallest || budget.units! < smallest.units! ? budget : smallest,
        undefined,
      )
    : undefined;
  const tied =
    binding && budgets.filter((budget) => budget.units === binding.units);
  const loading =
    (quotas && !catalogLookup) ||
    (quotas && global && !statusLookup) ||
    (rates && global && can(config, "config:read") && !rateConfigLookup) ||
    (rates && global && !!rateConfig && !rateLookup);
  const incomplete =
    (quotas && (!policies || !status)) ||
    (rates && (!rateConfig || !rateStatus)) ||
    (!!config.features.organizations && !!record.team && !tenant);

  return (
    <section
      className="panel key-card key-limits"
      aria-labelledby="key-limits-title"
    >
      <h2>
        <span id="key-limits-title">Limits</span>
        <Help>
          Balances include outstanding reservations. Shared policies can bind on
          any request. Model, provider, client and end-user limits depend on the
          request. The snapshot uses the gateway&apos;s UTC windows. Admission
          also checks access and approved prices.
        </Help>
      </h2>
      {loading && <p role="status">Loading limits…</p>}
      {!loading && incomplete && (
        <p role="status">Some limits or balances are unavailable.</p>
      )}
      {!loading && !incomplete && !rows.length && (
        <p>No applicable quota or rate policies.</p>
      )}
      {!loading &&
        global &&
        status &&
        (!config.features.organizations || tenant) &&
        binding?.remaining !== undefined && (
          <p title={`Observed ${quotaUTCTime(status.observed_at)}`}>
            Shared spending headroom now {usd(binding.remaining)} ·{" "}
            {binding.period}.{" "}
            {tied && tied.length > 1 ? (
              <>Shared policy balances tie for the lowest remaining amount.</>
            ) : (
              <>
                {binding.row.scope} policy <strong>{binding.row.id}</strong>{" "}
                binds first among shared budgets.
              </>
            )}
          </p>
        )}
      {rows.length > 0 && (
        <table className="key-usage-table">
          <thead>
            <tr>
              <th scope="col">Policy</th>
              <th scope="col">Scope</th>
              <th scope="col">Current limits</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((row) => (
              <tr
                key={JSON.stringify([
                  row.href,
                  row.id,
                  row.scope,
                  row.subjectID,
                  row.scopeDetail,
                ])}
              >
                <td>{row.href ? <a href={row.href}>{row.id}</a> : row.id}</td>
                <td>
                  {row.scope}
                  {row.scopeDetail && <small>{row.scopeDetail}</small>}
                </td>
                <td>
                  {row.usage.map((usage, i) => (
                    <div key={i}>{usage}</div>
                  ))}
                  {row.sharedRate &&
                    row.sharedRate.remaining ===
                      tightestRates.get(row.sharedRate.window) && (
                      <small>
                        Tightest observed shared{" "}
                        {perWindow[row.sharedRate.window]} request limit
                      </small>
                    )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
}

function ChildBalance({
  config,
  policy,
  childID,
  scope,
  readable,
}: {
  config: Config;
  policy: QuotaPolicy;
  childID: string;
  scope: string;
  readable: boolean;
}) {
  const child = policy.child!;
  const period = child.budget_period || policy.budget_period;
  const counter = useKeyLookup<QuotaChildStatus>(
    readable && config.features.hierarchical_quotas
      ? `/quota-policies/${encodeURIComponent(policy.id)}/children?limit=100`
      : "",
    scope,
  )?.data;
  const current =
    counter?.policy_id === policy.id &&
    counter.subject === policy.subject &&
    counter.subject_id === policy.subject_id &&
    counter.child?.selector === child.selector &&
    counter.child?.budget_usd === child.budget_usd &&
    (!child.budget_usd || counter.budget_period === period) &&
    counter.child?.tpm === child.tpm &&
    counter.child?.tpd === child.tpd
      ? counter.children?.find((item) => item.child_id === childID)
      : undefined;
  return (
    <>
      {config.features.budget_limits && child.budget_usd && (
        <div>
          {quotaDecimal(current?.remaining_usd) ? (
            <>{usd(current.remaining_usd)} left</>
          ) : (
            "USD remaining unavailable"
          )}
          {" · "}
          {budgetPeriodLabel(period)}
        </div>
      )}
      {config.features.tpm_limits && child.tpm && (
        <div>
          {count(current?.tokens_remaining, child.tpm, "tokens this minute")}
        </div>
      )}
      {config.features.tpd_limits && child.tpd && (
        <div>
          {count(current?.tokens_day_remaining, child.tpd, "tokens today")}
        </div>
      )}
    </>
  );
}

function rateLink(config: Config, p: RatePolicy) {
  return can(config, "rates:read") &&
    can(config, "rates:manage") &&
    config.features.rate_policy_management &&
    policyWritable(p, config)
    ? `#/rate_policies?policy=${encodeURIComponent(p.id)}`
    : undefined;
}
