import { useEffect, useState } from "react";
import { api } from "./api";

// Cost optimization: what the gateway cache, provider prompt
// caching and the auto-router saved across every key the reader may see.

type Bucket = {
  requests: number;
  tokens: number;
  saved_usd: number;
  unpriced_rows: number;
};
type Savings = {
  key_id: string;
  total_saved_usd: number;
  gateway_cache: Bucket;
  prompt_caching: Bucket;
  auto_router: Bucket;
  days?: {
    day: string;
    gateway_cache: Bucket;
    prompt_caching: Bucket;
    auto_router: Bucket;
  }[];
  note?: string;
};

// truncated: a storage bound of the server cut aggregated rows (the key
// ranking, or, with extreme cardinality, the daily totals), so a partial
// report is never presented as complete.
type Report = { total: Savings; keys: Savings[]; truncated?: boolean };

const usd = (v: number) =>
  v >= 0.01 || v === 0 ? `$${v.toFixed(2)}` : `$${v.toPrecision(2)}`;

export function SavingsPanel({
  from,
  to,
  team,
}: {
  from: string;
  to: string;
  team?: string;
}) {
  const [data, setData] = useState<Report | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    const q = new URLSearchParams({ from, to });
    if (team) q.set("team", team);
    let active = true;
    api<Report>(`/savings?${q}`)
      .then((d) => active && (setData(d), setError("")))
      .catch((e: Error) => active && setError(e.message));
    return () => {
      active = false;
    };
  }, [from, to, team]);
  if (error)
    return (
      <p className="insight-error" role="alert">
        Savings unavailable: {error}
      </p>
    );
  if (!data) return <p className="muted">Loading savings…</p>;
  const t = data.total;
  const drivers: [string, Bucket][] = [
    ["Gateway cache", t.gateway_cache],
    ["Provider prompt caching", t.prompt_caching],
    ["Auto-router", t.auto_router],
  ];
  return (
    <section className="panel insight-panel" aria-label="Cost optimization">
      <header className="insight-heading">
        <h2>Cost optimization</h2>
        <strong aria-label="Total saved">{usd(t.total_saved_usd)} saved</strong>
      </header>
      <p className="insight-description">{t.note}</p>
      <div className="compliance-summary" aria-label="Savings by driver">
        {drivers.map(([name, b]) => (
          <div key={name}>
            <span>{name}</span>
            <strong>{usd(b.saved_usd)}</strong>
            <small>
              {b.requests} requests · {b.tokens} tokens
              {b.unpriced_rows ? ` · ${b.unpriced_rows} without a price` : ""}
            </small>
          </div>
        ))}
      </div>
      {!!data.keys.length && (
        <div className="compliance-table-wrap">
          <table className="compliance-table" aria-label="Keys that saved most">
            <thead>
              <tr>
                <th>Key</th>
                <th>Saved</th>
                <th>Cache</th>
                <th>Router</th>
              </tr>
            </thead>
            <tbody>
              {data.keys.map((k) => (
                <tr key={k.key_id}>
                  <td>
                    <code>{k.key_id}</code>
                  </td>
                  <td>{usd(k.total_saved_usd)}</td>
                  <td>
                    {usd(
                      k.gateway_cache.saved_usd + k.prompt_caching.saved_usd,
                    )}
                  </td>
                  <td>{usd(k.auto_router.saved_usd)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {!data.keys.length && (
        <p className="list-empty">
          No cached answer, prompt-cache read or auto-routed request in this
          period.
        </p>
      )}
      {data.truncated && (
        <p className="insight-meta" role="note">
          Showing the top keys only: a storage bound cut some aggregated rows,
          so these figures may be a lower bound.
        </p>
      )}
    </section>
  );
}
