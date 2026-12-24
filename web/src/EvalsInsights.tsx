import { useEffect, useRef, useState, type ReactNode } from "react";
import { promptPageHash } from "./promptTrafficModel";
import { CompareSummary, TraceSideBySide } from "./ExperimentTraces";
import { X } from "lucide-react";
import { api, number, time, type Team } from "./api";
import { Empty } from "./components";
import { ComparisonCharts, type CompareCharts } from "./EvalsCompareCharts";
import {
  compareQuery,
  latestRuns,
  scoreOps,
  type CompareView,
  type ItemFilter,
  type ScoreFilter,
  type ScoreOp,
} from "./evalsCompareLink";
import {
  formatLedgerCost,
  formatSignedDelta,
  formatTokens,
  ledgerCostTitle,
  type LedgerCost,
} from "./format";
import { EvalsAction, EvalsEmpty } from "./EvalsEmpty";
import { Identifier } from "./Identifier";
import { ScrollTable } from "./ScrollTable";
import { TimeSeriesChart } from "./TimeSeriesChart";

// Experiment comparison (several runs against a baseline) and score
// analytics (distribution and trend of one score), two evaluation screens.

type CmpScore = {
  value?: number;
  string_value?: string;
  data_type: string;
  comment?: string;
};
// runSource names how a run was produced: the model the gateway called, or
// "API" for a run a client linked through the public API, with
// the model label the client gave, if any.
export function runSource(r: { origin?: string; model: string }): string {
  if (r.origin !== "api") return r.model;
  return r.model ? `API · ${r.model}` : "API";
}

type CmpRun = {
  id: string;
  name: string;
  model: string;
  origin?: string;
  status: string;
  total: number;
  done: number;
  failed: number;
  completed: number;
  input_tokens: number;
  output_tokens: number;
  average_latency_ms?: number;
  p50_latency_ms?: number;
  p95_latency_ms?: number;
  prompt_id?: string;
  prompt_revision?: number;
  team_id?: string;
  dataset_as_of?: string;
  task_cost?: LedgerCost;
  judge_cost?: LedgerCost;
  evaluators?: {
    id: string;
    name: string;
    version: number;
    judge_model?: string;
  }[];
  scores: Record<
    string,
    {
      data_type: string;
      count: number;
      avg?: number;
      distribution?: Record<string, number>;
      // ok results assessed pass, and pass or fail.
      passed?: number;
      assessed?: number;
    }
  >;
  vs_baseline?: Record<
    string,
    {
      improved: number;
      regressed: number;
      unchanged: number;
      changed: number;
      missing?: number;
    }
  >;
  // This run's average minus the baseline's, over all items.
  avg_delta?: Record<string, number>;
  cost?: LedgerCost;
};
type CmpCell = {
  status: string;
  output?: string;
  error?: string;
  latency_ms: number;
  request_id?: string;
  // A traced run's item trace and request span.
  trace_id?: string;
  span_id?: string;
  input_tokens?: number;
  output_tokens?: number;
  cost?: LedgerCost;
  scores: Record<string, CmpScore>;
  delta?: Record<string, number>;
};
type CmpItem = {
  item_id: string;
  input: unknown;
  expected_output?: unknown;
  item_differs: boolean;
  regressed: boolean;
  changed: boolean;
  runs: Record<string, CmpCell>;
};
type Comparison = {
  baseline: string;
  runs: CmpRun[];
  same_items: boolean;
  total_items: number;
  items: CmpItem[];
  charts?: CompareCharts;
};

const text = (v: unknown) =>
  v === undefined || v === null
    ? ""
    : typeof v === "string"
      ? v
      : JSON.stringify(v);
const scoreLabel = (s: CmpScore) =>
  s.string_value ??
  (s.data_type === "boolean"
    ? s.value === 1
      ? "true"
      : "false"
    : String(s.value));
const fixed = (v: number | undefined | null, digits = 2) =>
  v === undefined || v === null ? "—" : v.toFixed(digits);
const PAGE = 50;

export function RunComparison({
  view,
  onView,
  onClose,
  allRuns = [],
  costVisible = false,
  cellAction,
  summary,
}: {
  // experiment_summaries.
  summary?: {
    csrf: string;
    team: string;
    chatModels: { id: string }[];
    canManage: boolean;
  };
  // An action on one compared cell (send the item to a review queue).
  cellAction?: (run: { id: string; name: string }, itemID: string) => ReactNode;
  view: CompareView;
  // A changed baseline or filter; the caller keeps it in the address.
  onView: (v: CompareView) => void;
  onClose: () => void;
  // Every listed run, to mark the latest run of the dataset.
  allRuns?: { id: string; dataset_id: string; created_at: string }[];
  // usage_valuation and analytics:read, the run detail's rule.
  costVisible?: boolean;
}) {
  const [showCharts, setShowCharts] = useState(true);
  // Runs as rows, or the score matrix: one row per evaluator, one column
  // per run, deltas against the baseline.
  const [layout, setLayout] = useState<"runs" | "matrix">("runs");
  // Two item traces side by side.
  const [sideBySide, setSideBySide] = useState<{
    left: string;
    right: string;
    leftLabel: string;
    rightLabel: string;
  } | null>(null);
  const [data, setData] = useState<Comparison | null>(null);
  const [error, setError] = useState("");
  const request = useRef(0);
  const panel = useRef<HTMLDivElement>(null);
  useEffect(() => {
    panel.current?.scrollIntoView({ block: "start" });
  }, []);
  const viewKey = compareQuery(view, PAGE, 0);
  async function load(offset: number) {
    const id = ++request.current;
    setError("");
    try {
      const page = await api<Comparison>(
        `/evals/compare?${compareQuery(view, PAGE, offset)}`,
      );
      // A newer selection, baseline or filter wins over a late answer.
      if (id !== request.current) return;
      setData((old) =>
        offset && old
          ? { ...page, items: [...old.items, ...page.items] }
          : page,
      );
    } catch (err) {
      if (id !== request.current) return;
      setData(null);
      setError((err as Error).message);
    }
  }
  useEffect(() => {
    void load(0);
  }, [viewKey]);
  const runs = data?.runs || [];
  const names = [...new Set(runs.flatMap((r) => Object.keys(r.scores)))].sort();
  const latest = latestRuns(allRuns);
  const runName = (id: string) => runs.find((r) => r.id === id)?.name || id;
  const baseline = data?.baseline || view.baseline;
  const anyCost = costVisible;
  return (
    <div
      ref={panel}
      className="panel identity-form"
      aria-label="Run comparison"
    >
      <div className="panel-head">
        <h3>Compare {view.runs.length} runs</h3>
        <button
          className="icon-button"
          aria-label="Close comparison"
          onClick={onClose}
        >
          <X size={16} />
        </button>
      </div>
      <ul className="evals-cmp-runs" aria-label="Compared runs">
        {view.runs.map((id) => (
          <li key={id}>
            <strong>{runName(id)}</strong>
            {id === baseline && (
              <span className="evals-chip baseline" aria-label="baseline">
                baseline
              </span>
            )}
            {latest.has(id) && (
              <span
                className="evals-chip latest"
                aria-label="latest"
                title="The most recent run of this dataset"
              >
                latest
              </span>
            )}
            {id !== baseline && (
              <button
                type="button"
                className="identity-link"
                aria-label={`Make ${runName(id)} the baseline`}
                onClick={() => onView({ ...view, baseline: id })}
              >
                Make baseline
              </button>
            )}
          </li>
        ))}
      </ul>
      <div className="identity-grid">
        <label>
          Baseline
          <select
            aria-label="Comparison baseline"
            value={view.baseline}
            onChange={(e) => onView({ ...view, baseline: e.target.value })}
          >
            {view.runs.map((id) => (
              <option key={id} value={id}>
                {runName(id)}
                {latest.has(id) ? " · latest" : ""}
              </option>
            ))}
          </select>
        </label>
        <label>
          Items
          <select
            aria-label="Comparison filter"
            value={view.items}
            onChange={(e) =>
              onView({ ...view, items: e.target.value as ItemFilter })
            }
          >
            <option value="all">All items</option>
            <option value="regressed">Regressions only</option>
            <option value="changed">Changes only</option>
          </select>
        </label>
        <label>
          Layout
          <select
            aria-label="Comparison layout"
            value={layout}
            onChange={(e) => setLayout(e.target.value as "runs" | "matrix")}
          >
            <option value="runs">Runs as rows</option>
            <option value="matrix">Score matrix (scores as rows)</option>
          </select>
        </label>
        <label className="evals-chart-toggle">
          <input
            type="checkbox"
            checked={showCharts}
            onChange={(e) => setShowCharts(e.target.checked)}
          />
          Charts
        </label>
      </div>
      <ScoreFilterForm
        key={JSON.stringify(view.score)}
        value={view.score}
        runs={view.runs.map((id) => [id, runName(id)] as [string, string])}
        scores={Object.fromEntries(
          names.map((n) => {
            const a = runs.map((r) => r.scores[n]).find(Boolean);
            const labels = [
              ...new Set(
                runs.flatMap((r) =>
                  Object.keys(r.scores[n]?.distribution || {}),
                ),
              ),
            ].sort();
            return [n, { dataType: a?.data_type || "numeric", labels }];
          }),
        )}
        onApply={(score) => onView({ ...view, score })}
      />
      {error && (
        <div className="identity-message" role="status">
          {error}
        </div>
      )}
      {data && !data.same_items && (
        <div className="identity-message" role="note">
          The runs read different versions of some items (marked below); their
          answers are not directly comparable.
        </div>
      )}
      {data?.charts && showCharts && (
        <ComparisonCharts
          runs={runs}
          charts={data.charts}
          baseline={data.baseline}
        />
      )}
      {data && (
        <p className="evals-cmp-logs">
          <a
            className="identity-link"
            href={`#/traces?q=${encodeURIComponent(`origin:experiment request_id:(${view.runs.map((id) => `"eval.${id}."*`).join(" OR ")})`)}`}
          >
            Traces of these runs
          </a>
        </p>
      )}
      {data && <RunConfiguration runs={runs} baseline={data.baseline} />}
      {data && summary && (
        <CompareSummary
          runs={view.runs}
          baseline={data.baseline}
          team={summary.team}
          chatModels={summary.chatModels}
          canManage={summary.canManage}
          csrf={summary.csrf}
        />
      )}
      {sideBySide && (
        <TraceSideBySide {...sideBySide} onClose={() => setSideBySide(null)} />
      )}
      {data && layout === "matrix" && (
        <ScoreMatrix runs={runs} names={names} baseline={data.baseline} />
      )}
      {data && layout === "runs" && (
        // Wide comparisons scroll with the run column pinned; on a phone
        // each run is a card that names every value (a 1050 px
        // table in a 312 px box showed only its first column).
        <ScrollTable
          label="Runs side by side"
          sticky
          stack="md"
          className="evals-cmp-scroll"
        >
          <table className="evals-cmp-table" aria-label="Run summary">
            <thead>
              <tr>
                <th>Run</th>
                {names.map((n) => (
                  <th key={n} className="num">
                    {n}
                  </th>
                ))}
                <th className="num">Items</th>
                <th className="num">Latency avg · p50 · p95</th>
                <th className="num">Tokens in · out</th>
                {anyCost && <th className="num">Cost</th>}
                {anyCost && runs.some((r) => r.task_cost) && (
                  <th className="num">Task · judges</th>
                )}
              </tr>
            </thead>
            <tbody>
              {runs.map((r) => (
                <tr
                  key={r.id}
                  className={r.id === data.baseline ? "baseline" : ""}
                >
                  <td data-label="Run">
                    <div className="evals-cmp-cell">
                      <strong>{r.name}</strong>
                      <small>
                        {runSource(r)}
                        {r.prompt_id
                          ? ` · ${r.prompt_id}@${r.prompt_revision || "yaml"}`
                          : ""}
                        {r.id === data.baseline ? " · baseline" : ""}
                        {latest.has(r.id) ? " · latest" : ""}
                      </small>
                    </div>
                  </td>
                  {names.map((n) => {
                    const a = r.scores[n];
                    const t = r.vs_baseline?.[n];
                    const d = r.avg_delta?.[n];
                    return (
                      <td
                        key={n}
                        className="num"
                        data-label={n}
                        aria-label={`${r.name} ${n}`}
                      >
                        <div className="evals-cmp-cell">
                          {!a
                            ? "—"
                            : a.avg !== undefined
                              ? `${fixed(a.avg)} (${a.count})`
                              : Object.entries(a.distribution || {})
                                  .sort(([x], [y]) => x.localeCompare(y))
                                  .map(([l, c]) => `${l} ${c}`)
                                  .join(" · ")}
                          {d !== undefined && (
                            <span
                              className={`evals-avg-delta ${d > 1e-9 ? "up" : d < -1e-9 ? "down" : ""}`}
                              aria-label={`${r.name} ${n} against the baseline`}
                              title={`${r.name} average minus ${runName(data.baseline)} average, over all items`}
                            >
                              {" "}
                              {formatSignedDelta(d)} vs baseline
                            </span>
                          )}
                          {t && (
                            <small>
                              ↗ {t.improved} · ↘ {t.regressed} · = {t.unchanged}
                              {t.changed ? ` · ≠ ${t.changed}` : ""}
                              {t.missing ? ` · ${t.missing} missing` : ""}
                            </small>
                          )}
                        </div>
                      </td>
                    );
                  })}
                  <td className="num" data-label="Items">
                    {r.completed}/{r.total}
                    {r.failed ? ` · ${r.failed} failed` : ""}
                  </td>
                  <td className="num" data-label="Latency avg · p50 · p95">
                    {r.average_latency_ms
                      ? `${Math.round(r.average_latency_ms)} · ${r.p50_latency_ms ?? "—"} · ${r.p95_latency_ms ?? "—"} ms`
                      : "—"}
                  </td>
                  <td
                    className="num"
                    data-label="Tokens in · out"
                    aria-label={`Tokens of ${r.name}`}
                  >
                    <div className="evals-cmp-cell">
                      {number(r.input_tokens + r.output_tokens)}
                      <small>
                        {formatTokens(r.input_tokens)} in ·{" "}
                        {formatTokens(r.output_tokens)} out
                      </small>
                    </div>
                  </td>
                  {anyCost && (
                    <td
                      className="num"
                      data-label="Cost"
                      aria-label={`Cost of ${r.name}`}
                      title={ledgerCostTitle(r.cost)}
                    >
                      {formatLedgerCost(r.cost)}
                    </td>
                  )}
                  {anyCost && runs.some((x) => x.task_cost) && (
                    <td
                      className="num"
                      data-label="Task · judges"
                      aria-label={`Cost split of ${r.name}`}
                    >
                      {r.task_cost ? formatLedgerCost(r.task_cost) : "—"} ·{" "}
                      {r.judge_cost ? formatLedgerCost(r.judge_cost) : "—"}
                    </td>
                  )}
                </tr>
              ))}
            </tbody>
          </table>
        </ScrollTable>
      )}
      {data && !data.items.length && (
        <Empty
          label={
            view.score || view.items !== "all"
              ? "No items match these filters"
              : "No items match"
          }
        />
      )}
      {data && data.items.length > 0 && (
        <ScrollTable
          label="Items side by side"
          sticky
          stack="md"
          className="evals-cmp-scroll"
        >
          <table className="evals-cmp-table items" aria-label="Item comparison">
            <thead>
              <tr>
                <th>Item</th>
                {runs.map((r) => (
                  <th key={r.id}>
                    {r.name}
                    {r.id === data.baseline ? " (baseline)" : ""}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {data.items.map((it) => (
                <tr
                  key={it.item_id}
                  aria-label={`Compared item ${it.item_id}`}
                  className={it.regressed ? "regressed" : ""}
                >
                  <td data-label="Item">
                    <div className="evals-cmp-cell">
                      <strong>{it.item_id}</strong>
                      {(() => {
                        const traced = runs.filter(
                          (r) => it.runs[r.id]?.trace_id,
                        );
                        return traced.length >= 2 ? (
                          <button
                            type="button"
                            className="identity-link"
                            aria-label={`Compare the traces of ${it.item_id}`}
                            onClick={() =>
                              setSideBySide({
                                left: it.runs[traced[0].id].trace_id!,
                                right: it.runs[traced[1].id].trace_id!,
                                leftLabel: traced[0].name,
                                rightLabel: traced[1].name,
                              })
                            }
                          >
                            Compare traces
                          </button>
                        ) : null;
                      })()}
                      {it.item_differs && (
                        <small className="evals-warn">
                          item version differs
                        </small>
                      )}
                      <p>
                        <b>Input</b> {text(it.input)}
                      </p>
                      {it.expected_output !== undefined &&
                        it.expected_output !== null && (
                          <p>
                            <b>Expected</b> {text(it.expected_output)}
                          </p>
                        )}
                    </div>
                  </td>
                  {runs.map((r) => {
                    const cell = it.runs[r.id];
                    const head = `${r.name}${r.id === data.baseline ? " (baseline)" : ""}`;
                    if (!cell)
                      return (
                        <td key={r.id} data-label={head}>
                          —
                        </td>
                      );
                    return (
                      <td key={r.id} className={cell.status} data-label={head}>
                        <div className="evals-cmp-cell">
                          <p>{cell.output || cell.error || cell.status}</p>
                          {cell.trace_id && (
                            <a
                              className="identity-link"
                              href={`#/traces/${encodeURIComponent(cell.trace_id)}${cell.span_id ? `?span=${encodeURIComponent(cell.span_id)}` : ""}`}
                              aria-label={`Trace of ${it.item_id} in ${r.name}`}
                            >
                              Trace
                            </a>
                          )}
                          <div className="evals-scores">
                            {Object.entries(cell.scores).map(([n, s]) => {
                              const d = cell.delta?.[n];
                              return (
                                <span
                                  key={n}
                                  title={s.comment}
                                  className={
                                    d === undefined || Math.abs(d) < 1e-9
                                      ? ""
                                      : d > 0
                                        ? "up"
                                        : "down"
                                  }
                                >
                                  {n}: {scoreLabel(s)}
                                  {d !== undefined && Math.abs(d) >= 1e-9
                                    ? ` (${d > 0 ? "+" : ""}${fixed(d)})`
                                    : ""}
                                </span>
                              );
                            })}
                          </div>
                          <small
                            className="evals-cmp-usage"
                            aria-label={`Usage of ${r.name} on ${it.item_id}`}
                          >
                            {cell.latency_ms} ms ·{" "}
                            {formatTokens(cell.input_tokens)} in ·{" "}
                            {formatTokens(cell.output_tokens)} out
                            {anyCost && (
                              <>
                                {" · "}
                                <span
                                  aria-label={`Cost of ${r.name} on ${it.item_id}`}
                                  title={ledgerCostTitle(cell.cost)}
                                >
                                  {formatLedgerCost(cell.cost)}
                                </span>
                              </>
                            )}
                          </small>
                          {cell.request_id && (
                            <span className="evals-cmp-request">
                              <Identifier
                                value={cell.request_id}
                                request
                                max={30}
                              />
                            </span>
                          )}
                          {cellAction?.(r, it.item_id)}
                        </div>
                      </td>
                    );
                  })}
                </tr>
              ))}
            </tbody>
          </table>
        </ScrollTable>
      )}
      {data && data.items.length < data.total_items && (
        <div className="identity-actions">
          <button
            className="identity-button"
            onClick={() => void load(data.items.length)}
          >
            Load more ({data.items.length} of {data.total_items})
          </button>
        </div>
      )}
    </div>
  );
}

// The score filter of the comparison: a score name, an operator and a
// value, in one run or any. Labels take = and ≠ only; numbers and booleans
// every operator. Applied with the button, so typing does not reload.
function ScoreFilterForm({
  value,
  runs,
  scores,
  onApply,
}: {
  value: ScoreFilter | null;
  runs: [string, string][];
  scores: Record<string, { dataType: string; labels: string[] }>;
  onApply: (v: ScoreFilter | null) => void;
}) {
  const [draft, setDraft] = useState<ScoreFilter>(
    value || { score: "", op: "eq", value: "", run: "" },
  );
  const names = [
    ...new Set([...Object.keys(scores), ...(value ? [value.score] : [])]),
  ].sort();
  const kind = scores[draft.score]?.dataType || "numeric";
  const labelled = kind === "categorical" || kind === "text";
  const ops = labelled
    ? scoreOps.filter(([o]) => o === "eq" || o === "ne")
    : scoreOps;
  const labels = scores[draft.score]?.labels || [];
  const ready =
    !!draft.score &&
    draft.value.trim() !== "" &&
    (labelled || kind === "boolean" || Number.isFinite(Number(draft.value)));
  return (
    <fieldset className="evals-score-filter" aria-label="Score filter">
      <legend>Filter items by score</legend>
      <label>
        Score
        <select
          aria-label="Filter score"
          value={draft.score}
          onChange={(e) => {
            const next = e.target.value;
            const k = scores[next]?.dataType || "numeric";
            setDraft({
              ...draft,
              score: next,
              op:
                (k === "categorical" || k === "text") &&
                draft.op !== "eq" &&
                draft.op !== "ne"
                  ? "eq"
                  : draft.op,
              value: k === "boolean" ? "false" : "",
            });
          }}
        >
          <option value="">Choose a score</option>
          {names.map((n) => (
            <option key={n} value={n}>
              {n}
            </option>
          ))}
        </select>
      </label>
      <label>
        Operator
        <select
          aria-label="Filter operator"
          value={draft.op}
          onChange={(e) =>
            setDraft({ ...draft, op: e.target.value as ScoreOp })
          }
        >
          {ops.map(([o, l]) => (
            <option key={o} value={o}>
              {l}
            </option>
          ))}
        </select>
      </label>
      <label>
        Value
        {kind === "boolean" ? (
          <select
            aria-label="Filter value"
            value={draft.value}
            onChange={(e) => setDraft({ ...draft, value: e.target.value })}
          >
            <option value="false">false</option>
            <option value="true">true</option>
          </select>
        ) : labelled && labels.length ? (
          <select
            aria-label="Filter value"
            value={draft.value}
            onChange={(e) => setDraft({ ...draft, value: e.target.value })}
          >
            <option value="">Choose a label</option>
            {labels.map((l) => (
              <option key={l} value={l}>
                {l}
              </option>
            ))}
          </select>
        ) : (
          <input
            aria-label="Filter value"
            inputMode={labelled ? "text" : "decimal"}
            maxLength={200}
            value={draft.value}
            onChange={(e) => setDraft({ ...draft, value: e.target.value })}
            onKeyDown={(e) => {
              if (e.key === "Enter" && ready)
                onApply({ ...draft, value: draft.value.trim() });
            }}
          />
        )}
      </label>
      <label>
        In run
        <select
          aria-label="Filter run"
          value={draft.run}
          onChange={(e) => setDraft({ ...draft, run: e.target.value })}
        >
          <option value="">Any compared run</option>
          {runs.map(([id, name]) => (
            <option key={id} value={id}>
              {name}
            </option>
          ))}
        </select>
      </label>
      <div className="evals-score-filter-actions">
        <button
          type="button"
          className="identity-button primary"
          disabled={!ready}
          onClick={() => onApply({ ...draft, value: draft.value.trim() })}
        >
          Apply
        </button>
        {value && (
          <button
            type="button"
            className="identity-button"
            onClick={() => onApply(null)}
          >
            Clear
          </button>
        )}
      </div>
    </fieldset>
  );
}

type Analytics = {
  data_type?: string;
  data_types: Record<string, number>;
  from: string;
  to: string;
  interval: string;
  count: number;
  mean?: number;
  std?: number;
  min?: number;
  max?: number;
  mode?: string;
  histogram?: { lower: number; upper: number; count: number }[];
  categories?: { label: string; count: number }[];
  by_source: Record<string, number>;
  trend: { at: string; count: number; avg: number | null }[];
};

const periods: [string, number][] = [
  ["24 hours", 1],
  ["7 days", 7],
  ["30 days", 30],
  ["90 days", 90],
];

export function ScoreAnalytics({
  teams,
  names,
}: {
  teams: Team[];
  names: (team: string) => string[];
}) {
  const [f, setF] = useState({
    team: "",
    name: "",
    days: 30,
    source: "",
    target: "",
    dataType: "",
  });
  const [result, setResult] = useState<Analytics | null>(null);
  const [error, setError] = useState("");
  const request = useRef(0);
  // A changed question invalidates the answer on screen.
  useEffect(() => {
    request.current++;
    setResult(null);
    setError("");
  }, [f.team, f.name, f.days, f.source, f.target, f.dataType]);
  // A single choice is the choice: one team, and one score of it.
  useEffect(() => {
    if (!f.team && teams.length === 1)
      setF((x) => ({ ...x, team: teams[0].id }));
    else if (f.team && !f.name && names(f.team).length === 1)
      setF((x) => ({ ...x, name: names(f.team)[0] }));
  }, [f.team, f.name, teams, names]);
  async function analyze() {
    const id = ++request.current;
    const to = new Date();
    const from = new Date(to.getTime() - f.days * 86400000);
    const q = new URLSearchParams({
      team_id: f.team,
      name: f.name,
      from: from.toISOString(),
      to: to.toISOString(),
    });
    if (f.source) q.set("source", f.source);
    if (f.target) q.set("target_type", f.target);
    if (f.dataType) q.set("data_type", f.dataType);
    try {
      const r = await api<Analytics>(`/evals/score-analytics?${q}`);
      if (id === request.current) setResult(r);
    } catch (err) {
      if (id === request.current) setError((err as Error).message);
    }
  }
  const bars =
    result?.histogram?.map((b) => ({
      label: `${fixed(b.lower)}–${fixed(b.upper)}`,
      count: b.count,
    })) ||
    result?.categories?.map((c) => ({ label: c.label, count: c.count })) ||
    [];
  const peak = Math.max(1, ...bars.map((b) => b.count));
  return (
    <section aria-label="Score analytics">
      <h3 className="evals-subhead">Score analytics</h3>
      <div className="list-toolbar evals-analytics-filters">
        <label>
          Team
          <select
            aria-label="Analytics team"
            value={f.team}
            onChange={(e) => setF({ ...f, team: e.target.value, name: "" })}
          >
            <option value="">Choose a team</option>
            {teams.map((t) => (
              <option key={t.id} value={t.id}>
                {t.name}
              </option>
            ))}
          </select>
        </label>
        <label>
          Score
          <select
            aria-label="Analytics score"
            value={f.name}
            onChange={(e) => setF({ ...f, name: e.target.value })}
          >
            <option value="">—</option>
            {names(f.team).map((n) => (
              <option key={n}>{n}</option>
            ))}
          </select>
        </label>
        <label>
          Period
          <select
            aria-label="Analytics period"
            value={f.days}
            onChange={(e) => setF({ ...f, days: Number(e.target.value) })}
          >
            {periods.map(([label, days]) => (
              <option key={days} value={days}>
                Last {label}
              </option>
            ))}
          </select>
        </label>
        <label>
          Source
          <select
            aria-label="Analytics source"
            value={f.source}
            onChange={(e) => setF({ ...f, source: e.target.value })}
          >
            <option value="">All sources</option>
            <option value="eval">Judges</option>
            <option value="annotation">Annotation</option>
            <option value="api">API feedback</option>
          </select>
        </label>
        <label>
          Target
          <select
            aria-label="Analytics target"
            value={f.target}
            onChange={(e) => setF({ ...f, target: e.target.value })}
          >
            <option value="">All targets</option>
            <option value="request">Requests</option>
            <option value="session">Sessions</option>
            <option value="run_item">Experiment items</option>
          </select>
        </label>
        <label>
          Data type
          <select
            aria-label="Analytics data type"
            value={f.dataType}
            onChange={(e) => setF({ ...f, dataType: e.target.value })}
          >
            <option value="">Automatic</option>
            <option value="numeric">Numeric</option>
            <option value="boolean">Boolean</option>
            <option value="categorical">Categorical</option>
            <option value="text">Text</option>
          </select>
        </label>
        <EvalsAction>
          <button
            className="identity-button primary evals-grid-button"
            disabled={!f.team || !f.name}
            onClick={() => void analyze()}
          >
            Analyze
          </button>
        </EvalsAction>
      </div>
      {error && (
        <div className="identity-message" role="status">
          {error}
        </div>
      )}
      {!result && !error && (
        <EvalsEmpty
          compact
          title="Choose a team and a score, then Analyze"
          anchor="#score-analytics"
        >
          Score analytics shows how one score of a team is spread (a histogram
          for numbers, a count per label) and how it moved over the period, from
          judges, reviewers and application feedback alike.
        </EvalsEmpty>
      )}
      {result && !result.count && (
        <EvalsEmpty title="No scores in this period" anchor="#score-analytics">
          No score of this name matches the period and filters. Widen the
          period, clear the source or target filter, or check that judges or
          applications write scores with this name.
        </EvalsEmpty>
      )}
      {result && result.count > 0 && (
        <div className="evals-analytics">
          <div className="evals-stats" aria-label="Score statistics">
            <span>
              <small>Count</small>
              {number(result.count)}
            </span>
            {result.mean !== undefined && (
              <span>
                <small>
                  {result.data_type === "boolean" ? "True rate" : "Mean"}
                </small>
                {result.data_type === "boolean"
                  ? `${(result.mean * 100).toFixed(1)}%`
                  : fixed(result.mean, 3)}
              </span>
            )}
            {result.std !== undefined && result.data_type === "numeric" && (
              <span>
                <small>Std dev</small>
                {fixed(result.std, 3)}
              </span>
            )}
            {result.data_type === "numeric" && (
              <span>
                <small>Range</small>
                {fixed(result.min)} – {fixed(result.max)}
              </span>
            )}
            {result.mode && (
              <span>
                <small>Mode</small>
                {result.mode}
              </span>
            )}
            <span>
              <small>By source</small>
              {Object.entries(result.by_source)
                .map(([s, n]) => `${s} ${n}`)
                .join(" · ")}
            </span>
          </div>
          {bars.length > 0 && (
            <div aria-label="Score distribution" className="evals-bars">
              <h4>Distribution</h4>
              {bars.map((b) => (
                <div key={b.label} className="evals-bar">
                  <span>{b.label}</span>
                  <i>
                    <b style={{ width: `${(b.count / peak) * 100}%` }} />
                  </i>
                  <span>{b.count}</span>
                </div>
              ))}
            </div>
          )}
          <div aria-label="Score trend" className="evals-trend">
            <h4>
              Trend by {result.interval}
              <small>
                {time(result.from)} – {time(result.to)}
              </small>
            </h4>
            <TimeSeriesChart
              label={`Scores per ${result.interval}`}
              buckets={result.trend.map((b) => ({
                at: b.at,
                value: b.count,
                detail: b.avg === null ? undefined : `average ${fixed(b.avg)}`,
              }))}
              from={result.from}
              to={result.to}
              interval={result.interval}
              unit="scores"
            />
          </div>
        </div>
      )}
    </section>
  );
}

// The value of one evaluator in one run for the score matrix: its pass
// rate with pass criteria, else its mean, else its top label's share.
function matrixValue(a: CmpRun["scores"][string] | undefined): {
  text: string;
  rate?: number;
} {
  if (!a) return { text: "—" };
  if (a.assessed) {
    const rate = (a.passed ?? 0) / a.assessed;
    return {
      text: `${Math.round(rate * 100)}% pass (${a.passed}/${a.assessed})`,
      rate,
    };
  }
  if (a.avg !== undefined) return { text: `${fixed(a.avg)} mean`, rate: a.avg };
  const labels = Object.entries(a.distribution || {}).sort(
    (x, y) => y[1] - x[1],
  );
  if (!labels.length) return { text: "—" };
  const total = labels.reduce((n, [, c]) => n + c, 0);
  return { text: `${labels[0][0]} ${labels[0][1]}/${total}` };
}

/** Score matrix: scores as rows, runs as columns, each cell its
 * pass rate, mean or top label, with the delta against the baseline and,
 * for a categorical score, how many items changed label. */
function ScoreMatrix({
  runs,
  names,
  baseline,
}: {
  runs: CmpRun[];
  names: string[];
  baseline: string;
}) {
  const base = runs.find((r) => r.id === baseline);
  return (
    <ScrollTable
      label="Score matrix"
      sticky
      stack="md"
      className="evals-cmp-scroll"
    >
      <table className="evals-cmp-table" aria-label="Score matrix">
        <thead>
          <tr>
            <th>Score</th>
            {runs.map((r) => (
              <th key={r.id} className="num">
                {r.name}
                {r.id === baseline ? " (baseline)" : ""}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {names.map((n) => {
            const b = matrixValue(base?.scores[n]);
            return (
              <tr key={n} aria-label={`Score ${n}`}>
                <td data-label="Score">
                  <strong>{n}</strong>
                </td>
                {runs.map((r) => {
                  const v = matrixValue(r.scores[n]);
                  const t = r.vs_baseline?.[n];
                  const kind = (x?: CmpRun["scores"][string]) =>
                    x?.assessed ? "rate" : x?.avg !== undefined ? "mean" : "";
                  // A delta only between values of one kind: a pass rate
                  // against a pass rate, a mean against a mean.
                  const d =
                    r.id !== baseline &&
                    v.rate !== undefined &&
                    b.rate !== undefined &&
                    kind(r.scores[n]) === kind(base?.scores[n])
                      ? v.rate - b.rate
                      : undefined;
                  return (
                    <td
                      key={r.id}
                      className="num"
                      data-label={`${r.name}${r.id === baseline ? " (baseline)" : ""}`}
                      aria-label={`${n} in ${r.name}`}
                    >
                      <div className="evals-cmp-cell">
                        {v.text}
                        {d !== undefined && (
                          <span
                            className={`evals-avg-delta ${d > 1e-9 ? "up" : d < -1e-9 ? "down" : ""}`}
                          >
                            {" "}
                            {formatSignedDelta(
                              r.scores[n]?.assessed ? d * 100 : d,
                            )}
                            {r.scores[n]?.assessed ? " pts" : ""} vs baseline
                          </span>
                        )}
                        {t && (
                          <small>
                            ↗ {t.improved} · ↘ {t.regressed}
                            {t.changed ? ` · ↻ ${t.changed} changed` : ""}
                          </small>
                        )}
                      </div>
                    </td>
                  );
                })}
              </tr>
            );
          })}
        </tbody>
      </table>
    </ScrollTable>
  );
}

/** What each compared run ran: model, prompt and revision with
 * a link to the revision, dataset version and evaluator versions; rows
 * that differ are marked, and Differences only hides the rest. */
function RunConfiguration({
  runs,
  baseline,
}: {
  runs: CmpRun[];
  baseline: string;
}) {
  const [diffOnly, setDiffOnly] = useState(false);
  const rows: [string, (r: CmpRun) => ReactNode, (r: CmpRun) => string][] = [
    // An API run names itself (API · <model the client gave>), as in the
    // list and the run summary.
    ["Model", (r) => runSource(r) || "—", (r) => runSource(r)],
    [
      "Prompt",
      (r) =>
        r.prompt_id ? (
          <a
            className="identity-link"
            href={promptPageHash(r.prompt_id, r.prompt_revision, r.team_id)}
          >
            {r.prompt_id}{" "}
            {r.prompt_revision ? "r" + r.prompt_revision : "(file)"}
          </a>
        ) : (
          "item input"
        ),
      (r) => (r.prompt_id || "") + "@" + (r.prompt_revision || 0),
    ],
    [
      "Dataset as of",
      (r) =>
        r.dataset_as_of ? new Date(r.dataset_as_of).toLocaleString() : "—",
      (r) => r.dataset_as_of || "",
    ],
    [
      "Evaluators",
      (r) =>
        (r.evaluators || []).map((e) => e.name + " v" + e.version).join(", ") ||
        "—",
      (r) =>
        (r.evaluators || [])
          .map((e) => e.id + ":" + e.version)
          .sort()
          .join(","),
    ],
  ];
  const differs = (key: (r: CmpRun) => string) =>
    new Set(runs.map(key)).size > 1;
  const shown = rows.filter(([, , key]) => !diffOnly || differs(key));
  return (
    <section className="evals-cmp-config" aria-label="Run configuration">
      <label className="evals-chart-toggle">
        <input
          type="checkbox"
          checked={diffOnly}
          onChange={(e) => setDiffOnly(e.target.checked)}
        />
        Differences only
      </label>
      <ScrollTable
        label="Configuration"
        sticky
        stack="md"
        className="evals-cmp-scroll"
      >
        <table className="evals-cmp-table" aria-label="Configuration">
          <thead>
            <tr>
              <th>Setting</th>
              {runs.map((r) => (
                <th key={r.id}>
                  {r.name}
                  {r.id === baseline ? " (baseline)" : ""}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {shown.map(([label, cell, key]) => (
              <tr key={label} className={differs(key) ? "regressed" : ""}>
                <td data-label="Setting">
                  <strong>{label}</strong>
                  {differs(key) ? <small> differs</small> : null}
                </td>
                {runs.map((r) => (
                  <td key={r.id} data-label={r.name}>
                    {cell(r)}
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </ScrollTable>
    </section>
  );
}
