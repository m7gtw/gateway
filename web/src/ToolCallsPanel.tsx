import { Help } from "./Help";
import { useEffect, useMemo, useRef, useState } from "react";
import { AlertTriangle, CheckCircle2, Clock, Wrench } from "lucide-react";
import { api, number } from "./api";
import { Metric } from "./components";
import { ScrollTable } from "./ScrollTable";
import { TimeSeriesChart } from "./TimeSeriesChart";
import { analyticsWindow, type AnalyticsFilters } from "./analyticsQuery";
import { qualityBucket } from "./quality.ts";
import {
  latencyText,
  percentText,
  toolBuckets,
  toolLabel,
  type ToolAnswer,
} from "./toolCalls.ts";
import "./quality.css";

// Succeeded and failed calls: the order of the stacked bars and their
// legend, in the validated status colours.
const toolParts: [string, string][] = [
  ["Succeeded", "var(--color-success)"],
  ["Failed", "var(--color-danger)"],
];

// ToolCallsPanel is Usage → Tools (tool_call_analytics): per
// tool, the calls, the errors, the success and error rate and the average
// latency, with calls over time, from the tool spans the gateway stores.
// Every figure is GET /traces/tools over the Usage screen's range.
export function ToolCallsPanel({
  filters,
  version,
  onInspectTraces,
}: {
  filters: AnalyticsFilters;
  version: number;
  onInspectTraces?: (address: {
    scope: "traces" | "spans";
    q: string;
    from: string;
    to: string;
  }) => void;
}) {
  const [answer, setAnswer] = useState<ToolAnswer | null>(null);
  const [error, setError] = useState("");
  const request = useRef(0);
  const window_ = useMemo(() => {
    try {
      return analyticsWindow(filters);
    } catch {
      return null;
    }
  }, [filters]);
  useEffect(() => {
    if (!window_) return;
    const id = ++request.current;
    setError("");
    const q = new URLSearchParams({ from: window_.from, to: window_.to });
    if (/^[a-z0-9][a-z0-9_-]*$/.test(filters.team))
      q.set("q", `team:${filters.team}`);
    api<ToolAnswer>(`/traces/tools?${q}`)
      .then((a) => {
        if (id === request.current) setAnswer(a);
      })
      .catch((err) => {
        if (id !== request.current) return;
        setError((err as Error).message);
        setAnswer(null);
      });
  }, [window_?.from, window_?.to, filters.team, version]);
  if (error)
    return (
      <div className="analysis-error-state" role="alert">
        <strong>Tool calls unavailable</strong>
        <p>{error}</p>
      </div>
    );
  if (!answer || !window_)
    return (
      <div className="analysis-loading" role="status">
        Loading tool calls…
      </div>
    );
  const t = answer.totals;
  const interval = qualityBucket(window_.from, window_.to);
  const buckets = toolBuckets(answer.series, interval);
  return (
    <div className="quality-panel" data-testid="tool-calls-panel">
      <div className="metric-grid">
        <Metric
          label="Tool calls"
          value={number(t.calls)}
          icon={<Wrench />}
          detail={`${t.tools} ${t.tools === 1 ? "tool" : "tools"} called in this range`}
          color="cyan"
        />
        <Metric
          label="Average latency"
          value={latencyText(t.avg_latency_ms)}
          icon={<Clock />}
          detail="Of the calls the gateway ran; a client's own tools have no duration"
          color="violet"
        />
        <Metric
          label="Success rate"
          value={percentText(t.success_rate)}
          icon={<CheckCircle2 />}
          detail="Calls whose tool span is not an error"
          color="green"
        />
        <Metric
          label="Failed calls"
          value={number(t.errors)}
          icon={<AlertTriangle />}
          detail={`Error rate ${percentText(t.error_rate)}`}
          color="amber"
        />
      </div>
      {answer.tools.length === 0 ? (
        <div className="analysis-empty-note" role="status">
          <strong>No tool call in this selection.</strong>
          <span>
            Tool calls appear here when the gateway runs an MCP tool for a
            request, or a client reports the tools it ran. Try a wider range.
          </span>
        </div>
      ) : (
        <>
          <section
            className="panel analysis-status"
            aria-label="Tool performance"
          >
            <div className="analysis-section-head">
              <h2 aria-label="Tool performance">
                Tool performance
                <Help>
                  Per tool, most called first: calls, failed calls, success and
                  error rate, and the mean latency of the calls with a duration.
                  {answer.truncated
                    ? " This range holds more tools and steps than one answer: narrow it for every tool."
                    : ""}
                  {answer.read_store === "analytics_store"
                    ? " Read from the analytics store."
                    : ""}
                </Help>
              </h2>
            </div>
            <ScrollTable label="Tools in this selection" stack="sm">
              <table className="quality-table">
                <thead>
                  <tr>
                    <th>Tool</th>
                    <th>Calls</th>
                    <th>Success rate</th>
                    <th>Error rate</th>
                    <th>Avg latency</th>
                  </tr>
                </thead>
                <tbody>
                  {answer.tools.map((r) => (
                    <tr key={`${r.server ?? ""}\u0000${r.name}`}>
                      <td data-label="Tool">
                        {onInspectTraces ? (
                          <button
                            type="button"
                            className="identity-link"
                            onClick={() =>
                              onInspectTraces({
                                scope: "spans",
                                q: `span.kind:tool name:"${r.name.replaceAll('"', "")}"`,
                                from: window_.from,
                                to: window_.to,
                              })
                            }
                          >
                            {toolLabel(r)}
                          </button>
                        ) : (
                          toolLabel(r)
                        )}
                      </td>
                      <td data-label="Calls">
                        {number(r.calls)}
                        {r.errors > 0 && (
                          <small> ({number(r.errors)} failed)</small>
                        )}
                      </td>
                      <td data-label="Success rate">
                        {percentText(r.success_rate)}
                      </td>
                      <td data-label="Error rate">
                        {percentText(r.error_rate)}
                      </td>
                      <td data-label="Avg latency">
                        {latencyText(r.avg_latency_ms)}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </ScrollTable>
          </section>
          <section
            className="panel analysis-status"
            aria-label="Tool usage over time"
          >
            <div className="analysis-section-head">
              <h2 aria-label="Tool usage over time">
                Tool usage over time
                <Help>
                  Calls per {interval}, the failed part on top; an empty{" "}
                  {interval} is a gap, not a zero.
                </Help>
              </h2>
              <span className="quality-legend">
                {toolParts.map(([label, color]) => (
                  <span key={label}>
                    <i style={{ background: color }} />
                    {label}
                  </span>
                ))}
              </span>
            </div>
            <TimeSeriesChart
              label={`Tool calls per ${interval}`}
              buckets={buckets}
              from={window_.from}
              to={window_.to}
              interval={interval}
              unit="calls"
              partColors={toolParts.map(([, color]) => color)}
            />
          </section>
        </>
      )}
    </div>
  );
}
