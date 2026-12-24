import { Help } from "./Help";
import { useEffect, useState } from "react";
import { api } from "./api";

// The budget charge beside the estimate (budget_charge_reports).
// The budget is settled at the approved rate captured at admission (or the
// provider invoice after a reconciliation); the estimate is priced from the
// price book with discounts and margins. They differ by design; this view
// counts where they agree and why they do not.

export type BudgetChargeSummary = {
  charged_usd: string;
  charged: number;
  held: number;
  estimated_share?: string;
};

export type BudgetCharge = {
  state: string;
  amount_usd: string | null;
  held_usd?: string;
  estimated?: boolean;
};

type Window = {
  start?: string;
  events: number;
  linked: number;
  consistent: number;
  reconciliation: number;
  margin: number;
  rate: number;
  only_budget_known: number;
  only_estimate_known: number;
  neither_known: number;
  unlinked: number;
  archived: number;
  tokens_only: number;
  estimated_usd: string;
  budget_charged_usd: string;
  estimated_share?: string | null;
  budget_estimated_share?: string | null;
};

type Consistency = {
  bucket_seconds: number;
  charge_accounting: { consistency_tolerance_usd: string };
  totals: Window;
  windows: Window[];
  estimate_unknown_reasons: { reason: string; events: number }[];
};

const differs = (w: Window) =>
  w.reconciliation +
  w.margin +
  w.rate +
  w.only_budget_known +
  w.only_estimate_known +
  w.neither_known;

export function budgetChargeLabel(charge: BudgetCharge) {
  const state = charge.state.replaceAll("_", " ");
  if (charge.amount_usd !== null)
    return `${state} ${charge.amount_usd}${charge.estimated ? " estimated" : ""}`;
  if (charge.held_usd) return `${state} (${charge.held_usd} reserved)`;
  return state;
}

export function BudgetChargeConsistency({ query }: { query: string }) {
  const [data, setData] = useState<Consistency | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    const abort = new AbortController();
    setData(null);
    setError("");
    void api<Consistency>(`/valuation/consistency?${query}`, {
      signal: abort.signal,
    })
      .then((value) => {
        if (!abort.signal.aborted) setData(value);
      })
      .catch((err: Error) => {
        if (!abort.signal.aborted) setError(err.message);
      });
    return () => abort.abort();
  }, [query]);
  if (error)
    return (
      <p role="alert" className="budget-consistency-error">
        Budget charge comparison unavailable: {error}
      </p>
    );
  if (!data) return <p role="status">Comparing budget charges…</p>;
  const t = data.totals;
  const rows = data.windows.filter((w) => differs(w) > 0);
  return (
    <section
      className="budget-consistency"
      aria-label="Budget charge beside the estimate"
    >
      <h3 aria-label="Charged against budget vs estimated cost">
        Charged against budget vs estimated cost
        <Help>
          The budget is charged at the approved rate captured when each request
          was admitted, or at the provider&apos;s invoice after a
          reconciliation. The estimate uses the price book, with discounts and
          margins. Where both are known they agree within{" "}
          {data.charge_accounting.consistency_tolerance_usd} USD unless a reason
          below applies.
        </Help>
      </h3>

      <dl className="budget-consistency-totals">
        {(
          [
            ["Both known and agreeing", t.consistent],
            ["Differ: approved rate vs price book", t.rate],
            ["Differ: discount or margin", t.margin],
            ["Differ: reconciled to the invoice", t.reconciliation],
            ["Only the budget charge known", t.only_budget_known],
            [
              "Estimated share of spend (%)",
              t.estimated_share == null
                ? "—"
                : (Number(t.estimated_share) * 100).toFixed(1),
            ],
            [
              "Estimated share of budget charges (%)",
              t.budget_estimated_share == null
                ? "—"
                : (Number(t.budget_estimated_share) * 100).toFixed(1),
            ],
            ["Only the estimate known (budget held)", t.only_estimate_known],
            ["Neither known", t.neither_known],
            ["Not linked to a reservation", t.unlinked + t.archived],
          ] as const
        ).map(([label, value]) => (
          <div key={label}>
            <dt>{label}</dt>
            <dd>{value}</dd>
          </div>
        ))}
      </dl>
      <p className="muted">
        Where both are known: {t.budget_charged_usd} USD charged against budget,{" "}
        {t.estimated_usd} USD estimated.
      </p>
      {data.estimate_unknown_reasons.length > 0 && (
        <p className="muted">
          Estimate unknown while the budget charge is known:{" "}
          {data.estimate_unknown_reasons
            .map((r) => `${r.reason.replaceAll("_", " ")} (${r.events})`)
            .join(", ")}
        </p>
      )}
      {rows.length > 0 ? (
        <div className="table-scroll">
          <table
            className="data-table"
            aria-label="Windows where the budget charge and the estimate differ"
          >
            <thead>
              <tr>
                <th>Window (UTC)</th>
                <th>Agree</th>
                <th>Rate</th>
                <th>Margin</th>
                <th>Reconciled</th>
                <th>One side only</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((w) => (
                <tr key={w.start}>
                  <td>
                    {w.start
                      ? new Date(w.start)
                          .toISOString()
                          .slice(0, data.bucket_seconds === 86400 ? 10 : 16)
                          .replace("T", " ")
                      : ""}
                  </td>
                  <td>{w.consistent}</td>
                  <td>{w.rate}</td>
                  <td>{w.margin}</td>
                  <td>{w.reconciliation}</td>
                  <td>
                    {w.only_budget_known +
                      w.only_estimate_known +
                      w.neither_known}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : (
        <p className="muted">No window has a difference.</p>
      )}
    </section>
  );
}
