import { useEffect, useRef, useState } from "react";
import { chartOf, figure, type WidgetData } from "./dashboards.ts";

// The series colors are the validated five-color categorical palette of
// design-tokens/tokens.json (chart.eval-runs), in its fixed order. The
// palette separates neighbours, not every pair, so a series is never told
// by color alone: each has its own marker, a legend entry and a row of the
// table under the chart.
const palette = [
  "var(--color-chart-eval-runs-1)",
  "var(--color-chart-eval-runs-2)",
  "var(--color-chart-eval-runs-3)",
  "var(--color-chart-eval-runs-4)",
  "var(--color-chart-eval-runs-5)",
];

function Marker({
  shape,
  x,
  y,
  r,
  fill,
}: {
  shape: number;
  x: number;
  y: number;
  r: number;
  fill: string;
}) {
  switch (shape % 5) {
    case 1:
      return (
        <rect x={x - r} y={y - r} width={2 * r} height={2 * r} fill={fill} />
      );
    case 2:
      return (
        <path
          d={`M${x} ${y - r * 1.3}L${x + r * 1.3} ${y}L${x} ${y + r * 1.3}L${x - r * 1.3} ${y}Z`}
          fill={fill}
        />
      );
    case 3:
      return (
        <path
          d={`M${x} ${y - r * 1.2}L${x + r * 1.2} ${y + r}L${x - r * 1.2} ${y + r}Z`}
          fill={fill}
        />
      );
    case 4:
      return (
        <path
          d={`M${x - r} ${y - r}L${x + r} ${y + r}M${x + r} ${y - r}L${x - r} ${y + r}`}
          stroke={fill}
          strokeWidth={2}
          fill="none"
        />
      );
  }
  return <circle cx={x} cy={y} r={r} fill={fill} />;
}

function tick(t: number, span: number) {
  return new Date(t).toLocaleString(
    undefined,
    span <= 2 * 86_400_000
      ? { hour: "2-digit", minute: "2-digit" }
      : { month: "short", day: "numeric" },
  );
}

// DashboardChart draws a widget's series over time as lines or bars, with
// a legend, a value per bucket on hover or focus, and the same numbers as
// a table. A bucket without a value is a gap, never a zero.
export function DashboardChart({
  data,
  form,
  label,
}: {
  data: WidgetData;
  form: "line" | "bar";
  label: string;
}) {
  const box = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(0);
  const [active, setActive] = useState<number | null>(null);
  useEffect(() => {
    const el = box.current;
    if (!el) return;
    const measure = () => setWidth(Math.max(220, Math.floor(el.clientWidth)));
    measure();
    const observer =
      typeof ResizeObserver === "undefined"
        ? null
        : new ResizeObserver(measure);
    observer?.observe(el);
    return () => observer?.disconnect();
  }, []);
  const chart = chartOf(data);
  if (chart.empty)
    return (
      <p className="dash-chart-empty">
        No measurements reported in this range.
      </p>
    );
  const height = 200;
  const pad = { left: 46, right: 12, top: 12, bottom: 26 };
  const plotW = Math.max(1, width - pad.left - pad.right);
  const plotH = height - pad.top - pad.bottom;
  const n = chart.times.length;
  const first = chart.times[0];
  const last = chart.times[n - 1];
  const step = n > 1 ? (last - first) / (n - 1) : 3_600_000;
  // Each bucket owns a slot, so a bar and a line point sit over the same
  // instant.
  const slot = plotW / Math.max(1, n);
  const cx = (i: number) => pad.left + slot * (i + 0.5);
  const y = (v: number) => pad.top + plotH - (v / chart.top) * plotH;
  const yTicks = [0, chart.top / 2, chart.top];
  const tickCount = Math.max(2, Math.min(6, Math.floor(plotW / 90), n));
  const xTicks = Array.from({ length: tickCount }, (_, i) =>
    Math.round((i * (n - 1)) / Math.max(1, tickCount - 1)),
  ).filter((v, i, all) => all.indexOf(v) === i);
  const groupW = Math.max(2, slot * 0.72);
  const barW = Math.max(1, groupW / chart.series.length);
  const sparse = n <= 40;
  const tipLines =
    active === null
      ? []
      : chart.series.map(
          (s) => `${s.name}: ${figure(s.values[active], data.unit)}`,
        );
  return (
    <div className="dash-chart">
      <ul className="dash-legend" aria-label={`${label}: series`}>
        {chart.series.map((s, i) => (
          <li key={s.key + i}>
            <svg width="14" height="14" aria-hidden="true">
              <Marker shape={i} x={7} y={7} r={4} fill={palette[i % 5]} />
            </svg>
            <span>{s.name}</span>
          </li>
        ))}
      </ul>
      <div className="dash-plot" ref={box}>
        {/* Drawn only once measured: a guessed width made a grid parent
            grow to it on a phone and the page scrolled sideways. */}
        {width > 0 && (
          <svg
            width={width}
            height={height}
            role="img"
            aria-label={`${label}, ${form} chart`}
            className="dash-chart-svg"
            onMouseLeave={() => setActive(null)}
          >
            {yTicks.map((v) => (
              <g key={v}>
                <line
                  x1={pad.left}
                  x2={pad.left + plotW}
                  y1={y(v)}
                  y2={y(v)}
                  className={v === 0 ? "dash-baseline" : "dash-gridline"}
                />
                <text
                  x={pad.left - 6}
                  y={y(v) + 4}
                  textAnchor="end"
                  className="dash-tick"
                >
                  {figure(v, data.unit, true)}
                </text>
              </g>
            ))}
            {xTicks.map((i, k) => (
              <text
                key={i}
                x={cx(i)}
                y={height - 8}
                className="dash-tick"
                textAnchor={
                  k === 0 ? "start" : k === xTicks.length - 1 ? "end" : "middle"
                }
              >
                {tick(chart.times[i], last - first + step)}
              </text>
            ))}
            {form === "bar"
              ? chart.series.map((s, si) =>
                  s.values.map((v, i) =>
                    v === null || v === 0 ? null : (
                      <rect
                        key={`${si}-${i}`}
                        x={cx(i) - groupW / 2 + si * barW}
                        y={y(v)}
                        width={Math.max(1, barW - 1)}
                        height={Math.max(1, pad.top + plotH - y(v))}
                        fill={palette[si % 5]}
                      />
                    ),
                  ),
                )
              : chart.series.map((s, si) => {
                  // A gap ends a line: unknown is not zero.
                  const runs: string[] = [];
                  let open = false;
                  s.values.forEach((v, i) => {
                    if (v === null) {
                      open = false;
                      return;
                    }
                    runs.push(`${open ? "L" : "M"}${cx(i)} ${y(v)}`);
                    open = true;
                  });
                  return (
                    <g key={si}>
                      <path
                        d={runs.join("")}
                        fill="none"
                        stroke={palette[si % 5]}
                        strokeWidth={2}
                        strokeLinejoin="round"
                      />
                      {s.values.map((v, i) =>
                        v !== null &&
                        (sparse ||
                          i === s.values.length - 1 ||
                          s.values[i - 1] === null ||
                          s.values[i + 1] === null) ? (
                          <Marker
                            key={i}
                            shape={si}
                            x={cx(i)}
                            y={y(v)}
                            r={sparse ? 3 : 3.5}
                            fill={palette[si % 5]}
                          />
                        ) : null,
                      )}
                    </g>
                  );
                })}
            {active !== null && (
              <line
                x1={cx(active)}
                x2={cx(active)}
                y1={pad.top}
                y2={pad.top + plotH}
                className="dash-crosshair"
              />
            )}
            {chart.times.map((t, i) => (
              <rect
                key={t}
                className="dash-hit"
                x={pad.left + slot * i}
                y={pad.top}
                width={slot}
                height={plotH}
                tabIndex={0}
                aria-label={`${new Date(t).toLocaleString()}: ${chart.series
                  .map((s) => `${s.name} ${figure(s.values[i], data.unit)}`)
                  .join(", ")}`}
                onMouseEnter={() => setActive(i)}
                onFocus={() => setActive(i)}
                onBlur={() => setActive(null)}
              />
            ))}
          </svg>
        )}
        {active !== null && width > 0 && (
          <div
            className="dash-tip"
            role="tooltip"
            // Kept inside the card at either end of the axis.
            style={{
              left: Math.min(
                Math.max(cx(active), 90),
                Math.max(90, width - 90),
              ),
            }}
          >
            <strong>{new Date(chart.times[active]).toLocaleString()}</strong>
            {tipLines.map((line) => (
              <span key={line}>{line}</span>
            ))}
          </div>
        )}
      </div>
      <details className="dash-table">
        <summary>Show the numbers</summary>
        <div className="table-scroll">
          <table>
            <thead>
              <tr>
                <th>Time</th>
                {chart.series.map((s, i) => (
                  <th key={s.key + i}>{s.name}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {chart.times.map((t, i) => (
                <tr key={t}>
                  <td>{new Date(t).toLocaleString()}</td>
                  {chart.series.map((s, si) => (
                    <td key={si}>{figure(s.values[i], data.unit)}</td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </details>
    </div>
  );
}
