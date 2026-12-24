import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { formatUSD } from "./format";
import { api } from "./api";
import { budgetPeriodLabel } from "./QuotaCalendar.ts";
import type { QuotaChildStatus, QuotaPolicy } from "./QuotaTypes";

const count = (n?: number) =>
  n === undefined ? "—" : new Intl.NumberFormat("en-US").format(n);

/**
 * Current use of each child of a per-child template. The status table
 * shows only the parent's cumulative ceiling; this reads the child counters.
 */
export function QuotaChildrenPanel({
  policies,
  context,
}: {
  policies: QuotaPolicy[];
  context: string;
}) {
  const templates = policies.filter((p) => p.child && !p.disabled);
  const [selected, setSelected] = useState("");
  const [data, setData] = useState<QuotaChildStatus | null>(null);
  const [error, setError] = useState("");
  const generation = useRef(0);
  const id = templates.some((p) => p.id === selected)
    ? selected
    : templates[0]?.id || "";
  useEffect(() => {
    const current = ++generation.current;
    const abort = new AbortController();
    setData(null);
    setError("");
    if (!id) return () => abort.abort();
    api<QuotaChildStatus>(
      `/quota-policies/${encodeURIComponent(id)}/children?limit=100`,
      { signal: abort.signal },
    )
      .then((value) => {
        if (generation.current === current && Array.isArray(value?.children))
          setData(value);
      })
      .catch((cause: Error) => {
        if (generation.current === current && !abort.signal.aborted)
          setError(cause.message);
      });
    return () => abort.abort();
  }, [id, context]);
  if (!templates.length) return null;
  return (
    <section className="panel quota-section" aria-label="Per-child usage">
      <div className="quota-section-head">
        <div>
          <h2 aria-label="Per-child usage">
            Per-child usage
            <Help>
              Each child of a template has its own counters in the current UTC
              windows, highest share of its ceiling first. Committed USD
              includes open and unknown reservations; it is not confirmed spend.
            </Help>
          </h2>
        </div>
      </div>
      <label className="quota-child-template">
        Template
        <select
          aria-label="Child template"
          value={id}
          onChange={(e) => setSelected(e.target.value)}
        >
          {templates.map((p) => (
            <option key={p.id} value={p.id}>
              {p.id} ({p.subject} {p.subject_id})
            </option>
          ))}
        </select>
      </label>
      {error && (
        <p role="alert" className="error-banner">
          {error}
        </p>
      )}
      {data && !data.children.length && (
        <p>No child has used this template in the current windows.</p>
      )}
      {data && data.children.length > 0 && (
        <div className="table-scroll">
          <table className="data-table quota-table">
            <thead>
              <tr>
                <th>{data.child.selector}</th>
                <th>Tokens this minute</th>
                <th>Tokens today</th>
                <th>
                  USD
                  {data.budget_period
                    ? ` / ${budgetPeriodLabel(data.budget_period)}`
                    : ""}
                </th>
              </tr>
            </thead>
            <tbody>
              {data.children.map((c) => (
                <tr key={c.child_id}>
                  <td>
                    <code>{c.child_id}</code>
                  </td>
                  <td>
                    {count(c.tokens_used)}
                    {c.tokens_remaining !== undefined && (
                      <small>{count(c.tokens_remaining)} left</small>
                    )}
                  </td>
                  <td>
                    {count(c.tokens_day_used)}
                    {c.tokens_day_remaining !== undefined && (
                      <small>{count(c.tokens_day_remaining)} left</small>
                    )}
                  </td>
                  <td>
                    {c.committed_usd === undefined
                      ? "—"
                      : formatUSD(c.committed_usd)}
                    {c.remaining_usd !== undefined && (
                      <small>{formatUSD(c.remaining_usd)} left</small>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {data?.truncated && (
        <p>Only the first {data.children.length} children are listed.</p>
      )}
    </section>
  );
}
