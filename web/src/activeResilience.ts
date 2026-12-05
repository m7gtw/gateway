import { configParameterCatalog } from "./parameterCatalog.ts";
import { readCircuitPolicy } from "./resilienceSettings.ts";
import type { TargetHealthCheck, Config } from "./api";
import {
  matchingParameterCatalog,
  type TargetHealthDefinition,
  type ActiveResilienceDefinition,
} from "./parameterCatalog.ts";
import { managedDurationNanoseconds, managedPolicy } from "./managedPolicy.ts";
import { validPassthroughPath } from "./modelPassthrough.ts";
export const record = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
export const exact = (
  v: unknown,
  keys: readonly string[],
  optional: readonly string[] = [],
): v is Record<string, unknown> =>
  record(v) &&
  keys.every((k) => Object.hasOwn(v, k)) &&
  Object.keys(v).every((k) => keys.includes(k) || optional.includes(k));
const integer = (
  v: unknown,
  min = 0,
  max = Number.MAX_SAFE_INTEGER,
): v is number =>
  typeof v === "number" && Number.isSafeInteger(v) && v >= min && v <= max;
export function activeResilienceDefinitions(v: unknown): {
  target: TargetHealthDefinition;
  global: ActiveResilienceDefinition;
} | null {
  if (
    !record(v) ||
    (v.version !== 23 &&
      v.version !== 24 &&
      v.version !== 25 &&
      v.version !== 26 &&
      v.version !== 27) ||
    !matchingParameterCatalog(v) ||
    !Array.isArray(v.parameters)
  )
    return null;
  const target = v.parameters.find(
      (p) => record(p) && p.kind === "target_health_check",
    ),
    global = v.parameters.find(
      (p) => record(p) && p.kind === "active_resilience",
    );
  return target && global
    ? {
        target: structuredClone(target) as TargetHealthDefinition,
        global: structuredClone(global) as ActiveResilienceDefinition,
      }
    : null;
}
export function targetHealthAccess(v: unknown): boolean {
  return exact(v, ["write"]) && v.write === true;
}
export function resilienceAccess(v: unknown): {
  health_write: boolean;
  shared_write: boolean;
} {
  return exact(v, ["health_write", "shared_write"]) &&
    typeof v.health_write === "boolean" &&
    typeof v.shared_write === "boolean"
    ? { health_write: v.health_write, shared_write: v.shared_write }
    : { health_write: false, shared_write: false };
}
export function targetHealthError(
  v: unknown,
  d: TargetHealthDefinition | null,
): string {
  if (v === undefined) return "";
  if (!d)
    return "Target health metadata is unavailable; reload before editing.";
  if (
    !exact(v, ["path"], ["method", "success_statuses"]) ||
    !validPassthroughPath(v.path, d.path.maximum_bytes) ||
    (Object.hasOwn(v, "method") && !d.method.values.includes(v.method as never))
  )
    return "Use GET or HEAD and a canonical provider-relative health path.";
  const statuses = Object.hasOwn(v, "success_statuses")
    ? v.success_statuses
    : d.success_statuses.default;
  if (
    !Array.isArray(statuses) ||
    statuses.length < d.success_statuses.minimum_items ||
    statuses.length > d.success_statuses.maximum_items ||
    new Set(statuses).size !== statuses.length ||
    statuses.some(
      (v) =>
        !integer(v, d.success_statuses.minimum, d.success_statuses.maximum),
    )
  )
    return "Use unique admitted 2xx success statuses.";
  return "";
}
export type HealthSettings = {
  interval: string;
  timeout: string;
  stale_after: string;
  max_concurrent: number;
  failure_threshold: number;
  success_threshold: number;
  unknown_policy: string;
};
export type SharedSettings = { half_open_lease: string };
const healthKeys = [
    "interval",
    "timeout",
    "stale_after",
    "max_concurrent",
    "failure_threshold",
    "success_threshold",
    "unknown_policy",
  ] as const,
  sharedKeys = ["half_open_lease"] as const;
export function activeSettingsError(
  v: unknown,
  scope: "health_checks" | "shared_circuit",
  d: ActiveResilienceDefinition,
  partial = false,
): string {
  const fields = d.fields.filter((f) => f.key.startsWith(scope + ".")),
    keys = fields.map((f) => f.key.split(".")[1]);
  if (!exact(v, partial ? [] : keys, partial ? keys : []))
    return "Unsupported active resilience settings.";
  for (const f of fields) {
    const k = f.key.split(".")[1];
    if (!Object.hasOwn(v, k)) continue;
    const x = v[k];
    if (f.kind === "duration") {
      const n = managedDurationNanoseconds(x),
        min = managedDurationNanoseconds(f.minimum),
        max = managedDurationNanoseconds(f.maximum);
      if (
        n === null ||
        min === null ||
        max === null ||
        n < min ||
        n > max ||
        n % 1000000n !== 0n
      )
        return "Use bounded durations in whole milliseconds.";
    } else if (f.kind === "integer") {
      if (!integer(x, Number(f.minimum), Number(f.maximum)))
        return "Use bounded whole-number settings.";
    } else if (typeof x !== "string" || !f.values?.includes(x))
      return "Unsupported unknown-target policy.";
  }
  if (scope === "health_checks") {
    const n = (k: string) =>
      managedDurationNanoseconds(
        v[k] ?? fields.find((f) => f.key === scope + "." + k)?.default,
      )!;
    if (n("stale_after") < n("interval") + n("timeout"))
      return "Stale duration must cover the probe interval plus timeout.";
  }
  return "";
}
export type ResiliencePolicyV2 = {
  schema_version: 2;
  version: number;
  source: "yaml" | "console";
  resiliency: {
    circuit_breaker: { failure_threshold?: number; open_duration: string };
    health_checks: Partial<HealthSettings> | null;
    shared_circuit: Partial<SharedSettings> | null;
    state_retention: string;
    state_timeout: string;
  };
  effective: {
    circuit_breaker: { failure_threshold: number; open_duration_ms: number };
    health_checks: HealthSettings;
    shared_circuit: SharedSettings;
    state_retention: string;
    state_timeout: string;
  };
  defaults: {
    health_checks: HealthSettings;
    shared_circuit: SharedSettings;
    state_retention: string;
    state_timeout: string;
  };
  sources: {
    health_checks: Record<keyof HealthSettings, "default" | "yaml" | "console">;
    shared_circuit: { half_open_lease: "default" | "yaml" | "console" };
    state_retention: "default" | "yaml" | "console";
    state_timeout: "default" | "yaml" | "console";
  };
  flags: {
    active_health_checks: boolean;
    health_based_routing: boolean;
    shared_circuit_breaker: boolean;
  };
  access: { health_write: boolean; shared_write: boolean };
  settings?: unknown[];
};
export function readResiliencePolicyV2(
  v: unknown,
  catalog: unknown,
): ResiliencePolicyV2 | null {
  const d = activeResilienceDefinitions(catalog);
  if (
    !d ||
    !exact(
      v,
      [
        "schema_version",
        "version",
        "source",
        "resiliency",
        "effective",
        "defaults",
        "sources",
        "flags",
        "access",
      ],
      ["settings"],
    ) ||
    v.schema_version !== 2 ||
    !integer(v.version) ||
    !["yaml", "console"].includes(v.source as string) ||
    !exact(v.resiliency, [
      "circuit_breaker",
      "health_checks",
      "shared_circuit",
      "state_retention",
      "state_timeout",
    ]) ||
    !exact(v.effective, [
      "circuit_breaker",
      "health_checks",
      "shared_circuit",
      "state_retention",
      "state_timeout",
    ]) ||
    !exact(v.defaults, [
      "health_checks",
      "shared_circuit",
      "state_retention",
      "state_timeout",
    ]) ||
    !exact(v.sources, [
      "health_checks",
      "shared_circuit",
      "state_retention",
      "state_timeout",
    ]) ||
    !exact(v.flags, [
      "active_health_checks",
      "health_based_routing",
      "shared_circuit_breaker",
    ]) ||
    Object.values(v.flags).some((f) => typeof f !== "boolean") ||
    !exact(v.access, ["health_write", "shared_write"]) ||
    Object.values(v.access).some((f) => typeof f !== "boolean")
  )
    return null;
  const raw = v.resiliency;
  if (
    !readCircuitPolicy(
      {
        version: v.version,
        source: v.source,
        resiliency: { circuit_breaker: raw.circuit_breaker },
        effective: v.effective.circuit_breaker,
        ...(Object.hasOwn(v, "settings") ? { settings: v.settings } : {}),
      },
      catalog,
    )
  )
    return null;
  if (
    !exact(raw.circuit_breaker, ["open_duration"], ["failure_threshold"]) ||
    typeof raw.circuit_breaker.open_duration !== "string" ||
    !exact(v.effective.circuit_breaker, [
      "failure_threshold",
      "open_duration_ms",
    ]) ||
    !integer(v.effective.circuit_breaker.failure_threshold, 1, 100) ||
    !integer(v.effective.circuit_breaker.open_duration_ms, 1000, 600000)
  )
    return null;
  for (const scope of ["health_checks", "shared_circuit"] as const) {
    if (
      activeSettingsError(v.effective[scope], scope, d.global) ||
      activeSettingsError(v.defaults[scope], scope, d.global) ||
      (raw[scope] !== null &&
        activeSettingsError(raw[scope], scope, d.global, true))
    )
      return null;
    const keys = scope === "health_checks" ? healthKeys : sharedKeys;
    if (
      !exact(v.sources[scope], keys) ||
      Object.values(v.sources[scope]).some(
        (x) => !["default", "yaml", "console"].includes(x as string),
      )
    )
      return null;
    for (const f of d.global.fields.filter((f) =>
      f.key.startsWith(scope + "."),
    )) {
      const k = f.key.split(".")[1],
        defaultValue = (v.defaults[scope] as Record<string, unknown>)[k];
      if (
        f.kind === "duration"
          ? managedDurationNanoseconds(defaultValue) !==
            managedDurationNanoseconds(f.default)
          : String(defaultValue) !== f.default
      )
        return null;
      const configured = raw[scope] as Record<string, unknown> | null,
        expected =
          configured && Object.hasOwn(configured, k) && configured[k] !== ""
            ? v.source
            : "default";
      if ((v.sources[scope] as Record<string, unknown>)[k] !== expected)
        return null;
      const expectedValue = configured?.[k] ?? defaultValue,
        actual = (v.effective[scope] as Record<string, unknown>)[k];
      if (
        f.kind === "duration"
          ? managedDurationNanoseconds(actual) !==
            managedDurationNanoseconds(expectedValue)
          : actual !== expectedValue
      )
        return null;
    }
  }
  const timeout = d.global.fields.find((f) => f.key === "state_timeout");
  if (
    !timeout ||
    typeof raw.state_timeout !== "string" ||
    typeof v.effective.state_timeout !== "string" ||
    typeof v.defaults.state_timeout !== "string" ||
    !["default", "yaml", "console"].includes(
      v.sources.state_timeout as string,
    ) ||
    stateTimeoutError(raw.state_timeout, d.global) ||
    managedDurationNanoseconds(v.defaults.state_timeout) !==
      managedDurationNanoseconds(timeout.default) ||
    managedDurationNanoseconds(v.effective.state_timeout) !==
      managedDurationNanoseconds(raw.state_timeout || timeout.default) ||
    v.sources.state_timeout !==
      (raw.state_timeout !== "" ? v.source : "default")
  )
    return null;
  const retention = d.global.fields.find((f) => f.key === "state_retention");
  if (
    !retention ||
    typeof raw.state_retention !== "string" ||
    typeof v.effective.state_retention !== "string" ||
    typeof v.defaults.state_retention !== "string" ||
    !["default", "yaml", "console"].includes(
      v.sources.state_retention as string,
    )
  )
    return null;
  const defaultN = managedDurationNanoseconds(retention.default),
    effectiveN = managedDurationNanoseconds(v.effective.state_retention),
    rawN = managedDurationNanoseconds(raw.state_retention || retention.default);
  if (
    defaultN === null ||
    managedDurationNanoseconds(v.defaults.state_retention) !== defaultN ||
    effectiveN !== rawN ||
    v.sources.state_retention !==
      (raw.state_retention !== "" ? v.source : "default") ||
    retentionError(
      raw.state_retention,
      v.effective.health_checks as HealthSettings,
      v.effective.shared_circuit as SharedSettings,
      v.effective.circuit_breaker.open_duration_ms as number,
      d.global,
    )
  )
    return null;
  const rawCircuit = raw.circuit_breaker,
    effectiveCircuit = v.effective.circuit_breaker,
    threshold =
      rawCircuit.failure_threshold ??
      Number(
        managedPolicy("resiliency.circuit_breaker.failure_threshold").default,
      ),
    duration = managedDurationNanoseconds(
      rawCircuit.open_duration ||
        managedPolicy("resiliency.circuit_breaker.open_duration").default,
    );
  if (
    threshold !== effectiveCircuit.failure_threshold ||
    duration === null ||
    duration / 1000000n !== BigInt(effectiveCircuit.open_duration_ms as number)
  )
    return null;
  if (Object.hasOwn(v, "settings") && !Array.isArray(v.settings)) return null;
  return structuredClone(v) as ResiliencePolicyV2;
}
export function targetHealthPresent(
  targets: readonly { health_check?: TargetHealthCheck }[] | undefined,
): boolean {
  return !!targets?.some((t) => t.health_check !== undefined);
}
export function healthAuthority(c: Config, csrf: string): string {
  return JSON.stringify([
    c.admin_user_id,
    c.admin_role,
    c.permissions,
    c.features.resilience_management,
    c.features.active_health_checks,
    c.features.health_based_routing,
    c.features.shared_circuit_breaker,
    c.resilience_access,
    c.target_health_access,
    !!activeResilienceDefinitions(configParameterCatalog(c)),
    csrf,
  ]);
}

export function retentionError(
  value: unknown,
  health: HealthSettings,
  shared: SharedSettings,
  openMs: number,
  d: ActiveResilienceDefinition,
): string {
  const f = d.fields.find((f) => f.key === "state_retention");
  if (!f || typeof value !== "string")
    return "Invalid state retention metadata.";
  const ns = managedDurationNanoseconds(value || f.default),
    min = managedDurationNanoseconds(f.minimum),
    max = managedDurationNanoseconds(f.maximum),
    stale = managedDurationNanoseconds(health.stale_after),
    lease = managedDurationNanoseconds(shared.half_open_lease);
  if (
    ns === null ||
    min === null ||
    max === null ||
    stale === null ||
    lease === null ||
    ns < min ||
    ns > max ||
    ns % 1000000n !== 0n ||
    ns < stale ||
    ns < lease ||
    !Number.isSafeInteger(openMs) ||
    ns < BigInt(openMs) * 1000000n
  )
    return "State retention must cover stale health, half-open lease and circuit cooldown within its bounded range.";
  return "";
}

export function stateTimeoutError(
  value: unknown,
  d: ActiveResilienceDefinition,
): string {
  const f = d.fields.find((f) => f.key === "state_timeout");
  if (!f || typeof value !== "string")
    return "Invalid state operation timeout.";
  const ns = managedDurationNanoseconds(value || f.default),
    min = managedDurationNanoseconds(f.minimum),
    max = managedDurationNanoseconds(f.maximum);
  return ns === null ||
    min === null ||
    max === null ||
    ns < min ||
    ns > max ||
    ns % 1000000n !== 0n
    ? "State operation timeout must be within its bounds in whole milliseconds."
    : "";
}
