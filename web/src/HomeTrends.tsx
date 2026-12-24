import { useId, useMemo, useState } from "react";
import { compact, number } from "./api";
import { dashboardUSD, formatUSD } from "./format";
import { Help } from "./Help";
import { useHomeQuery } from "./useHomeQuery";

// Small line charts of the Home page: how each total moved over the period.
// One query, bucketed by minute (1h), hour (24h, 7d) or day (30d), the same data and
// checks as the Usage screen. A bucket with no request is a real zero for
// counts; latency and cost have no value there (a gap), never a zero.

type Series = { name: string; color: string; values: (number | null)[] };

// The console's validated usage palette (design-tokens), in fixed order.
const SERIES_1 = "var(--color-chart-usage-1)";
const SERIES_2 = "var(--color-chart-usage-2)";
const ERRORS = "var(--color-chart-home-trend-errors)";

function trendPath(from: string, to: string, bucket: string, cost: boolean) {
  const metrics = [
    "requests",
    "errors",
    "total_tokens",
    "p95_latency_ms",
    "p99_latency_ms",
    ...(cost ? ["cost_usd"] : []),
  ].join(",");
  const query = new URLSearchParams({
    from,
    to,
    bucket,
    timezone: Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC",
    metrics,
    order_by: "bucket",
    order: "asc",
    limit: "500",
  });
  return `/analytics/query?${query}`;
}

// Monotone cubic interpolation (Fritsch–Carlson) through the points of one
// run: the curve stays between neighbouring values.
function monotone(points: [number, number][]): string {
  const n = points.length;
  if (n === 0) return "";
  if (n === 1) return `M${points[0][0].toFixed(1)},${points[0][1].toFixed(1)}`;
  const dx: number[] = [];
  const slope: number[] = [];
  for (let i = 0; i < n - 1; i++) {
    dx[i] = points[i + 1][0] - points[i][0];
    slope[i] = (points[i + 1][1] - points[i][1]) / (dx[i] || 1);
  }
  const tangent: number[] = [slope[0]];
  for (let i = 1; i < n - 1; i++)
    tangent[i] =
      slope[i - 1] * slope[i] <= 0 ? 0 : (slope[i - 1] + slope[i]) / 2;
  tangent[n - 1] = slope[n - 2];
  for (let i = 0; i < n - 1; i++) {
    if (slope[i] === 0) {
      tangent[i] = 0;
      tangent[i + 1] = 0;
      continue;
    }
    const a = tangent[i] / slope[i];
    const b = tangent[i + 1] / slope[i];
    const h = a * a + b * b;
    if (h > 9) {
      const t = 3 / Math.sqrt(h);
      tangent[i] = t * a * slope[i];
      tangent[i + 1] = t * b * slope[i];
    }
  }
  let d = `M${points[0][0].toFixed(1)},${points[0][1].toFixed(1)}`;
  for (let i = 0; i < n - 1; i++) {
    const [x0, y0] = points[i];
    const [x1, y1] = points[i + 1];
    const h = dx[i] / 3;
    d += `C${(x0 + h).toFixed(1)},${(y0 + tangent[i] * h).toFixed(1)} ${(x1 - h).toFixed(1)},${(y1 - tangent[i + 1] * h).toFixed(1)} ${x1.toFixed(1)},${y1.toFixed(1)}`;
  }
  return d;
}

function Spark({
  title,
  help,
  series,
  times,
  bucket,
  format,
  total,
}: {
  title: string;
  help?: string;
  series: Series[];
  times: number[];
  bucket: string;
  format: (v: number) => string;
  total?: string;
}) {
  const [hover, setHover] = useState<number | null>(null);
  const id = useId();
  const W = 240;
  const H = 64;
  const pad = 4;
  const finite = series
    .flatMap((s) => s.values)
    .filter((v): v is number => v !== null && Number.isFinite(v));
  const max = Math.max(1, ...finite);
  const x = (i: number) =>
    pad + (i * (W - 2 * pad)) / Math.max(1, times.length - 1);
  const y = (v: number) => H - pad - (v / max) * (H - 2 * pad);
  // A smooth line (monotone cubic: it never overshoots a value, so it never
  // dips below zero or invents a peak) that breaks where a value is missing,
  // so a gap reads as "no data".
  const path = (values: (number | null)[]) => {
    const runs: [number, number][][] = [];
    let run: [number, number][] = [];
    values.forEach((v, i) => {
      if (v === null || !Number.isFinite(v)) {
        if (run.length) runs.push(run);
        run = [];
        return;
      }
      run.push([x(i), y(v)]);
    });
    if (run.length) runs.push(run);
    return runs.map(monotone).join("");
  };
  const when = (t: number) =>
    new Date(t).toLocaleString(undefined, {
      month: "short",
      day: "numeric",
      ...(bucket !== "day" ? { hour: "2-digit", minute: "2-digit" } : {}),
    });
  const empty = finite.length === 0;
  return (
    <section className="panel home-trend" aria-label={title}>
      <div className="home-trend-head">
        <span className="home-trend-title">
          {title}
          {help && <Help>{help}</Help>}
        </span>
        {series.length > 1 ? (
          <span className="home-trend-legend">
            {series.map((s) => (
              <span key={s.name}>
                <i style={{ background: s.color }} aria-hidden="true" />
                {s.name}
              </span>
            ))}
          </span>
        ) : (
          total && <span className="home-trend-total">{total}</span>
        )}
      </div>
      {empty ? (
        <p className="home-muted home-trend-empty">No data in this period.</p>
      ) : (
        <div
          className="home-trend-plot"
          onMouseLeave={() => setHover(null)}
          onMouseMove={(e) => {
            const box = e.currentTarget.getBoundingClientRect();
            const ratio = (e.clientX - box.left) / box.width;
            setHover(
              Math.max(
                0,
                Math.min(
                  times.length - 1,
                  Math.round(ratio * (times.length - 1)),
                ),
              ),
            );
          }}
        >
          <svg
            viewBox={`0 0 ${W} ${H}`}
            preserveAspectRatio="none"
            role="img"
            aria-labelledby={id}
          >
            <title id={id}>
              {title} over the period, from {when(times[0])} to{" "}
              {when(times[times.length - 1])}
            </title>
            <line
              className="home-trend-base"
              x1={pad}
              x2={W - pad}
              y1={H - pad}
              y2={H - pad}
            />
            {series.map((s) => (
              <path
                key={s.name}
                d={path(s.values)}
                fill="none"
                stroke={s.color}
                strokeWidth={2}
                strokeLinejoin="round"
                strokeLinecap="round"
                vectorEffect="non-scaling-stroke"
              />
            ))}
            {hover !== null && (
              <line
                className="home-trend-cursor"
                x1={x(hover)}
                x2={x(hover)}
                y1={pad}
                y2={H - pad}
                vectorEffect="non-scaling-stroke"
              />
            )}
          </svg>
          {series.map((s) =>
            s.values.map((v, i) =>
              v !== null &&
              Number.isFinite(v) &&
              (i === 0 || s.values[i - 1] === null) &&
              (i === s.values.length - 1 || s.values[i + 1] === null) ? (
                // A value with no neighbour has no line: it shows as a dot,
                // drawn in HTML so the stretched plot does not flatten it.
                <span
                  key={`${s.name}-${i}`}
                  className="home-trend-dot"
                  style={{
                    left: `${(x(i) / W) * 100}%`,
                    top: `${(y(v) / H) * 100}%`,
                    background: s.color,
                  }}
                  aria-hidden="true"
                />
              ) : null,
            ),
          )}
          {hover !== null && (
            <div
              className="home-trend-tip"
              role="tooltip"
              style={{
                left: `${(x(hover) / W) * 100}%`,
                transform: `translateX(${x(hover) > W / 2 ? "-100%" : "0"})`,
              }}
            >
              <strong>{when(times[hover])}</strong>
              {series.map((s) => (
                <span key={s.name}>
                  {series.length > 1 && (
                    <i style={{ background: s.color }} aria-hidden="true" />
                  )}
                  {series.length > 1 ? `${s.name} ` : ""}
                  {s.values[hover] === null
                    ? "no data"
                    : format(s.values[hover] as number)}
                </span>
              ))}
            </div>
          )}
        </div>
      )}
    </section>
  );
}

export function HomeTrends({
  from,
  to,
  period,
  cost,
}: {
  from?: string;
  to?: string;
  period: string;
  cost: boolean;
}) {
  const bucket = period === "1h" ? "minute" : period === "30d" ? "day" : "hour";
  const { data } = useHomeQuery(
    from && to ? trendPath(from, to, bucket, cost) : null,
  );
  const points = useMemo(() => {
    if (!data || !from || !to) return null;
    const col = (name: string) => data.columns.indexOf(name);
    const at = new Map<number, (string | number | null)[]>();
    for (const row of data.rows) {
      const t = Date.parse(String(row[col("bucket")]));
      if (Number.isFinite(t)) at.set(t, row);
    }
    // Every bucket of the range, so a quiet minute, hour or day is on the line.
    const step =
      bucket === "minute" ? 60_000 : bucket === "hour" ? 3600_000 : 86400_000;
    const known = [...at.keys()].sort((a, b) => a - b);
    const first = known[0] ?? Date.parse(from);
    const start = Date.parse(from);
    let t0 = first;
    while (t0 - step >= start) t0 -= step;
    const times: number[] = [];
    for (let t = t0; t <= Date.parse(to); t += step) times.push(t);
    const near = (t: number) => {
      // Buckets keep their local offset: match within half a step.
      for (const k of known) if (Math.abs(k - t) < step / 2) return at.get(k);
      return undefined;
    };
    const pick = (
      row: (string | number | null)[] | undefined,
      name: string,
    ) => {
      const i = col(name);
      const v = row && i >= 0 ? row[i] : null;
      return v === null || v === undefined || v === "" ? null : Number(v);
    };
    const rows = times.map(near);
    const count = (name: string) =>
      rows.map((r) => (r ? (pick(r, name) ?? 0) : 0));
    const measured = (name: string) =>
      rows.map((r) => (r ? pick(r, name) : null));
    return {
      times,
      requests: count("requests"),
      errors: count("errors"),
      tokens: count("total_tokens"),
      p95: measured("p95_latency_ms"),
      p99: measured("p99_latency_ms"),
      cost: cost ? measured("cost_usd") : null,
    };
  }, [data, from, to, bucket, cost]);
  if (!points || points.times.length < 2) return null;
  const sum = (v: (number | null)[]) =>
    v.reduce<number>((n, x) => n + (x ?? 0), 0);
  const ms = (v: number) => `${number(Math.round(v))} ms`;
  return (
    <div className="home-trends" aria-label="Trends">
      <Spark
        title="Spend"
        help={
          cost
            ? "Known cost per bucket: requests without a price are not counted as zero."
            : "Not measured: usage valuation is off."
        }
        series={[
          {
            name: "Spend",
            color: SERIES_1,
            values: points.cost ?? points.times.map(() => null),
          },
        ]}
        times={points.times}
        bucket={bucket}
        format={(v) => formatUSD(String(v))}
        total={
          points.cost && points.cost.some((v) => v !== null)
            ? dashboardUSD(sum(points.cost)).text
            : undefined
        }
      />
      <Spark
        title="Requests"
        series={[
          { name: "Requests", color: SERIES_1, values: points.requests },
        ]}
        times={points.times}
        bucket={bucket}
        format={(v) => number(v)}
        total={number(sum(points.requests))}
      />
      <Spark
        title="Tokens"
        series={[{ name: "Tokens", color: SERIES_1, values: points.tokens }]}
        times={points.times}
        bucket={bucket}
        format={(v) => compact(v)}
        total={compact(sum(points.tokens))}
      />
      <Spark
        title="Latency"
        help="The 95th and 99th percentile of request latency in each bucket."
        series={[
          { name: "p95", color: SERIES_1, values: points.p95 },
          { name: "p99", color: SERIES_2, values: points.p99 },
        ]}
        times={points.times}
        bucket={bucket}
        format={ms}
      />
      <Spark
        title="Errors"
        series={[{ name: "Errors", color: ERRORS, values: points.errors }]}
        times={points.times}
        bucket={bucket}
        format={(v) => number(v)}
        total={number(sum(points.errors))}
      />
    </div>
  );
}
