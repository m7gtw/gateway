import { useState } from "react";
import { ArrowRight, Search } from "lucide-react";
import { compact, number, type Breakdown, type Report } from "./api";
import {
  measured,
  ratio,
  tokenCoverage,
  type AnalyticsFilters,
} from "./analyticsQuery";
import { ScrollTable } from "./ScrollTable";

type Dimension =
  | "model"
  | "provider"
  | "team"
  | "principal"
  | "key"
  | "operation"
  | "end_user";
const groups: Record<Dimension, keyof Report> = {
  model: "by_model",
  provider: "by_provider",
  team: "by_team",
  principal: "by_principal",
  key: "by_key",
  operation: "by_operation",
  end_user: "by_end_user",
};
const labels: Record<Dimension, string> = {
  model: "Models",
  provider: "Providers",
  team: "Teams",
  principal: "Principals",
  key: "Virtual keys",
  operation: "Operations",
  end_user: "End users",
};
export function AnalyticsBreakdown({
  report,
  consumers = false,
  onFilter,
  onLogs,
  onTraces,
}: {
  report: Report;
  consumers?: boolean;
  onFilter: (field: keyof AnalyticsFilters, value: string) => void;
  onLogs?: (field: keyof AnalyticsFilters, value: string) => void;
  // Opens the trace explorer on this row and the report's window; failed
  // narrows it to the traces in error.
  onTraces?: (
    field: keyof AnalyticsFilters,
    value: string,
    failed?: boolean,
  ) => void;
}) {
  const [dimension, setDimension] = useState<Dimension>(
    consumers ? "team" : "model",
  );
  const [query, setQuery] = useState(""),
    [sort, setSort] = useState("requests");
  const items = (report[groups[dimension]] || []) as Breakdown[];
  const rows = items
    .filter((x) =>
      x.name.toLocaleLowerCase().includes(query.toLocaleLowerCase()),
    )
    .sort((a, b) => {
      const v = (x: Breakdown) =>
        sort === "tokens"
          ? x.input_tokens + x.output_tokens
          : sort === "errors"
            ? (ratio(x.errors, x.requests) ?? -1)
            : sort === "latency"
              ? (x.p95_latency_ms ?? -1)
              : x.requests;
      return v(b) - v(a) || a.name.localeCompare(b.name);
    });
  const field = dimension === "key" ? "key_id" : dimension;
  return (
    <section
      className="panel analysis-breakdown"
      aria-label={consumers ? "Consumer attribution" : "Model comparison"}
    >
      <div className="analysis-section-head">
        <div>
          <div className="eyebrow">
            {consumers ? "ATTRIBUTION" : "COMPARE & INVESTIGATE"}
          </div>
          <h2>
            {consumers
              ? "Who is driving usage?"
              : "Which models need attention?"}
          </h2>
        </div>
        <label className="analysis-inline-label">
          Group by
          <select
            aria-label="Group by"
            value={dimension}
            onChange={(e) => {
              setDimension(e.target.value as Dimension);
              setQuery("");
            }}
          >
            {(consumers
              ? [
                  "team",
                  "principal",
                  "key",
                  ...(report.by_end_user ? ["end_user"] : []),
                ]
              : ["model", "provider", "operation"]
            ).map((x) => (
              <option key={x} value={x}>
                {labels[x as Dimension]}
              </option>
            ))}
          </select>
        </label>
      </div>
      <div className="analysis-table-toolbar">
        <label className="analysis-search">
          <Search size={16} />
          <input
            aria-label="Search breakdown"
            placeholder={"Search " + labels[dimension].toLowerCase()}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
        </label>
        <select
          aria-label="Sort breakdown"
          value={sort}
          onChange={(e) => setSort(e.target.value)}
        >
          <option value="requests">Most requests</option>
          <option value="tokens">Most tokens</option>
          <option value="errors">Highest error rate</option>
          <option value="latency">Highest P95 latency</option>
        </select>
      </div>
      <p className="analysis-table-note">
        Top 20 groups by request count in this selection.{" "}
        {report.truncated_dimensions?.includes(groups[dimension])
          ? "Additional groups are omitted. "
          : ""}
        Search and sorting apply to these returned groups; they do not rank the
        full inventory.
      </p>
      {/* The group column stays in place while the metrics scroll; on a
          phone each group is a card (a 959 px table in a 320 px
          box with no hint). */}
      <ScrollTable label="Groups" sticky stack="sm">
        <table className="data-table analysis-table">
          <thead>
            <tr>
              <th>{labels[dimension]}</th>
              <th>Requests / share</th>
              <th>Reported tokens</th>
              <th>Usage coverage</th>
              <th>Avg / P95</th>
              <th>Error rate</th>
              <th>Investigate</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((item) => {
              const error = ratio(item.errors, item.requests),
                coverage = tokenCoverage(item.token_reports, item.calls);
              return (
                <tr key={item.name}>
                  <td data-label={labels[dimension]}>
                    <strong>{item.name || "Unattributed"}</strong>
                    {item.name && (
                      <button
                        className="analysis-filter-link"
                        onClick={() => onFilter(field, item.name)}
                        aria-label={"Filter " + field + " " + item.name}
                      >
                        Focus this group <ArrowRight size={12} />
                      </button>
                    )}
                  </td>
                  <td data-label="Requests / share">
                    <strong>{number(item.requests)}</strong>
                    <small>
                      {(
                        ratio(item.requests, report.summary.requests) ?? 0
                      ).toFixed(1)}
                      % of selection
                    </small>
                  </td>
                  <td data-label="Reported tokens">
                    {!item.token_reports
                      ? "Not reported"
                      : compact(item.input_tokens + item.output_tokens)}
                    <small>
                      {item.token_reports
                        ? compact(item.input_tokens) +
                          " in · " +
                          compact(item.output_tokens) +
                          " out"
                        : "Input/output counters unavailable"}
                    </small>
                  </td>
                  <td data-label="Usage coverage">
                    {coverage === null
                      ? "Not reported"
                      : coverage.toFixed(1) + "%"}
                    <small>
                      {item.token_reports === undefined ||
                      item.calls === undefined
                        ? "Coverage unavailable"
                        : number(item.token_reports) +
                          " of " +
                          number(item.calls) +
                          " calls reported tokens"}
                    </small>
                  </td>
                  <td data-label="Avg / P95">
                    {measured(item.average_latency_ms) === null
                      ? "—"
                      : number(Math.round(item.average_latency_ms!)) + " ms"}
                    <small>
                      P95{" "}
                      {measured(item.p95_latency_ms) === null
                        ? "not reported"
                        : number(Math.round(item.p95_latency_ms!)) + " ms"}
                    </small>
                  </td>
                  <td data-label="Error rate">
                    <span
                      className={
                        item.errors ? "analysis-error" : "analysis-success"
                      }
                    >
                      {error === null ? "—" : error.toFixed(1) + "%"}
                    </span>
                    {onTraces && item.name && item.errors > 0 ? (
                      <button
                        type="button"
                        className="text-button"
                        onClick={() => onTraces(field, item.name, true)}
                        aria-label={"View traces in error for " + item.name}
                      >
                        {number(item.errors)} errors
                      </button>
                    ) : (
                      <small>{number(item.errors)} errors</small>
                    )}
                  </td>
                  <td data-label="Investigate">
                    {onLogs && item.name && (
                      <button
                        className="identity-button"
                        onClick={() => onLogs(field, item.name)}
                        aria-label={
                          "Inspect requests for " +
                          (item.name || "unattributed")
                        }
                      >
                        Inspect requests <ArrowRight size={13} />
                      </button>
                    )}
                    {onTraces && item.name && (
                      <button
                        className="identity-button"
                        onClick={() => onTraces(field, item.name)}
                        aria-label={"View traces for " + item.name}
                      >
                        View traces <ArrowRight size={13} />
                      </button>
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </ScrollTable>
      {!rows.length && (
        <p className="analysis-no-results" role="status">
          No groups match this selection.
        </p>
      )}
    </section>
  );
}
