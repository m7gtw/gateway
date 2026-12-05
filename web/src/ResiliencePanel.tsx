import { configParameterCatalog } from "./parameterCatalog.ts";
import { ActiveResiliencePanel } from "./ActiveResiliencePanel";
import { activeResilienceDefinitions } from "./activeResilience";
import { useEffect, useState } from "react";
import { InsightPanel } from "./InsightPanel";
import { api, type Config } from "./api";

type Snapshot = {
  scope: "process";
  process_instance_id: string;
  observed_at: string;
  failure_threshold: number;
  open_duration_ms: number;
  items: {
    destination_id: string;
    provider_id: string;
    model_id: string;
    state: "closed" | "open" | "half_open";
    failure_count: number;
    next_probe_at?: string;
    probe_in_flight: boolean;
  }[];
};

function LegacyResiliencePanel({ config }: { config: Config }) {
  const [snapshot, setSnapshot] = useState<Snapshot | null>(null);
  const [error, setError] = useState("");
  const [revision, setRevision] = useState(0);
  const [loading, setLoading] = useState(false);
  useEffect(() => {
    const controller = new AbortController();
    let active = true;
    setLoading(true);
    setError("");
    void api<Snapshot>("/resilience", { signal: controller.signal })
      .then((data) => {
        if (active) setSnapshot(data);
      })
      .catch((e: Error) => {
        if (active) {
          setError(e.message);
          setSnapshot(null);
        }
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
      controller.abort();
    };
  }, [config.version, revision]);
  return (
    <InsightPanel
      title="Destination circuit breakers"
      description="Observations from the process that answered this request. Each replica has independent circuit state. Closed means admission is allowed; it is not a provider health check."
      action="Refresh status"
      loading={loading}
      onRefresh={() => setRevision((n) => n + 1)}
    >
      {error && (
        <p className="insight-error" role="alert">
          Circuit status unavailable: {error}
        </p>
      )}
      {snapshot && (
        <p className="insight-meta">
          Opens after {snapshot.failure_threshold} consecutive failures ·
          cooldown {snapshot.open_duration_ms / 1000}s · observed{" "}
          {new Date(snapshot.observed_at).toLocaleString()} · process{" "}
          <code>{snapshot.process_instance_id}</code>
        </p>
      )}
      {!loading && !error && snapshot && !snapshot.items.length && (
        <p className="list-empty">
          No destinations observed in this process since the last configuration
          change.
        </p>
      )}
      <div className="insight-list">
        {snapshot?.items.map((item) => (
          <div className="insight-row" key={item.destination_id}>
            <div>
              <h3>
                {item.provider_id} / {item.model_id}
              </h3>
              <small>
                {item.state.replaceAll("_", " ")} · {item.failure_count}{" "}
                consecutive failures
                {item.probe_in_flight ? " · Probe in flight" : ""}
              </small>
              {item.next_probe_at && (
                <small>
                  Next probe eligible:{" "}
                  {new Date(item.next_probe_at).toLocaleString()}
                </small>
              )}
            </div>
          </div>
        ))}
      </div>
    </InsightPanel>
  );
}

export function ResiliencePanel({ config }: { config: Config }) {
  if (activeResilienceDefinitions(configParameterCatalog(config)))
    return <ActiveResiliencePanel config={config} />;
  if (
    config.features.active_health_checks ||
    config.features.health_based_routing ||
    config.features.shared_circuit_breaker
  )
    return (
      <InsightPanel
        title="Resilience status"
        description="Active resilience metadata is unavailable; reload with a compatible console."
        loading={false}
        action="Reload console"
        onRefresh={() => window.location.reload()}
      >
        <p role="alert">
          No shared or active health state is inferred from a legacy snapshot.
        </p>
      </InsightPanel>
    );
  return <LegacyResiliencePanel config={config} />;
}
