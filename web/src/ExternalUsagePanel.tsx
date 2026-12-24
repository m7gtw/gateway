import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import { isoDay } from "./QuotaBillingConnectors";

// External usage connectors: usage that may have bypassed the
// gateway, reported after the fact; never enforcement.

type UsageRun = {
  id: string;
  period_start: string;
  period_end: string;
  records: number;
  new_records: number;
  corrected_records: number;
  withdrawn_records: number;
  created_at: string;
};
type UsageConnector = {
  id: string;
  source: string;
  account_id: string;
  provider_id?: string;
  finalization_hours: number;
  admin_key_env: string;
  credential_configured: boolean;
  runs: UsageRun[];
};
type UsageDay = {
  day: string;
  connector_id: string;
  tool: string;
  model: string;
  actors: number;
  requests: number;
  sessions: number;
  input_tokens: number;
  output_tokens: number;
  provider_estimated_usd: string | null;
  state: string;
  possible_overlap: boolean;
};

export function ExternalUsagePanel({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const [items, setItems] = useState<UsageConnector[]>([]);
  const [deferred, setDeferred] = useState<string[]>([]);
  const [days, setDays] = useState<UsageDay[]>([]);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [reload, setReload] = useState(0);
  const active = useRef<AbortController | null>(null);
  const today = new Date();
  const from = isoDay(new Date(today.getTime() - 30 * 86400000));
  const to = isoDay(new Date(today.getTime() + 86400000));
  const enabled =
    !!config.features.external_usage_connectors && can(config, "quotas:read");
  const manage =
    enabled && config.admin_role === "admin" && can(config, "quotas:manage");
  useEffect(() => {
    active.current?.abort();
    const c = new AbortController();
    active.current = c;
    if (!enabled) return () => c.abort();
    setBusy(true);
    setError("");
    void Promise.all([
      api<{
        usage_connectors: UsageConnector[];
        deferred_sources: string[];
      }>("/external-usage/connectors", { signal: c.signal }),
      api<{ days: UsageDay[] }>(`/external-usage?from=${from}&to=${to}`, {
        signal: c.signal,
      }),
    ])
      .then(([l, r]) => {
        if (c.signal.aborted) return;
        setItems(l.usage_connectors ?? []);
        setDeferred(l.deferred_sources ?? []);
        setDays(r.days ?? []);
      })
      .catch((e) => {
        if (!c.signal.aborted) setError((e as Error).message);
      })
      .finally(() => {
        if (!c.signal.aborted) setBusy(false);
      });
    return () => c.abort();
  }, [enabled, reload]);
  if (!enabled) return null;
  async function sync(id: string) {
    const c = active.current!;
    setBusy(true);
    setError("");
    try {
      await api(
        `/external-usage/connectors/${encodeURIComponent(id)}/sync`,
        {
          method: "POST",
          signal: c.signal,
          body: JSON.stringify({ from, to }),
        },
        csrf,
      );
      if (!c.signal.aborted) setReload((n) => n + 1);
    } catch (e) {
      if (!c.signal.aborted) setError((e as Error).message);
    } finally {
      if (!c.signal.aborted) setBusy(false);
    }
  }
  return (
    <details className="feature-group">
      <summary>External usage</summary>
      <section className="panel" aria-label="External usage">
        <h2 aria-label="External usage">
          External usage
          <Help>
            Usage reported by the provider after the fact, including traffic
            that did not pass through this gateway. Reporting only: it never
            admits or refuses a request. Days with gateway traffic to the same
            provider are marked possible overlap and never added together.
          </Help>
        </h2>

        {items.map((c) => (
          <div key={c.id}>
            <h3>
              {c.id} · {c.source} · account {c.account_id}
              {c.provider_id && ` · provider ${c.provider_id}`}
            </h3>
            <p>
              Credential {c.admin_key_env}:{" "}
              {c.credential_configured ? "set" : "not set"} · final after{" "}
              {c.finalization_hours} h
              {c.runs[0] &&
                ` · last run ${c.runs[0].records} records (${c.runs[0].new_records} new, ${c.runs[0].corrected_records} corrected, ${c.runs[0].withdrawn_records} withdrawn)`}
            </p>
            {manage && (
              <button
                className="identity-button"
                disabled={busy || !c.credential_configured}
                onClick={() => void sync(c.id)}
              >
                Sync {c.id} (last 30 days)
              </button>
            )}
          </div>
        ))}
        {deferred.length > 0 && (
          <p>Not yet available: {deferred.join(", ")}.</p>
        )}
        {days.length === 0 ? (
          <p>No external usage in the last 30 days.</p>
        ) : (
          <div className="table-scroll">
            <table aria-label="External usage by day">
              <thead>
                <tr>
                  <th>Day</th>
                  <th>Tool</th>
                  <th>Model</th>
                  <th>Requests / sessions</th>
                  <th>Tokens in/out</th>
                  <th>Provider estimate</th>
                  <th>State</th>
                </tr>
              </thead>
              <tbody>
                {days.map((d) => (
                  <tr key={`${d.day}/${d.connector_id}/${d.tool}/${d.model}`}>
                    <td>{d.day.slice(0, 10)}</td>
                    <td>{d.tool}</td>
                    <td>{d.model}</td>
                    <td>
                      {d.requests} / {d.sessions}
                    </td>
                    <td>
                      {d.input_tokens} / {d.output_tokens}
                    </td>
                    <td>{d.provider_estimated_usd ?? "—"}</td>
                    <td>
                      {d.state}
                      {d.possible_overlap ? " · possible overlap" : ""}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {error && (
          <p role="alert" className="insight-error">
            External usage unavailable: {error}
          </p>
        )}
      </section>
    </details>
  );
}
