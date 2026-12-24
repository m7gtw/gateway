import { RowMenu } from "./RowMenu";
import { useTeamNames } from "./teamNames";
import { Help } from "./Help";
import { useState } from "react";
import { Search } from "lucide-react";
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
  keyNames,
  consumers = false,
  onFilter,
  onLogs,
  onTraces,
}: {
  report: Report;
  keyNames: ReadonlyMap<string, string>;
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
  const teamNames = useTeamNames();
  const labelFor = (id: string) =>
    (dimension === "team"
      ? teamNames[id]
      : dimension === "key"
        ? keyNames.get(id)
        : id) ||
    id ||
    "Unattributed";
  const items = (report[groups[dimension]] || []) as Breakdown[];
  const rows = items
    .filter(
      (x) =>
        x.name.toLocaleLowerCase().includes(query.toLocaleLowerCase()) ||
        labelFor(x.name)
          .toLocaleLowerCase()
          .includes(query.toLocaleLowerCase()),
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
        <h2>
          {consumers ? "Consumer attribution" : "Model comparison"}
          <Help>
            The report returns up to 20 groups by request count. Search and
            sorting apply to the returned groups.
          </Help>
        </h2>
      </div>
      <div className="analysis-table-toolbar">
        <label className="analysis-inline-label">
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
      {report.truncated_dimensions?.includes(groups[dimension]) && (
        <p className="analysis-table-note">
          Showing the top 20 groups by request count.
        </p>
      )}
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
              <th>
                <span className="sr-only">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {rows.map((item) => {
              const error = ratio(item.errors, item.requests),
                coverage = tokenCoverage(item.token_reports, item.calls);
              return (
                <tr key={item.name}>
                  <td data-label={labels[dimension]}>
                    <strong title={item.name || undefined}>
                      {labelFor(item.name)}
                    </strong>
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
                    <small>{number(item.errors)} errors</small>
                  </td>
                  <td data-label="Manage">
                    {item.name && (
                      <RowMenu label={`Manage ${labelFor(item.name)}`}>
                        <button
                          className="identity-button"
                          onClick={() => onFilter(field, item.name)}
                          aria-label={"Filter " + field + " " + item.name}
                        >
                          Focus this group
                        </button>
                        {onTraces && item.errors > 0 && (
                          <button
                            className="identity-button"
                            onClick={() => onTraces(field, item.name, true)}
                            aria-label={"View traces in error for " + item.name}
                          >
                            View error traces
                          </button>
                        )}
                        {onLogs && item.name && (
                          <button
                            className="identity-button"
                            onClick={() => onLogs(field, item.name)}
                            aria-label={
                              "Inspect requests for " +
                              (item.name || "unattributed")
                            }
                          >
                            Inspect requests
                          </button>
                        )}
                        {onTraces && item.name && (
                          <button
                            className="identity-button"
                            onClick={() => onTraces(field, item.name)}
                            aria-label={"View traces for " + item.name}
                          >
                            View traces
                          </button>
                        )}
                      </RowMenu>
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
