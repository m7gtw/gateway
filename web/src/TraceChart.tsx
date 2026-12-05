import { useEffect, useState } from "react";
import { api } from "./api";
import { formatTokens, formatUSD, localTime } from "./format";
import {
  chartLayout,
  chartTerm,
  formatMicros,
  type ChartSeries,
} from "./traceModel";

// The explorer's chart: one metric of the query's rows over
// time or as a top list, by one breakdown. The plain count over time is
// the strip the facets read already carries; any other choice asks
// /traces/chart with the list's own question.

type ChartView = {
  from: string;
  to: string;
  metric: string;
  by: string;
  unit: string;
  step_seconds: number;
  series: ChartSeries[];
  metrics: string[];
  groups: string[];
};

export type ChartChoice = { metric: string; by: string; view: "time" | "top" };

export const defaultChartChoice: ChartChoice = {
  metric: "count",
  by: "none",
  view: "time",
};

const metricLabels: Record<string, string> = {
  count: "Count",
  errors: "Errors",
  duration: "Mean duration",
  tokens: "Tokens",
  cost: "Cost",
};
const groupLabels: Record<string, string> = {
  none: "No breakdown",
  status: "Status",
  origin: "Origin",
  team: "Team",
  model: "Model",
};

export function plainChart(c: ChartChoice) {
  return c.metric === "count" && c.by === "none" && c.view === "time";
}

function valueText(metric: string, v: number): string {
  if (metric === "duration") return formatMicros(Math.round(v));
  if (metric === "cost") return formatUSD(v.toFixed(6));
  if (metric === "tokens") return formatTokens(v);
  return Math.round(v).toLocaleString();
}

export function ChartControls({
  choice,
  metrics,
  onChange,
}: {
  choice: ChartChoice;
  // The metrics this reader may chart (cost only with cost visibility).
  metrics: string[];
  onChange: (next: ChartChoice) => void;
}) {
  return (
    <span className="traces-chart-controls">
      <label>
        <span className="sr-only">Chart metric</span>
        <select
          aria-label="Chart metric"
          value={choice.metric}
          onChange={(e) => onChange({ ...choice, metric: e.target.value })}
        >
          {metrics.map((m) => (
            <option key={m} value={m}>
              {metricLabels[m] ?? m}
            </option>
          ))}
        </select>
      </label>
      <label>
        <span className="sr-only">Chart breakdown</span>
        <select
          aria-label="Chart breakdown"
          value={choice.by}
          onChange={(e) => onChange({ ...choice, by: e.target.value })}
        >
          {Object.keys(groupLabels).map((g) => (
            <option key={g} value={g}>
              {groupLabels[g]}
            </option>
          ))}
        </select>
      </label>
      <label>
        <span className="sr-only">Chart form</span>
        <select
          aria-label="Chart form"
          value={choice.view}
          onChange={(e) =>
            onChange({ ...choice, view: e.target.value as "time" | "top" })
          }
        >
          <option value="time">Over time</option>
          <option value="top">Top list</option>
        </select>
      </label>
    </span>
  );
}

export function TraceChart({
  choice,
  question,
  tick,
  onTerm,
}: {
  choice: ChartChoice;
  // The list's question (scope, range, query) as a query string.
  question: string;
  tick: number;
  // Narrows the query to one group of the breakdown.
  onTerm: (field: string, value: string) => void;
}) {
  const [view, setView] = useState<ChartView | null>(null);
  const [error, setError] = useState("");

  useEffect(() => {
    const controller = new AbortController();
    const p = new URLSearchParams(question);
    p.set("metric", choice.metric);
    p.set("by", choice.by);
    api<ChartView>(`/traces/chart?${p}`, { signal: controller.signal })
      .then((r) => {
        setView(r);
        setError("");
      })
      .catch((e: Error) => {
        if (controller.signal.aborted) return;
        setView(null);
        setError(e.message);
      });
    return () => controller.abort();
  }, [question, choice.metric, choice.by, tick]);

  if (error)
    return (
      <p className="traces-chart-empty" role="status">
        Chart unavailable: {error}
      </p>
    );
  if (!view)
    return <div className="traces-chart is-loading" aria-busy="true" />;
  const layout = chartLayout(
    view.series ?? [],
    5,
    view.metric === "duration",
    choice.view === "time"
      ? { from: view.from, to: view.to, stepSeconds: view.step_seconds }
      : undefined,
  );
  const title = `${metricLabels[view.metric] ?? view.metric}${view.by === "none" ? "" : ` by ${groupLabels[view.by]?.toLowerCase() ?? view.by}`}`;
  if (!layout.series.length)
    return (
      <p className="traces-chart-empty" role="status">
        {title}: nothing in this range.
      </p>
    );
  const field = chartTerm(view.by);
  const legend = (
    <ul className="traces-chart-legend" aria-label={`${title}: totals`}>
      {layout.series.map((s) => (
        <li key={s.key}>
          <span
            className={`traces-series-swatch traces-series-${s.color}`}
            aria-hidden="true"
          />
          {field && !s.folded && s.key !== "" ? (
            <button
              type="button"
              className="traces-chart-key"
              title={`Filter by ${field}:${s.key}`}
              onClick={() => onTerm(field, s.key)}
            >
              {s.label}
            </button>
          ) : (
            <span className="traces-chart-key">{s.label}</span>
          )}
          <strong>{valueText(view.metric, s.total)}</strong>
        </li>
      ))}
    </ul>
  );
  if (choice.view === "top") {
    const peak = Math.max(...layout.series.map((s) => s.total), 0) || 1;
    return (
      <div className="traces-chart" data-chart="top">
        <ol className="traces-toplist" aria-label={`${title}: top list`}>
          {layout.series.map((s) => (
            <li key={s.key}>
              {field && !s.folded && s.key !== "" ? (
                <button
                  type="button"
                  className="traces-chart-key"
                  title={`Filter by ${field}:${s.key}`}
                  onClick={() => onTerm(field, s.key)}
                >
                  {s.label}
                </button>
              ) : (
                <span className="traces-chart-key">{s.label}</span>
              )}
              <span className="traces-toplist-track" aria-hidden="true">
                <span
                  className={`traces-toplist-bar traces-series-${s.color}`}
                  style={{ width: `${(s.total / peak) * 100}%` }}
                />
              </span>
              <strong>{valueText(view.metric, s.total)}</strong>
            </li>
          ))}
        </ol>
      </div>
    );
  }
  return (
    <div className="traces-chart" data-chart="time">
      <div
        className="traces-histogram traces-chart-bars"
        role="img"
        aria-label={`${title} over time, ${layout.buckets.length} intervals of ${view.step_seconds} s`}
      >
        {layout.buckets.map((b) => (
          <span
            key={b.at}
            className="traces-histogram-bar"
            title={`${localTime(b.at)}: ${b.parts
              .map(
                (p) =>
                  `${layout.series[p.series].label} ${valueText(view.metric, p.value)}`,
              )
              .join(", ")}`}
          >
            {b.parts.map((p) => (
              <span
                key={p.series}
                className={`traces-series-${layout.series[p.series].color}`}
                style={{ height: `${(p.value / layout.peak) * 100}%` }}
              />
            ))}
          </span>
        ))}
      </div>
      {legend}
    </div>
  );
}
