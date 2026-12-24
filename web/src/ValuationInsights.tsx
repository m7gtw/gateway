import { Help } from "./Help";
import { useState } from "react";
import { number, time } from "./api";
import type { ValuationReport } from "./UsageValuationPanel";

// Plot ratios only. The monetary amounts and totals retain the exact decimal
// strings returned by PostgreSQL; this function never sums money as a float.
function units(raw: string | null) {
  if (raw === null || !/^\d{1,40}(?:\.\d{1,24})?$/.test(raw)) return null;
  const [whole, fraction = ""] = raw.split(".");
  return BigInt(whole + fraction.padEnd(24, "0"));
}
const exactAmount = (raw: string | null) =>
  raw === null
    ? "Unknown"
    : raw.includes(".")
      ? raw.replace(/0+$/, "").replace(/\.$/, "")
      : raw;

export function ValuationInsights({
  data,
  from,
  to,
}: {
  data: ValuationReport;
  from: string;
  to: string;
}) {
  const [group, setGroup] = useState<
    "by_model" | "by_team" | "by_provider" | "by_tag"
  >("by_model");
  const [selected, setSelected] = useState<number | null>(null);
  const step = (data.bucket_seconds || 3600) * 1000;
  const observed = new Map(
    (data.timeline || []).map((p) => [new Date(p.time).getTime(), p]),
  );
  const timeline: NonNullable<ValuationReport["timeline"]> = [];
  for (
    let at = Math.floor(new Date(from).getTime() / step) * step;
    at < new Date(to).getTime() && timeline.length < 2170;
    at += step
  )
    timeline.push(
      observed.get(at) || {
        time: new Date(at).toISOString(),
        coverage: { events: 0, known: 0, partial: 0, unknown: 0, unvalued: 0 },
        known_amount_usd: null,
      },
    );
  const groups = data[group] || [];
  const amounts = timeline.map((x) => units(x.known_amount_usd));
  const max = amounts.reduce<bigint>(
    (m, x) => (x !== null && x > m ? x : m),
    0n,
  );
  const y = (v: bigint) =>
    180 - (max === 0n ? 0 : (Number((v * 1000000n) / max) / 1000000) * 160);
  const active = timeline[selected ?? Math.max(0, timeline.length - 1)];
  const colors: Record<string, string> = {
    known: "var(--color-chart-valuation-known)",
    partial: "var(--color-chart-valuation-partial)",
    unknown: "var(--color-chart-valuation-unknown)",
    unvalued: "var(--color-chart-valuation-unvalued)",
  };
  return (
    <div className="valuation-insights">
      <section
        className="analysis-chart valuation-trend"
        aria-label="Known estimate over time"
      >
        <div className="analysis-section-head">
          <div>
            <div className="eyebrow">KNOWN TEXT-TOKEN ESTIMATES</div>
            <h2 aria-label="Estimated cost over time">
              Estimated cost over time
              <Help>
                Buckets include only known estimates. Gaps and unknown amounts
                are not interpolated; these amounts are not total provider
                spend.
              </Help>
            </h2>
          </div>
          <span className="muted">USD · excludes unknown amounts</span>
        </div>
        {timeline.some((x) => x.known_amount_usd !== null) ? (
          <>
            <svg
              viewBox="0 0 760 200"
              preserveAspectRatio="none"
              role="img"
              aria-label="Known estimated cost chart"
              tabIndex={0}
              onPointerMove={(e) => {
                const r = e.currentTarget.getBoundingClientRect();
                setSelected(
                  Math.min(
                    timeline.length - 1,
                    Math.max(
                      0,
                      Math.floor(
                        ((e.clientX - r.left) / r.width) * timeline.length,
                      ),
                    ),
                  ),
                );
              }}
              onKeyDown={(e) => {
                if (["ArrowLeft", "ArrowRight"].includes(e.key)) {
                  e.preventDefault();
                  setSelected(
                    Math.max(
                      0,
                      Math.min(
                        timeline.length - 1,
                        (selected ?? 0) + (e.key === "ArrowRight" ? 1 : -1),
                      ),
                    ),
                  );
                }
              }}
            >
              {[20, 100, 180].map((v) => (
                <line
                  key={v}
                  x1="0"
                  x2="760"
                  y1={v}
                  y2={v}
                  stroke="var(--color-line)"
                  strokeDasharray="4 6"
                />
              ))}
              {amounts.map((value, i) =>
                value === null ? null : (
                  <rect
                    key={i}
                    x={(i * 760) / timeline.length + 2}
                    width={Math.max(1, 760 / timeline.length - 4)}
                    y={y(value)}
                    height={Math.max(2, 180 - y(value))}
                    rx="3"
                    fill={
                      selected === i
                        ? "var(--color-chart-valuation-trend-selected)"
                        : "var(--color-chart-valuation-trend-bar)"
                    }
                  />
                ),
              )}
            </svg>
            <div className="analysis-chart-dates">
              <span>{timeline[0] && time(timeline[0].time)}</span>
              <span>{timeline.at(-1) && time(timeline.at(-1)!.time)}</span>
            </div>
            {active && (
              <div className="analysis-chart-readout" aria-live="polite">
                <time>{time(active.time)}</time>
                <span>
                  Known estimate{" "}
                  <strong>{exactAmount(active.known_amount_usd)} USD</strong>
                </span>
                <span>
                  Coverage
                  <strong>
                    {active.coverage.known} / {active.coverage.events} known
                    events
                  </strong>
                </span>
              </div>
            )}
          </>
        ) : (
          <div className="analysis-chart-empty">
            No known estimates in this selection. Unknown amounts are not zero.
          </div>
        )}
      </section>
      <section className="valuation-coverage" aria-label="Estimation coverage">
        <div className="eyebrow">HOW MUCH IS ACTUALLY KNOWN?</div>
        <h2>Estimate coverage</h2>
        <strong className="valuation-coverage-percent">
          {data.coverage.events
            ? ((data.coverage.known / data.coverage.events) * 100).toFixed(1) +
              "%"
            : "—"}
        </strong>
        <p>of persisted events have a known text-token estimate</p>
        <div className="valuation-coverage-bar">
          {Object.entries(colors).map(([key, color]) => (
            <span
              key={key}
              style={{
                width:
                  (data.coverage.events
                    ? (Number(
                        data.coverage[key as keyof typeof data.coverage] ?? 0,
                      ) /
                        data.coverage.events) *
                      100
                    : 0) + "%",
                background: color,
              }}
            />
          ))}
        </div>
        <dl>
          {Object.entries(colors).map(([key, color]) => (
            <div key={key}>
              <dt>
                <i style={{ background: color }} />
                {key}
              </dt>
              <dd>
                {number(
                  Number(data.coverage[key as keyof typeof data.coverage] ?? 0),
                )}
              </dd>
            </div>
          ))}
        </dl>
      </section>
      <section
        className="valuation-attribution"
        aria-label="Estimated cost attribution"
      >
        <div className="analysis-section-head">
          <h2 aria-label="Where known estimates come from">
            Where known estimates come from
            <Help>
              Top 20 groups by persisted event count; amounts are aggregated
              before event pagination.{" "}
              {data.truncated_dimensions?.includes(group)
                ? "Additional groups are omitted."
                : ""}
            </Help>
          </h2>
          <select
            aria-label="Estimate group by"
            value={group}
            onChange={(e) => setGroup(e.target.value as typeof group)}
          >
            <option value="by_model">Models</option>
            <option value="by_team">Teams</option>
            <option value="by_provider">Providers</option>
            {data.tag_dimension && (
              <option value="by_tag">Tag: {data.tag_dimension}</option>
            )}
          </select>
        </div>

        <div className="table-scroll">
          <table className="data-table">
            <thead>
              <tr>
                <th>Group</th>
                <th>Known estimate · USD</th>
                <th>Known / persisted events</th>
                <th>Partial / unknown / unvalued</th>
              </tr>
            </thead>
            <tbody>
              {groups.map((item) => (
                <tr key={item.name}>
                  <td>{item.name || "Unattributed"}</td>
                  <td>{exactAmount(item.known_amount_usd)}</td>
                  <td>
                    {item.coverage.known} / {item.coverage.events}
                  </td>
                  <td>
                    {item.coverage.partial} / {item.coverage.unknown} /{" "}
                    {item.coverage.unvalued}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {!groups.length && (
          <p className="analysis-table-note">
            No attribution data returned for this selection.
          </p>
        )}
      </section>
    </div>
  );
}
