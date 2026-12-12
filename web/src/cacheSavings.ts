import type { AnalyticsFilters } from "./analyticsQuery";

// What chat answer cache hits saved (cache_hit_savings), read
// through the structured usage query: the server applies the team scope and
// the flag, and sums what each hit recorded from the call that produced its
// stored answer. Nothing is priced here; an unknown saving stays unknown.
export type SavingsGrouping = "model" | "team" | "key_id";
export const savingsGroupingLabels: Record<SavingsGrouping, string> = {
  model: "Alias",
  team: "Team",
  key_id: "Key",
};
export type SavingsRow = {
  group: string;
  hits: number;
  // cost is the exact decimal the server summed, null when no hit of the
  // group recorded one; costHits is how many hits it adds.
  cost: string | null;
  costHits: number;
  // tokens and latencyMs are null when no hit of the group recorded them.
  tokens: number | null;
  latencyMs: number | null;
  latencyHits: number;
};
const metrics = [
  "cache_hits",
  "saved_cost_usd",
  "saved_cost_hits",
  "saved_input_tokens",
  "saved_output_tokens",
  "saved_latency_ms",
  "saved_latency_hits",
];

export function cacheSavingsQuery(
  filters: AnalyticsFilters,
  window: { from: string; to: string },
  grouping: SavingsGrouping,
): string {
  const q = new URLSearchParams({
    from: window.from,
    to: window.to,
    group_by: grouping,
    metrics: metrics.join(","),
    order_by: "cache_hits",
    limit: "50",
  });
  for (const key of [
    "team",
    "model",
    "provider",
    "key_id",
    "principal",
  ] as const) {
    const value = filters[key];
    if (value) q.append(key, value);
  }
  // Only chat has an answer cache with recorded savings; the exact cache of
  // embeddings and moderations records none.
  q.append("operation", "chat");
  return q.toString();
}

const count = (v: unknown) =>
  typeof v === "number" && Number.isFinite(v) && v >= 0 ? v : 0;
const known = (v: unknown) =>
  typeof v === "number" && Number.isFinite(v) && v >= 0 ? v : null;

// Groups without a hit are left out: they saved nothing to show.
export function readCacheSavings(
  value: unknown,
  grouping: SavingsGrouping,
): SavingsRow[] {
  const v = value as { columns?: unknown; rows?: unknown };
  const expected = [grouping, ...metrics];
  if (
    !v ||
    !Array.isArray(v.columns) ||
    !Array.isArray(v.rows) ||
    v.columns.length !== expected.length ||
    v.columns.some((c, i) => c !== expected[i])
  )
    throw new Error("Invalid cache savings response");
  return v.rows
    .map((raw): SavingsRow => {
      if (!Array.isArray(raw) || raw.length !== expected.length)
        throw new Error("Invalid cache savings response");
      return {
        group: typeof raw[0] === "string" ? raw[0] : "",
        hits: count(raw[1]),
        cost: typeof raw[2] === "string" ? raw[2] : null,
        costHits: count(raw[3]),
        tokens:
          known(raw[4]) === null && known(raw[5]) === null
            ? null
            : count(raw[4]) + count(raw[5]),
        latencyMs: known(raw[6]),
        latencyHits: count(raw[7]),
      };
    })
    .filter((row) => row.hits > 0);
}

// savedTime prints a saved latency in the largest unit that keeps it
// readable: 840 ms, 12.4 s, 3.2 min, 1.5 h.
export function savedTime(ms: number): string {
  if (ms < 1000) return `${Math.round(ms)} ms`;
  const s = ms / 1000;
  if (s < 60) return `${s.toFixed(1)} s`;
  if (s < 3600) return `${(s / 60).toFixed(1)} min`;
  return `${(s / 3600).toFixed(1)} h`;
}
