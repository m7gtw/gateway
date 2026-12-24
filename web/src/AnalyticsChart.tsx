import { useId, useState } from "react";
import { compact, number, time, type Report } from "./api";
import { denseTimeline, ratio } from "./analyticsQuery";

type Kind = "requests" | "tokens" | "latency" | "errors";
// The validated usage palette of design-tokens/tokens.json.
const palette = ["var(--color-chart-usage-1)", "var(--color-chart-usage-2)"];
export function AnalyticsChart({
  report,
  kind,
  title,
}: {
  report: Report;
  kind: Kind;
  title: string;
}) {
  const points = denseTimeline(report),
    [selected, setSelected] = useState<number | null>(null);
  const id = useId().replaceAll(":", "");
  const names =
    kind === "requests"
      ? ["Requests", "Errors"]
      : kind === "tokens"
        ? ["Input tokens", "Output tokens"]
        : kind === "latency"
          ? ["Average", "P95"]
          : ["Error rate"];
  const values = points.map((p) =>
    kind === "requests"
      ? [p.requests, p.errors]
      : kind === "tokens"
        ? p.token_reports
          ? [p.input_tokens ?? null, p.output_tokens ?? null]
          : [null, null]
        : kind === "latency"
          ? p.requests
            ? [p.average_latency_ms ?? null, p.p95_latency_ms ?? null]
            : [null, null]
          : [ratio(p.errors, p.requests)],
  );
  const finite = values
    .flat()
    .filter((x): x is number => x !== null && Number.isFinite(x));
  const max = Math.max(kind === "errors" ? 100 : 1, ...finite);
  const W = 760,
    H = 200,
    pad = 10;
  const x = (i: number) =>
    pad + (i * (W - 2 * pad)) / Math.max(1, points.length - 1);
  const y = (v: number) => H - pad - (v / max) * (H - 2 * pad);
  const format = (v: number | null) =>
    v === null
      ? "Not reported"
      : kind === "latency"
        ? number(Math.round(v)) + " ms"
        : kind === "errors"
          ? v.toFixed(1) + "%"
          : number(v);
  const active =
    selected === null
      ? Math.max(0, points.length - 1)
      : Math.min(selected, points.length - 1);
  return (
    <section className="panel analysis-chart" aria-label={title}>
      <div className="analysis-section-head">
        <h2>{title}</h2>
        <span className="muted">
          {kind === "latency"
            ? "End-to-end · ms"
            : kind === "errors"
              ? "% of stored requests"
              : "Persisted usage"}
        </span>
      </div>
      {names.length > 1 && (
        <div className="analysis-chart-legend">
          {names.map((name, i) => (
            <span key={name}>
              <i style={{ background: palette[i] }} />
              {name}
            </span>
          ))}
        </div>
      )}
      {!finite.length ? (
        <div className="analysis-chart-empty">
          No measurements reported in this interval.
        </div>
      ) : (
        <div className="analysis-plot">
          <div className="analysis-axis">
            <span>{compact(max)}</span>
            <span>{compact(max / 2)}</span>
            <span>0</span>
          </div>
          <svg
            viewBox={"0 0 " + W + " " + H}
            preserveAspectRatio="none"
            role="img"
            aria-label={title + " chart"}
            tabIndex={0}
            onKeyDown={(e) => {
              if (["ArrowLeft", "ArrowRight"].includes(e.key)) {
                e.preventDefault();
                setSelected(
                  Math.max(
                    0,
                    Math.min(
                      points.length - 1,
                      active + (e.key === "ArrowRight" ? 1 : -1),
                    ),
                  ),
                );
              }
            }}
            onPointerMove={(e) => {
              const r = e.currentTarget.getBoundingClientRect();
              setSelected(
                Math.max(
                  0,
                  Math.min(
                    points.length - 1,
                    Math.round(
                      ((e.clientX - r.left) / r.width) * (points.length - 1),
                    ),
                  ),
                ),
              );
            }}
          >
            <defs>
              {names.map((_, i) => (
                <linearGradient key={i} id={id + i} x1="0" y1="0" x2="0" y2="1">
                  <stop offset="0%" stopColor={palette[i]} stopOpacity=".22" />
                  <stop offset="100%" stopColor={palette[i]} stopOpacity="0" />
                </linearGradient>
              ))}
            </defs>
            {[0, 0.5, 1].map((n) => (
              <line
                key={n}
                x1="0"
                x2={W}
                y1={y(max * n)}
                y2={y(max * n)}
                stroke="var(--color-line)"
                strokeDasharray="4 6"
              />
            ))}
            {names.map((_, series) => {
              let drawing = false;
              const coords = values
                .map((v, i) => {
                  if (v[series] === null || v[series] === undefined) {
                    drawing = false;
                    return "";
                  }
                  const p = (drawing ? "L" : "M") + x(i) + "," + y(v[series]!);
                  drawing = true;
                  return p;
                })
                .join(" ");
              return (
                <g key={series}>
                  <path
                    d={coords}
                    fill="none"
                    stroke={palette[series]}
                    strokeWidth="2.5"
                    vectorEffect="non-scaling-stroke"
                  />
                  {values.map((v, i) =>
                    v[series] !== null &&
                    v[series] !== undefined &&
                    ((values[i - 1]?.[series] == null &&
                      values[i + 1]?.[series] == null) ||
                      selected === i) ? (
                      <circle
                        key={i}
                        cx={x(i)}
                        cy={y(v[series]!)}
                        r="4"
                        fill={palette[series]}
                      />
                    ) : null,
                  )}
                </g>
              );
            })}
            {selected !== null && (
              <line
                x1={x(active)}
                x2={x(active)}
                y1="0"
                y2={H}
                stroke="var(--color-text-soft)"
                strokeDasharray="3 4"
              />
            )}
          </svg>
        </div>
      )}
      <div className="analysis-chart-dates">
        <span>{time(report.from)}</span>
        <span>{time(report.to)}</span>
      </div>
      {points[active] && (
        <div className="analysis-chart-readout" aria-live="polite">
          <time>{time(points[active].time)}</time>
          {names.map((name, i) => (
            <span key={name}>
              {name} <strong>{format(values[active]?.[i] ?? null)}</strong>
            </span>
          ))}
        </div>
      )}
    </section>
  );
}
