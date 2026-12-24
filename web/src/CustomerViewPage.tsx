import { PageTitle } from "./PageTitle";
import type { BudgetChargeSummary } from "./BudgetChargeConsistency";
import { useEffect, useState } from "react";
import { spendLabel, type CustomerEffective } from "./CustomerPortalPage";
import "./usageTags.css";

// Self-service customer view. An operator's backend hands one of
// its customers a link /customer-view#token=gwcv_...; the token travels in
// the fragment (never to the server in a URL), is removed from the address
// bar at once and kept only in memory. The page reads only that customer's
// own scope: its ceiling, committed spend and daily usage.

type ViewDay = {
  day: string;
  requests: number;
  input_tokens: number;
  output_tokens: number;
  estimated_usd: string;
  // What the budgets took (budget_charge_reports).
  budget_charge?: BudgetChargeSummary;
  not_valued: number;
};

type CustomerView = {
  view: {
    scope: "organization" | "member";
    organization: string;
    name?: string;
    member?: string;
    effective?: CustomerEffective;
    expires_at: string;
  };
  usage: ViewDay[];
  truncated: boolean;
};

// readViewToken takes the token out of the fragment and the address bar.
export function readViewToken(): string {
  const match = /^#token=(gwcv_[a-f0-9]{48})$/.exec(window.location.hash);
  if (window.location.hash)
    window.history.replaceState(null, "", window.location.pathname);
  return match ? match[1] : "";
}

export function CustomerViewPage() {
  const [token] = useState(readViewToken);
  const [data, setData] = useState<CustomerView | null>(null);
  const [error, setError] = useState(
    token ? "" : "This view link is incomplete. Ask for a new link.",
  );
  useEffect(() => {
    if (!token) return;
    const abort = new AbortController();
    void fetch("/v1/customer-view", {
      signal: abort.signal,
      credentials: "omit",
      cache: "no-store",
      headers: { Accept: "application/json", Authorization: `Bearer ${token}` },
    })
      .then(async (response) => {
        if (abort.signal.aborted) return;
        if (response.status === 401) {
          setError("This view link is invalid, expired or revoked.");
          return;
        }
        if (!response.ok) {
          setError(`The view is unavailable (${response.status}).`);
          return;
        }
        setData((await response.json()) as CustomerView);
      })
      .catch((cause) => {
        if (!abort.signal.aborted) setError((cause as Error).message);
      });
    return () => abort.abort();
  }, [token]);
  const v = data?.view;
  const totals = (data?.usage ?? []).reduce(
    (acc, d) => ({
      requests: acc.requests + d.requests,
      tokens: acc.tokens + d.input_tokens + d.output_tokens,
    }),
    { requests: 0, tokens: 0 },
  );
  return (
    <main className="usage-tags-page customer-view">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">USAGE</div>
          <PageTitle
            title={
              v
                ? v.scope === "member"
                  ? `Usage of ${v.member}`
                  : `Usage of ${v.name || v.organization}`
                : "Usage"
            }
          >
            Read-only. Estimated USD sums known valuations, priced from the
            price book; it is not an invoice. Charged against budget, when
            shown, is what your budget counted.
          </PageTitle>
        </div>
      </div>
      {error && (
        <section className="panel" role="alert">
          <h2>{error}</h2>
        </section>
      )}
      {v && (
        <>
          <section className="panel" aria-label="Budget">
            <h2>Budget this period</h2>
            <p>{spendLabel(v.effective)}</p>
            <p>
              <small>
                Link valid until {new Date(v.expires_at).toLocaleString()}.
              </small>
            </p>
          </section>
          <section className="panel" aria-label="Daily usage">
            <h2>Last 30 days</h2>
            <p>
              {totals.requests} requests, {totals.tokens} tokens.
            </p>
            <div className="usage-tag-table">
              <table>
                <thead>
                  <tr>
                    <th>Day</th>
                    <th>Requests</th>
                    <th>Tokens in/out</th>
                    <th>Estimated USD</th>
                    {data.usage.some((d) => d.budget_charge) && (
                      <th>Charged against budget</th>
                    )}
                  </tr>
                </thead>
                <tbody>
                  {data.usage.length === 0 && (
                    <tr>
                      <td colSpan={4}>No usage in this period.</td>
                    </tr>
                  )}
                  {data.usage.map((d) => (
                    <tr key={d.day}>
                      <td>{d.day.slice(0, 10)}</td>
                      <td>{d.requests}</td>
                      <td>
                        {d.input_tokens}/{d.output_tokens}
                      </td>
                      <td>
                        ${d.estimated_usd}
                        {d.not_valued ? ` (+${d.not_valued} not valued)` : ""}
                      </td>
                      {data.usage.some((x) => x.budget_charge) && (
                        <td>
                          {d.budget_charge
                            ? `$${d.budget_charge.charged_usd}`
                            : "—"}
                        </td>
                      )}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </section>
        </>
      )}
    </main>
  );
}
