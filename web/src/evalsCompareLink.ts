// The comparison's address: a compared set, its baseline and its
// filters live in the hash, so a reload or a pasted link opens the same
// comparison.
//
//   #/evals/compare?runs=<a>,<b>[,…]&baseline=<a>[&items=regressed|changed]
//     [&score=<name>&op=<eq|ne|gt|gte|lt|lte>&value=<v>[&score_run=<run>]]
//
// App.tsx routes #/evals/compare… to the Evals page; the server checks
// every run against the session, so a link never widens access.

export type ItemFilter = "all" | "regressed" | "changed";
export type ScoreOp = "eq" | "ne" | "gt" | "gte" | "lt" | "lte";
export const scoreOps: [ScoreOp, string][] = [
  ["eq", "="],
  ["ne", "≠"],
  ["gt", ">"],
  ["gte", "≥"],
  ["lt", "<"],
  ["lte", "≤"],
];

export type ScoreFilter = {
  score: string;
  op: ScoreOp;
  value: string;
  // One compared run, or any of them when empty.
  run: string;
};

export type CompareView = {
  runs: string[];
  baseline: string;
  items: ItemFilter;
  score: ScoreFilter | null;
};

const runID = /^[A-Za-z0-9._:-]{1,200}$/;
const prefix = "#/evals/compare";

export function parseCompareHash(hash: string): CompareView | null {
  if (hash !== prefix && !hash.startsWith(prefix + "?")) return null;
  const q = new URLSearchParams(hash.slice(prefix.length + 1));
  const runs = [
    ...new Set(
      (q.get("runs") || "")
        .split(",")
        .map((r) => r.trim())
        .filter(Boolean),
    ),
  ];
  if (runs.length < 2 || runs.length > 5 || !runs.every((r) => runID.test(r)))
    return null;
  const baseline = runs.includes(q.get("baseline") || "")
    ? q.get("baseline")!
    : runs[0];
  const items = (["regressed", "changed"] as const).find(
    (f) => f === q.get("items"),
  );
  const name = (q.get("score") || "").trim();
  const op = scoreOps.find(([o]) => o === (q.get("op") || "eq"))?.[0];
  const value = q.get("value") || "";
  const run = q.get("score_run") || "";
  const score =
    name && name.length <= 80 && op && value && value.length <= 200
      ? { score: name, op, value, run: runs.includes(run) ? run : "" }
      : null;
  return { runs, baseline, items: items || "all", score };
}

export function compareHash(v: CompareView): string {
  const q = new URLSearchParams();
  q.set("runs", v.runs.join(","));
  q.set("baseline", v.baseline);
  if (v.items !== "all") q.set("items", v.items);
  if (v.score) {
    q.set("score", v.score.score);
    q.set("op", v.score.op);
    q.set("value", v.score.value);
    if (v.score.run) q.set("score_run", v.score.run);
  }
  // Commas between run IDs stay readable.
  return `${prefix}?${q.toString().replaceAll("%2C", ",")}`;
}

// The compare API's query for a view and a page.
export function compareQuery(
  v: CompareView,
  limit: number,
  offset: number,
): string {
  const q = new URLSearchParams({
    runs: v.runs.join(","),
    baseline: v.baseline,
    filter: v.items,
    limit: String(limit),
    offset: String(offset),
  });
  if (v.score) {
    q.set("score", v.score.score);
    q.set("score_op", v.score.op);
    q.set("score_value", v.score.value);
    if (v.score.run) q.set("score_run", v.score.run);
  }
  return q.toString().replaceAll("%2C", ",");
}

// latestRuns names, per dataset, its most recent run.
export function latestRuns(
  runs: { id: string; dataset_id: string; created_at: string }[],
): Set<string> {
  const best = new Map<string, { id: string; at: number }>();
  for (const r of runs) {
    const at = Date.parse(r.created_at);
    const b = best.get(r.dataset_id);
    if (!b || at > b.at) best.set(r.dataset_id, { id: r.id, at });
  }
  return new Set([...best.values()].map((b) => b.id));
}
