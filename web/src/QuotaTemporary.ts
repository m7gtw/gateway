import {
  matchingParameterCatalog,
  type TemporaryBudgetDefinition,
} from "./parameterCatalog.ts";
import type { QuotaPolicy, QuotaTemporaryBudgetIncrease } from "./QuotaTypes";
const record = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
export function temporaryDefinition(
  v: unknown,
): TemporaryBudgetDefinition | null {
  if (
    !record(v) ||
    (v.version !== 17 &&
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
    (p) => record(p) && p.kind === "temporary_budget_increase",
  );
  return row ? (structuredClone(row) as TemporaryBudgetDefinition) : null;
}
// Parse complete absolute RFC3339 without losing nanoseconds or interpreting
// a timestamp in the workstation timezone. Validate the civil date before UTC.
export function quotaAbsoluteTime(
  v: unknown,
): { nanoseconds: bigint; utc: string } | null {
  if (typeof v !== "string" || v.length < 20 || v.length > 35) return null;
  const m =
    /^(\d{4})-(\d\d)-(\d\d)T(\d\d):(\d\d):(\d\d)(?:\.(\d{1,9}))?(Z|([+-])(\d\d):(\d\d))$/.exec(
      v,
    );
  if (!m) return null;
  const [y, month, day, hour, minute, second] = m.slice(1, 7).map(Number);
  if (
    y < 1 ||
    month < 1 ||
    month > 12 ||
    day < 1 ||
    day > 31 ||
    hour > 23 ||
    minute > 59 ||
    second > 59 ||
    Number(m[10] || 0) > 23 ||
    Number(m[11] || 0) > 59
  )
    return null;
  const date = new Date(0);
  date.setUTCFullYear(y, month - 1, day);
  date.setUTCHours(hour, minute, second, 0);
  if (
    date.getUTCFullYear() !== y ||
    date.getUTCMonth() !== month - 1 ||
    date.getUTCDate() !== day
  )
    return null;
  const offset =
    m[8] === "Z"
      ? 0
      : (m[9] === "-" ? -1 : 1) * (Number(m[10]) * 60 + Number(m[11]));
  date.setTime(date.getTime() - offset * 60000);
  if (date.getUTCFullYear() < 1 || date.getUTCFullYear() > 9999) return null;
  const fraction = m[7] || "",
    canonical = fraction.replace(/0+$/, "");
  return {
    nanoseconds:
      BigInt(date.getTime()) * 1000000n + BigInt(fraction.padEnd(9, "0")),
    utc:
      date.toISOString().replace(/\.000Z$/, "") +
      (canonical ? `.${canonical}` : "") +
      "Z",
  };
}
export function quotaUSDUnits(value: unknown, digits = 12): bigint | null {
  if (
    typeof value !== "string" ||
    value.length > 32 ||
    !new RegExp(`^(?:0|[1-9]\\d*)(?:\\.\\d{1,${digits}})?$`).test(value)
  )
    return null;
  const [whole, fraction = ""] = value.split(".");
  return BigInt(whole) * 1000000000000n + BigInt(fraction.padEnd(12, "0"));
}
export function temporaryIncreaseError(
  p: QuotaPolicy,
  definition: TemporaryBudgetDefinition | null,
): string {
  const value = p.temporary_budget_increase;
  if (value === undefined || value === null) return "";
  if (!definition)
    return "Temporary increase metadata is unavailable; reload before editing this profile.";
  if (
    !record(value) ||
    Object.keys(value).length !== 2 ||
    typeof value.amount_usd !== "string" ||
    typeof value.expires_at !== "string"
  )
    return "Provide only a decimal USD amount and absolute expiry for the temporary increase.";
  const base = quotaUSDUnits(p.budget_usd, definition.amount_fractional_digits),
    extra = quotaUSDUnits(
      value.amount_usd,
      definition.amount_fractional_digits,
    ),
    maximum = quotaUSDUnits(definition.maximum_effective_usd);
  if (
    base === null ||
    base <= 0n ||
    extra === null ||
    extra <= 0n ||
    maximum === null ||
    base + extra > maximum
  )
    return "Temporary increase requires a positive USD budget and positive amount; base plus amount must stay within the configured ceiling bound.";
  if (!quotaAbsoluteTime(value.expires_at))
    return "Use a complete RFC3339 timestamp with an explicit timezone; UTC and full precision are preserved.";
  return "";
}
export function readTemporaryIncrease(
  raw: unknown,
  p: QuotaPolicy,
  definition: TemporaryBudgetDefinition | null,
): QuotaTemporaryBudgetIncrease | null | false {
  if (raw === null) return null;
  if (!record(raw)) return false;
  const candidate = {
    ...p,
    temporary_budget_increase: raw as QuotaTemporaryBudgetIncrease,
  };
  return temporaryIncreaseError(candidate, definition)
    ? false
    : {
        amount_usd: raw.amount_usd as string,
        expires_at: raw.expires_at as string,
      };
}
export function temporaryState(
  profile: QuotaTemporaryBudgetIncrease | null | undefined,
  base: unknown,
  at: unknown,
  budget: boolean,
  enabled: boolean,
): {
  state: "not_configured" | "budget_disabled" | "expired" | "staged" | "active";
  applied: boolean;
  effective: bigint | null;
} | null {
  const units = base === undefined ? null : quotaUSDUnits(base);
  if (!profile)
    return { state: "not_configured", applied: false, effective: units };
  const now = quotaAbsoluteTime(at),
    expiry = quotaAbsoluteTime(profile.expires_at),
    extra = quotaUSDUnits(profile.amount_usd, 6);
  if (!now || !expiry || units === null || extra === null) return null;
  const state = !budget
    ? "budget_disabled"
    : now.nanoseconds >= expiry.nanoseconds
      ? "expired"
      : !enabled
        ? "staged"
        : "active";
  return {
    state,
    applied: state === "active",
    effective: units + (state === "active" ? extra : 0n),
  };
}
