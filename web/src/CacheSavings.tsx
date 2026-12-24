import { Help } from "./Help";
import { useEffect, useState } from "react";
import { api, number } from "./api";
import { type AnalyticsFilters } from "./analyticsQuery";
import { formatUSD } from "./format";
import {
  cacheSavingsQuery,
  readCacheSavings,
  savedTime,
  savingsGroupingLabels,
  type SavingsGrouping,
  type SavingsRow,
} from "./cacheSavings";

// What the chat answer cache saved (cache_hit_savings), by alias, team
// or key: the recorded cost, tokens and latency of the calls whose stored
// answers the hits replayed. Savings are shown apart from spend.
export function CacheSavings({
  filters,
  from,
  to,
}: {
  filters: AnalyticsFilters;
  from: string;
  to: string;
}) {
  const [grouping, setGrouping] = useState<SavingsGrouping>("model");
  const [rows, setRows] = useState<SavingsRow[] | null>(null);
  const [error, setError] = useState("");
  const query = cacheSavingsQuery(filters, { from, to }, grouping);
  useEffect(() => {
    const controller = new AbortController();
    setRows(null);
    setError("");
    api<unknown>("/analytics/query?" + query, { signal: controller.signal })
      .then((value) => {
        if (!controller.signal.aborted)
          setRows(readCacheSavings(value, grouping));
      })
      .catch((cause) => {
        if (controller.signal.aborted) return;
        setError(
          (cause as { status?: number }).status === 403
            ? "Cache savings are not available for your teams."
            : "Cache savings unavailable. Try again.",
        );
      });
    return () => controller.abort();
  }, [query, grouping]);
  const label = savingsGroupingLabels[grouping];
  return (
    <section className="panel analysis-breakdown" aria-label="Cache savings">
      <div className="analysis-section-head">
        <div>
          <div className="eyebrow">CHAT ANSWER CACHE</div>
          <h2 aria-label="What did cache hits save?">
            What did cache hits save?
            <Help>
              The cost, tokens and time of the provider calls these hits
              replaced, as recorded when each call ran. Not an estimate, and not
              spend. A hit whose stored answer has no record counts as unknown,
              never as zero.
            </Help>
          </h2>
        </div>
        <label className="analysis-inline-label">
          Savings grouping
          <select
            aria-label="Savings grouping"
            value={grouping}
            onChange={(e) => setGrouping(e.target.value as SavingsGrouping)}
          >
            {(Object.keys(savingsGroupingLabels) as SavingsGrouping[]).map(
              (g) => (
                <option key={g} value={g}>
                  {savingsGroupingLabels[g]}
                </option>
              ),
            )}
          </select>
        </label>
      </div>

      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {!rows && !error && <p role="status">Loading cache savings…</p>}
      {rows && (
        <div className="table-scroll">
          <table className="data-table analysis-table">
            <thead>
              <tr>
                <th>{label}</th>
                <th>Hits</th>
                <th>Saved cost</th>
                <th>Saved tokens</th>
                <th>Saved time</th>
              </tr>
            </thead>
            <tbody>
              {rows.length === 0 && (
                <tr>
                  <td colSpan={5}>No cache hit in this selection.</td>
                </tr>
              )}
              {rows.map((row) => (
                <tr key={row.group}>
                  <td>
                    <code>{row.group || "—"}</code>
                  </td>
                  <td>{number(row.hits)}</td>
                  <td>
                    <strong>{formatUSD(row.cost)}</strong>
                    {row.cost !== null && row.costHits < row.hits && (
                      <div className="muted">
                        {number(row.hits - row.costHits)} unknown
                      </div>
                    )}
                  </td>
                  <td>
                    {row.tokens === null ? "Unknown" : number(row.tokens)}
                  </td>
                  <td>
                    {row.latencyMs === null
                      ? "Unknown"
                      : savedTime(row.latencyMs)}
                    {row.latencyMs !== null && row.latencyHits < row.hits && (
                      <div className="muted">
                        {number(row.hits - row.latencyHits)} unknown
                      </div>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
