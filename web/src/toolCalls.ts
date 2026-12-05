// The tool calls view (tool_call_analytics): the answer of GET
// /traces/tools and the pure helpers of Usage → Tools.

export type ToolRow = {
  tool: string;
  name: string;
  server?: string;
  calls: number;
  errors: number;
  success_rate: number;
  error_rate: number;
  avg_latency_ms: number | null;
  timed_calls: number;
};

export type ToolPoint = { at: string; calls: number; errors: number };

export type ToolSeries = { key: string; folded?: boolean; points: ToolPoint[] };

export type ToolAnswer = {
  from: string;
  to: string;
  step_seconds: number;
  totals: {
    calls: number;
    errors: number;
    success_rate: number | null;
    error_rate: number | null;
    avg_latency_ms: number | null;
    tools: number;
  };
  tools: ToolRow[];
  series: ToolSeries[];
  truncated: boolean;
  read_store: string;
};

// percentText prints a fraction as a percentage with one decimal; "—"
// for none.
export function percentText(v: number | null | undefined): string {
  if (v === null || v === undefined || !Number.isFinite(v)) return "—";
  return `${(Math.round(v * 1000) / 10).toFixed(1)}%`;
}

// latencyText prints a mean latency in milliseconds, or seconds from 10 s.
export function latencyText(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms)) return "—";
  if (ms >= 10_000) return `${(Math.round(ms / 100) / 10).toFixed(1)} s`;
  return `${Math.round(ms * 10) / 10} ms`;
}

const bucketMS: Record<"hour" | "day", number> = {
  hour: 3_600_000,
  day: 86_400_000,
};

// toolBuckets sums every series' points into the chart's hour or day
// buckets (the API's steps are finer), as calls split into succeeded and
// failed parts. A bucket without a call is absent: a gap, not a zero.
export function toolBuckets(
  series: ToolSeries[],
  interval: "hour" | "day",
): { at: string; value: number; parts: number[]; detail: string }[] {
  const step = bucketMS[interval];
  const sums = new Map<number, { calls: number; errors: number }>();
  for (const s of series)
    for (const p of s.points) {
      const t = Date.parse(p.at);
      if (!Number.isFinite(t)) continue;
      const at = Math.floor(t / step) * step;
      const cur = sums.get(at) ?? { calls: 0, errors: 0 };
      cur.calls += p.calls;
      cur.errors += p.errors;
      sums.set(at, cur);
    }
  return [...sums.entries()]
    .sort((a, b) => a[0] - b[0])
    .map(([at, v]) => ({
      at: new Date(at).toISOString(),
      value: v.calls,
      parts: [v.calls - v.errors, v.errors],
      detail: `${v.calls} calls, ${v.errors} errors`,
    }));
}

// toolLabel names a row: the server and the tool when a server ran it.
export function toolLabel(r: Pick<ToolRow, "tool" | "server">): string {
  return r.server ? `${r.server} · ${r.tool}` : r.tool;
}
