import { Help } from "./Help";
import { useEffect, useState } from "react";
import { api } from "./api";
import { formatUSD } from "./format";
import { Identifier } from "./Identifier";
import {
  customerSpendRows,
  perRequestTiles,
  pricingCoverageRows,
  traceHref,
  type CustomerSpendRow,
  type PricingCoverageRow,
  type QueryAnswer,
  type ValuationPerRequest,
  type ValuationTopRequest,
} from "./costInsights";

export type { ValuationPerRequest, ValuationTopRequest };

// The cost of one request and the most expensive requests of the Cost view
// (cost_request_insights), and the spend by customer
// organization (customer_portal). Amounts stay exact decimal strings;
// unknown costs are counted apart, never as zero.

function tokens(row: ValuationTopRequest): string {
  if (row.input_tokens === null && row.output_tokens === null) return "—";
  return `${row.input_tokens ?? "?"} in · ${row.output_tokens ?? "?"} out`;
}

export function CostPerRequest({
  perRequest,
  mostExpensive,
  traces,
}: {
  perRequest: ValuationPerRequest;
  mostExpensive: ValuationTopRequest[];
  traces: boolean;
}) {
  return (
    <section className="cost-per-request" aria-label="Cost per request">
      <div className="analysis-section-head">
        <h3>Cost per request</h3>
        <span className="muted">
          {perRequest.priced} {perRequest.priced === 1 ? "request" : "requests"}{" "}
          with a known cost
          {perRequest.unpriced
            ? ` · ${perRequest.unpriced} without one, left out`
            : ""}
        </span>
      </div>
      <div className="analysis-status-grid">
        {perRequestTiles(perRequest).map((t) => (
          <div key={t.key}>
            <span>{t.label}</span>
            <strong>{t.value === null ? "—" : formatUSD(t.value)}</strong>
          </div>
        ))}
      </div>
      <h3 className="valuation-events-title">Most expensive requests</h3>
      {mostExpensive.length ? (
        <div className="table-scroll">
          <table className="data-table cost-top-requests">
            <thead>
              <tr>
                <th>Request</th>
                <th>Model</th>
                <th>Team / key</th>
                <th>Tokens</th>
                <th>Cost</th>
              </tr>
            </thead>
            <tbody>
              {mostExpensive.map((row) => (
                <tr key={row.request_id + row.at}>
                  <td>
                    <a
                      href={traceHref(row, traces)}
                      aria-label={`Open the trace of ${row.request_id}`}
                    >
                      <Identifier
                        value={row.request_id}
                        max={24}
                        copy={false}
                      />
                    </a>
                    <div className="muted">
                      {new Date(row.at).toLocaleString()}
                      {row.origin !== "app" ? ` · ${row.origin}` : ""}
                    </div>
                  </td>
                  <td>
                    {row.model}
                    <div className="muted">{row.provider}</div>
                  </td>
                  <td>
                    {row.team || "—"}
                    <div className="muted">{row.key_id}</div>
                  </td>
                  <td>{tokens(row)}</td>
                  <td>
                    <strong>{formatUSD(row.amount_usd)}</strong>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <p>No request with a known cost in this selection.</p>
      )}
    </section>
  );
}

// CustomerSpend reads the spend of each customer organization through the
// usage query, with the Cost view's range and team.
export function CustomerSpend({
  query,
  perRequest,
}: {
  query: URLSearchParams;
  perRequest: boolean;
}) {
  const [rows, setRows] = useState<CustomerSpendRow[] | null>(null);
  const [error, setError] = useState("");
  const key = query.toString();
  useEffect(() => {
    const q = new URLSearchParams(query);
    q.set("group_by", "customer_org");
    // Requests that named no customer stay out of the top groups.
    q.set("non_empty", "customer_org");
    q.set(
      "metrics",
      perRequest ? "cost_usd,requests,p95_cost_usd" : "cost_usd,requests",
    );
    q.set("order_by", "cost_usd");
    q.set("order", "desc");
    q.set("limit", "20");
    const abort = new AbortController();
    setError("");
    setRows(null);
    void api<QueryAnswer>(`/analytics/query?${q}`, { signal: abort.signal })
      .then((a) => !abort.signal.aborted && setRows(customerSpendRows(a)))
      .catch((e: Error) => !abort.signal.aborted && setError(e.message));
    return () => abort.abort();
  }, [key, perRequest]);
  return (
    <section className="cost-customers" aria-label="Spend by customer">
      <div className="analysis-section-head">
        <h3 aria-label="Spend by customer organization">
          Spend by customer organization
          <Help>Requests that named a customer through a trusted key</Help>
        </h3>
      </div>
      {error ? (
        <p role="alert">{error}</p>
      ) : !rows ? (
        <p role="status">Loading customers…</p>
      ) : rows.length ? (
        <div className="analysis-status-grid">
          {rows.map((r) => (
            <div key={r.customer}>
              <strong>{r.customer}</strong>
              <b>{formatUSD(r.cost)}</b>
              <span>
                {r.requests} {r.requests === 1 ? "request" : "requests"}
                {r.p95 !== null ? ` · p95 ${formatUSD(r.p95)}` : ""}
              </span>
            </div>
          ))}
        </div>
      ) : (
        <p>No request in this selection named a customer.</p>
      )}
    </section>
  );
}

// PricingCoverage is how many answered calls of the selection had a cost
// that could be computed (pricing_coverage): /analytics/query by
// pricing_status, the same figure the gateway_pricing_coverage_total
// series counts as calls happen.
export function PricingCoverage({ query }: { query: URLSearchParams }) {
  const [rows, setRows] = useState<PricingCoverageRow[] | null>(null);
  const [error, setError] = useState("");
  const key = query.toString();
  useEffect(() => {
    const q = new URLSearchParams(query);
    q.set("group_by", "pricing_status");
    // Calls that were not answered have nothing to price.
    q.set("non_empty", "pricing_status");
    q.set("metrics", "calls");
    const abort = new AbortController();
    setError("");
    setRows(null);
    void api<QueryAnswer>(`/analytics/query?${q}`, { signal: abort.signal })
      .then((a) => !abort.signal.aborted && setRows(pricingCoverageRows(a)))
      .catch((e: Error) => !abort.signal.aborted && setError(e.message));
    return () => abort.abort();
  }, [key]);
  return (
    <section className="cost-customers" aria-label="Pricing coverage">
      <div className="analysis-section-head">
        <h3 aria-label="Pricing coverage">
          Pricing coverage
          <Help>
            Answered model calls by whether their cost could be computed; the
            estimate above counts the complete ones
          </Help>
        </h3>
      </div>
      {error ? (
        <p role="alert">{error}</p>
      ) : !rows ? (
        <p role="status">Loading coverage…</p>
      ) : (
        <div className="analysis-status-grid">
          {rows.map((r) => (
            <div key={r.status} data-status={r.status}>
              <strong>{r.label}</strong>
              <b>
                {r.calls} {r.calls === 1 ? "call" : "calls"}
              </b>
              <span>
                {r.share === null
                  ? r.help
                  : `${(Math.round(r.share * 1000) / 10).toFixed(1)}% · ${r.help}`}
              </span>
            </div>
          ))}
        </div>
      )}
    </section>
  );
}
