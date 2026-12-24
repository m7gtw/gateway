import { configParameterCatalog } from "./parameterCatalog.ts";
import type { Config, RatePolicy, RatePolicyStatus } from "./api";
import {
  matchingParameterCatalog,
  type RatePolicyDefinition,
} from "./parameterCatalog.ts";
export type RateWindow = "1m" | "1h" | "1d";
export type RateDraft = {
  id: string;
  subject: RatePolicy["subject"];
  subject_id: string;
  rpm: number;
  max_concurrent: number;
  disabled: boolean;
  requests_per_window: number;
  window: RateWindow;
  model_id: string;
  mode: "enforce" | "observe";
};
export type RateCounterView = {
  limit: number;
  used: number;
  remaining: number;
  resetsAt: string;
  window: RateWindow;
  // An observed policy's requests past its limit: this window and the
  // windows that started in the last 15 minutes.
  wouldLimit?: number;
  wouldLimit15m?: number;
};
export type RateStatusView = {
  items: Map<string, RateCounterView>;
  concurrency: NonNullable<RatePolicyStatus["concurrency"]> | null;
};
const record = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const integer = (
  v: unknown,
  min = 0,
  max = Number.MAX_SAFE_INTEGER,
): v is number =>
  typeof v === "number" && Number.isSafeInteger(v) && v >= min && v <= max;
const stamp = (v: unknown): v is string =>
  typeof v === "string" &&
  /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?(?:Z|[+-]\d\d:\d\d)$/.test(v) &&
  Number.isFinite(Date.parse(v));
export const modelRate = (p: { subject: string }) =>
  p.subject === "model" || p.subject === "key_model";
export function rateDefinition(raw: unknown): RatePolicyDefinition | null {
  if (
    !record(raw) ||
    (raw.version !== 14 &&
      raw.version !== 15 &&
      raw.version !== 16 &&
      raw.version !== 17 &&
      raw.version !== 18 &&
      raw.version !== 19 &&
      raw.version !== 20 &&
      raw.version !== 21 &&
      raw.version !== 22 &&
      raw.version !== 23 &&
      raw.version !== 24 &&
      raw.version !== 25 &&
      raw.version !== 26 &&
      raw.version !== 27) ||
    !matchingParameterCatalog(raw) ||
    !Array.isArray(raw.parameters)
  )
    return null;
  const found = raw.parameters.find(
    (v) => record(v) && v.kind === "rate_policy",
  );
  return found ? (structuredClone(found) as RatePolicyDefinition) : null;
}
export function rateAccess(raw: unknown) {
  if (
    !record(raw) ||
    Object.keys(raw).length !== 3 ||
    !["model_write", "keymodel_write", "window_write"].every(
      (k) => Object.hasOwn(raw, k) && typeof raw[k] === "boolean",
    )
  )
    return { model_write: false, keymodel_write: false, window_write: false };
  return {
    model_write: raw.model_write as boolean,
    keymodel_write: raw.keymodel_write as boolean,
    window_write: raw.window_write as boolean,
  };
}
export function rateAuthority(config: Config | null, csrf: string) {
  return JSON.stringify([
    config?.admin_user_id,
    config?.admin_role,
    [...(config?.permissions || [])].sort(),
    config?.features.rate_limits,
    config?.features.concurrency_limits,
    config?.features.rate_policy_management,
    config?.features.end_user_rate_limits,
    config?.features.model_rate_limits,
    config?.features.key_model_rate_limits,
    config?.features.long_window_rate_limits,
    config?.features.rate_limit_observe_mode,
    rateAccess(config?.rate_policy_access),
    matchingParameterCatalog(configParameterCatalog(config)),
    csrf,
  ]);
}
export function policyWritable(
  p: { subject: string; window?: string },
  config: Config,
) {
  if (!modelRate(p)) return true;
  const access = rateAccess(config.rate_policy_access);
  return (
    !!rateDefinition(configParameterCatalog(config)) &&
    (p.subject === "model" ? access.model_write : access.keymodel_write) &&
    ((p.window || "1m") === "1m" || access.window_write)
  );
}
export function policyEnforced(config: Config, p: RatePolicy) {
  if (modelRate(p))
    return (
      !!config.features.rate_limits &&
      !!config.features[
        p.subject === "model" ? "model_rate_limits" : "key_model_rate_limits"
      ] &&
      ((p.window || "1m") === "1m" || !!config.features.long_window_rate_limits)
    );
  return !!(
    (p.rpm && config.features.rate_limits) ||
    (p.max_concurrent && config.features.concurrency_limits)
  );
}
export function rateDraft(p: RatePolicy): RateDraft {
  return {
    id: p.id,
    subject: p.subject,
    subject_id: p.subject_id,
    rpm: p.rpm || 0,
    max_concurrent: p.max_concurrent || 0,
    disabled: p.disabled,
    requests_per_window: p.requests_per_window || 0,
    window: p.window || "1m",
    model_id: p.model_id || "",
    mode: p.mode === "observe" ? "observe" : "enforce",
  };
}
// These are only the previously released legacy editor bounds. New model
// profiles never derive authority or defaults from this compatibility object.
const legacy = {
  rpm: { minimum: 0, maximum: 1000000, creation_preset: 60 },
  max_concurrent: { minimum: 0, maximum: 100000, default: 0 },
};
export function legacyRateBounds(definition: RatePolicyDefinition | null) {
  return definition || legacy;
}
export function validRateDraft(
  d: RateDraft,
  definition: RatePolicyDefinition | null,
) {
  if (!d.subject_id) return false;
  // Observe-only counts requests per window; it does not apply to a
  // concurrency cap.
  if (d.mode === "observe" && d.max_concurrent !== 0) return false;
  if (modelRate(d)) {
    if (!definition) return false;
    return (
      integer(
        d.requests_per_window,
        definition.requests_per_window.minimum,
        definition.requests_per_window.maximum,
      ) &&
      definition.window.values.includes(d.window) &&
      (!d.model_id ? d.subject === "model" : d.subject === "key_model") &&
      d.rpm === 0 &&
      d.max_concurrent === 0
    );
  }
  const bounds = legacyRateBounds(definition);
  return (
    integer(d.rpm, bounds.rpm.minimum, bounds.rpm.maximum) &&
    integer(
      d.max_concurrent,
      bounds.max_concurrent.minimum,
      bounds.max_concurrent.maximum,
    ) &&
    d.rpm + d.max_concurrent > 0 &&
    !(d.subject === "end_user" && d.max_concurrent > 0)
  );
}
export function ratePayload(d: RateDraft, wasModel: boolean) {
  // An enforced policy keeps the payload of before: mode is sent only to
  // observe.
  const mode = d.mode === "observe" ? { mode: "observe" } : {};
  if (modelRate(d))
    return {
      id: d.id,
      subject: d.subject,
      subject_id: d.subject_id,
      requests_per_window: d.requests_per_window,
      window: d.window,
      ...(d.subject === "key_model" ? { model_id: d.model_id } : {}),
      disabled: d.disabled,
      ...mode,
    };
  return {
    id: d.id,
    subject: d.subject,
    subject_id: d.subject_id,
    rpm: d.rpm,
    max_concurrent: d.max_concurrent,
    disabled: d.disabled,
    ...(wasModel ? { requests_per_window: 0, window: "", model_id: "" } : {}),
    ...mode,
  };
}
function concurrency(
  raw: unknown,
  config: Config,
): RateStatusView["concurrency"] {
  if (raw === undefined) return null;
  if (
    !record(raw) ||
    Object.keys(raw).length !== 3 ||
    raw.scope !== "process" ||
    typeof raw.process_instance_id !== "string" ||
    !raw.process_instance_id ||
    !Array.isArray(raw.items)
  )
    throw Error();
  const seen = new Set<string>();
  const items = raw.items.map((v) => {
    if (
      !record(v) ||
      Object.keys(v).length !== 3 ||
      typeof v.id !== "string" ||
      seen.has(v.id) ||
      !integer(v.max_concurrent, 1) ||
      !integer(v.in_flight)
    )
      throw Error();
    const p = config.rate_policies.find((p) => p.id === v.id);
    if (
      !p ||
      p.disabled ||
      p.max_concurrent !== v.max_concurrent ||
      modelRate(p)
    )
      throw Error();
    seen.add(v.id);
    return {
      id: v.id,
      max_concurrent: v.max_concurrent,
      in_flight: v.in_flight,
    };
  });
  return {
    scope: "process",
    process_instance_id: raw.process_instance_id,
    items,
  };
}
export function readVersionedRateStatus(raw: unknown, config: Config) {
  if (
    !record(raw) ||
    raw.schema_version !== 2 ||
    raw.configuration_version !== config.version ||
    !Array.isArray(raw.items) ||
    !Array.isArray(config.rate_policies)
  )
    return null;
  // Config can omit mode. V2 reports observed policies in the same snapshot.
  const observed = new Set(
    raw.items
      .filter(record)
      .filter((row) => row.mode === "observe")
      .map((row) => row.id),
  );
  return readRateStatus(
    raw,
    config.features.rate_limit_observe_mode
      ? {
          ...config,
          rate_policies: config.rate_policies.map((p) =>
            p.mode === undefined && observed.has(p.id)
              ? { ...p, mode: "observe" }
              : p,
          ),
        }
      : config,
  );
}

export function readRateStatus(
  raw: unknown,
  config: Config,
): RateStatusView | null {
  try {
    if (!record(raw) || !Array.isArray(raw.items)) return null;
    const v2 = raw.schema_version === 2;
    if (raw.schema_version !== undefined && !v2) return null;
    const allowed = v2
      ? [
          "schema_version",
          "configuration_version",
          "observed_at",
          "items",
          "concurrency",
        ]
      : ["window_start", "resets_at", "items", "concurrency"];
    if (Object.keys(raw).some((k) => !allowed.includes(k))) return null;
    if (
      v2 &&
      (!integer(raw.configuration_version) ||
        raw.configuration_version !== config.version ||
        !(
          (raw.observed_at === null &&
            !config.features.rate_limits &&
            raw.items.length === 0) ||
          (stamp(raw.observed_at) && !!config.features.rate_limits)
        ))
    )
      return null;
    const items = new Map<string, RateCounterView>();
    for (const row of raw.items) {
      if (!record(row) || typeof row.id !== "string" || items.has(row.id))
        return null;
      const p = config.rate_policies.find((p) => p.id === row.id);
      if (
        !p ||
        p.disabled ||
        p.subject === "end_user" ||
        !policyEnforced(config, p)
      )
        return null;
      const isModel = modelRate(p),
        limit = isModel ? p.requests_per_window : p.rpm,
        window = isModel ? p.window || "1m" : "1m";
      const expected = v2
        ? [
            "id",
            "subject",
            "subject_id",
            "window",
            "window_start",
            "resets_at",
            "used",
            "remaining",
            isModel ? "requests_per_window" : "rpm",
            ...(p.subject === "key_model" ? ["model_id"] : []),
            ...(p.mode === "observe"
              ? ["mode", "would_limit", "would_limit_15m"]
              : []),
          ]
        : ["id", "rpm", "used", "remaining"];
      if (
        Object.keys(row).length !== expected.length ||
        !expected.every((k) => Object.hasOwn(row, k))
      )
        return null;
      if (
        !integer(limit, 1) ||
        !integer(row.used) ||
        !integer(row.remaining, 0, limit) ||
        row.remaining !== Math.max(0, limit - row.used)
      )
        return null;
      const start = v2 ? row.window_start : raw.window_start,
        reset = v2 ? row.resets_at : raw.resets_at;
      if (!stamp(start) || !stamp(reset)) return null;
      const width =
        window === "1d" ? 86400000 : window === "1h" ? 3600000 : 60000;
      if (
        Date.parse(reset) - Date.parse(start) !== width ||
        Date.parse(start) % width !== 0
      )
        return null;
      if (v2) {
        if (
          row.subject !== p.subject ||
          row.subject_id !== p.subject_id ||
          row.model_id !==
            (p.subject === "key_model" ? p.model_id : undefined) ||
          row.window !== window ||
          (isModel ? row.requests_per_window !== limit : row.rpm !== limit) ||
          !stamp(raw.observed_at) ||
          Date.parse(raw.observed_at) < Date.parse(start) ||
          Date.parse(raw.observed_at) >= Date.parse(reset)
        )
          return null;
      } else if (isModel || row.rpm !== limit) return null;
      const observed = v2 && p.mode === "observe";
      if (
        observed &&
        (row.mode !== "observe" ||
          !integer(row.would_limit) ||
          row.would_limit !== Math.max(0, row.used - limit) ||
          !integer(row.would_limit_15m) ||
          row.would_limit_15m < row.would_limit)
      )
        return null;
      items.set(row.id, {
        limit,
        used: row.used,
        remaining: row.remaining,
        resetsAt: reset,
        window,
        ...(observed
          ? {
              wouldLimit: row.would_limit as number,
              wouldLimit15m: row.would_limit_15m as number,
            }
          : {}),
      });
    }
    return { items, concurrency: concurrency(raw.concurrency, config) };
  } catch {
    return null;
  }
}
