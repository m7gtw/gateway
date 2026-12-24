import { Help } from "./Help";
import { useEffect, useState } from "react";
import { ArrowRight } from "lucide-react";
import { api, number } from "./api";
import { type AnalyticsFilters } from "./analyticsQuery";
import {
  ownerGroupingLabels,
  ownerKindLabels,
  ownerPattern,
  ownerQuery,
  readOwnerTable,
  type OwnerGrouping,
  type OwnerKind,
  type OwnerTable,
} from "./ownerBreakdown";

// Usage by key owner (identity_ownership): the people and workloads
// that own the keys used. Ownership attributes usage; it never grants access.
export function AnalyticsOwners({
  filters,
  from,
  to,
  onLogs,
}: {
  filters: AnalyticsFilters;
  from: string;
  to: string;
  onLogs?: (owner: string) => void;
}) {
  const [grouping, setGrouping] = useState<OwnerGrouping>("owner");
  const [kind, setKind] = useState<OwnerKind>("");
  const [draft, setDraft] = useState(""),
    [owner, setOwner] = useState("");
  const [table, setTable] = useState<OwnerTable | null>(null);
  const [error, setError] = useState(""),
    [loading, setLoading] = useState(false);
  let query = "",
    invalid = "";
  try {
    query = ownerQuery(filters, { from, to }, grouping, kind, owner);
  } catch (cause) {
    invalid = (cause as Error).message;
  }
  useEffect(() => {
    if (!query) return;
    const controller = new AbortController();
    setLoading(true);
    setError("");
    api<unknown>("/analytics/query?" + query, { signal: controller.signal })
      .then((value) => {
        if (!controller.signal.aborted)
          setTable(readOwnerTable(value, grouping));
      })
      .catch((cause) => {
        if (controller.signal.aborted) return;
        const status = (cause as { status?: number }).status;
        setTable(null);
        setError(
          status === 403
            ? "Owner analytics is not available for your teams."
            : status === 400
              ? "The owner breakdown does not accept this selection."
              : "Owner breakdown unavailable. Try again.",
        );
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    return () => controller.abort();
  }, [query, grouping]);
  const second =
    grouping === "owner,model"
      ? "Model"
      : grouping === "owner,team"
        ? "Team"
        : "";
  return (
    <section className="panel analysis-breakdown" aria-label="Usage by owner">
      <div className="analysis-section-head">
        <div>
          <div className="eyebrow">KEY OWNERSHIP</div>
          <h2 aria-label="Which people and workloads own this usage?">
            Which people and workloads own this usage?
            <Help>
              The owner of the key at the time of each request, within your
              authorized teams. Ownership attributes usage; it never grants
              access. Top 50 groups by requests.
            </Help>
          </h2>
        </div>
        <label className="analysis-inline-label">
          Owner grouping
          <select
            aria-label="Owner grouping"
            value={grouping}
            onChange={(e) => setGrouping(e.target.value as OwnerGrouping)}
          >
            {(Object.keys(ownerGroupingLabels) as OwnerGrouping[]).map((g) => (
              <option key={g} value={g}>
                {ownerGroupingLabels[g]}
              </option>
            ))}
          </select>
        </label>
      </div>
      <form
        className="analysis-table-toolbar"
        onSubmit={(e) => {
          e.preventDefault();
          setOwner(draft.trim());
        }}
      >
        <select
          aria-label="Owner kind"
          value={kind}
          onChange={(e) => setKind(e.target.value as OwnerKind)}
        >
          {(Object.keys(ownerKindLabels) as OwnerKind[]).map((k) => (
            <option key={k} value={k}>
              {ownerKindLabels[k]}
            </option>
          ))}
        </select>
        <input
          aria-label="Owner filter"
          placeholder="user:usr_… or workload:…"
          maxLength={80}
          value={draft}
          onChange={(e) => setDraft(e.target.value)}
        />
        <button
          type="submit"
          className="identity-button"
          disabled={!!draft.trim() && !ownerPattern.test(draft.trim())}
        >
          Filter owner
        </button>
        {owner && (
          <button
            type="button"
            className="identity-button"
            onClick={() => {
              setDraft("");
              setOwner("");
            }}
          >
            Clear owner
          </button>
        )}
      </form>
      {filters.tags && (
        <p className="analysis-table-note">
          Tag filters do not apply to this breakdown.
        </p>
      )}
      {invalid && (
        <p className="form-error" role="alert">
          {invalid}
        </p>
      )}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {loading && <p role="status">Loading owners…</p>}
      {table && !error && (
        <div className="table-scroll">
          <table className="data-table analysis-table">
            <thead>
              <tr>
                <th>Owner</th>
                <th>Kind</th>
                {second && <th>{second}</th>}
                <th>Requests</th>
                <th>Errors</th>
                <th>Input tokens</th>
                <th>Output tokens</th>
                <th aria-label="Actions" />
              </tr>
            </thead>
            <tbody>
              {table.rows.length === 0 && (
                <tr>
                  <td colSpan={second ? 8 : 7}>No usage in this selection.</td>
                </tr>
              )}
              {table.rows.map((row) => (
                <tr key={row.owner + "\u0000" + row.second}>
                  <td>
                    <code>{row.id || "No owner"}</code>
                  </td>
                  <td>
                    {row.kind === "user"
                      ? "Person"
                      : row.kind === "workload"
                        ? "Workload"
                        : "—"}
                  </td>
                  {second && <td>{row.second || "—"}</td>}
                  <td>{number(row.requests)}</td>
                  <td>{number(row.errors)}</td>
                  <td>{number(row.input_tokens)}</td>
                  <td>{number(row.output_tokens)}</td>
                  <td className="analysis-owner-actions">
                    {row.kind && (
                      <button
                        type="button"
                        className="link-button"
                        aria-label={"Filter by owner " + row.id}
                        onClick={() => {
                          setDraft(row.owner);
                          setOwner(row.owner);
                        }}
                      >
                        Filter
                      </button>
                    )}
                    {row.kind && onLogs && (
                      <button
                        type="button"
                        className="link-button"
                        aria-label={"Inspect logs of owner " + row.id}
                        onClick={() => onLogs(row.owner)}
                      >
                        Logs <ArrowRight size={12} />
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {table.truncated && (
            <p className="analysis-table-note">
              {number(table.total)} groups in all; only the first 50 are shown.
            </p>
          )}
        </div>
      )}
    </section>
  );
}
