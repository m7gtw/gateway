import { useEffect, useRef, useState } from "react";
import { number } from "./api";

// Comparison charts: the
// average of each score per run, the distribution of each score and of
// latency with bins shared by every run, and tokens per run. A run keeps its
// color (the order it was selected in) whatever the baseline; the five
// colors were validated for color blindness and contrast on the console
// surface, so do not swap a single color. They are the eval-runs palette
// of design-tokens/tokens.json. Each chart has a data table.

const runColors = [
  "var(--color-chart-eval-runs-1)",
  "var(--color-chart-eval-runs-2)",
  "var(--color-chart-eval-runs-3)",
  "var(--color-chart-eval-runs-4)",
  "var(--color-chart-eval-runs-5)",
];

type ChartBin = {
  label?: string;
  lower?: number;
  upper?: number;
  counts: Record<string, number>;
};
type CompareChart = { data_type: string; bins: ChartBin[] };
export type CompareCharts = {
  scores: Record<string, CompareChart>;
  latency?: CompareChart;
};
type ChartRun = {
  id: string;
  name: string;
  input_tokens: number;
  output_tokens: number;
  p50_latency_ms?: number;
  p95_latency_ms?: number;
  scores: Record<string, { data_type: string; avg?: number }>;
};

const short = (v: number) =>
  Math.abs(v) >= 1000 ? number(Math.round(v)) : String(+v.toFixed(2));
const binLabel = (b: ChartBin) =>
  b.label ??
  (b.lower === b.upper
    ? short(b.lower ?? 0)
    : `${short(b.lower ?? 0)}–${short(b.upper ?? 0)}`);

// The width of a chart's plot, measured, so the axis can thin its labels
// and a narrow card can switch to horizontal bars.
function useWidth() {
  const ref = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(0);
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const measure = () => setWidth(el.clientWidth);
    measure();
    const observer =
      typeof ResizeObserver === "undefined"
        ? null
        : new ResizeObserver(measure);
    observer?.observe(el);
    return () => observer?.disconnect();
  }, []);
  return [ref, width] as const;
}

// Below this plot width a histogram is drawn sideways: one labelled row
// per bin, so no bin label has to fit under a column a few pixels wide.
const HORIZONTAL_BELOW = 360;

type Tip = { text: string; left: number; top: number } | null;

function Bar({
  value,
  peak,
  color,
  label,
  vertical,
  onTip,
}: {
  value: number;
  peak: number;
  color: string;
  label: string;
  vertical?: boolean;
  onTip: (tip: Tip) => void;
}) {
  const size = `${peak > 0 ? Math.max(0, (value / peak) * 100) : 0}%`;
  const show = (e: React.SyntheticEvent<HTMLElement>) => {
    const box = e.currentTarget.getBoundingClientRect();
    const card = e.currentTarget
      .closest(".evals-chart")!
      .getBoundingClientRect();
    onTip({
      text: label,
      left: box.left - card.left + box.width / 2,
      top: box.top - card.top,
    });
  };
  return (
    <span
      className="evals-chart-hit"
      role="img"
      aria-label={label}
      tabIndex={0}
      onMouseEnter={show}
      onFocus={show}
      onMouseLeave={() => onTip(null)}
      onBlur={() => onTip(null)}
    >
      <b
        style={{
          background: color,
          ...(vertical ? { height: size } : { width: size }),
        }}
      />
    </span>
  );
}

function Card({
  title,
  note,
  children,
  table,
}: {
  title: string;
  note?: string;
  children: (onTip: (t: Tip) => void) => React.ReactNode;
  table: React.ReactNode;
}) {
  const [tip, setTip] = useState<Tip>(null);
  return (
    <figure className="evals-chart" aria-label={title} data-layout-panel>
      <figcaption>
        <strong>{title}</strong>
        {note && <small>{note}</small>}
      </figcaption>
      <div className="evals-chart-plot">{children(setTip)}</div>
      {tip && (
        <div
          className="evals-chart-tip"
          role="tooltip"
          style={{ left: tip.left, top: tip.top }}
        >
          {tip.text}
        </div>
      )}
      <details>
        <summary>Data</summary>
        {table}
      </details>
    </figure>
  );
}

// PerRun draws one horizontal bar per run, its value labelled at the end.
function PerRun({
  title,
  note,
  runs,
  value,
  format,
  peak,
}: {
  title: string;
  note?: string;
  runs: ChartRun[];
  value: (r: ChartRun) => number | undefined;
  format: (v: number) => string;
  peak?: number;
}) {
  const values = runs.map(value);
  const top = peak ?? Math.max(0, ...values.map((v) => v ?? 0));
  return (
    <Card
      title={title}
      note={note}
      table={
        <table className="evals-chart-data">
          <tbody>
            {runs.map((r, i) => (
              <tr key={r.id}>
                <th>{r.name}</th>
                <td>{values[i] === undefined ? "—" : format(values[i]!)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      }
    >
      {(onTip) =>
        runs.map((r, i) => (
          <div className="evals-chart-row" key={r.id}>
            <span title={r.name}>{r.name}</span>
            <i>
              {values[i] !== undefined && (
                <Bar
                  value={values[i]!}
                  peak={top}
                  color={runColors[i]}
                  label={`${r.name}: ${format(values[i]!)}`}
                  onTip={onTip}
                />
              )}
            </i>
            <small>{values[i] === undefined ? "—" : format(values[i]!)}</small>
          </div>
        ))
      }
    </Card>
  );
}

// Distribution draws grouped vertical bars: one group per shared bin, one
// bar per run.
function Distribution({
  title,
  note,
  runs,
  chart,
}: {
  title: string;
  note?: string;
  runs: ChartRun[];
  chart: CompareChart;
}) {
  const peak = Math.max(
    1,
    ...chart.bins.flatMap((b) => runs.map((r) => b.counts[r.id] ?? 0)),
  );
  const [ref, width] = useWidth();
  // Every label whole, never cut to "3–…": when the bins are
  // too narrow for their labels, only every n-th bin is labelled; the
  // tooltip and the data table name every bin.
  const longest = Math.max(1, ...chart.bins.map((b) => binLabel(b).length));
  const every = Math.max(
    1,
    Math.ceil((longest * 7 + 12) / Math.max(1, width / chart.bins.length)),
  );
  return (
    <Card
      title={title}
      note={note}
      table={
        <table className="evals-chart-data">
          <thead>
            <tr>
              <th>Bin</th>
              {runs.map((r) => (
                <th key={r.id}>{r.name}</th>
              ))}
            </tr>
          </thead>
          <tbody>
            {chart.bins.map((b) => (
              <tr key={binLabel(b)}>
                <th>{binLabel(b)}</th>
                {runs.map((r) => (
                  <td key={r.id}>{b.counts[r.id] ?? 0}</td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      }
    >
      {(onTip) => (
        <div ref={ref}>
          {width > 0 && width < HORIZONTAL_BELOW ? (
            <div className="evals-hist-rows">
              {chart.bins.map((b) => (
                <div className="evals-hist-bin" key={binLabel(b)}>
                  <small>{binLabel(b)}</small>
                  {runs.map((r, i) => (
                    <div className="evals-chart-row evals-hist-bar" key={r.id}>
                      <i>
                        <Bar
                          value={b.counts[r.id] ?? 0}
                          peak={peak}
                          color={runColors[i]}
                          label={`${r.name} · ${binLabel(b)}: ${b.counts[r.id] ?? 0} items`}
                          onTip={onTip}
                        />
                      </i>
                      <small>{b.counts[r.id] ?? 0}</small>
                    </div>
                  ))}
                </div>
              ))}
            </div>
          ) : (
            <>
              <div className="evals-chart-columns">
                {chart.bins.map((b) => (
                  <div className="evals-chart-group" key={binLabel(b)}>
                    {runs.map((r, i) => (
                      <Bar
                        key={r.id}
                        vertical
                        value={b.counts[r.id] ?? 0}
                        peak={peak}
                        color={runColors[i]}
                        label={`${r.name} · ${binLabel(b)}: ${b.counts[r.id] ?? 0} items`}
                        onTip={onTip}
                      />
                    ))}
                  </div>
                ))}
              </div>
              <div className="evals-chart-axis" aria-hidden="true">
                {chart.bins.map((b, i) => (
                  <span key={binLabel(b)}>
                    {i % every === 0 ? binLabel(b) : ""}
                  </span>
                ))}
              </div>
            </>
          )}
        </div>
      )}
    </Card>
  );
}

export function ComparisonCharts({
  runs,
  charts,
  baseline,
}: {
  runs: ChartRun[];
  charts: CompareCharts;
  baseline: string;
}) {
  const names = Object.keys(charts.scores).sort();
  return (
    <section className="evals-charts" aria-label="Comparison charts">
      <div className="evals-chart-legend" aria-label="Runs">
        {runs.map((r, i) => (
          <span key={r.id}>
            <i style={{ background: runColors[i] }} />
            {r.name}
            {r.id === baseline ? " (baseline)" : ""}
          </span>
        ))}
      </div>
      <div className="evals-chart-grid">
        {names.map((n) => {
          const chart = charts.scores[n];
          const numeric =
            chart.data_type === "numeric" || chart.data_type === "boolean";
          const hasAvg =
            numeric && runs.some((r) => r.scores[n]?.avg !== undefined);
          const upper = chart.bins.at(-1)?.upper;
          return (
            <div className="evals-chart-pair" key={n}>
              {hasAvg && (
                <PerRun
                  title={`${n} · average`}
                  note={
                    chart.data_type === "boolean"
                      ? "share of true"
                      : "mean of the values"
                  }
                  runs={runs}
                  value={(r) => r.scores[n]?.avg}
                  format={(v) =>
                    chart.data_type === "boolean"
                      ? `${Math.round(v * 100)}%`
                      : short(v)
                  }
                  peak={
                    chart.data_type === "boolean"
                      ? 1
                      : Math.max(
                          upper ?? 0,
                          ...runs.map((r) => r.scores[n]?.avg ?? 0),
                        )
                  }
                />
              )}
              <Distribution
                title={`${n} · distribution`}
                note="items per bin, bins shared by every run"
                runs={runs}
                chart={chart}
              />
            </div>
          );
        })}
        {charts.latency && (
          <div className="evals-chart-pair">
            <PerRun
              title="Latency · p95"
              note="completed items"
              runs={runs}
              value={(r) => r.p95_latency_ms}
              format={(v) => `${number(Math.round(v))} ms`}
            />
            <Distribution
              title="Latency · distribution"
              note="ms, completed items"
              runs={runs}
              chart={charts.latency}
            />
          </div>
        )}
        <div className="evals-chart-pair">
          <PerRun
            title="Tokens"
            note="input + output"
            runs={runs}
            value={(r) => r.input_tokens + r.output_tokens}
            format={(v) => number(v)}
          />
        </div>
      </div>
    </section>
  );
}
