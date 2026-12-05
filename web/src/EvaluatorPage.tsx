import { useEffect, useState } from "react";
import { ArrowLeft } from "lucide-react";
import { api, time } from "./api";
import {
  healthClasses,
  healthDetail,
  healthText,
  type EvaluatorHealth,
} from "./EvalsPage";
import {
  judgeCostText,
  judgeSpanOf,
  valueText,
  type EvaluationResult,
} from "./Evaluations";
import { Dialog, EvaluatorChips, useLoad } from "./EvaluatorParts";
import {
  AutomationsMonitorsTab,
  type EvaluatorAutomations,
  type EvaluatorMonitoring,
} from "./EvaluatorMonitors";
import { Identifier } from "./Identifier";
import { TabStrip } from "./TabStrip";
import { RunsPanel } from "./EvaluatorGallery";
import { TimeSeriesChart } from "./TimeSeriesChart";
import { formatLedgerCost, localTime, utcTitle } from "./format";
import {
  backfillBody,
  backfillWindows,
  categoryTrend,
  costBasisLabel,
  diffRows,
  diffSummary,
  evaluatorType,
  jobCountRows,
  pendingLabel,
  percentText,
  reasonText,
  tracesHref,
  usdText,
  type CategoryPoint,
  type CostEstimate,
  type DiffLine,
  type EvaluatorPageTab,
  type EvaluatorRecord,
} from "./evaluators.ts";

// The evaluator page: what one evaluator produced (Results),
// what it is (Configuration), how it changed (Versions) and whether it
// runs (Health), with its lifecycle actions in the header. The server
// decides every action; the buttons follow the session's permissions.

type OpenTrace = (traceID: string, spanID?: string) => void;

type Stats = {
  results: number;
  pass: number;
  fail: number;
  errors: number;
  skipped: number;
  pass_rate?: number;
  cost?: {
    state: "known" | "partial" | "unknown";
    known_usd: string;
    requests: number;
    unvalued_requests: number;
  };
  cost_per_result_usd?: string;
  input_tokens?: number;
  output_tokens?: number;
  avg_tokens?: number;
};
type ResultsView = {
  from: string;
  to: string;
  step: string;
  summary: Stats;
  series: {
    bucket: string;
    pass: number;
    fail: number;
    none: number;
    errors: number;
    skipped: number;
  }[];
  categories: { label: string; count: number; share: number }[];
  category_series?: CategoryPoint[];
  version_markers: { version: number; at: string }[];
  traces_query: string;
  mean?: number;
  next_cursor?: string;
  data: EvaluationResult[];
};
type VersionRow = {
  version: number;
  source: string;
  note?: string;
  created_by: string;
  created_at: string;
  published: boolean;
  restored_from?: number;
  published_at?: string;
  published_by?: string;
  spec_text?: string;
  stats?: Stats;
};
type CompareView = {
  a: VersionRow;
  b: VersionRow;
  diff: DiffLine[];
  from: string;
  to: string;
};
type HealthView = {
  health?: EvaluatorHealth;
  by_reason: { status: string; reason: string; count: number }[];
  jobs: Record<string, number>;
  events: {
    id: number;
    at: string;
    action: string;
    actor: string;
    from_status?: string;
    to_status?: string;
    from_version?: number;
    to_version?: number;
    reason?: string;
  }[];
  window_days: number;
  status: string;
  paused_reason?: string;
  judge_latency_ms?: number;
  judge_requests?: number;
  spent_today_usd?: string;
  max_daily_cost_usd?: string;
};
type Job = {
  id: number;
  evaluator_version: number;
  scope: string;
  target: string;
  trace_id?: string;
  span_id?: string;
  session_id?: string;
  kind: string;
  status: string;
  outcome?: string;
  attempts: number;
  due_at: string;
  created_at: string;
  error?: string;
  finished_at?: string;
};

const pageTabs: [EvaluatorPageTab, string][] = [
  ["results", "Results"],
  ["configuration", "Configuration"],
  ["versions", "Versions"],
  ["health", "Health"],
  ["runs", "Runs"],
  ["automations", "Automations & monitors"],
];
// Pass, fail, no assessment, errors, skipped: the order of the stacked
// bars and of their legend.
const seriesParts: [string, string][] = [
  ["Pass", "var(--color-success)"],
  ["Fail", "var(--color-danger)"],
  ["No assessment", "var(--color-info)"],
  ["Errors", "var(--color-warning)"],
  ["Skipped", "var(--color-text-faint)"],
];
// One colour per category of the trend, in the order of its legend.
const categoryColors = [
  "var(--color-chart-eval-runs-1)",
  "var(--color-chart-eval-runs-2)",
  "var(--color-chart-eval-runs-3)",
  "var(--color-chart-eval-runs-4)",
  "var(--color-chart-eval-runs-5)",
];
const sourceLabels: Record<string, string> = {
  save: "Saved",
  restore: "Restored",
  migration: "Migrated",
  recovered_from_run: "Recovered from a run",
  rule_fold: "Folded from a rule",
  yaml: "Configuration file",
};

const Time = ({ at }: { at: string }) => (
  <time dateTime={at} title={utcTitle(at)}>
    {localTime(at)}
  </time>
);

function resultState(r: EvaluationResult): [string, string] {
  if (r.status === "error") return ["is-error", "Error"];
  if (r.status === "skipped") return ["is-skipped", "Skipped"];
  if (r.assessment === "pass") return ["is-pass", "Pass"];
  if (r.assessment === "fail") return ["is-fail", "Fail"];
  return ["is-none", "No assessment"];
}

export function EvaluatorPage({
  id,
  tab,
  csrf,
  canManage,
  canPublish,
  narrow,
  editNote = false,
  version,
  teamName,
  onTab,
  onEdit,
  onBack,
  onChanged,
  onDeleted,
  onOpenTrace,
  monitoring = null,
  automations = null,
  codeOn = false,
}: {
  // On-demand runs (code_evaluators): the Runs tab.
  codeOn?: boolean;
  id: string;
  tab: EvaluatorPageTab;
  csrf: string;
  canManage: boolean;
  canPublish: boolean;
  // Below 768 px the editor is read-only: no Edit action.
  narrow: boolean;
  // The edit address was opened on a narrow screen: say why it is not
  // the editor.
  editNote?: boolean;
  // Changes after a write elsewhere (the editor saved).
  version: number;
  teamName: (id: string) => string;
  onTab: (tab: EvaluatorPageTab) => void;
  onEdit: () => void;
  onBack: () => void;
  onChanged: () => void;
  onDeleted: () => void;
  onOpenTrace?: OpenTrace;
  // Evaluation monitors: half of the Automations & monitors
  // tab, when on.
  monitoring?: EvaluatorMonitoring | null;
  // Review automations: the other half of that tab, when on.
  automations?: EvaluatorAutomations | null;
}) {
  const [local, setLocal] = useState(0);
  const stamp = `${version}:${local}`;
  const base = `/evals/evaluators/${encodeURIComponent(id)}`;
  const { data: ev, error } = useLoad<EvaluatorRecord>(base, stamp);
  const [notice, setNotice] = useState({ text: "", ok: true });
  const [busy, setBusy] = useState(false);
  const [dialog, setDialog] = useState<"" | "delete" | "backfill">("");
  // Writes go through here: one at a time, then the page reads again.
  async function act<T>(
    action: () => Promise<T>,
    done: (r: T) => string,
  ): Promise<T | undefined> {
    setBusy(true);
    setNotice({ text: "", ok: true });
    try {
      const r = await action();
      setNotice({ text: done(r), ok: true });
      setLocal((n) => n + 1);
      onChanged();
      return r;
    } catch (e) {
      setNotice({ text: (e as Error).message, ok: false });
    } finally {
      setBusy(false);
    }
  }
  const post = <T,>(path: string, body?: unknown) =>
    api<T>(
      base + path,
      { method: "POST", body: JSON.stringify(body ?? {}) },
      csrf,
    );
  const setStatus = (status: string) =>
    act(
      () => post<EvaluatorRecord>("/status", { status }),
      (r) =>
        `${r.name} is ${status === "active" ? "active" : status === "paused" ? "paused" : "disabled"}`,
    );

  if (error)
    return (
      <div className="evaluator-page">
        <button type="button" className="link-button" onClick={onBack}>
          <ArrowLeft size={13} aria-hidden="true" /> Evaluators
        </button>
        <p className="identity-message" role="alert">
          {error}
        </p>
      </div>
    );
  if (!ev) return <p className="muted">Loading the evaluator…</p>;

  const managed = ev.managed_by === "yaml";
  const status = ev.status ?? "draft";
  const published = ev.published_version !== undefined;
  return (
    <div className="evaluator-page">
      <button type="button" className="link-button" onClick={onBack}>
        <ArrowLeft size={13} aria-hidden="true" /> Evaluators
      </button>
      <header className="evaluator-head">
        <div>
          <h2>{ev.name}</h2>
          <EvaluatorChips ev={ev} />
          <p className="muted">
            {ev.description ? `${ev.description} · ` : ""}
            {teamName(ev.team_id)} · version {ev.version}
            {published
              ? ` · published version ${ev.published_version}`
              : " · not published"}
            {status === "paused" && ev.paused_reason
              ? ` · paused: ${ev.paused_reason}`
              : ""}
          </p>
        </div>
        {!managed && (
          <div className="identity-actions" aria-label="Evaluator actions">
            {canManage && !narrow && (
              <button
                type="button"
                className="identity-button"
                onClick={onEdit}
              >
                Edit
              </button>
            )}
            {canPublish && status === "active" && (
              <button
                type="button"
                className="identity-button"
                disabled={busy}
                onClick={() => void setStatus("paused")}
              >
                Pause
              </button>
            )}
            {canPublish &&
              published &&
              (status === "paused" || status === "disabled") && (
                <button
                  type="button"
                  className="identity-button"
                  disabled={busy}
                  onClick={() => void setStatus("active")}
                >
                  Resume
                </button>
              )}
            {canPublish && (status === "active" || status === "paused") && (
              <button
                type="button"
                className="identity-button"
                disabled={busy}
                onClick={() => void setStatus("disabled")}
              >
                Disable
              </button>
            )}
            {canPublish && published && status === "active" && (
              <button
                type="button"
                className="identity-button"
                disabled={busy}
                onClick={() => setDialog("backfill")}
              >
                Backfill
              </button>
            )}
            {canManage && (
              <button
                type="button"
                className="identity-button danger"
                disabled={busy}
                onClick={() => setDialog("delete")}
              >
                Delete
              </button>
            )}
          </div>
        )}
      </header>
      {managed && (
        <p className="evaluator-note" role="note">
          This evaluator is declared in the configuration file and is read-only
          here: change it in the file.
        </p>
      )}
      {!managed && !canPublish && (
        <p className="evaluator-note" role="note">
          Publishing, pausing and backfilling an evaluator need the{" "}
          <code>evaluators:publish</code> permission.
        </p>
      )}
      {notice.text && (
        <div
          className={notice.ok ? "success-banner" : "identity-message"}
          role="status"
        >
          {notice.text}
        </div>
      )}
      <TabStrip
        label="Evaluator sections"
        tabs={pageTabs
          .filter(([id]) => id !== "automations" || monitoring || automations)
          .filter(([id]) => id !== "runs" || codeOn)
          .map(([id, label]) => ({ id, label }))}
        value={tab}
        onChange={onTab}
      />
      {tab === "results" && (
        <ResultsTab base={base} stamp={stamp} onOpenTrace={onOpenTrace} />
      )}
      {tab === "configuration" && (
        <ConfigurationTab
          ev={ev}
          base={base}
          stamp={stamp}
          narrowNote={narrow && (editNote || (canManage && !managed))}
        />
      )}
      {tab === "versions" && (
        <VersionsTab
          ev={ev}
          base={base}
          stamp={stamp}
          busy={busy}
          canRestore={canManage && !managed}
          canPublish={canPublish && !managed}
          onPublish={(v) =>
            act(
              () => post<EvaluatorRecord>("/publish", { version: v }),
              (r) => `Version ${v} of ${r.name} is published`,
            )
          }
          onRestore={(v) =>
            act(
              () => post<EvaluatorRecord>(`/restore/${v}`),
              (r) =>
                `Version ${v} restored as version ${r.version}; publish it to run it`,
            )
          }
        />
      )}
      {tab === "health" && (
        <HealthTab base={base} stamp={stamp} onOpenTrace={onOpenTrace} />
      )}
      {tab === "runs" && codeOn && (
        <RunsPanel
          evaluator={ev}
          csrf={csrf}
          canRun={canPublish}
          narrow={narrow}
          onChanged={onChanged}
        />
      )}
      {tab === "automations" && (monitoring || automations) && (
        <AutomationsMonitorsTab
          monitoring={monitoring}
          automations={automations}
          ev={{ ...ev, type: evaluatorType(ev) }}
        />
      )}
      {dialog === "delete" && (
        <Dialog label={`Delete ${ev.name}`} onClose={() => setDialog("")}>
          <p>
            The evaluator stops running and leaves the list. Its results stay on
            the traces they judged.
          </p>
          <div className="evaluator-dialog-foot">
            <button
              type="button"
              className="identity-button"
              onClick={() => setDialog("")}
            >
              Cancel
            </button>
            <button
              type="button"
              className="identity-button primary"
              disabled={busy}
              onClick={async () => {
                setBusy(true);
                try {
                  await api(base, { method: "DELETE" }, csrf);
                  onChanged();
                  onDeleted();
                } catch (e) {
                  setNotice({ text: (e as Error).message, ok: false });
                  setDialog("");
                } finally {
                  setBusy(false);
                }
              }}
            >
              Delete evaluator
            </button>
          </div>
        </Dialog>
      )}
      {dialog === "backfill" && (
        <BackfillDialog
          name={ev.name}
          unit={ev.scope ?? "span"}
          run={(body) =>
            post<BackfillAnswer>("/backfill", body).then((r) => {
              if (!body.dry_run) {
                setNotice({
                  text: `${r.queued} ${r.queued === 1 ? "run" : "runs"} queued for version ${r.version}`,
                  ok: true,
                });
                setLocal((n) => n + 1);
              }
              return r;
            })
          }
          onClose={() => setDialog("")}
        />
      )}
    </div>
  );
}

type BackfillAnswer = {
  matched: number;
  limit: number;
  version: number;
  dry_run: boolean;
  queued: number;
  cost?: CostEstimate;
};

// A backfill runs the published version over the past. It always starts
// with a dry run: how many targets match and what judging them costs.
function BackfillDialog({
  name,
  unit,
  run,
  onClose,
}: {
  name: string;
  unit: string;
  run: (body: ReturnType<typeof backfillBody>) => Promise<BackfillAnswer>;
  onClose: () => void;
}) {
  const [hours, setHours] = useState(24);
  const [limit, setLimit] = useState("500");
  const [dry, setDry] = useState<BackfillAnswer | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const send = async (dryRun: boolean) => {
    setBusy(true);
    setError("");
    try {
      const r = await run(backfillBody(hours, Number(limit), dryRun));
      if (dryRun) setDry(r);
      else onClose();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog label={`Backfill ${name}`} onClose={onClose}>
      <p>
        Runs the published version over past traffic its filter selects, newest
        first. Sampling is not applied, and a target this version already judged
        is skipped.
      </p>
      <div className="evaluator-dialog-fields">
        <label>
          Window
          <select
            aria-label="Backfill window"
            value={hours}
            onChange={(e) => {
              setHours(Number(e.target.value));
              setDry(null);
            }}
          >
            {backfillWindows.map(([h, label]) => (
              <option key={h} value={h}>
                {label}
              </option>
            ))}
          </select>
        </label>
        <label>
          Limit (1–1000 {unit}s)
          <input
            aria-label="Backfill limit"
            type="number"
            min={1}
            max={1000}
            value={limit}
            onChange={(e) => {
              setLimit(e.target.value);
              setDry(null);
            }}
          />
        </label>
      </div>
      {error && (
        <p className="identity-message" role="alert">
          {error}
        </p>
      )}
      {dry && (
        <p className="evaluator-dry" role="status" aria-label="Dry run">
          <strong>
            {dry.matched}{" "}
            {dry.matched === 1 ? `${unit} matches` : `${unit}s match`}
          </strong>{" "}
          (limit {dry.limit}), judged by version {dry.version}. Estimated cost:{" "}
          {dry.cost
            ? `${dry.cost.basis === "none" ? "US$0" : usdText(dry.cost.weekly_usd)}${costBasisLabel(dry.cost) ? ` (${costBasisLabel(dry.cost)})` : ""}`
            : "not shown to this session"}
          .
        </p>
      )}
      <div className="evaluator-dialog-foot">
        <button type="button" className="identity-button" onClick={onClose}>
          Cancel
        </button>
        <button
          type="button"
          className={`identity-button${dry ? "" : " primary"}`}
          disabled={busy}
          onClick={() => void send(true)}
        >
          Dry run
        </button>
        {dry && (
          <button
            type="button"
            className="identity-button primary"
            disabled={busy || !dry.matched}
            onClick={() => void send(false)}
          >
            Queue {dry.matched} {dry.matched === 1 ? "run" : "runs"}
          </button>
        )}
      </div>
    </Dialog>
  );
}

function ResultsTab({
  base,
  stamp,
  onOpenTrace,
}: {
  base: string;
  stamp: string;
  onOpenTrace?: OpenTrace;
}) {
  const [assessment, setAssessment] = useState("");
  const [version, setVersion] = useState("");
  const query = new URLSearchParams();
  // The filter is an assessment (pass, fail) or a status (error, skipped):
  // results that could not judge are found by their own filter, not by
  // paging past every pass and fail.
  if (assessment.startsWith("status:"))
    query.set("status", assessment.slice("status:".length));
  else if (assessment) query.set("assessment", assessment);
  if (version) query.set("version", version);
  const path = `${base}/results${query.toString() ? `?${query}` : ""}`;
  const { data, error } = useLoad<ResultsView>(path, stamp);
  // Every version that has results, kept while the version filter narrows
  // the answer to one.
  const [versions, setVersions] = useState<number[]>([]);
  useEffect(() => {
    if (data && !version)
      setVersions(data.version_markers.map((m) => m.version));
  }, [data, version]);
  // Later pages of the table, appended under the first.
  const [more, setMore] = useState<{
    path: string;
    rows: EvaluationResult[];
    cursor?: string;
  }>({ path: "", rows: [] });
  const extra = more.path === path ? more : { path, rows: [], cursor: "" };
  const cursor = more.path === path ? more.cursor : data?.next_cursor;
  if (error)
    return (
      <p className="identity-message" role="alert">
        {error}
      </p>
    );
  if (!data) return <p className="muted">Loading results…</p>;
  const s = data.summary;
  const rows = [...data.data, ...extra.rows];
  const trend = categoryTrend(
    data.category_series ?? [],
    categoryColors.length,
  );
  return (
    <div role="tabpanel" aria-label="Results" className="evaluator-tab">
      <div className="evaluator-stats" aria-label="Result summary">
        <div>
          <span>Pass rate</span>
          <strong>{percentText(s.pass_rate)}</strong>
        </div>
        <div>
          <span>Results</span>
          <strong>{s.results.toLocaleString("en")}</strong>
        </div>
        <div>
          <span>Pass / fail</span>
          <strong>
            {s.pass.toLocaleString("en")} / {s.fail.toLocaleString("en")}
          </strong>
        </div>
        <div>
          <span>Errors</span>
          <strong>{s.errors.toLocaleString("en")}</strong>
        </div>
        <div>
          <span>Skipped</span>
          <strong>{s.skipped.toLocaleString("en")}</strong>
        </div>
        {data.mean !== undefined && (
          <div>
            <span>Mean score</span>
            <strong>{Number(data.mean.toFixed(3))}</strong>
          </div>
        )}
      </div>
      <section className="panel evaluator-panel" aria-label="Results over time">
        <div className="evaluator-panel-head">
          <h3>Results over time</h3>
          <span className="evaluator-legend">
            {seriesParts.map(([label, color]) => (
              <span key={label}>
                <i style={{ background: color }} />
                {label}
              </span>
            ))}
          </span>
        </div>
        {data.series.length ? (
          <TimeSeriesChart
            label="Results over time"
            from={data.from}
            to={data.to}
            interval={data.step}
            unit="results"
            partColors={seriesParts.map(([, color]) => color)}
            markers={data.version_markers.map((m) => ({
              at: m.at,
              label: `v${m.version}`,
            }))}
            buckets={data.series.map((b) => ({
              at: b.bucket,
              value: b.pass + b.fail + b.none + b.errors + b.skipped,
              parts: [b.pass, b.fail, b.none, b.errors, b.skipped],
              detail: `${b.pass} pass, ${b.fail} fail, ${b.errors} errors, ${b.skipped} skipped`,
            }))}
          />
        ) : (
          <p className="muted">No result in this window.</p>
        )}
        {data.version_markers.length > 0 && (
          <p className="muted" aria-label="Version markers">
            First result of each version:{" "}
            {data.version_markers.map((m, i) => (
              <span key={m.version}>
                {i ? ", " : ""}v{m.version} <Time at={m.at} />
              </span>
            ))}
          </p>
        )}
      </section>
      <div className="evaluator-columns">
        {data.categories.length > 0 && (
          <section
            className="panel evaluator-panel"
            aria-label="Top categories"
          >
            <h3>Top categories</h3>
            <ul className="evaluator-bars">
              {data.categories.map((c) => (
                <li key={c.label}>
                  <span className="evaluator-bar-label">{c.label}</span>
                  <span className="evaluator-bar-track" aria-hidden="true">
                    <span
                      style={{ width: `${Math.min(100, c.share * 100)}%` }}
                    />
                  </span>
                  <span className="data-num">
                    {c.count} · {percentText(c.share)}
                  </span>
                </li>
              ))}
            </ul>
          </section>
        )}
        {trend.buckets.length > 0 && (
          <section
            className="panel evaluator-panel"
            aria-label="Categories over time"
          >
            <div className="evaluator-panel-head">
              <h3>Categories over time</h3>
              <span className="evaluator-legend">
                {trend.labels.map((label, i) => (
                  <span key={label}>
                    <i style={{ background: categoryColors[i] }} />
                    {label}
                  </span>
                ))}
              </span>
            </div>
            <TimeSeriesChart
              label="Categories over time"
              from={data.from}
              to={data.to}
              interval={data.step}
              unit="results"
              partColors={categoryColors}
              buckets={trend.buckets}
            />
          </section>
        )}
      </div>
      <div className="evaluator-toolbar">
        <div
          className="evaluator-segments"
          role="group"
          aria-label="Result filter"
        >
          {[
            ["", "All"],
            ["pass", "Pass"],
            ["fail", "Fail"],
            ["status:error", "Errors"],
            ["status:skipped", "Skipped"],
          ].map(([v, label]) => (
            <button
              key={v}
              type="button"
              aria-pressed={assessment === v}
              onClick={() => setAssessment(v)}
            >
              {label}
            </button>
          ))}
        </div>
        <label>
          Version
          <select
            aria-label="Version filter"
            value={version}
            onChange={(e) => setVersion(e.target.value)}
          >
            <option value="">All versions</option>
            {versions.map((v) => (
              <option key={v} value={v}>
                Version {v}
              </option>
            ))}
          </select>
        </label>
        {data.traces_query && (
          <a
            className="link-button"
            href={tracesHref("traces", data.traces_query)}
          >
            View in Traces
          </a>
        )}
      </div>
      {!rows.length ? (
        <p className="muted">No result matches these filters.</p>
      ) : (
        <ul className="evaluator-results" aria-label="Evaluator results">
          {rows.map((r) => {
            const [cls, label] = resultState(r);
            return (
              <li key={r.id} className={cls}>
                <div className="evaluator-result-main">
                  <span className={`evaluation-state ${cls}`}>{label}</span>
                  <strong>{valueText(r)}</strong>
                  {r.evaluator_version !== undefined && (
                    <span className="muted">v{r.evaluator_version}</span>
                  )}
                  <Time at={r.created_at} />
                  {judgeCostText(r) && (
                    <span className="muted">{judgeCostText(r)}</span>
                  )}
                </div>
                {r.status && r.status !== "ok" && (
                  <p className="evaluation-reason">
                    {r.status_reason ? reasonText(r.status_reason) : r.status}
                    {r.error?.message ? ` — ${r.error.message}` : ""}
                  </p>
                )}
                {r.comment && <p className="evaluation-comment">{r.comment}</p>}
                <div className="evaluator-result-links">
                  {r.trace_id && <Identifier value={r.trace_id} max={18} />}
                  {!r.trace_id && r.session_id && (
                    <span className="muted">session {r.session_id}</span>
                  )}
                  {r.trace_id && onOpenTrace && (
                    <button
                      type="button"
                      className="link-button"
                      aria-label={`View trace ${r.trace_id}`}
                      onClick={() => onOpenTrace(r.trace_id!, r.span_id)}
                    >
                      View trace
                    </button>
                  )}
                  {r.judge_trace_id && onOpenTrace && (
                    <button
                      type="button"
                      className="link-button"
                      aria-label={`View judge trace of result ${r.id}`}
                      onClick={() =>
                        onOpenTrace(
                          r.judge_trace_id!,
                          judgeSpanOf(r.judge_trace_id!),
                        )
                      }
                    >
                      View judge trace
                    </button>
                  )}
                </div>
              </li>
            );
          })}
        </ul>
      )}
      {cursor && (
        <button
          type="button"
          className="identity-button"
          onClick={async () => {
            const q = new URLSearchParams(query);
            q.set("cursor", cursor);
            try {
              const next = await api<ResultsView>(`${base}/results?${q}`);
              setMore({
                path,
                rows: [...extra.rows, ...next.data],
                cursor: next.next_cursor ?? "",
              });
            } catch {
              setMore({ path, rows: extra.rows, cursor: "" });
            }
          }}
        >
          Load more results
        </button>
      )}
    </div>
  );
}

function ConfigurationTab({
  ev,
  base,
  stamp,
  narrowNote,
}: {
  ev: EvaluatorRecord;
  base: string;
  stamp: string;
  narrowNote: boolean;
}) {
  const published = ev.published_version;
  const ahead = published === undefined || ev.version > published;
  const live = useLoad<VersionRow>(
    published === undefined ? null : `${base}/versions/${published}`,
    stamp,
  );
  const latest = useLoad<VersionRow>(
    ahead ? `${base}/versions/${ev.version}` : null,
    stamp,
  );
  const failure = live.error || latest.error;
  return (
    <div role="tabpanel" aria-label="Configuration" className="evaluator-tab">
      {narrowNote && (
        <p className="evaluator-note" role="note">
          Edit on a wider screen (≥ 768 px). This screen shows the configuration
          as it is.
        </p>
      )}
      {failure && (
        <p className="identity-message" role="alert">
          {failure}
        </p>
      )}
      {published !== undefined && (
        <section className="panel evaluator-panel">
          <h3>Published version {published}</h3>
          <p className="muted">The version live traffic runs.</p>
          {live.data ? (
            <pre
              className="evaluator-spec"
              aria-label={`Specification of version ${published}`}
            >
              {live.data.spec_text}
            </pre>
          ) : (
            !live.error && <p className="muted">Loading…</p>
          )}
        </section>
      )}
      {ahead && (
        <section className="panel evaluator-panel">
          <h3>
            {published === undefined ? "Draft" : "Latest"} version {ev.version}
          </h3>
          <p className="evaluator-note" role="note">
            {published === undefined
              ? "Not published yet: it runs on no traffic until a version is published."
              : "Draft ahead of the published version: live traffic keeps running the published one until this is published."}
          </p>
          {latest.data ? (
            <pre
              className="evaluator-spec"
              aria-label={`Specification of version ${ev.version}`}
            >
              {latest.data.spec_text}
            </pre>
          ) : (
            !latest.error && <p className="muted">Loading…</p>
          )}
        </section>
      )}
    </div>
  );
}

function statRows(
  s: Stats | undefined,
): [string, (s: Stats) => string | number][] {
  const rows: [string, (s: Stats) => string | number][] = [
    ["Results", (x) => x.results.toLocaleString("en")],
    ["Pass rate", (x) => percentText(x.pass_rate)],
    ["Errors", (x) => x.errors.toLocaleString("en")],
    ["Skipped", (x) => x.skipped.toLocaleString("en")],
  ];
  // Costs and tokens are answered only to a session that may see costs.
  if (s?.cost)
    rows.push(
      ["Total cost", (x) => formatLedgerCost(x.cost)],
      [
        "Cost per result",
        (x) => (x.cost_per_result_usd ? usdText(x.cost_per_result_usd) : "—"),
      ],
      [
        "Tokens (average)",
        (x) =>
          x.avg_tokens === undefined
            ? "—"
            : Math.round(x.avg_tokens).toLocaleString("en"),
      ],
      [
        "Tokens (total)",
        (x) =>
          x.input_tokens === undefined && x.output_tokens === undefined
            ? "—"
            : ((x.input_tokens ?? 0) + (x.output_tokens ?? 0)).toLocaleString(
                "en",
              ),
      ],
    );
  return rows;
}

function VersionsTab({
  ev,
  base,
  stamp,
  busy,
  canRestore,
  canPublish,
  onPublish,
  onRestore,
}: {
  ev: EvaluatorRecord;
  base: string;
  stamp: string;
  busy: boolean;
  canRestore: boolean;
  canPublish: boolean;
  onPublish: (version: number) => Promise<unknown>;
  onRestore: (version: number) => Promise<unknown>;
}) {
  const { data, error } = useLoad<{ data: VersionRow[] }>(
    `${base}/versions`,
    stamp,
  );
  const [picked, setPicked] = useState<number[]>([]);
  const [pair, setPair] = useState<[number, number] | null>(null);
  const [confirm, setConfirm] = useState<{
    kind: "publish" | "restore";
    version: number;
  } | null>(null);
  const compare = useLoad<CompareView>(
    pair ? `${base}/compare?a=${pair[0]}&b=${pair[1]}` : null,
    stamp,
  );
  if (error)
    return (
      <p className="identity-message" role="alert">
        {error}
      </p>
    );
  if (!data) return <p className="muted">Loading versions…</p>;
  const toggle = (v: number) =>
    setPicked((old) =>
      old.includes(v)
        ? old.filter((x) => x !== v)
        : [...old.slice(-1), v].sort((x, y) => x - y),
    );
  return (
    <div role="tabpanel" aria-label="Versions" className="evaluator-tab">
      <div className="evaluator-toolbar">
        <span className="muted">
          Pick two versions to compare their specification and their results.
        </span>
        <button
          type="button"
          className="identity-button primary"
          disabled={picked.length !== 2}
          onClick={() => setPair([picked[0], picked[1]])}
        >
          Compare
        </button>
      </div>
      <ul className="evaluator-versions" aria-label="Evaluator versions">
        {data.data.map((v) => (
          <li key={v.version}>
            <label className="evaluator-version-pick">
              <input
                type="checkbox"
                aria-label={`Compare version ${v.version}`}
                checked={picked.includes(v.version)}
                onChange={() => toggle(v.version)}
              />
              <strong>Version {v.version}</strong>
            </label>
            {v.published && (
              <span className="evaluator-chip is-status-active">Published</span>
            )}
            <span className="evaluator-version-meta">
              {sourceLabels[v.source] ?? v.source}
              {v.note ? ` · ${v.note}` : ""} · {v.created_by} ·{" "}
              <Time at={v.created_at} />
            </span>
            <span className="evaluator-version-actions">
              {canPublish && !v.published && (
                <button
                  type="button"
                  className="link-button"
                  aria-label={`Publish version ${v.version}`}
                  disabled={busy}
                  onClick={() =>
                    setConfirm({ kind: "publish", version: v.version })
                  }
                >
                  Publish
                </button>
              )}
              {canRestore && v.version !== ev.version && (
                <button
                  type="button"
                  className="link-button"
                  aria-label={`Restore version ${v.version}`}
                  disabled={busy}
                  onClick={() =>
                    setConfirm({ kind: "restore", version: v.version })
                  }
                >
                  Restore
                </button>
              )}
            </span>
          </li>
        ))}
      </ul>
      {pair && compare.error && (
        <p className="identity-message" role="alert">
          {compare.error}
        </p>
      )}
      {pair && compare.data && <VersionCompare view={compare.data} />}
      {confirm && (
        <Dialog
          label={
            confirm.kind === "publish"
              ? `Publish version ${confirm.version}`
              : `Restore version ${confirm.version}`
          }
          onClose={() => setConfirm(null)}
        >
          <p>
            {confirm.kind === "publish"
              ? `Live traffic starts running version ${confirm.version} of ${ev.name}.`
              : `Version ${confirm.version} is saved again as a new latest version of ${ev.name}. Nothing changes for live traffic until that version is published.`}
          </p>
          <div className="evaluator-dialog-foot">
            <button
              type="button"
              className="identity-button"
              onClick={() => setConfirm(null)}
            >
              Cancel
            </button>
            <button
              type="button"
              className="identity-button primary"
              disabled={busy}
              onClick={async () => {
                const { kind, version } = confirm;
                setConfirm(null);
                await (kind === "publish"
                  ? onPublish(version)
                  : onRestore(version));
              }}
            >
              {confirm.kind === "publish" ? "Publish" : "Restore"}
            </button>
          </div>
        </Dialog>
      )}
    </div>
  );
}

function VersionCompare({ view }: { view: CompareView }) {
  const rows = diffRows(view.diff);
  const changed = diffSummary(view.diff);
  const sides = [view.a, view.b];
  return (
    <section
      className="panel evaluator-panel"
      aria-label={`Version ${view.a.version} compared with version ${view.b.version}`}
    >
      <h3>
        Version {view.a.version} → version {view.b.version}
      </h3>
      <p className="muted">
        {changed.added || changed.removed
          ? `${changed.added} ${changed.added === 1 ? "line" : "lines"} added, ${changed.removed} removed.`
          : "The two specifications are the same."}
      </p>
      <div
        className="evaluator-diff"
        role="group"
        aria-label="Specification difference"
      >
        <div className="evaluator-diff-head" aria-hidden="true">
          <span>Version {view.a.version}</span>
          <span>Version {view.b.version}</span>
        </div>
        {rows.map((row, i) => (
          <div className="evaluator-diff-row" key={i}>
            {[row.left, row.right].map((cell, side) =>
              cell ? (
                <span
                  key={side}
                  className={`evaluator-diff-cell is-${cell.op} ${side ? "is-right" : "is-left"}`}
                >
                  <span className="evaluator-diff-mark" aria-hidden="true">
                    {cell.op === "insert"
                      ? "+"
                      : cell.op === "delete"
                        ? "−"
                        : " "}
                  </span>
                  <span className="sr-only">
                    {cell.op === "insert"
                      ? "Added: "
                      : cell.op === "delete"
                        ? "Removed: "
                        : ""}
                  </span>
                  <code>{cell.text || " "}</code>
                </span>
              ) : (
                <span key={side} className="evaluator-diff-cell is-empty" />
              ),
            )}
          </div>
        ))}
      </div>
      <h4>Results by version</h4>
      <p className="muted">
        From <Time at={view.from} /> to <Time at={view.to} />.
      </p>
      <div className="evaluator-compare-stats">
        <table aria-label="Results by version">
          <thead>
            <tr>
              <th scope="col">Figure</th>
              {sides.map((v) => (
                <th scope="col" key={v.version}>
                  Version {v.version}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {statRows(view.a.stats ?? view.b.stats).map(([label, read]) => (
              <tr key={label}>
                <th scope="row">{label}</th>
                {sides.map((v) => (
                  <td key={v.version}>{v.stats ? read(v.stats) : "—"}</td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </section>
  );
}

function HealthTab({
  base,
  stamp,
  onOpenTrace,
}: {
  base: string;
  stamp: string;
  onOpenTrace?: OpenTrace;
}) {
  const { data, error } = useLoad<HealthView>(`${base}/health`, stamp);
  const jobs = useLoad<{ data: Job[] }>(`${base}/jobs?limit=100`, stamp);
  // "Up to N min" is read against the clock, which moves.
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 30_000);
    return () => window.clearInterval(timer);
  }, []);
  if (error)
    return (
      <p className="identity-message" role="alert">
        {error}
      </p>
    );
  if (!data) return <p className="muted">Loading health…</p>;
  const h = data.health;
  return (
    <div role="tabpanel" aria-label="Health" className="evaluator-tab">
      <section className="panel evaluator-panel" aria-label="Health state">
        <h3>State</h3>
        {h ? (
          <p>
            <span
              className={`evaluation-state ${healthClasses[h.state] ?? ""}`}
            >
              {healthText(h)}
            </span>{" "}
            <span className="muted">
              {h.reason ? `${reasonText(h.reason)} · ` : ""}
              {healthDetail(h)}
            </span>
          </p>
        ) : (
          <p className="muted">
            Health is measured with evaluation tracing, which is off for this
            team.
          </p>
        )}
        {data.status === "paused" && data.paused_reason && (
          <p className="evaluator-note" role="note">
            Paused: {data.paused_reason}
          </p>
        )}
        <div className="evaluator-stats" aria-label="Health figures">
          {h && (
            <>
              <div>
                <span>Results · {data.window_days} d</span>
                <strong>{h.results_7d.toLocaleString("en")}</strong>
              </div>
              <div>
                <span>Errors · {data.window_days} d</span>
                <strong>{h.errors_7d.toLocaleString("en")}</strong>
              </div>
              <div>
                <span>Skipped · {data.window_days} d</span>
                <strong>{h.skipped_7d.toLocaleString("en")}</strong>
              </div>
            </>
          )}
          {data.judge_latency_ms !== undefined && (
            <div>
              <span>Judge latency (average)</span>
              <strong>{Math.round(data.judge_latency_ms)} ms</strong>
              <small>{data.judge_requests} judge requests</small>
            </div>
          )}
          {data.max_daily_cost_usd !== undefined && (
            <div>
              <span>Spent today</span>
              <strong>{usdText(data.spent_today_usd)}</strong>
              <small>
                of the daily ceiling {usdText(data.max_daily_cost_usd)} (UTC
                day)
              </small>
            </div>
          )}
        </div>
      </section>
      <div className="evaluator-columns">
        <section
          className="panel evaluator-panel"
          aria-label="Errors and skips by reason"
        >
          <h3>Errors and skips by reason</h3>
          {data.by_reason.length ? (
            <ul className="evaluator-facts">
              {data.by_reason.map((r) => (
                <li key={r.status + r.reason}>
                  <span
                    className={`evaluation-state ${r.status === "error" ? "is-error" : "is-skipped"}`}
                  >
                    {r.status}
                  </span>
                  <span>{reasonText(r.reason)}</span>
                  <span className="data-num">{r.count}</span>
                </li>
              ))}
            </ul>
          ) : (
            <p className="muted">
              No error or skip in the last {data.window_days} days.
            </p>
          )}
        </section>
        <section className="panel evaluator-panel" aria-label="Runs">
          <h3>Runs · {data.window_days} d</h3>
          {jobCountRows(data.jobs).length ? (
            <ul className="evaluator-facts">
              {jobCountRows(data.jobs).map((j) => (
                <li key={j.status + j.outcome}>
                  <span className={`job-status job-${j.status}`}>
                    {j.status}
                  </span>
                  <span>{j.outcome ? reasonText(j.outcome) : ""}</span>
                  <span className="data-num">{j.count}</span>
                </li>
              ))}
            </ul>
          ) : (
            <p className="muted">No run in the last {data.window_days} days.</p>
          )}
        </section>
      </div>
      <section className="panel evaluator-panel" aria-label="Events">
        <h3>Events</h3>
        {data.events.length ? (
          <ol className="evaluator-events">
            {data.events.map((e) => (
              <li key={e.id}>
                <strong>{reasonText(e.action)}</strong>
                <span>
                  {e.actor}
                  {e.from_status || e.to_status
                    ? ` · ${e.from_status || "—"} → ${e.to_status || "—"}`
                    : ""}
                  {e.from_version !== undefined || e.to_version !== undefined
                    ? ` · version ${e.from_version ?? "—"} → ${e.to_version ?? "—"}`
                    : ""}
                  {e.reason ? ` · ${e.reason}` : ""}
                </span>
                <Time at={e.at} />
              </li>
            ))}
          </ol>
        ) : (
          <p className="muted">No event yet.</p>
        )}
      </section>
      <section className="panel evaluator-panel" aria-label="Execution log">
        <h3>Execution log</h3>
        {jobs.error && (
          <p className="identity-message" role="alert">
            {jobs.error}
          </p>
        )}
        {jobs.data && !jobs.data.data.length && (
          <p className="muted">No run yet.</p>
        )}
        {!!jobs.data?.data.length && (
          <ul className="evaluator-jobs">
            {jobs.data.data.map((j) => (
              <li key={j.id}>
                <span className={`job-status job-${j.status}`}>
                  {j.status === "pending"
                    ? pendingLabel(j.due_at, now)
                    : j.status}
                </span>
                <span>
                  {j.outcome ? `${reasonText(j.outcome)} · ` : ""}
                  {j.kind} · {j.scope} · v{j.evaluator_version}
                  {j.attempts > 1 ? ` · attempt ${j.attempts}` : ""}
                </span>
                <span className="evaluator-job-target">
                  <Identifier value={j.target} max={18} />
                  {j.trace_id && onOpenTrace && (
                    <button
                      type="button"
                      className="link-button"
                      aria-label={`View trace ${j.trace_id}`}
                      onClick={() => onOpenTrace(j.trace_id!, j.span_id)}
                    >
                      View trace
                    </button>
                  )}
                </span>
                {j.error && <span className="job-error">{j.error}</span>}
                <span className="muted">
                  {j.finished_at ? (
                    <Time at={j.finished_at} />
                  ) : (
                    <>queued {time(j.created_at)}</>
                  )}
                </span>
              </li>
            ))}
          </ul>
        )}
      </section>
    </div>
  );
}
