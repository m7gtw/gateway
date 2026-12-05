// KPI cards with the previous period (quality_kpi_cards): the
// requests, average duration, cost and error rate of the selection beside
// the period of equal length just before it, from one /analytics/query
// answer with compare=previous.

export type KpiAnswer = {
  columns: string[];
  rows: unknown[][];
  previous?: { from: string; to: string; columns: string[]; rows: unknown[][] };
};

export type Kpi = {
  key: "requests" | "avg_latency_ms" | "cost_usd" | "error_rate";
  current: number | null;
  previous: number | null;
  // change is (current - previous) / previous; null when there is no
  // previous value to compare with (none, or zero), or when a cost is
  // partial in either period.
  change: number | null;
  // partial: the cost leaves out requests without a known cost, in the
  // current period (unpriced) or the previous one (previousUnpriced).
  unpriced?: number;
  previousUnpriced?: number;
};

export const kpiMetrics = [
  "requests",
  "avg_latency_ms",
  "error_rate",
  "cost_usd",
] as const;

function cell(
  columns: string[],
  rows: unknown[][],
  name: string,
): number | null {
  const i = columns.indexOf(name);
  if (i < 0 || rows.length === 0) return null;
  const v = rows[0][i];
  if (v === null || v === undefined || v === "") return null;
  const n = typeof v === "number" ? v : Number(v);
  return Number.isFinite(n) ? n : null;
}

// kpisOf reads the four figures of both periods. A metric the answer does
// not hold (cost without usage_valuation) is left out.
export function kpisOf(a: KpiAnswer): Kpi[] {
  const out: Kpi[] = [];
  // No request in a period means no duration, rate or cost to show,
  // rather than a zero.
  const read = (columns: string[], rows: unknown[][], key: string) =>
    key !== "requests" && !cell(columns, rows, "requests")
      ? null
      : cell(columns, rows, key);
  for (const key of kpiMetrics) {
    if (!a.columns.includes(key)) continue;
    const current = read(a.columns, a.rows, key);
    const previous = a.previous
      ? read(a.previous.columns, a.previous.rows, key)
      : null;
    // A cost sums the known valuations only: with unpriced requests in
    // either period it is a lower bound, and its change says nothing.
    const unpriced =
      key === "cost_usd"
        ? (cell(a.columns, a.rows, "unpriced_requests") ?? 0)
        : 0;
    const previousUnpriced =
      key === "cost_usd" && a.previous
        ? (cell(a.previous.columns, a.previous.rows, "unpriced_requests") ?? 0)
        : 0;
    const change =
      current !== null &&
      previous !== null &&
      previous !== 0 &&
      !unpriced &&
      !previousUnpriced
        ? (current - previous) / previous
        : null;
    const k: Kpi = { key, current, previous, change };
    if (key === "cost_usd") {
      k.unpriced = unpriced;
      k.previousUnpriced = previousUnpriced;
    }
    out.push(k);
  }
  return out;
}

// changeText says how a figure moved: "+12.5%", "−3.0%", "no change", or
// "" when there is nothing to compare with.
export function changeText(change: number | null): string {
  if (change === null || !Number.isFinite(change)) return "";
  if (Math.abs(change) < 0.0005) return "no change";
  const pct = (Math.round(Math.abs(change) * 1000) / 10).toFixed(1);
  return `${change > 0 ? "+" : "−"}${pct}%`;
}

// kpiTone says whether a move is good or bad news for the figure: more
// requests is neutral; a longer duration, a higher cost or error rate is
// worse.
export function kpiTone(k: Kpi): "better" | "worse" | "neutral" {
  if (k.change === null || Math.abs(k.change) < 0.0005 || k.key === "requests")
    return "neutral";
  return k.change > 0 ? "worse" : "better";
}
