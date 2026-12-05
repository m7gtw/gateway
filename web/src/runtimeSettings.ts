import type { RuntimeBootSettings, RuntimePolicySetting } from "./api";

import {
  parameterDefinitions,
  matchingParameterCatalog,
  type RuntimeIntegerParameterDefinition,
  type FractionParameterDefinition,
} from "./parameterCatalog.ts";
const labels = {
  "runtime.gc_percent": "GC percent",
  "runtime.memory_limit_share": "Memory share",
  "runtime.memory_limit_mib": "Memory limit (MiB)",
} as const;
type RuntimeKey = keyof typeof labels;
export const runtimePolicySettings = Object.freeze(
  parameterDefinitions("runtime")
    .filter(
      (
        d,
      ): d is RuntimeIntegerParameterDefinition | FractionParameterDefinition =>
        Object.hasOwn(labels, d.key) &&
        (d.kind === "runtime_integer" || d.kind === "fraction"),
    )
    .map((d) =>
      Object.freeze({
        ...d,
        key: d.key as RuntimeKey,
        label: labels[d.key as RuntimeKey],
        sources: Object.freeze([...d.sources]),
        ...(d.kind === "runtime_integer"
          ? {
              sentinels: Object.freeze(
                d.sentinels.map((s) => Object.freeze({ ...s })),
              ),
            }
          : {}),
      }),
    ),
);

const signedDecimal = /^(?:0|-?[1-9]\d*)$/;
const unsignedDecimal = /^(?:0|[1-9]\d*)$/;
const maxBytes = 9223372036854775807n;
const maxGC = Number(
  runtimePolicySettings.find((d) => d.key === "runtime.gc_percent")!.maximum,
);

function exactObject(
  value: unknown,
  fields: string[],
): value is Record<string, unknown> {
  return (
    !!value &&
    typeof value === "object" &&
    !Array.isArray(value) &&
    Object.keys(value).length === fields.length &&
    fields.every((field) => Object.hasOwn(value, field))
  );
}

function validPolicy(key: string, value: unknown): value is string {
  if (typeof value !== "string" || value.length > 32) return false;
  const spec = runtimePolicySettings.find((d) => d.key === key);
  if (!spec) return false;
  if (spec.kind === "fraction") {
    // Go FormatFloat('g') can emit exponents for small positive fractions.
    if (!/^(?:0|[1-9]\d*)(?:\.\d+)?(?:e[+-]?\d+)?$/.test(value)) return false;
    const share = Number(value);
    return (
      Number.isFinite(share) &&
      share > Number(spec.minimum) &&
      share <= Number(spec.maximum)
    );
  }
  if (!signedDecimal.test(value)) return false;
  const integer = BigInt(value);
  return integer >= BigInt(spec.minimum) && integer <= BigInt(spec.maximum);
}

// A distinct, bounded policy/capture contract: no arbitrary config table and no
// coercion of int64 bytes through JavaScript numbers. Return independent data.
export function readRuntimeBootSettings(
  value: unknown,
  catalog?: unknown,
): RuntimeBootSettings | null {
  if (!matchingParameterCatalog(catalog)) return null;
  if (
    !exactObject(value, ["configured", "applied", "restart_required"]) ||
    value.restart_required !== true ||
    !Array.isArray(value.configured) ||
    value.configured.length !== runtimePolicySettings.length
  )
    return null;
  const configured: RuntimePolicySetting[] = [];
  for (const spec of runtimePolicySettings) {
    const matches = value.configured.filter(
      (row) =>
        row &&
        typeof row === "object" &&
        !Array.isArray(row) &&
        row.key === spec.key,
    );
    if (matches.length !== 1) return null;
    const row = matches[0];
    if (
      !exactObject(row, [
        "key",
        "group",
        "value",
        "default",
        "source",
        "restart_required",
      ]) ||
      row.group !== "runtime" ||
      row.restart_required !== true ||
      row.default !== spec.default
    )
      return null;
    if (!(row.value === null && row.source === null)) {
      if (
        (row.source !== "default" && row.source !== "yaml") ||
        !validPolicy(spec.key, row.value) ||
        (row.source === "default" && row.value !== spec.default)
      )
        return null;
    }
    configured.push({
      key: spec.key,
      group: "runtime",
      value: row.value as string | null,
      default: spec.default,
      source: row.source as RuntimePolicySetting["source"],
      restart_required: true,
    });
  }
  const applied = value.applied;
  if (
    !exactObject(applied, [
      "gc_percent",
      "gc_source",
      "memory_limit_bytes",
      "memory_source",
    ])
  )
    return null;
  if (!(applied.gc_percent === null && applied.gc_source === null)) {
    if (
      typeof applied.gc_percent !== "number" ||
      !Number.isInteger(applied.gc_percent) ||
      applied.gc_percent < -1 ||
      applied.gc_percent > maxGC ||
      !["default", "yaml", "environment", "runtime"].includes(
        applied.gc_source as string,
      )
    )
      return null;
  }
  if (
    !(applied.memory_limit_bytes === null && applied.memory_source === null)
  ) {
    if (
      typeof applied.memory_limit_bytes !== "string" ||
      applied.memory_limit_bytes.length > 19 ||
      !unsignedDecimal.test(applied.memory_limit_bytes) ||
      BigInt(applied.memory_limit_bytes) > maxBytes ||
      !["yaml", "derived", "environment", "runtime"].includes(
        applied.memory_source as string,
      )
    )
      return null;
  }
  return {
    configured,
    applied: {
      gc_percent: applied.gc_percent as number | null,
      gc_source:
        applied.gc_source as RuntimeBootSettings["applied"]["gc_source"],
      memory_limit_bytes: applied.memory_limit_bytes as string | null,
      memory_source:
        applied.memory_source as RuntimeBootSettings["applied"]["memory_source"],
    },
    restart_required: true,
  };
}
