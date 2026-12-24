import { Help } from "./Help";
import { useEffect, useState } from "react";
import { api } from "./api";
import "./providerNetwork.css";

type Member = {
  id: string;
  authenticated: boolean;
  scheme: string;
  ejected: boolean;
  consecutive_failures: number;
  successes: number;
  connection_failures: number;
  ejected_until?: string;
  last_failure_at?: string;
};
type Pool = {
  id: string;
  strategy: string;
  max_in_flight: number;
  max_connections_per_member: number;
  failure_threshold: number;
  cooldown_seconds: number;
  providers: string[];
  members: Member[];
};

/**
 * Named outbound proxy pools and the passive member health this
 * replica observed. Pools are defined in the YAML; providers select one in
 * their network policy.
 */
export function ProxyPoolsPanel({ refresh }: { refresh: string }) {
  const [pools, setPools] = useState<Pool[] | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    const abort = new AbortController();
    setError("");
    api<{ proxy_pools: Pool[] }>("/proxy-pools", { signal: abort.signal })
      .then((v) => {
        if (!abort.signal.aborted)
          setPools(
            Array.isArray(v?.proxy_pools) &&
              v.proxy_pools.every(
                (p) =>
                  typeof p?.id === "string" &&
                  typeof p.strategy === "string" &&
                  Array.isArray(p.providers) &&
                  Array.isArray(p.members) &&
                  p.members.every(
                    (m) =>
                      typeof m?.id === "string" &&
                      typeof m.ejected === "boolean",
                  ),
              )
              ? v.proxy_pools
              : null,
          );
      })
      .catch((cause: Error) => {
        if (!abort.signal.aborted) setError(cause.message);
      });
    return () => abort.abort();
  }, [refresh]);
  return (
    <section className="panel proxy-pools-panel" aria-label="Proxy pools">
      <div className="panel-head">
        <h3 aria-label="Proxy pools">
          Proxy pools
          <Help>
            Pools are defined in the YAML (proxy_pools); a provider requires one
            in its network policy. Health is passive and per replica:
            consecutive connection failures eject a member for the cooldown. A
            call is never sent directly when no member can connect.
          </Help>
        </h3>
      </div>

      {error && (
        <p className="error-banner" role="alert">
          {error}
        </p>
      )}
      {pools && !pools.length && <p>No proxy pool is configured.</p>}
      {pools?.map((p) => (
        <div key={p.id} className="table-scroll">
          <h4>
            {p.id} · {p.strategy.replace("_", " ")} · {p.max_in_flight} in
            flight ·{" "}
            {p.providers.length ? p.providers.join(", ") : "no provider"}
          </h4>
          <p className="feature-help">
            Ejects a member after {p.failure_threshold} consecutive connection
            failures for {p.cooldown_seconds} s ·{" "}
            {p.max_connections_per_member
              ? `${p.max_connections_per_member} connections per member`
              : "connections per member unlimited"}
          </p>
          <table className="data-table">
            <thead>
              <tr>
                <th>Member</th>
                <th>State</th>
                <th>Successes</th>
                <th>Connection failures</th>
              </tr>
            </thead>
            <tbody>
              {p.members.map((m) => (
                <tr key={m.id}>
                  <td>
                    <code>{m.id}</code>
                    <small>
                      {m.scheme}
                      {m.authenticated ? " · authenticated" : ""}
                    </small>
                  </td>
                  <td>
                    {m.ejected
                      ? `Ejected until ${m.ejected_until}`
                      : m.consecutive_failures
                        ? `${m.consecutive_failures} recent failures`
                        : "Healthy"}
                  </td>
                  <td>{m.successes}</td>
                  <td>{m.connection_failures}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ))}
    </section>
  );
}
