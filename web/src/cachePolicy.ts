import {
  parameterDefinitions,
  type ManagedDurationParameterDefinition,
  type DefaultedIntegerParameterDefinition,
  type ManagedEnumParameterDefinition,
  type ConditionalFractionParameterDefinition,
} from "./parameterCatalog.ts";
import { managedDurationNanoseconds } from "./managedPolicy.ts";
type CacheDefinition =
  | ManagedDurationParameterDefinition
  | DefaultedIntegerParameterDefinition
  | ManagedEnumParameterDefinition
  | ConditionalFractionParameterDefinition;
export const cacheDefinitions = Object.freeze(
  parameterDefinitions("cache").map(
    (d) =>
      Object.freeze({
        ...d,
        sources: Object.freeze([...d.sources]),
        ...("values" in d ? { values: Object.freeze([...d.values]) } : {}),
      }) as CacheDefinition,
  ),
);
export function cachePolicy(key: string) {
  const d = cacheDefinitions.find((d) => d.key === key);
  if (!d) throw new Error("Unknown cache policy");
  return d;
}
export function cacheDurationPolicy(
  key: string,
): ManagedDurationParameterDefinition {
  const d = cachePolicy(key);
  if (d.kind !== "managed_duration") throw new Error("Not a cache duration");
  return d;
}
export function cacheIntegerPolicy(
  key: string,
): DefaultedIntegerParameterDefinition {
  const d = cachePolicy(key);
  if (d.kind !== "defaulted_integer")
    throw new Error("Not a defaulted cache integer");
  return d;
}
export function cacheEnumPolicy(key: string): ManagedEnumParameterDefinition {
  const d = cachePolicy(key);
  if (d.kind !== "managed_enum") throw new Error("Not a cache enum");
  return d;
}
export function cacheThresholdPolicy(): ConditionalFractionParameterDefinition {
  const d = cachePolicy("models[].semantic_cache.threshold");
  if (d.kind !== "conditional_fraction")
    throw new Error("Not a conditional fraction");
  return d;
}
export function validCacheDuration(
  key: string,
  value: unknown,
  allowDefault = false,
): boolean {
  const d = cacheDurationPolicy(key);
  if (value === "" && allowDefault && d.default !== null) return true;
  const ns = managedDurationNanoseconds(value);
  return (
    ns !== null &&
    ns >= managedDurationNanoseconds(d.minimum)! &&
    ns <= managedDurationNanoseconds(d.maximum)!
  );
}
export function validCacheInteger(
  key: string,
  value: unknown,
  raw = false,
): boolean {
  const d = cacheIntegerPolicy(key);
  return (
    typeof value === "number" &&
    Number.isSafeInteger(value) &&
    ((raw && value === 0) ||
      (value >= Number(d.minimum) && value <= Number(d.maximum)))
  );
}
export function validCacheEnum(
  key: string,
  value: unknown,
  allowDefault = false,
): boolean {
  const d = cacheEnumPolicy(key);
  return (
    (allowDefault && (value === "" || value === undefined)) ||
    (typeof value === "string" && d.values.includes(value))
  );
}
export function validCacheThreshold(
  value: unknown,
  embedded: boolean,
): boolean {
  const d = cacheThresholdPolicy();
  if (value === undefined) return !embedded;
  return (
    typeof value === "number" &&
    Number.isFinite(value) &&
    (embedded
      ? value >= Number(d.minimum) && value <= Number(d.maximum)
      : value === Number(d.inactive_value))
  );
}
export function cacheDurationRange(key: string): string {
  const d = cacheDurationPolicy(key);
  return `${d.minimum}–${d.maximum}`;
}
