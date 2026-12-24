import { Help } from "./Help";
import { useEffect, useMemo, useRef, useState } from "react";
import { AlertTriangle, Coins, RefreshCcw, XCircle } from "lucide-react";
import { api, number } from "./api";
import { Metric } from "./components";
import { ScrollTable } from "./ScrollTable";
import { analyticsWindow, type AnalyticsFilters } from "./analyticsQuery";
import { formatUSD, localTime, utcTitle } from "./format.ts";
import {
  failureKindLabels,
  failureLabel,
  failureStatusLabels,
  failureStatuses,
  fixPrompt,
  insightsWindow,
  wastedGroupLabel,
  wastedKindLabels,
  wastedKindText,
  wastedTotalText,
  type FailureAnswer,
  type FailureGroup,
  type FailureStatus,
  type WastedAnswer,
} from "./routeExperiments.ts";
import "./quality.css";

function TraceLinks({ ids }: { ids: string[] }) {
  if (!ids.length) return <>—</>;
  return (
    <span className="insight-traces">
      {ids.map((id) => (
        <a key={id} className="identity-link" href={`#/traces/${id}`}>
          {id.slice(0, 8)}
        </a>
      ))}
    </span>
  );
}

// InsightsPanel is Usage → Insights (failure_insights): what the
// range paid for nothing (wasted spend, from the ledger) and the failures
// it had, grouped, each with the triage status its team gave it.
export function InsightsPanel({
  filters,
  version,
  csrf,
  canManage,
}: {
  filters: AnalyticsFilters;
  version: number;
  csrf: string;
  canManage: boolean;
}) {
  const [wasted, setWasted] = useState<WastedAnswer | null>(null);
  const [failures, setFailures] = useState<FailureAnswer | null>(null);
  const [error, setError] = useState("");
  const [message, setMessage] = useState("");
  const [statusFilter, setStatusFilter] = useState<FailureStatus | "">("open");
  const [reload, setReload] = useState(0);
  const request = useRef(0);
  const window_ = useMemo(() => {
    try {
      return insightsWindow(analyticsWindow(filters));
    } catch {
      return null;
    }
  }, [filters]);
  useEffect(() => {
    if (!window_) return;
    const id = ++request.current;
    setError("");
    const q = new URLSearchParams({ from: window_.from, to: window_.to });
    const f = new URLSearchParams(q);
    const w = new URLSearchParams(q);
    if (/^[a-z0-9][a-z0-9_-]*$/.test(filters.team)) {
      f.set("q", `team:${filters.team}`);
      // The wasted spend reads the same team as the failures.
      w.set("team", filters.team);
    }
    Promise.all([
      api<WastedAnswer>(`/insights/wasted-spend?${w}`),
      api<FailureAnswer>(`/insights/failures?${f}`),
    ])
      .then(([w, fa]) => {
        if (id !== request.current) return;
        setWasted(w);
        setFailures(fa);
      })
      .catch((err) => {
        if (id !== request.current) return;
        setError((err as Error).message);
      });
  }, [window_?.from, window_?.to, filters.team, version, reload]);
  async function setStatus(g: FailureGroup, status: FailureStatus) {
    setMessage("");
    try {
      await api(
        `/insights/failures/${g.fingerprint}`,
        {
          method: "PUT",
          body: JSON.stringify({
            team_id: g.team_id,
            status,
            note: g.note || "",
            expected_version: g.status_version,
          }),
        },
        csrf,
      );
      setMessage(`Marked ${failureStatusLabels[status].toLowerCase()}.`);
    } catch (err) {
      const e = err as Error & { status?: number };
      setMessage(
        e.status === 409
          ? "The status changed since it was read; the list was reloaded."
          : e.message,
      );
    }
    setReload((n) => n + 1);
  }
  async function copyPrompt(g: FailureGroup) {
    const text = fixPrompt(g, failures?.gateway_version || "");
    try {
      await navigator.clipboard.writeText(text);
      setMessage("Fix prompt copied.");
    } catch {
      setMessage("The clipboard is unavailable in this browser.");
    }
  }
  if (error)
    return (
      <div className="analysis-error-state" role="alert">
        <strong>Insights unavailable</strong>
        <p>{error}</p>
      </div>
    );
  if (!wasted || !failures || !window_)
    return (
      <div className="analysis-loading" role="status">
        Loading insights…
      </div>
    );
  const kind = (k: string) => wasted.kinds.find((x) => x.kind === k);
  const icons = [
    <RefreshCcw key="r" />,
    <XCircle key="f" />,
    <AlertTriangle key="e" />,
  ];
  const groups = failures.groups.filter(
    (g) => !statusFilter || g.status === statusFilter,
  );
  return (
    <div className="quality-panel" data-testid="insights-panel">
      {window_.clamped && (
        <p className="muted" role="note">
          Insights read at most 31 days: the last 31 days of the range are
          shown.
        </p>
      )}
      {message && (
        <p className="muted" role="status">
          {message}
        </p>
      )}
      <div className="metric-grid">
        <Metric
          label="Wasted spend"
          value={wastedTotalText(wasted)}
          icon={<Coins />}
          detail={
            wasted.unknown > 0
              ? `${number(wasted.unknown)} paid items have no known amount`
              : `${number(wasted.items)} items paid for nothing`
          }
          color="amber"
        />
        {(
          ["retried_sends", "failed_requests", "failed_evaluations"] as const
        ).map((k, i) => (
          <Metric
            key={k}
            label={wastedKindLabels[k]}
            value={wastedKindText(kind(k))}
            icon={icons[i]}
            detail={`${number(kind(k)?.items ?? 0)} items${kind(k)?.unknown ? `, ${number(kind(k)!.unknown)} unknown` : ""}`}
            color={i === 0 ? "cyan" : i === 1 ? "violet" : "green"}
          />
        ))}
      </div>
      <section className="panel analysis-status" aria-label="Wasted spend">
        <div className="analysis-section-head">
          <h2 aria-label="Wasted spend">
            Wasted spend
            <Help>
              Earlier sends of retried or fallen-back requests, requests that
              ended in an error, and answers that failed an evaluation, from the
              ledger. Unknown amounts are never counted as zero.
              {wasted.truncated ? " Only the largest groups are listed." : ""}
            </Help>
          </h2>
        </div>
        {wasted.groups.length === 0 ? (
          <div className="analysis-empty-note" role="status">
            <strong>Nothing paid for nothing in this range.</strong>
          </div>
        ) : (
          <ScrollTable label="Wasted spend groups" stack="sm">
            <table className="quality-table">
              <thead>
                <tr>
                  <th>Kind</th>
                  <th>Group</th>
                  <th>Items</th>
                  <th>Known cost</th>
                  <th>Evidence</th>
                </tr>
              </thead>
              <tbody>
                {wasted.groups.map((g, i) => (
                  <tr key={`${g.kind}-${i}`}>
                    <td data-label="Kind">{wastedKindLabels[g.kind]}</td>
                    <td data-label="Group">{wastedGroupLabel(g)}</td>
                    <td data-label="Items">
                      {number(g.items)}
                      {g.unknown > 0 && (
                        <small> ({number(g.unknown)} unknown)</small>
                      )}
                    </td>
                    <td data-label="Known cost">{formatUSD(g.known_usd)}</td>
                    <td data-label="Evidence">
                      <TraceLinks ids={g.evidence_traces} />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </ScrollTable>
        )}
      </section>
      <section className="panel analysis-status" aria-label="Failures">
        <div className="analysis-section-head">
          <h2 aria-label="Failures">
            Failures
            <Help>
              Failed provider sends, tool calls and gateway errors, grouped,
              most frequent first. Gateway{" "}
              {failures.gateway_version || "unknown"}.
              {failures.truncated
                ? " More groups exist than one answer holds."
                : ""}
              {failures.read_store === "analytics_store"
                ? " Read from the analytics store."
                : ""}
            </Help>
          </h2>
        </div>
        <div className="insight-status-filter" role="group" aria-label="Status">
          {failureStatuses.map((st) => (
            <button
              key={st}
              type="button"
              className={statusFilter === st ? "chip selected" : "chip"}
              aria-pressed={statusFilter === st}
              onClick={() => setStatusFilter(statusFilter === st ? "" : st)}
            >
              {failureStatusLabels[st]} ({failures.status_counts[st] ?? 0})
            </button>
          ))}
        </div>
        {groups.length === 0 ? (
          <div className="analysis-empty-note" role="status">
            <strong>No failure group with this status in the range.</strong>
          </div>
        ) : (
          <ScrollTable label="Failure groups" stack="md">
            <table className="quality-table">
              <thead>
                <tr>
                  <th>Failure</th>
                  <th>Count</th>
                  <th>First and last seen</th>
                  <th>Evidence</th>
                  <th>Status</th>
                  <th>Fix</th>
                </tr>
              </thead>
              <tbody>
                {groups.map((g) => (
                  <tr key={g.team_id + "/" + g.fingerprint}>
                    <td data-label="Failure">
                      <strong>{failureLabel(g)}</strong>
                      <small>
                        {" "}
                        {failureKindLabels[g.kind]} · team {g.team_id}
                      </small>
                    </td>
                    <td data-label="Count">
                      {number(g.count)}
                      <small> in {number(g.traces)} traces</small>
                    </td>
                    <td data-label="First and last seen">
                      <span title={utcTitle(g.first_seen)}>
                        {localTime(g.first_seen)}
                      </span>
                      {" → "}
                      <span title={utcTitle(g.last_seen)}>
                        {localTime(g.last_seen)}
                      </span>
                    </td>
                    <td data-label="Evidence">
                      <TraceLinks ids={g.evidence_traces} />
                    </td>
                    <td data-label="Status">
                      {canManage ? (
                        <select
                          aria-label={`Status of ${failureLabel(g)}`}
                          value={g.status}
                          onChange={(e) =>
                            setStatus(g, e.target.value as FailureStatus)
                          }
                        >
                          {failureStatuses.map((st) => (
                            <option key={st} value={st}>
                              {failureStatusLabels[st]}
                            </option>
                          ))}
                        </select>
                      ) : (
                        failureStatusLabels[g.status]
                      )}
                    </td>
                    <td data-label="Fix">
                      <button
                        type="button"
                        className="identity-link"
                        onClick={() => copyPrompt(g)}
                      >
                        Copy fix prompt
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </ScrollTable>
        )}
      </section>
    </div>
  );
}
