import { configParameterCatalog } from "./parameterCatalog.ts";
import {
  moneySubjectDefinition,
  moneySubjectError,
  moneyScope,
} from "./QuotaScopes.ts";
import {
  temporaryDefinition,
  readTemporaryIncrease,
  temporaryState,
  quotaUSDUnits,
} from "./QuotaTemporary.ts";
import type { Config } from "./api";
import type {
  QuotaBudgetPeriod,
  QuotaCatalog,
  QuotaPolicy,
  QuotaStatus,
} from "./QuotaTypes";
import {
  matchingParameterCatalog,
  type CalendarBudgetDefinition,
  type LifetimeBudgetDefinition,
} from "./parameterCatalog.ts";
import { quotaDecimal } from "./QuotaHelpers.ts";
const record = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const integer = (v: unknown): v is number =>
  typeof v === "number" && Number.isSafeInteger(v) && v >= 0;
const stamp = (v: unknown): v is string =>
  typeof v === "string" &&
  /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?(?:Z|[+-]\d\d:\d\d)$/.test(v) &&
  Number.isFinite(Date.parse(v));
export const extendedBudgetPeriod = (p: unknown) =>
  p === "week" || p === "quarter" || p === "year";
export function calendarDefinition(
  v: unknown,
): CalendarBudgetDefinition | null {
  if (
    !record(v) ||
    (v.version !== 15 &&
      v.version !== 16 &&
      v.version !== 17 &&
      v.version !== 18 &&
      v.version !== 19 &&
      v.version !== 20 &&
      v.version !== 21 &&
      v.version !== 22 &&
      v.version !== 23 &&
      v.version !== 24 &&
      v.version !== 25 &&
      v.version !== 26 &&
      v.version !== 27) ||
    !matchingParameterCatalog(v) ||
    !Array.isArray(v.parameters)
  )
    return null;
  const row = v.parameters.find(
    (p) => record(p) && p.kind === "calendar_budget_period",
  );
  return row ? (structuredClone(row) as CalendarBudgetDefinition) : null;
}
export const lifetimeBudgetPeriod = (p: unknown) => p === "lifetime";
export function lifetimeDefinition(
  v: unknown,
): LifetimeBudgetDefinition | null {
  if (
    !record(v) ||
    (v.version !== 16 &&
      v.version !== 17 &&
      v.version !== 18 &&
      v.version !== 19 &&
      v.version !== 20 &&
      v.version !== 21 &&
      v.version !== 22 &&
      v.version !== 23 &&
      v.version !== 24 &&
      v.version !== 25 &&
      v.version !== 26 &&
      v.version !== 27) ||
    !matchingParameterCatalog(v) ||
    !Array.isArray(v.parameters)
  )
    return null;
  const row = v.parameters.find(
    (p) => record(p) && p.kind === "lifetime_budget_policy",
  );
  return row ? (structuredClone(row) as LifetimeBudgetDefinition) : null;
}
function readAccess(
  v: unknown,
  version?: unknown,
): {
  calendar_write: boolean;
  lifetime_write: boolean;
  temporary_write: boolean;
  global_write: boolean;
  provider_write: boolean;
} {
  const denied = {
    calendar_write: false,
    lifetime_write: false,
    temporary_write: false,
    global_write: false,
    provider_write: false,
  };
  if (!record(v) || typeof v.calendar_write !== "boolean") return denied;
  const count = Object.keys(v).length;
  if (
    count === 1 &&
    version !== 16 &&
    version !== 17 &&
    version !== 18 &&
    version !== 19 &&
    version !== 20 &&
    version !== 21 &&
    version !== 22 &&
    version !== 23 &&
    version !== 24 &&
    version !== 25 &&
    version !== 26 &&
    version !== 27
  )
    return {
      calendar_write: v.calendar_write,
      lifetime_write: false,
      temporary_write: false,
      global_write: false,
      provider_write: false,
    };
  if (
    version === 16 &&
    count === 2 &&
    typeof v.lifetime_write === "boolean" &&
    Object.hasOwn(v, "lifetime_write")
  )
    return {
      calendar_write: v.calendar_write,
      lifetime_write: v.lifetime_write,
      temporary_write: false,
      global_write: false,
      provider_write: false,
    };
  if (
    version === 17 &&
    count === 3 &&
    typeof v.lifetime_write === "boolean" &&
    typeof v.temporary_write === "boolean"
  )
    return {
      calendar_write: v.calendar_write,
      lifetime_write: v.lifetime_write,
      temporary_write: v.temporary_write,
      global_write: false,
      provider_write: false,
    };
  if (
    (version === 18 ||
      version === 19 ||
      version === 20 ||
      version === 21 ||
      version === 22 ||
      version === 23 ||
      version === 24 ||
      version === 25 ||
      version === 26 ||
      version === 27) &&
    count === 5 &&
    typeof v.lifetime_write === "boolean" &&
    typeof v.temporary_write === "boolean" &&
    typeof v.global_write === "boolean" &&
    typeof v.provider_write === "boolean"
  )
    return {
      calendar_write: v.calendar_write,
      lifetime_write: v.lifetime_write,
      temporary_write: v.temporary_write,
      global_write: v.global_write,
      provider_write: v.provider_write,
    };
  return denied;
}
export function quotaCalendarAccess(v: unknown, version?: unknown): boolean {
  return readAccess(v, version).calendar_write;
}
export function quotaLifetimeAccess(v: unknown, version?: unknown): boolean {
  return readAccess(v, version).lifetime_write;
}
export function quotaTemporaryAccess(v: unknown, version?: unknown): boolean {
  return readAccess(v, version).temporary_write;
}
export function quotaMoneyAccess(v: unknown, version: unknown) {
  const caps = readAccess(v, version);
  return {
    global_write: caps.global_write,
    provider_write: caps.provider_write,
  };
}
export function quotaCalendarWritable(
  config: Config,
  p?: QuotaPolicy,
): boolean {
  const metadata = configParameterCatalog(config);
  if (moneyScope(p?.subject)) {
    const caps = quotaMoneyAccess(
      config.quota_policy_access,
      metadata?.version,
    );
    if (
      !moneySubjectDefinition(metadata) ||
      !(p?.subject === "global" ? caps.global_write : caps.provider_write)
    )
      return false;
  }
  if (
    p?.temporary_budget_increase &&
    (!temporaryDefinition(metadata) ||
      !quotaTemporaryAccess(config.quota_policy_access, metadata?.version))
  )
    return false;
  if (lifetimeBudgetPeriod(p?.budget_period))
    return (
      !!lifetimeDefinition(metadata) &&
      quotaLifetimeAccess(config.quota_policy_access, metadata?.version)
    );
  return (
    !p ||
    !extendedBudgetPeriod(p.budget_period) ||
    (!!calendarDefinition(metadata) &&
      quotaCalendarAccess(config.quota_policy_access, metadata?.version))
  );
}
export function quotaAuthority(config: Config, csrf: string) {
  return JSON.stringify([
    config.admin_role,
    config.admin_user_id,
    [...(config.viewer_team_ids || [])].sort(),
    [...(config.permissions || [])].sort(),
    config.features.budget_limits,
    config.features.tpm_limits,
    config.features.quota_management,
    config.features.calendar_budget_periods,
    config.features.lifetime_budget_limits,
    config.features.temporary_budget_increases,
    config.features.global_budget_limits,
    config.features.provider_budget_limits,
    quotaMoneyAccess(
      config.quota_policy_access,
      configParameterCatalog(config)?.version,
    ),
    !!moneySubjectDefinition(configParameterCatalog(config)),
    config.providers?.map((p) => p.id).sort(),
    quotaTemporaryAccess(
      config.quota_policy_access,
      configParameterCatalog(config)?.version,
    ),
    !!temporaryDefinition(configParameterCatalog(config)),
    quotaCalendarAccess(
      config.quota_policy_access,
      configParameterCatalog(config)?.version,
    ),
    quotaLifetimeAccess(
      config.quota_policy_access,
      configParameterCatalog(config)?.version,
    ),
    !!lifetimeDefinition(configParameterCatalog(config)),
    !!calendarDefinition(configParameterCatalog(config)),
    csrf,
  ]);
}
export function budgetPeriodLabel(period: unknown): string {
  switch (period) {
    case "day":
      return "UTC calendar day";
    case "week":
      return "UTC calendar week (Monday)";
    case "month":
      return "UTC calendar month";
    case "quarter":
      return "UTC calendar quarter";
    case "year":
      return "UTC calendar year";
    case "lifetime":
      return "nonresetting lifetime";
    default:
      return "Unavailable period";
  }
}
function midnight(year: number, month: number, day = 1) {
  const result = new Date(0);
  result.setUTCFullYear(year, month, day);
  result.setUTCHours(0, 0, 0, 0);
  return result;
}
export function calendarWindow(
  at: string,
  period: QuotaBudgetPeriod,
): { start: number; end: number } | null {
  if (!stamp(at)) return null;
  const now = new Date(at),
    y = now.getUTCFullYear(),
    m = now.getUTCMonth(),
    d = now.getUTCDate();
  let start: Date, end: Date;
  switch (period) {
    case "day":
      start = midnight(y, m, d);
      end = midnight(y, m, d + 1);
      break;
    case "week":
      start = midnight(y, m, d - ((now.getUTCDay() + 6) % 7));
      end = new Date(start.getTime() + 7 * 86400000);
      break;
    case "month":
      start = midnight(y, m);
      end = midnight(y, m + 1);
      break;
    case "quarter":
      start = midnight(y, Math.floor(m / 3) * 3);
      end = midnight(y, Math.floor(m / 3) * 3 + 3);
      break;
    case "year":
      start = midnight(y, 0);
      end = midnight(y + 1, 0);
      break;
    default:
      return null;
  }
  return { start: start.getTime(), end: end.getTime() };
}
export function quotaUTCTime(value: string | null | undefined): string {
  if (!stamp(value)) return "Unavailable";
  return new Intl.DateTimeFormat("en", {
    timeZone: "UTC",
    year: "numeric",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
    timeZoneName: "short",
  }).format(new Date(value));
}
function units(value: unknown): bigint | null {
  if (!quotaDecimal(value)) return null;
  const [whole, fraction = ""] = value.split(".");
  return BigInt(whole) * 1000000000000n + BigInt(fraction.padEnd(12, "0"));
}
export function readQuotaStatus(
  raw: unknown,
  catalog: QuotaCatalog,
  config: Config,
): QuotaStatus | null {
  if (
    !record(raw) ||
    !Array.isArray(raw.items) ||
    !stamp(raw.observed_at) ||
    typeof raw.tpm_enabled !== "boolean" ||
    typeof raw.budget_enabled !== "boolean"
  )
    return null;
  if (raw.schema_version === undefined) {
    // An old backend has no snapshot binding. Never use it for calendar extensions.
    if (
      catalog.policies.some(
        (p) =>
          !p.disabled &&
          (extendedBudgetPeriod(p.budget_period) ||
            lifetimeBudgetPeriod(p.budget_period) ||
            !!p.temporary_budget_increase ||
            moneyScope(p.subject)),
      ) ||
      raw.items.some((v) => {
        if (
          !record(v) ||
          extendedBudgetPeriod(v.budget_period) ||
          lifetimeBudgetPeriod(v.budget_period)
        )
          return true;
        const p = catalog.policies.find((p) => p.id === v.id);
        return (
          !p ||
          p.disabled ||
          p.subject === "end_user" ||
          p.subject !== v.subject ||
          p.subject_id !== v.subject_id ||
          p.budget_period !== v.budget_period
        );
      })
    )
      return null;
    return raw as unknown as QuotaStatus;
  }
  const v5 = raw.schema_version === 5;
  if (v5 && !moneySubjectDefinition(configParameterCatalog(config)))
    return null;
  if (!v5 && catalog.policies.some((p) => !p.disabled && moneyScope(p.subject)))
    return null;
  const v4 = raw.schema_version === 4 || v5;
  if (
    !v4 &&
    catalog.policies.some((p) => !p.disabled && p.temporary_budget_increase)
  )
    return null;
  const v3 = raw.schema_version === 3 || v4;
  if (
    !v3 &&
    catalog.policies.some(
      (p) => !p.disabled && lifetimeBudgetPeriod(p.budget_period),
    )
  )
    return null;
  if (
    (!v3 && raw.schema_version !== 2) ||
    Object.keys(raw).length !== (v5 ? 12 : v4 ? 10 : v3 ? 9 : 8) ||
    (v5 &&
      (typeof raw.global_budget_limits_enabled !== "boolean" ||
        raw.global_budget_limits_enabled !==
          !!config.features.global_budget_limits ||
        typeof raw.provider_budget_limits_enabled !== "boolean" ||
        raw.provider_budget_limits_enabled !==
          !!config.features.provider_budget_limits)) ||
    (v4 &&
      (typeof raw.temporary_budget_increases_enabled !== "boolean" ||
        raw.temporary_budget_increases_enabled !==
          !!config.features.temporary_budget_increases)) ||
    (v3 &&
      (typeof raw.lifetime_budget_limits_enabled !== "boolean" ||
        raw.lifetime_budget_limits_enabled !==
          !!config.features.lifetime_budget_limits)) ||
    !integer(raw.version) ||
    raw.version !== catalog.version ||
    raw.base_fingerprint !== catalog.base_fingerprint ||
    typeof raw.calendar_budget_periods_enabled !== "boolean" ||
    raw.tpm_enabled !== !!config.features.tpm_limits ||
    raw.budget_enabled !== !!config.features.budget_limits ||
    raw.calendar_budget_periods_enabled !==
      !!config.features.calendar_budget_periods
  )
    return null;
  const seen = new Set<string>();
  const allowed = [
    "id",
    "subject",
    "subject_id",
    "tpm",
    "tokens_used",
    "tokens_remaining",
    "minute_resets_at",
    "tpd",
    "tokens_day_used",
    "tokens_day_remaining",
    "day_resets_at",
    "budget_usd",
    "budget_period",
    "soft_budget",
    "alert_thresholds",
    "committed_usd",
    "remaining_usd",
    "budget_resets_at",
    "budget_window_start",
    ...(v4
      ? [
          "temporary_budget_increase",
          "effective_budget_usd",
          "temporary_increase_applied",
          "temporary_increase_state",
        ]
      : []),
  ];
  for (const item of raw.items) {
    if (
      !record(item) ||
      typeof item.id !== "string" ||
      (Object.hasOwn(item, "soft_budget") &&
        typeof item.soft_budget !== "boolean") ||
      (Object.hasOwn(item, "alert_thresholds") &&
        !Array.isArray(item.alert_thresholds)) ||
      seen.has(item.id) ||
      Object.keys(item).some((k) => !allowed.includes(k))
    )
      return null;
    seen.add(item.id);
    const p = catalog.policies.find((v) => v.id === item.id);
    if (
      !p ||
      p.disabled ||
      p.subject === "end_user" ||
      p.subject !== item.subject ||
      p.subject_id !== item.subject_id ||
      p.budget_usd !== item.budget_usd ||
      p.budget_period !== item.budget_period ||
      !!p.soft_budget !== !!item.soft_budget ||
      JSON.stringify(p.alert_thresholds || []) !==
        JSON.stringify(item.alert_thresholds || [])
    )
      return null;
    if (
      moneyScope(p.subject) &&
      moneySubjectError(
        p,
        moneySubjectDefinition(configParameterCatalog(config)),
        config.providers?.map((p) => p.id),
      )
    )
      return null;
    let effectiveLimit = units(p.budget_usd);
    if (v4) {
      const profile = readTemporaryIncrease(
        item.temporary_budget_increase,
        p,
        temporaryDefinition(configParameterCatalog(config)),
      );
      if (
        profile === false ||
        JSON.stringify(profile) !==
          JSON.stringify(p.temporary_budget_increase || null)
      )
        return null;
      const decision = temporaryState(
        profile,
        p.budget_usd,
        raw.observed_at,
        raw.budget_enabled,
        raw.temporary_budget_increases_enabled as boolean,
      );
      if (
        !decision ||
        typeof item.temporary_increase_applied !== "boolean" ||
        item.temporary_increase_applied !== decision.applied ||
        item.temporary_increase_state !== decision.state ||
        (decision.effective === null
          ? item.effective_budget_usd !== null
          : quotaUSDUnits(item.effective_budget_usd) !== decision.effective)
      )
        return null;
      effectiveLimit = decision.effective;
    }
    for (const [limit, used, remaining, reset, period] of [
      ["tpm", "tokens_used", "tokens_remaining", "minute_resets_at", "minute"],
      [
        "tpd",
        "tokens_day_used",
        "tokens_day_remaining",
        "day_resets_at",
        "day",
      ],
    ] as const) {
      if ((p[limit] || undefined) !== item[limit]) return null;
      if (p[limit]) {
        const boundary =
          period === "minute"
            ? Math.floor(Date.parse(raw.observed_at) / 60000) * 60000 + 60000
            : calendarWindow(raw.observed_at, "day")!.end;
        if (
          !integer(item[used]) ||
          !integer(item[remaining]) ||
          item[remaining] !== Math.max(0, p[limit]! - item[used]) ||
          !stamp(item[reset]) ||
          Date.parse(item[reset]) !== boundary
        )
          return null;
      } else if ([used, remaining, reset].some((k) => Object.hasOwn(item, k)))
        return null;
    }
    if (p.budget_usd) {
      const window = lifetimeBudgetPeriod(p.budget_period)
          ? null
          : calendarWindow(raw.observed_at, p.budget_period!),
        limit = effectiveLimit,
        used = units(item.committed_usd),
        remaining = units(item.remaining_usd);
      // Both monetary observations may be unavailable; never synthesize zero.
      if (
        (item.committed_usd === undefined) !==
        (item.remaining_usd === undefined)
      )
        return null;
      if (
        item.committed_usd !== undefined &&
        (limit === null ||
          used === null ||
          remaining === null ||
          remaining !== (limit > used ? limit - used : 0n))
      )
        return null;
      if (lifetimeBudgetPeriod(p.budget_period)) {
        if (
          !v3 ||
          item.budget_window_start !== null ||
          item.budget_resets_at !== null
        )
          return null;
      } else if (
        !window ||
        !stamp(item.budget_window_start) ||
        !stamp(item.budget_resets_at) ||
        Date.parse(item.budget_window_start) !== window.start ||
        Date.parse(item.budget_resets_at) !== window.end
      )
        return null;
    } else {
      if (
        ["committed_usd", "remaining_usd"].some((k) => Object.hasOwn(item, k))
      )
        return null;
      if (v3) {
        if (item.budget_window_start !== null || item.budget_resets_at !== null)
          return null;
      } else if (
        ["budget_window_start", "budget_resets_at"].some((k) =>
          Object.hasOwn(item, k),
        )
      )
        return null;
    }
  }
  return raw as unknown as QuotaStatus;
}

export function quotaBaseWritable(
  catalog: QuotaCatalog,
  config: Config,
): boolean {
  const access = catalog.quota_base_access;
  return (
    catalog.configuration_version === config.version &&
    record(access) &&
    Object.keys(access).length === 1 &&
    access.adopt_write === true
  );
}
