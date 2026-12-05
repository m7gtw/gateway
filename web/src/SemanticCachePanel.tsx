import { useEffect, useState } from "react";
import { api, can, number, type Config } from "./api";
import { InsightPanel } from "./InsightPanel";

type SemanticCacheSnapshot = {
  backend: "postgres" | "redis" | "memory";
  // false on redis: no inventory, so counts are -1. Absent before.
  entries_known?: boolean;
  purged?: number;
  // "failed": the backend the flag does not select was not purged.
  inactive_purge?: "failed";
  policies: {
    alias: string;
    enabled: boolean;
    ttl_ms: number;
    mode: "exact" | "semantic";
    embedding_model?: string;
    threshold?: number;
    scope: "key" | "team";
    entries: number;
  }[];
};

export function SemanticCachePanel({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [snapshot, setSnapshot] = useState<SemanticCacheSnapshot | null>(null);
  const [revision, setRevision] = useState(0);
  const [loading, setLoading] = useState(false);
  const [purging, setPurging] = useState("");
  const [error, setError] = useState("");
  useEffect(() => {
    const controller = new AbortController();
    let active = true;
    setLoading(true);
    setError("");
    void api<SemanticCacheSnapshot>("/semantic-cache", {
      signal: controller.signal,
    })
      .then((data) => {
        if (active) setSnapshot({ ...data, policies: data.policies ?? [] });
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
  async function purge(alias: string) {
    setPurging(alias);
    setError("");
    try {
      const data = await api<SemanticCacheSnapshot>(
        `/semantic-cache?model=${encodeURIComponent(alias)}`,
        { method: "DELETE" },
        csrf,
      );
      setSnapshot({ ...data, policies: data.policies ?? [] });
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setPurging("");
    }
  }
  return (
    <InsightPanel
      title="Chat answer cache"
      description="Per-alias chat cache, exact or by meaning of the last user message. Entries are sealed and scoped to a key or team; questions and answers are never shown here."
      action="Refresh chat cache status"
      loading={loading || Boolean(purging)}
      onRefresh={() => setRevision((n) => n + 1)}
    >
      {error && (
        <p role="alert" className="insight-error">
          Chat cache status unavailable: {error}
        </p>
      )}
      {snapshot && (
        <>
          <p className="insight-meta">
            {snapshot.backend === "postgres"
              ? "PostgreSQL · shared by every replica"
              : snapshot.backend === "redis"
                ? "Redis cache backend · shared by every replica on this namespace · entry counts unknown"
                : "Memory · this process only"}
            {snapshot.purged !== undefined &&
              (snapshot.purged < 0
                ? " · purged: old entries are no longer read and expire with their TTL"
                : ` · ${number(snapshot.purged)} entries purged`)}
          </p>
          {snapshot.inactive_purge === "failed" && (
            <p role="alert" className="insight-error">
              The other chat cache backend could not be purged. Its answers
              expire with their TTL; keep distributed_semantic_cache as it is
              until then.
            </p>
          )}
          {!snapshot.policies.length && (
            <p className="list-empty">
              No active alias has a chat cache policy. Configure one in the
              model editor.
            </p>
          )}
          <div className="insight-list">
            {snapshot.policies.map((policy) => (
              <div className="insight-row" key={policy.alias}>
                <div>
                  <h3>{policy.alias}</h3>
                  <small>
                    {policy.enabled ? "Enabled" : "Disabled"} ·{" "}
                    {policy.mode === "semantic"
                      ? `by meaning with ${policy.embedding_model} ≥ ${policy.threshold}`
                      : "exact question only"}{" "}
                    · {policy.scope} scope · TTL {policy.ttl_ms / 1000}s
                    {policy.entries >= 0 &&
                      ` · ${number(policy.entries)} live entries`}
                  </small>
                </div>
                {can(config, "providers:manage") && (
                  <button
                    className="identity-button"
                    aria-label={`Purge chat cache of ${policy.alias}`}
                    onClick={() => purge(policy.alias)}
                    disabled={Boolean(purging)}
                  >
                    Purge
                  </button>
                )}
              </div>
            ))}
          </div>
        </>
      )}
    </InsightPanel>
  );
}
