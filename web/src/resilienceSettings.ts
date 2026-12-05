import { matchingParameterCatalog } from "./parameterCatalog.ts";
import {
  managedPolicy,
  managedDurationNanoseconds,
  validManagedDuration,
  validManagedInteger,
} from "./managedPolicy.ts";
import type { StreamTimeouts } from "./api";

type Source = "default" | "yaml" | "console";
export type CircuitSetting = {
  key:
    | "resiliency.circuit_breaker.failure_threshold"
    | "resiliency.circuit_breaker.open_duration";
  group: "resilience";
  value: string | null;
  default: string;
  source: Source | null;
  restart_required: boolean;
};
export type CircuitPolicy = {
  version: number;
  source: "yaml" | "console";
  resiliency: {
    circuit_breaker: { failure_threshold?: number; open_duration: string };
  };
  effective: { failure_threshold: number; open_duration_ms: number };
  settings?: CircuitSetting[];
};
type Clock = keyof StreamTimeouts;
export type StreamSettings = {
  version: number;
  override: StreamTimeouts | null;
  effective: Record<Clock, string>;
  sources: Record<Clock, Source>;
  defaults?: Record<Clock, string>;
};
const object = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const shape = (
  v: unknown,
  required: readonly string[],
  optional: readonly string[] = [],
): v is Record<string, unknown> =>
  object(v) &&
  required.every((k) => Object.hasOwn(v, k)) &&
  Object.keys(v).every((k) => required.includes(k) || optional.includes(k));
const integer = (v: unknown, min: number, max: number) =>
  typeof v === "number" && Number.isSafeInteger(v) && v >= min && v <= max;
const duration = (v: unknown, min: bigint, max: bigint) => {
  const ns = managedDurationNanoseconds(v);
  return ns !== null && ns >= min && ns <= max;
};

export function readCircuitPolicy(
  value: unknown,
  catalog?: unknown,
): CircuitPolicy | null {
  if (!matchingParameterCatalog(catalog)) return null;
  if (
    !shape(
      value,
      ["version", "source", "resiliency", "effective"],
      ["settings"],
    ) ||
    !integer(value.version, 0, Number.MAX_SAFE_INTEGER) ||
    !["yaml", "console"].includes(value.source as string) ||
    !shape(value.effective, ["failure_threshold", "open_duration_ms"]) ||
    !validManagedInteger(
      "resiliency.circuit_breaker.failure_threshold",
      value.effective.failure_threshold,
    ) ||
    !integer(
      value.effective.open_duration_ms,
      Number(
        managedDurationNanoseconds(
          managedPolicy("resiliency.circuit_breaker.open_duration").minimum,
        )! / 1000000n,
      ),
      Number(
        managedDurationNanoseconds(
          managedPolicy("resiliency.circuit_breaker.open_duration").maximum,
        )! / 1000000n,
      ),
    ) ||
    !shape(value.resiliency, ["circuit_breaker"]) ||
    !shape(
      value.resiliency.circuit_breaker,
      ["open_duration"],
      ["failure_threshold"],
    )
  )
    return null;
  const raw = value.resiliency.circuit_breaker;
  if (
    (raw.open_duration !== "" &&
      !validManagedDuration(
        "resiliency.circuit_breaker.open_duration",
        raw.open_duration,
      )) ||
    (Object.hasOwn(raw, "failure_threshold") &&
      !validManagedInteger(
        "resiliency.circuit_breaker.failure_threshold",
        raw.failure_threshold,
      ))
  )
    return null;
  const result: CircuitPolicy = {
    version: value.version as number,
    source: value.source as CircuitPolicy["source"],
    resiliency: {
      circuit_breaker: {
        open_duration: raw.open_duration as string,
        ...(raw.failure_threshold === undefined
          ? {}
          : { failure_threshold: raw.failure_threshold as number }),
      },
    },
    effective: {
      failure_threshold: value.effective.failure_threshold as number,
      open_duration_ms: value.effective.open_duration_ms as number,
    },
  };
  if (Object.hasOwn(value, "settings")) {
    if (!Array.isArray(value.settings) || value.settings.length !== 2)
      return null;
    const specs = [
      [
        "resiliency.circuit_breaker.failure_threshold",
        managedPolicy("resiliency.circuit_breaker.failure_threshold").default!,
      ],
      [
        "resiliency.circuit_breaker.open_duration",
        managedPolicy("resiliency.circuit_breaker.open_duration").default!,
      ],
    ] as const;
    const rows: CircuitSetting[] = [];
    for (const [index, [key, fallback]] of specs.entries()) {
      const matches = value.settings.filter(
        (row) => object(row) && row.key === key,
      );
      if (matches.length !== 1) return null;
      const row = matches[0];
      if (
        !shape(row, [
          "key",
          "group",
          "value",
          "default",
          "source",
          "restart_required",
        ]) ||
        row.group !== "resilience" ||
        typeof row.restart_required !== "boolean" ||
        (index === 0
          ? row.default !== fallback
          : managedDurationNanoseconds(row.default) !==
            managedDurationNanoseconds(
              managedPolicy("resiliency.circuit_breaker.open_duration").default,
            )!)
      )
        return null;
      if (!(row.value === null && row.source === null)) {
        if (
          typeof row.value !== "string" ||
          !["default", "yaml", "console"].includes(row.source as string) ||
          row.restart_required !== (row.source !== "console")
        )
          return null;
        if (
          index === 0
            ? !validManagedInteger(
                key,
                /^(?:0|[1-9]\d*)$/.test(row.value) ? Number(row.value) : NaN,
              )
            : !validManagedDuration(key, row.value)
        )
          return null;
        if (
          row.source === "default" &&
          (index === 0
            ? row.value !== managedPolicy(key).default
            : managedDurationNanoseconds(row.value) !==
              managedDurationNanoseconds(
                managedPolicy("resiliency.circuit_breaker.open_duration")
                  .default,
              )!)
        )
          return null;
      } else if (row.restart_required !== true) return null;
      rows.push({
        key,
        group: "resilience",
        value: row.value as string | null,
        default: fallback,
        source: row.source as Source | null,
        restart_required: row.restart_required,
      });
    }
    result.settings = rows;
  }
  return result;
}

export const streamClockSpecs = (
  [
    ["first_byte", "First byte", "network.stream_first_byte_timeout"],
    ["idle", "Idle between bytes", "network.stream_idle_timeout"],
    ["max_duration", "Maximum duration", "network.stream_max_duration"],
    ["write_stall", "Client write stall", "network.client_write_stall_timeout"],
  ] as const
).map(([key, label, policyKey]) => {
  const d = managedPolicy(policyKey);
  return {
    key,
    label,
    policyKey,
    fallback: managedDurationNanoseconds(d.default)!,
    min: managedDurationNanoseconds(d.minimum)!,
    max: managedDurationNanoseconds(d.maximum)!,
  };
});
export function readStreamSettings(
  value: unknown,
  catalog?: unknown,
): StreamSettings | null {
  if (!matchingParameterCatalog(catalog)) return null;
  const names = streamClockSpecs.map((s) => s.key);
  if (
    !shape(
      value,
      ["version", "override", "effective", "sources"],
      ["defaults"],
    ) ||
    !integer(value.version, 0, Number.MAX_SAFE_INTEGER) ||
    !shape(value.effective, names) ||
    !shape(value.sources, names) ||
    !(
      value.override === null ||
      (shape(value.override, [], names) &&
        Object.keys(value.override).length > 0)
    )
  )
    return null;
  for (const spec of streamClockSpecs) {
    if (
      !duration(value.effective[spec.key], spec.min, spec.max) ||
      !["yaml", "default", "console"].includes(
        value.sources[spec.key] as string,
      )
    )
      return null;
    if (
      object(value.override) &&
      Object.hasOwn(value.override, spec.key) &&
      !validManagedDuration(spec.policyKey, value.override[spec.key])
    )
      return null;
  }
  const result: StreamSettings = {
    version: value.version as number,
    override: value.override === null ? null : { ...value.override },
    effective: { ...value.effective } as Record<Clock, string>,
    sources: { ...value.sources } as Record<Clock, Source>,
  };
  if (Object.hasOwn(value, "defaults")) {
    if (
      !shape(value.defaults, names) ||
      !streamClockSpecs.every(
        (spec) =>
          managedDurationNanoseconds(
            (value.defaults as Record<string, unknown>)[spec.key],
          ) === spec.fallback,
      )
    )
      return null;
    result.defaults = { ...value.defaults } as Record<Clock, string>;
  }
  return result;
}
