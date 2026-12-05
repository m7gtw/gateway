// The pure parts of the Cost view's cost per request,
// kept apart from the component so the unit tests can load them.

export type ValuationPerRequest = {
  priced: number;
  unpriced: number;
  p50_usd: string | null;
  p95_usd: string | null;
  p99_usd: string | null;
  max_usd: string | null;
  avg_usd: string | null;
};

export type ValuationTopRequest = {
  request_id: string;
  trace_id: string;
  at: string;
  team: string;
  key_id: string;
  model: string;
  provider: string;
  operation: string;
  origin: string;
  amount_usd: string;
  input_tokens: number | null;
  output_tokens: number | null;
};

// traceHref opens a request's trace on the Traces screen, or its request
// log entry when the trace explorer is off or the row has no trace.
export function traceHref(row: ValuationTopRequest, traces: boolean): string {
  if (traces && /^[0-9a-f]{32}$/.test(row.trace_id))
    return `#/traces/${row.trace_id}`;
  return `#/logs/request/${encodeURIComponent(row.request_id)}`;
}

export function perRequestTiles(p: ValuationPerRequest) {
  return [
    { key: "p50", label: "Median", value: p.p50_usd },
    { key: "p95", label: "p95", value: p.p95_usd },
    { key: "p99", label: "p99", value: p.p99_usd },
    { key: "max", label: "Largest", value: p.max_usd },
    { key: "avg", label: "Mean", value: p.avg_usd },
  ];
}

export type QueryAnswer = { columns: string[]; rows: unknown[][] };

export type CustomerSpendRow = {
  customer: string;
  requests: number;
  cost: string | null;
  p95: string | null;
};

export function customerSpendRows(answer: QueryAnswer): CustomerSpendRow[] {
  const at = (name: string) => answer.columns.indexOf(name);
  const c = at("customer_org");
  return answer.rows
    .filter((row) => row[c] !== "")
    .map((row) => ({
      customer: String(row[c]),
      requests: Number(row[at("requests")] ?? 0),
      cost: (row[at("cost_usd")] as string | null) ?? null,
      p95:
        at("p95_cost_usd") >= 0
          ? (row[at("p95_cost_usd")] as string | null)
          : null,
    }));
}

// The pricing coverage statuses (pricing_coverage), in display
// order, with what each means.
export const pricingStatuses: [string, string, string][] = [
  ["complete", "Complete", "A known cost, a valid zero included"],
  ["partial", "Partial", "Final usage or a cached-token price missing"],
  ["inconsistent", "Inconsistent", "Counters that do not add up, or negative"],
  ["unavailable", "Unavailable", "No price applies"],
  [
    "covered",
    "Covered by subscription",
    "Paid by the person's own provider plan: tokens counted, no amount",
  ],
];

export type PricingCoverageRow = {
  status: string;
  label: string;
  help: string;
  calls: number;
  share: number | null;
};

// pricingCoverageRows reads group_by=pricing_status&metrics=calls into one
// row per status, absent ones as zero; share is of the answered calls.
export function pricingCoverageRows(a: QueryAnswer): PricingCoverageRow[] {
  const si = a.columns.indexOf("pricing_status");
  const ci = a.columns.indexOf("calls");
  const counts = new Map<string, number>();
  if (si >= 0 && ci >= 0)
    for (const row of a.rows) {
      const n = Number(row[ci]);
      if (Number.isFinite(n)) counts.set(String(row[si]), n);
    }
  const total = [...counts.values()].reduce((x, y) => x + y, 0);
  return pricingStatuses.map(([status, label, help]) => {
    const calls = counts.get(status) ?? 0;
    return { status, label, help, calls, share: total ? calls / total : null };
  });
}
