import { exact } from "./activeResilience.ts";
const integer = (v: unknown, min = 0, max = Number.MAX_SAFE_INTEGER) =>
  typeof v === "number" && Number.isSafeInteger(v) && v >= min && v <= max;
const identifier = (v: unknown) =>
  typeof v === "string" && v.length > 0 && !/[\x00-\x1f\x7f]/.test(v);
const timestamp = (v: unknown) =>
  typeof v === "string" &&
  /^(?!0000)\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?(?:Z|[+-]\d\d:\d\d)$/.test(
    v,
  ) &&
  Number.isFinite(Date.parse(v));
export type HealthObservation = {
  destination_id: string;
  provider_id: string;
  model_id: string;
  state: "unknown" | "healthy" | "unhealthy" | "stale";
  consecutive_failures: number;
  consecutive_successes: number;
  checked_at: string | null;
  next_probe_at: string | null;
  last_status: number | null;
  probe_in_flight: boolean;
};
export type CircuitObservation = {
  destination_id: string;
  provider_id: string;
  model_id: string;
  state: "closed" | "open" | "half_open";
  failure_count: number;
  next_probe_at?: string;
  probe_in_flight: boolean;
};
export type ActiveResilienceStatus = {
  schema_version: 2;
  configuration_version: number;
  observed_at: string;
  health: {
    enabled: boolean;
    routing_enabled: boolean;
    unknown_policy: "deny" | "allow";
    items: HealthObservation[];
  };
  circuit: {
    scope: "process" | "postgres";
    enabled: boolean;
    failure_threshold: number;
    open_duration_ms: number;
    half_open_lease_ms: number;
    items: CircuitObservation[];
  };
};
export function readActiveResilienceStatus(
  v: unknown,
  version: number,
  features?: Record<string, boolean>,
): ActiveResilienceStatus | null {
  if (
    !exact(v, [
      "schema_version",
      "configuration_version",
      "observed_at",
      "health",
      "circuit",
    ]) ||
    v.schema_version !== 2 ||
    !integer(v.configuration_version) ||
    v.configuration_version !== version ||
    !timestamp(v.observed_at) ||
    !exact(v.health, [
      "enabled",
      "routing_enabled",
      "unknown_policy",
      "items",
    ]) ||
    typeof v.health.enabled !== "boolean" ||
    typeof v.health.routing_enabled !== "boolean" ||
    (v.health.routing_enabled && !v.health.enabled) ||
    !["deny", "allow"].includes(v.health.unknown_policy as string) ||
    !Array.isArray(v.health.items) ||
    v.health.items.length > 4096 ||
    !exact(v.circuit, [
      "scope",
      "enabled",
      "failure_threshold",
      "open_duration_ms",
      "half_open_lease_ms",
      "items",
    ]) ||
    !["process", "postgres"].includes(v.circuit.scope as string) ||
    typeof v.circuit.enabled !== "boolean" ||
    !integer(v.circuit.failure_threshold, 1, 100) ||
    !integer(v.circuit.open_duration_ms, 1000, 600000) ||
    !integer(v.circuit.half_open_lease_ms, 1000, 600000) ||
    !Array.isArray(v.circuit.items) ||
    v.circuit.items.length > 4096
  )
    return null;
  if (
    features &&
    (v.health.enabled !== !!features.active_health_checks ||
      v.health.routing_enabled !== !!features.health_based_routing ||
      v.circuit.enabled !== !!features.circuit_breaker ||
      v.circuit.scope !==
        (features.shared_circuit_breaker ? "postgres" : "process"))
  )
    return null;
  if (v.circuit.scope === "postgres" && v.circuit.enabled !== true) return null;
  const seen = new Set<string>();
  for (const i of v.health.items) {
    if (
      !exact(i, [
        "destination_id",
        "provider_id",
        "model_id",
        "state",
        "consecutive_failures",
        "consecutive_successes",
        "checked_at",
        "next_probe_at",
        "last_status",
        "probe_in_flight",
      ]) ||
      !["destination_id", "provider_id", "model_id"].every((k) =>
        identifier(i[k]),
      ) ||
      seen.has(i.destination_id as string) ||
      !["unknown", "healthy", "unhealthy", "stale"].includes(
        i.state as string,
      ) ||
      !integer(i.consecutive_failures) ||
      !integer(i.consecutive_successes) ||
      !(i.checked_at === null || timestamp(i.checked_at)) ||
      !(i.next_probe_at === null || timestamp(i.next_probe_at)) ||
      !(i.last_status === null || integer(i.last_status, 100, 599)) ||
      typeof i.probe_in_flight !== "boolean" ||
      (i.state !== "unknown" && i.checked_at === null)
    )
      return null;
    seen.add(i.destination_id as string);
  }
  seen.clear();
  for (const i of v.circuit.items) {
    if (
      !exact(
        i,
        [
          "destination_id",
          "provider_id",
          "model_id",
          "state",
          "failure_count",
          "probe_in_flight",
        ],
        ["next_probe_at"],
      ) ||
      !["destination_id", "provider_id", "model_id"].every((k) =>
        identifier(i[k]),
      ) ||
      seen.has(i.destination_id as string) ||
      !["closed", "open", "half_open"].includes(i.state as string) ||
      !integer(i.failure_count) ||
      typeof i.probe_in_flight !== "boolean" ||
      (Object.hasOwn(i, "next_probe_at") && !timestamp(i.next_probe_at))
    )
      return null;
    seen.add(i.destination_id as string);
  }
  return structuredClone(v) as ActiveResilienceStatus;
}
