import type { LifecycleBootSetting } from "./api";
import {
  parameterDefinitions,
  matchingParameterCatalog,
} from "./parameterCatalog.ts";
import { bootDurationNanoseconds } from "./bootSettings.ts";

const labels = {
  "lifecycle.drain_delay": "Drain delay",
  "lifecycle.shutdown_timeout": "Shutdown timeout",
} as const;
export const lifecycleBootSettings = Object.freeze(
  parameterDefinitions("lifecycle")
    .map((spec) => ({
      ...spec,
      sources: Object.freeze([...spec.sources]),
      key: spec.key as LifecycleBootSetting["key"],
      label: labels[spec.key as LifecycleBootSetting["key"]],
    }))
    .map((spec) => Object.freeze(spec)),
);

// In a Kubernetes Pod an omitted drain_delay defaults to 10s instead of the
// catalog's 2s (config.KubernetesDrainDelay): the row then reports that
// default, and a default-sourced value equals it.
const environmentDefaults: Partial<
  Record<LifecycleBootSetting["key"], string>
> = { "lifecycle.drain_delay": "10s" };

// The canonical spelling of a known default (compared as durations, as the
// catalog's own default always was), or null for any other value.
function knownDefault(
  key: LifecycleBootSetting["key"],
  fallback: string,
  value: unknown,
): string | null {
  const ns = bootDurationNanoseconds(value);
  if (ns === null) return null;
  if (ns === bootDurationNanoseconds(fallback)) return fallback;
  const environment = environmentDefaults[key];
  return environment !== undefined &&
    ns === bootDurationNanoseconds(environment)
    ? environment
    : null;
}

// This is a separate two-row capture. Invalid lifecycle data cannot invalidate
// the HTTP listener triple or healthcheck selection from the same response.
export function readLifecycleBootSettings(
  value: unknown,
  catalog?: unknown,
): LifecycleBootSetting[] | null {
  if (!matchingParameterCatalog(catalog)) return null;
  if (!Array.isArray(value) || value.length !== lifecycleBootSettings.length)
    return null;
  const fields = [
    "key",
    "group",
    "value",
    "default",
    "source",
    "restart_required",
  ];
  const rows: LifecycleBootSetting[] = [];
  for (const spec of lifecycleBootSettings) {
    const matches = value.filter(
      (row) =>
        row &&
        typeof row === "object" &&
        !Array.isArray(row) &&
        row.key === spec.key,
    );
    if (matches.length !== 1) return null;
    const row = matches[0] as Record<string, unknown>;
    if (
      Object.keys(row).length !== fields.length ||
      !fields.every((field) => Object.hasOwn(row, field)) ||
      row.group !== "lifecycle" ||
      row.restart_required !== true ||
      knownDefault(spec.key, spec.default, row.default) === null
    )
      return null;
    const rowDefault = knownDefault(spec.key, spec.default, row.default)!;
    if (row.value === null && row.source === null) {
      rows.push({
        key: spec.key,
        group: "lifecycle",
        value: null,
        default: rowDefault,
        source: null,
        restart_required: true,
      });
      continue;
    }
    if (
      row.source !== "default" &&
      row.source !== "yaml" &&
      row.source !== "environment"
    )
      return null;
    const ns = bootDurationNanoseconds(row.value);
    if (
      ns === null ||
      ns < bootDurationNanoseconds(spec.minimum)! ||
      ns > bootDurationNanoseconds(spec.maximum)! ||
      (row.source === "default" && ns !== bootDurationNanoseconds(rowDefault))
    )
      return null;
    rows.push({
      key: spec.key,
      group: "lifecycle",
      value: row.value as string,
      default: rowDefault,
      source: row.source,
      restart_required: true,
    });
  }
  return rows;
}
