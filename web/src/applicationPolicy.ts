import {
  parameterDefinitions,
  type ApplicationDefinition,
  type ApplicationGroup,
  type ApplicationDurationDefinition,
  type ApplicationIntegerDefinition,
  type PreservingIntegerDefinition,
  type VectorIntegerDefinition,
  type ApplicationEnumDefinition,
  type BoundedMapDefinition,
} from "./parameterCatalog.ts";
import { managedDurationNanoseconds } from "./managedPolicy.ts";
const groups: ApplicationGroup[] = [
  "logging",
  "metadata_retention",
  "realtime",
  "vector_stores",
  "secret_manager",
  "log_destinations",
];
export const applicationDefinitions = Object.freeze(
  groups
    .flatMap((g) => parameterDefinitions(g))
    .map(
      (d) =>
        Object.freeze({
          ...d,
          sources: Object.freeze([...d.sources]),
          ...("values" in d ? { values: Object.freeze([...d.values]) } : {}),
        }) as ApplicationDefinition,
    ),
);
export function applicationPolicy(key: string): ApplicationDefinition {
  const d = applicationDefinitions.find((x) => x.key === key);
  if (!d) throw new Error("Unknown application policy");
  return d;
}
export function applicationIntegerPolicy(
  key: string,
):
  | ApplicationIntegerDefinition
  | PreservingIntegerDefinition
  | VectorIntegerDefinition {
  const d = applicationPolicy(key);
  if (
    d.kind !== "defaulted_integer" &&
    d.kind !== "preserving_integer" &&
    d.kind !== "vector_integer"
  )
    throw new Error("Not an integer policy");
  return d;
}
export function applicationDurationPolicy(
  key: string,
): ApplicationDurationDefinition {
  const d = applicationPolicy(key);
  if (d.kind !== "managed_duration") throw new Error("Not a duration policy");
  return d;
}
export function applicationEnumPolicy(key: string): ApplicationEnumDefinition {
  const d = applicationPolicy(key);
  if (d.kind !== "managed_enum") throw new Error("Not an enum policy");
  return d;
}
export function realtimeMapPolicy(): BoundedMapDefinition {
  const d = applicationPolicy("realtime.key_session_limits");
  if (d.kind !== "bounded_map") throw new Error("Not a map schema");
  return d;
}
export function validApplicationInteger(
  key: string,
  value: unknown,
  raw = false,
): boolean {
  const d = applicationIntegerPolicy(key);
  return (
    typeof value === "number" &&
    Number.isSafeInteger(value) &&
    ((raw && value === 0) ||
      (d.kind === "preserving_integer" && value === 0) ||
      (value >= Number(d.minimum) && value <= Number(d.maximum)))
  );
}
export function validApplicationDuration(
  key: string,
  value: unknown,
  raw = false,
): boolean {
  const d = applicationDurationPolicy(key);
  if (raw && value === "") return true;
  const n = managedDurationNanoseconds(value);
  return (
    n !== null &&
    n >= managedDurationNanoseconds(d.minimum)! &&
    n <= managedDurationNanoseconds(d.maximum)!
  );
}
export function validRetentionPolicy(value: unknown, raw = false): boolean {
  if (!value || typeof value !== "object" || Array.isArray(value)) return false;
  const p = value as Record<string, unknown>;
  return (
    Object.keys(p).length === 3 &&
    ["retain_days", "batch_size", "interval"].every((k) =>
      Object.hasOwn(p, k),
    ) &&
    validApplicationInteger(
      "metadata_retention.retain_days",
      p.retain_days,
      raw,
    ) &&
    validApplicationInteger(
      "metadata_retention.batch_size",
      p.batch_size,
      raw,
    ) &&
    validApplicationDuration("metadata_retention.interval", p.interval, raw)
  );
}

export function applicationVectorPolicy(key: string): VectorIntegerDefinition {
  const d = applicationPolicy(key);
  if (d.kind !== "vector_integer")
    throw new Error("Not a vector integer policy");
  return d;
}
