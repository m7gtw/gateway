import { useEffect, useRef, useState } from "react";
import "./dataDisplay.css";

export type TimeBucket = {
  at: string;
  value: number;
  detail?: string;
  // The bucket's value split into parts, drawn stacked in partColors
  // order (pass, fail, …); their sum is value.
  parts?: number[];
};
// A moment marked on the time axis (a version's first result).
export type TimeMarker = { at: string; label: string };

const steps: Record<string, number> = {
  hour: 3_600_000,
  day: 86_400_000,
  week: 7 * 86_400_000,
};

// A round axis top: 1, 2 or 5 times a power of ten.
function niceMax(v: number) {
  if (v <= 1) return 1;
  const p = 10 ** Math.floor(Math.log10(v));
  return [1, 2, 5, 10].map((m) => m * p).find((m) => m >= v)!;
}

// TimeSeriesChart draws counts per time bucket with a time axis, a value
// axis and a tooltip per bucket. The score trend used to be a
// row of unlabelled bars: with one day of data it was a single bar pinned
// to the right edge and nothing said which day or how many. A series with
// one non-empty bucket is drawn as a labelled point.
export function TimeSeriesChart({
  label,
  buckets,
  from,
  to,
  interval,
  unit,
  color = "var(--color-chart-eval-trend-bar)",
  partColors,
  markers = [],
}: {
  label: string;
  buckets: TimeBucket[];
  from: string;
  to: string;
  interval: string;
  unit: string;
  color?: string;
  partColors?: string[];
  markers?: TimeMarker[];
}) {
  const box = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(0);
  const [tip, setTip] = useState<{ x: number; y: number; text: string } | null>(
    null,
  );
  useEffect(() => {
    const el = box.current;
    if (!el) return;
    const measure = () => setWidth(Math.max(200, Math.floor(el.clientWidth)));
    measure();
    const observer =
      typeof ResizeObserver === "undefined"
        ? null
        : new ResizeObserver(measure);
    observer?.observe(el);
    return () => observer?.disconnect();
  }, []);
  const height = 170;
  const pad = { left: 36, right: 12, top: 18, bottom: 26 };
  const start = Date.parse(from);
  const end = Math.max(Date.parse(to), start + 1);
  const step = steps[interval] ?? steps.day;
  const plotW = width - pad.left - pad.right;
  const plotH = height - pad.top - pad.bottom;
  const x = (t: number) => pad.left + ((t - start) / (end - start)) * plotW;
  const top = niceMax(Math.max(0, ...buckets.map((b) => b.value)));
  const y = (v: number) => pad.top + plotH - (v / top) * plotH;
  const barW = Math.max(3, Math.min(28, (step / (end - start)) * plotW - 2));
  const filled = buckets.filter((b) => b.value > 0);
  const single = filled.length === 1;
  const fmt = (t: number) =>
    new Date(t).toLocaleString(
      undefined,
      interval === "hour"
        ? { hour: "2-digit", minute: "2-digit" }
        : { month: "short", day: "numeric" },
    );
  const tickCount = Math.max(2, Math.min(6, Math.floor(plotW / 90)));
  const xTicks = Array.from(
    { length: tickCount },
    (_, i) => start + ((end - start) * i) / (tickCount - 1),
  );
  const yTicks = [0, top / 2, top].filter(
    (v, i, all) => all.indexOf(v) === i && (top >= 2 || v !== top / 2),
  );
  const center = (b: TimeBucket) =>
    Math.min(x(Date.parse(b.at) + step / 2), pad.left + plotW);
  const text = (b: TimeBucket) =>
    `${new Date(b.at).toLocaleString()}: ${b.value} ${unit}${b.detail ? `, ${b.detail}` : ""}`;
  return (
    <div className="ts-chart" ref={box}>
      {/* Drawn only once measured: a guessed width made a grid parent
          grow to it on a phone and the page scrolled sideways. */}
      {width > 0 && (
        <svg
          width={width}
          height={height}
          role="img"
          aria-label={label}
          className="ts-chart-svg"
        >
          <g className="ts-axis ts-axis-y">
            {yTicks.map((v) => (
              <g key={v}>
                <line
                  x1={pad.left}
                  x2={pad.left + plotW}
                  y1={y(v)}
                  y2={y(v)}
                  className={v === 0 ? "ts-baseline" : "ts-grid"}
                />
                <text x={pad.left - 6} y={y(v) + 4} textAnchor="end">
                  {Number.isInteger(v) ? v : v.toFixed(1)}
                </text>
              </g>
            ))}
          </g>
          <g className="ts-axis ts-axis-x">
            {xTicks.map((t, i) => (
              <text
                key={t}
                x={x(t)}
                y={height - 8}
                textAnchor={
                  i === 0 ? "start" : i === xTicks.length - 1 ? "end" : "middle"
                }
              >
                {fmt(t)}
              </text>
            ))}
          </g>
          {markers
            .filter((m) => {
              const t = Date.parse(m.at);
              return t >= start && t <= end;
            })
            .map((m) => (
              <g key={m.label + m.at} className="ts-marker">
                <line
                  x1={x(Date.parse(m.at))}
                  x2={x(Date.parse(m.at))}
                  y1={pad.top - 4}
                  y2={pad.top + plotH}
                />
                <text
                  x={x(Date.parse(m.at))}
                  y={pad.top - 7}
                  textAnchor={
                    x(Date.parse(m.at)) > pad.left + plotW - 30
                      ? "end"
                      : "start"
                  }
                >
                  {m.label}
                </text>
              </g>
            ))}
          {partColors ? (
            filled.map((b) => {
              let below = 0;
              return (b.parts ?? [b.value]).map((part, i) => {
                const y0 = y(below);
                below += part;
                return part > 0 ? (
                  <rect
                    key={`${b.at}-${i}`}
                    className="ts-bar"
                    x={center(b) - barW / 2}
                    y={y(below)}
                    width={barW}
                    height={Math.max(1, y0 - y(below))}
                    fill={partColors[i] ?? color}
                  />
                ) : null;
              });
            })
          ) : single ? (
            <g className="ts-point">
              <circle
                cx={center(filled[0])}
                cy={y(filled[0].value)}
                r={5}
                fill={color}
              />
              <text
                x={center(filled[0])}
                y={y(filled[0].value) - 9}
                textAnchor={
                  center(filled[0]) > pad.left + plotW - 40 ? "end" : "middle"
                }
              >
                {filled[0].value} {unit}
              </text>
            </g>
          ) : (
            filled.map((b) => (
              <rect
                key={b.at}
                className="ts-bar"
                x={center(b) - barW / 2}
                y={y(b.value)}
                width={barW}
                height={Math.max(1, pad.top + plotH - y(b.value))}
                rx={2}
                fill={color}
              />
            ))
          )}
          {buckets.map((b) => {
            const cx = center(b);
            const hit = Math.max(barW, 8);
            return (
              <rect
                key={`hit-${b.at}`}
                className="ts-hit"
                x={cx - hit / 2}
                y={pad.top}
                width={hit}
                height={plotH}
                tabIndex={b.value > 0 ? 0 : -1}
                aria-label={text(b)}
                onMouseEnter={() =>
                  setTip({ x: cx, y: y(b.value), text: text(b) })
                }
                onFocus={() => setTip({ x: cx, y: y(b.value), text: text(b) })}
                onMouseLeave={() => setTip(null)}
                onBlur={() => setTip(null)}
              />
            );
          })}
        </svg>
      )}
      {tip && (
        <div
          className="ts-chart-tip"
          role="tooltip"
          // Kept inside the card: a tooltip of the last bucket overflowed it.
          style={{
            left: Math.min(Math.max(tip.x, 100), width - 100),
            top: tip.y,
          }}
        >
          {tip.text}
        </div>
      )}
    </div>
  );
}
