import { useEffect, useRef, useState } from "react";
import { api, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";
import {
  readActiveResilienceStatus,
  type ActiveResilienceStatus,
} from "./activeResilienceStatus";
import { healthAuthority } from "./activeResilience";
const utc = (value: string) =>
  new Date(value).toISOString().replace("T", " ").replace("Z", " UTC");
export function ActiveResiliencePanel({ config }: { config: Config }) {
  const access = healthAuthority(config, "") + ":" + config.version,
    latest = useRef(access);
  latest.current = access;
  const turn = useRef(0),
    [loaded, setLoaded] = useState<{
      access: string;
      value: ActiveResilienceStatus;
    } | null>(null),
    [error, setError] = useState(""),
    [loading, setLoading] = useState(false),
    [revision, setRevision] = useState(0);
  const data = loaded?.access === access ? loaded.value : null;
  useEffect(() => {
    const generation = ++turn.current,
      abort = new AbortController(),
      current = () =>
        turn.current === generation &&
        latest.current === access &&
        !abort.signal.aborted;
    setLoaded(null);
    setError("");
    setLoading(true);
    api<unknown>("/resilience?version=2", { signal: abort.signal })
      .then((raw) => {
        const value = readActiveResilienceStatus(
          raw,
          config.version,
          config.features,
        );
        if (!value)
          throw Error(
            "Invalid or stale resilience snapshot; reload the console to review its configuration.",
          );
        if (current()) setLoaded({ access, value });
      })
      .catch((e) => {
        if (current()) {
          setError(e.message);
          setLoaded(null);
        }
      })
      .finally(() => {
        if (current()) setLoading(false);
      });
    return () => abort.abort();
  }, [access, revision]);
  return (
    <InsightPanel
      title="Destination health and circuit state"
      description="Endpoint probes and passive circuit admissions are separate signals. A healthy endpoint response is not inference, model-quality or connection-pool certification."
      action="Refresh resilience status"
      loading={loading}
      onRefresh={() => setRevision((n) => n + 1)}
    >
      {error && (
        <p className="insight-error" role="alert">
          Status unavailable: {error}. No health or admission state is inferred
          during a storage outage.
        </p>
      )}
      {data && (
        <>
          <p className="insight-meta">
            Configuration {data.configuration_version} · observed{" "}
            {utc(data.observed_at)} · circuit scope{" "}
            {data.circuit.scope === "postgres"
              ? "PostgreSQL shared across replicas"
              : "Current process only"}
          </p>
          <h3>Active endpoint observations</h3>
          <p className="feature-help">
            Probes{" "}
            {data.health.enabled
              ? "enabled"
              : "disabled; observations are inactive"}{" "}
            · routing {data.health.routing_enabled ? "enabled" : "disabled"} ·
            unknown or stale configured targets{" "}
            {data.health.unknown_policy === "allow"
              ? "allowed by explicit policy"
              : "denied by policy"}{" "}
            when health routing is active. Targets without checks retain
            existing eligibility. There is no all-unhealthy bypass.
          </p>
          {!data.health.items.length && (
            <p className="list-empty">
              No configured target health observations in this configuration.
            </p>
          )}
          <div className="insight-list">
            {data.health.items.map((i) => (
              <div className="insight-row" key={i.destination_id}>
                <div>
                  <h3>
                    {i.provider_id} / {i.model_id}
                  </h3>
                  <small>
                    {i.state} · {i.consecutive_failures} consecutive failures ·{" "}
                    {i.consecutive_successes} consecutive successes
                    {i.probe_in_flight
                      ? " · Probe lease reported in flight"
                      : ""}
                  </small>
                  <small>
                    {i.checked_at
                      ? "Last completed: " + utc(i.checked_at)
                      : "No completed observation"}{" "}
                    · HTTP status {i.last_status ?? "unavailable"}
                    {i.next_probe_at
                      ? " · Next probe eligible: " + utc(i.next_probe_at)
                      : ""}
                  </small>
                </div>
              </div>
            ))}
          </div>
          <h3>Passive destination circuits</h3>
          <p className="feature-help">
            {data.circuit.enabled ? "Enabled" : "Disabled"} · opens after{" "}
            {data.circuit.failure_threshold} consecutive failures · cooldown{" "}
            {data.circuit.open_duration_ms / 1000}s · configured shared
            half-open lease {data.circuit.half_open_lease_ms / 1000}s
            {data.circuit.scope === "process"
              ? " (inactive for process-local coordination)"
              : ""}
            . Closed means admission is permitted, not provider health. Leases
            fence a bounded claim; they do not prove remote execution has ended.
          </p>
          {!data.circuit.items.length && (
            <p className="list-empty">
              No passive circuit observations in this snapshot.
            </p>
          )}
          <div className="insight-list">
            {data.circuit.items.map((i) => (
              <div className="insight-row" key={i.destination_id}>
                <div>
                  <h3>
                    {i.provider_id} / {i.model_id}
                  </h3>
                  <small>
                    {i.state.replaceAll("_", " ")} · {i.failure_count}{" "}
                    consecutive failures
                    {i.probe_in_flight ? " · Half-open lease in flight" : ""}
                  </small>
                  {i.next_probe_at && (
                    <small>Next probe eligible: {utc(i.next_probe_at)}</small>
                  )}
                </div>
              </div>
            ))}
          </div>
        </>
      )}
    </InsightPanel>
  );
}
