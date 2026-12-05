import { useEffect, useState } from "react";
import { api, can, number, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";

type CacheSnapshot = {
  scope: "process" | "shared";
  backend?: string;
  usage_known?: boolean;
  available?: boolean;
  capacity_strategy?: string;
  process_instance_id: string;
  observed_at: string;
  entries: number;
  accounted_bytes: number;
  max_bytes: number;
  max_entries: number;
  max_response_bytes: number;
  counters: {
    hits: number;
    misses: number;
    stores: number;
    evictions: number;
    expired: number;
    purges: number;
    resets: number;
  };
  policies: { alias: string; enabled: boolean; ttl_ms: number }[];
};
// Health check: each step with its latency.
type CachePing = {
  status: "healthy" | "unhealthy";
  backend: string;
  checks: { name: string; ok: boolean; latency_ms: number }[];
  checked_at: string;
};
const stepLabels: Record<string, string> = {
  in_process: "In-process cache",
  ping: "Ping",
  generation: "Purge generation",
  write: "Write probe key",
  read: "Read it back",
  compare_and_swap: "Compare-and-swap",
  semantic_store: "Chat answer cache database",
};

export function CacheStatusPanel({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [snapshot, setSnapshot] = useState<CacheSnapshot | null>(null);
  const [revision, setRevision] = useState(0);
  const [loading, setLoading] = useState(false);
  const [purging, setPurging] = useState(false);
  const [confirmPurge, setConfirmPurge] = useState(false);
  const [error, setError] = useState("");
  const [health, setHealth] = useState<CachePing | null>(null);
  const [pinging, setPinging] = useState(false);
  async function ping() {
    setPinging(true);
    setHealth(null);
    try {
      setHealth(await api<CachePing>("/cache/ping", { method: "POST" }, csrf));
    } catch (e) {
      // 503 carries the same report; api() raises it as an error.
      const body = (e as { body?: CachePing }).body;
      setHealth(
        body?.checks
          ? body
          : {
              status: "unhealthy",
              backend: "?",
              checks: [],
              checked_at: new Date().toISOString(),
            },
      );
      if (!body?.checks) setError((e as Error).message);
    } finally {
      setPinging(false);
    }
  }
  useEffect(() => {
    const controller = new AbortController();
    let active = true;
    setLoading(true);
    setError("");
    void api<CacheSnapshot>("/cache", { signal: controller.signal })
      .then((data) => {
        if (active) setSnapshot(data);
      })
      .catch((e: Error) => {
        if (active) {
          setSnapshot(null);
          setError(e.message);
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
  async function purge() {
    setPurging(true);
    setError("");
    try {
      setSnapshot(
        await api<CacheSnapshot>("/cache", { method: "DELETE" }, csrf),
      );
      setConfirmPurge(false);
    } catch (e) {
      setSnapshot(null);
      setConfirmPurge(false);
      setError((e as Error).message);
    } finally {
      setPurging(false);
    }
  }
  return (
    <InsightPanel
      title="Exact response cache"
      description="Opt-in embeddings/moderations cache isolated by key and team. Memory is per process; remote backends share encrypted entries and purge generations. Counters are local observations. No response content or identity digests are exposed here."
      action="Refresh cache status"
      loading={loading || purging}
      onRefresh={() => setRevision((n) => n + 1)}
    >
      {error && (
        <p role="alert" className="insight-error">
          Cache status unavailable: {error}
        </p>
      )}
      {snapshot && (
        <>
          <p className="insight-meta">
            {snapshot.scope === "shared"
              ? "Shared occupancy unknown"
              : `${number(snapshot.entries)}/${number(snapshot.max_entries)} entries`}{" "}
            ·{" "}
            {snapshot.scope === "shared"
              ? `${number(snapshot.max_entries)} bounded slots`
              : `${number(snapshot.accounted_bytes)} bytes accounted`}{" "}
            / {number(snapshot.max_bytes)} byte limit · process{" "}
            <code>{snapshot.process_instance_id}</code>
          </p>
          <p className="insight-meta">
            {snapshot.backend || "memory"} ·{" "}
            {snapshot.available === false
              ? "Unavailable; requests bypass cache"
              : "Available"}{" "}
            · local counters: {number(snapshot.counters.hits)} hits ·{" "}
            {number(snapshot.counters.misses)} misses ·{" "}
            {number(snapshot.counters.evictions)} evictions ·{" "}
            {number(snapshot.counters.expired)} expired. Hits are requests, not
            new provider calls or financial savings.
          </p>
          {!snapshot.policies.length && (
            <p className="list-empty">
              No active alias has an exact cache policy. Configure a
              single-target embeddings or moderations alias to opt in.
            </p>
          )}
          <div className="insight-list">
            {snapshot.policies.map((policy) => (
              <div className="insight-row" key={policy.alias}>
                <div>
                  <h3>{policy.alias}</h3>
                  <small>
                    {policy.enabled ? "Enabled" : "Disabled"} · TTL{" "}
                    {policy.ttl_ms / 1000}s · explicit client opt-in required
                  </small>
                </div>
              </div>
            ))}
          </div>
        </>
      )}
      <div className="insight-meta" aria-label="Cache health check">
        <button
          className="identity-button"
          onClick={() => void ping()}
          disabled={pinging}
        >
          {pinging ? "Checking…" : "Ping cache"}
        </button>
        {health && (
          <>
            <p role="status">
              {health.status === "healthy" ? "Healthy" : "Unhealthy"} ·{" "}
              {health.backend}
            </p>
            <ul className="cache-ping-steps">
              {health.checks.map((step) => (
                <li key={step.name} className={step.ok ? "good" : "bad"}>
                  {step.ok ? "✓" : "✗"} {stepLabels[step.name] || step.name} ·{" "}
                  {step.latency_ms} ms
                </li>
              ))}
            </ul>
          </>
        )}
      </div>
      {can(config, "providers:manage") && (
        <div className="insight-meta">
          {confirmPurge ? (
            <>
              <p>
                Invalidate{" "}
                {snapshot?.scope === "shared"
                  ? "the shared backend generation across replicas"
                  : "entries in this process"}
                ? This does not cancel requests already served.
              </p>
              <button
                className="identity-button"
                onClick={purge}
                disabled={purging}
              >
                Confirm cache purge
              </button>{" "}
              <button
                className="identity-button"
                onClick={() => setConfirmPurge(false)}
                disabled={purging}
              >
                Cancel purge
              </button>
            </>
          ) : (
            <button
              className="identity-button"
              onClick={() => setConfirmPurge(true)}
              disabled={loading || purging}
            >
              Purge cache
            </button>
          )}
        </div>
      )}
    </InsightPanel>
  );
}
