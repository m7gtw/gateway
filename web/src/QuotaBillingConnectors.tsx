import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { formatUSD } from "./format";
import { api, can, type Config } from "./api";

// Provider cost-report connectors and the daily reconciliation.

export type ConnectorRun = {
  id: string;
  state: "imported" | "no_change";
  period_start: string;
  period_end: string;
  final_through: string;
  new_lines: number;
  corrected_lines: number;
  withdrawn_lines: number;
  rows: number;
  pages: number;
  created_at: string;
};

export type BillingConnector = {
  id: string;
  source: string;
  provider_id: string;
  account_id: string;
  admin_key_env: string;
  credential_configured: boolean;
  finalization_hours: number;
  max_days: number;
  runs: ConnectorRun[];
};

export type ReconciliationDay = {
  day: string;
  state: string;
  provider_charged_usd: string | null;
  gateway_requests: number;
  gateway_estimated_usd: string;
  gateway_not_fully_valued: number;
  ledger_unknown_reservations: number;
  difference_usd?: string;
};

export type Reconciliation = {
  provider_id: string;
  days: ReconciliationDay[];
  coverage: Record<string, number>;
  estimate_basis: string;
  provider_basis: string;
};

export const reconciliationStateLabel: Record<string, string> = {
  not_imported: "Not imported",
  provisional: "Provisional (provider may revise)",
  incomplete: "Incomplete (unpriced or unknown gateway cost)",
  provider_only: "Provider only (traffic outside this gateway)",
  gateway_only: "Gateway only (no provider charge imported)",
  no_activity: "No activity",
  comparable: "Comparable",
};

export function isoDay(d: Date): string {
  return d.toISOString().slice(0, 10);
}

export function QuotaBillingConnectors({
  config,
  csrf,
  onSynced,
}: {
  config: Config;
  csrf: string;
  onSynced: () => void;
}) {
  const [items, setItems] = useState<BillingConnector[]>([]);
  const [recon, setRecon] = useState<Reconciliation | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [reload, setReload] = useState(0);
  const today = new Date();
  const [from, setFrom] = useState(
    isoDay(new Date(today.getTime() - 30 * 86400000)),
  );
  const [to, setTo] = useState(isoDay(new Date(today.getTime() + 86400000)));
  const [provider, setProvider] = useState("");
  const active = useRef<AbortController | null>(null);
  const enabled =
    !!config.features.billing_connectors &&
    !!config.features.quota_finance &&
    can(config, "quotas:read");
  const manage =
    enabled &&
    config.admin_role === "admin" &&
    can(config, "quotas:manage") &&
    !!config.features.quota_management;
  useEffect(() => {
    active.current?.abort();
    const c = new AbortController();
    active.current = c;
    if (!enabled) return () => c.abort();
    setBusy(true);
    setError("");
    void api<{ billing_connectors: BillingConnector[] }>(
      "/quota-finance/connectors",
      {
        signal: c.signal,
      },
    )
      .then(async (v) => {
        if (c.signal.aborted) return;
        setItems(v.billing_connectors ?? []);
        const p = provider || v.billing_connectors?.[0]?.provider_id || "";
        if (!provider && p) setProvider(p);
        if (p) {
          const r = await api<Reconciliation>(
            `/quota-finance/reconciliation?provider_id=${encodeURIComponent(p)}&from=${from}&to=${to}`,
            { signal: c.signal },
          );
          if (!c.signal.aborted) setRecon(r);
        }
      })
      .catch((e) => {
        if (!c.signal.aborted) setError((e as Error).message);
      })
      .finally(() => {
        if (!c.signal.aborted) setBusy(false);
      });
    return () => c.abort();
  }, [enabled, reload, provider, from, to]);
  if (!enabled) return null;
  async function sync(id: string) {
    const c = active.current!;
    setBusy(true);
    setError("");
    try {
      const v = await api<{ version: number }>(
        "/quota-finance/report?limit=1",
        { signal: c.signal },
      );
      await api(
        `/quota-finance/connectors/${encodeURIComponent(id)}/sync`,
        {
          method: "POST",
          signal: c.signal,
          body: JSON.stringify({ version: v.version, from, to }),
        },
        csrf,
      );
      if (!c.signal.aborted) {
        setReload((n) => n + 1);
        onSynced();
      }
    } catch (e) {
      if (!c.signal.aborted) setError((e as Error).message);
    } finally {
      if (!c.signal.aborted) setBusy(false);
    }
  }
  return (
    <details className="feature-group">
      <summary>Provider cost connectors</summary>
      <section className="panel" aria-label="Provider cost connectors">
        <h2 aria-label="Provider cost connectors">
          Provider cost connectors
          <Help>
            Reads the provider's organization cost report with an administrative
            credential from the environment. A repeated sync imports only what
            changed; revisions become adjustments. Provider charges and gateway
            estimates stay separate.
          </Help>
        </h2>

        <div className="finance-connector-period">
          <label>
            From (UTC)
            <input
              type="date"
              value={from}
              onChange={(e) => setFrom(e.target.value)}
            />
          </label>
          <label>
            To (UTC, exclusive)
            <input
              type="date"
              value={to}
              onChange={(e) => setTo(e.target.value)}
            />
          </label>
        </div>
        {items.length === 0 && <p>No connector is configured in YAML.</p>}
        {items.map((c) => (
          <div key={c.id} className="finance-connector">
            <h3>
              {c.id} · {c.source} · provider {c.provider_id} · account{" "}
              {c.account_id}
            </h3>
            <p>
              Credential {c.admin_key_env}:{" "}
              {c.credential_configured ? "set" : "not set"} · final after{" "}
              {c.finalization_hours} h · up to {c.max_days} days per sync
            </p>
            {manage && (
              <button
                className="identity-button"
                disabled={busy || !c.credential_configured}
                onClick={() => void sync(c.id)}
              >
                Sync {c.id}
              </button>
            )}
            {c.runs.length > 0 && (
              // A table is as wide as a desk screen at least (style.css): it
              // scrolls inside this box, never the page.
              <div className="table-scroll">
                <table aria-label={`Runs of ${c.id}`}>
                  <thead>
                    <tr>
                      <th>When</th>
                      <th>Period</th>
                      <th>Result</th>
                      <th>New / corrected / withdrawn</th>
                    </tr>
                  </thead>
                  <tbody>
                    {c.runs.map((r) => (
                      <tr key={r.id}>
                        <td>{new Date(r.created_at).toLocaleString()}</td>
                        <td>
                          {r.period_start.slice(0, 10)} –{" "}
                          {r.period_end.slice(0, 10)}
                        </td>
                        <td>
                          {r.state === "imported" ? "Imported" : "No change"}
                        </td>
                        <td>
                          {r.new_lines} / {r.corrected_lines} /{" "}
                          {r.withdrawn_lines}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        ))}
        {recon && (
          <>
            <h3>Daily reconciliation · {recon.provider_id}</h3>
            <div
              className="usage-tag-facts"
              aria-label="Reconciliation coverage"
            >
              {Object.entries(recon.coverage).map(([k, n]) => (
                <span key={k}>
                  {reconciliationStateLabel[k] ?? k}: {n}
                </span>
              ))}
            </div>
            <p>
              Provider: {recon.provider_basis}. Gateway: {recon.estimate_basis}.
              A difference is shown only on comparable days.
            </p>
            <div className="table-scroll">
              <table aria-label="Daily reconciliation">
                <thead>
                  <tr>
                    <th>Day</th>
                    <th>State</th>
                    <th>Provider charged</th>
                    <th>Gateway estimate</th>
                    <th>Requests</th>
                    <th>Difference</th>
                  </tr>
                </thead>
                <tbody>
                  {recon.days.map((d) => (
                    <tr key={d.day}>
                      <td>{d.day.slice(0, 10)}</td>
                      <td>{reconciliationStateLabel[d.state] ?? d.state}</td>
                      <td>
                        {d.provider_charged_usd === undefined ||
                        d.provider_charged_usd === null
                          ? "—"
                          : formatUSD(d.provider_charged_usd)}
                      </td>
                      <td>{formatUSD(d.gateway_estimated_usd)}</td>
                      <td>{d.gateway_requests}</td>
                      <td>{d.difference_usd ?? "—"}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </>
        )}
        {error && (
          <p role="alert" className="insight-error">
            Connector unavailable: {error}
          </p>
        )}
      </section>
    </details>
  );
}
