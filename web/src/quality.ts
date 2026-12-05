// The Quality tab of Usage: pure helpers over the answers of
// the analytics query's evaluation metrics.

export type QueryAnswer = {
  columns: string[];
  rows: unknown[][];
  total_groups: number;
  truncated: boolean;
  read_store?: string;
  judge_cost_incomplete?: number;
};

export type QualityRow = {
  // key is the evaluator ID when the results name one (so a renamed
  // evaluator is one row), else the result name.
  key: string;
  evaluator_id: string;
  name: string;
  names: string[];
  evaluations: number;
  pass: number;
  fail: number;
  pass_rate: number | null;
  mean_score: number | null;
  feedback: number;
  errors: number;
  judge_cost_usd: string;
};

function cell(a: QueryAnswer, row: unknown[], column: string): unknown {
  const i = a.columns.indexOf(column);
  return i < 0 ? undefined : row[i];
}

const num = (v: unknown) => (typeof v === "number" ? v : 0);

// addDecimal adds two non-negative decimal strings exactly (money is
// never a float here).
export function addDecimal(a: string, b: string): string {
  const [ai, af = ""] = (a || "0").split(".");
  const [bi, bf = ""] = (b || "0").split(".");
  const scale = Math.max(af.length, bf.length);
  const sum = (
    BigInt(ai + af.padEnd(scale, "0")) + BigInt(bi + bf.padEnd(scale, "0"))
  )
    .toString()
    .padStart(scale + 1, "0");
  const out = scale
    ? `${sum.slice(0, sum.length - scale)}.${sum.slice(sum.length - scale)}`
    : sum;
  return out.includes(".") ? out.replace(/0+$/, "").replace(/\.$/, "") : out;
}

// qualityRows folds the per-evaluation answer (grouped by evaluator_id and
// evaluation) into one row per evaluator. names maps an evaluator ID to
// its name of now, when the reader may list evaluators.
export function qualityRows(
  a: QueryAnswer,
  names: Record<string, string> = {},
): QualityRow[] {
  const byKey = new Map<
    string,
    QualityRow & { weight: number; sum: number; scored: number }
  >();
  for (const row of a.rows) {
    const id = String(cell(a, row, "evaluator_id") ?? "");
    const name = String(cell(a, row, "evaluation") ?? "");
    const key = id || `name:${name}`;
    const evaluations = num(cell(a, row, "evaluations"));
    const mean = cell(a, row, "mean_score");
    let r = byKey.get(key);
    if (!r) {
      r = {
        key,
        evaluator_id: id,
        name,
        names: [],
        evaluations: 0,
        pass: 0,
        fail: 0,
        pass_rate: null,
        mean_score: null,
        feedback: 0,
        errors: 0,
        judge_cost_usd: "0",
        weight: 0,
        sum: 0,
        scored: 0,
      };
      byKey.set(key, r);
    }
    if (!r.names.includes(name)) r.names.push(name);
    // The name with the most results stands for the row unless the
    // evaluator's current name is known.
    if (evaluations > r.weight) {
      r.name = name;
      r.weight = evaluations;
    }
    r.evaluations += evaluations;
    r.pass += num(cell(a, row, "evaluation_pass"));
    r.fail += num(cell(a, row, "evaluation_fail"));
    r.feedback += num(cell(a, row, "feedback_count"));
    r.errors += num(cell(a, row, "evaluation_errors"));
    r.judge_cost_usd = addDecimal(
      r.judge_cost_usd,
      String(cell(a, row, "judge_cost_usd") ?? "0"),
    );
    if (typeof mean === "number") {
      r.sum += mean * evaluations;
      r.scored += evaluations;
    }
  }
  const out: QualityRow[] = [];
  for (const r of byKey.values()) {
    const { weight: _w, sum, scored, ...row } = r;
    if (row.evaluator_id && names[row.evaluator_id])
      row.name = names[row.evaluator_id];
    row.pass_rate =
      row.pass + row.fail > 0 ? row.pass / (row.pass + row.fail) : null;
    // A row folded from several names weights each mean by its results.
    row.mean_score = scored > 0 ? sum / scored : null;
    out.push(row);
  }
  return out.sort(
    (x, y) => y.evaluations - x.evaluations || x.name.localeCompare(y.name),
  );
}

// qualityTotals are the tiles above the table.
export function qualityTotals(rows: QualityRow[]) {
  let evaluations = 0,
    pass = 0,
    fail = 0,
    feedback = 0,
    cost = "0";
  for (const r of rows) {
    evaluations += r.evaluations;
    pass += r.pass;
    fail += r.fail;
    feedback += r.feedback;
    cost = addDecimal(cost, r.judge_cost_usd);
  }
  return {
    evaluations,
    pass,
    fail,
    feedback,
    cost,
    pass_rate: pass + fail > 0 ? pass / (pass + fail) : null,
  };
}

// rateText prints a pass rate as a percentage; a rate nothing stands on
// is a dash, never 0%.
export function rateText(rate: number | null | undefined): string {
  return rate === null || rate === undefined
    ? "—"
    : `${Math.round(rate * 1000) / 10}%`;
}

export function scoreText(v: number | null | undefined): string {
  return v === null || v === undefined
    ? "—"
    : String(Math.round(v * 1000) / 1000);
}

// qualityBucket is the calendar bucket of a series over a range.
export function qualityBucket(fromISO: string, toISO: string): "hour" | "day" {
  return Date.parse(toISO) - Date.parse(fromISO) <= 48 * 3_600_000
    ? "hour"
    : "day";
}

// qualitySeries turns a bucketed answer into the chart's points: the pass
// rate in percent (or, with "mean_score", the mean) where a bucket has
// results to stand on, nothing where it has none (a gap, not an invented
// zero).
export function qualitySeries(
  a: QueryAnswer,
  metric: "pass_rate" | "mean_score" = "pass_rate",
) {
  const at = a.columns.indexOf("bucket");
  const value = a.columns.indexOf(metric);
  const n = a.columns.indexOf("evaluations");
  const out: { at: string; value: number; detail: string }[] = [];
  for (const row of a.rows) {
    const r = row[value];
    if (typeof r !== "number") continue;
    const shown =
      metric === "pass_rate"
        ? Math.round(r * 1000) / 10
        : Math.round(r * 1000) / 1000;
    out.push({
      at: new Date(String(row[at])).toISOString(),
      value: shown,
      detail:
        metric === "pass_rate"
          ? `${shown}% pass (n=${num(row[n])})`
          : `mean ${shown} (n=${num(row[n])})`,
    });
  }
  return out;
}

// breakdownRows reads a two-column breakdown (a dimension, then metrics).
export function breakdownRows(a: QueryAnswer, dimension: string) {
  return a.rows.map((row) => ({
    label: String(cell(a, row, dimension) ?? ""),
    evaluations: num(cell(a, row, "evaluations")),
    pass_rate: cell(a, row, "pass_rate") as number | null,
    mean_score: cell(a, row, "mean_score") as number | null,
  }));
}
