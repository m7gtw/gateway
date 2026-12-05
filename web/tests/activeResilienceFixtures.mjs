import { trustedParameterCatalog } from "../src/parameterCatalog.ts";
export const activeCatalog = () => trustedParameterCatalog(23);
export const healthDefaults = () => ({
  interval: "30s",
  timeout: "5s",
  stale_after: "1m30s",
  max_concurrent: 4,
  failure_threshold: 2,
  success_threshold: 1,
  unknown_policy: "deny",
});
export function policyV2(version = 4) {
  return {
    schema_version: 2,
    version,
    source: "yaml",
    resiliency: {
      circuit_breaker: { failure_threshold: 3, open_duration: "30s" },
      health_checks: null,
      shared_circuit: null,
      state_retention: "",
      state_timeout: "",
    },
    effective: {
      circuit_breaker: { failure_threshold: 3, open_duration_ms: 30000 },
      health_checks: healthDefaults(),
      shared_circuit: { half_open_lease: "30s" },
      state_retention: "24h0m0s",
      state_timeout: "2s",
    },
    defaults: {
      health_checks: healthDefaults(),
      shared_circuit: { half_open_lease: "30s" },
      state_retention: "24h0m0s",
      state_timeout: "2s",
    },
    sources: {
      health_checks: Object.fromEntries(
        Object.keys(healthDefaults()).map((k) => [k, "default"]),
      ),
      shared_circuit: { half_open_lease: "default" },
      state_retention: "default",
      state_timeout: "default",
    },
    flags: {
      active_health_checks: true,
      health_based_routing: true,
      shared_circuit_breaker: true,
    },
    access: { health_write: true, shared_write: true },
  };
}
export const activeFlags = () => ({
  active_health_checks: true,
  health_based_routing: true,
  shared_circuit_breaker: true,
  circuit_breaker: true,
});
export function statusV2(version = 4) {
  return {
    schema_version: 2,
    configuration_version: version,
    observed_at: "2026-11-13T12:00:00Z",
    health: {
      enabled: true,
      routing_enabled: true,
      unknown_policy: "deny",
      items: [
        {
          destination_id: "health-opaque",
          provider_id: "openai",
          model_id: "reported-model",
          state: "healthy",
          consecutive_failures: 0,
          consecutive_successes: 2,
          checked_at: "2026-11-13T11:59:59Z",
          next_probe_at: "2026-11-13T12:00:29Z",
          last_status: 200,
          probe_in_flight: false,
        },
      ],
    },
    circuit: {
      scope: "postgres",
      enabled: true,
      failure_threshold: 3,
      open_duration_ms: 30000,
      half_open_lease_ms: 30000,
      items: [
        {
          destination_id: "circuit-opaque",
          provider_id: "openai",
          model_id: "reported-model",
          state: "open",
          failure_count: 3,
          next_probe_at: "2026-11-13T12:00:29Z",
          probe_in_flight: false,
        },
      ],
    },
  };
}
