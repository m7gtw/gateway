import { valueHistogram } from "./evaluatorLibrary.ts";
import { useState } from "react";
import { FlaskConical, Play } from "lucide-react";
import { api } from "./api";
import { Identifier } from "./Identifier";
import { localTime } from "./format";
import {
  percentText,
  reasonText,
  targetLabel,
  targetOf,
  usdText,
  variableWarnings,
  type EvaluatorScope,
  type TestTarget,
} from "./evaluators.ts";

// The editor's test pane: the draft is run on real traffic
// before it is saved. Auto test judges the newest targets the filter
// matches; Test manually resolves one target's variables, lets them be
// edited, and runs the judge on them. Runs are playground traffic: they
// cost what a judge call costs and write no result.

type TestRow = {
  target: TestTarget;
  status: "ok" | "error" | "skipped";
  status_reason?: string;
  message?: string;
  value?: number;
  string_value?: string;
  assessment?: "pass" | "fail" | "none";
  explanation?: string;
  raw?: string;
  input_preview?: string;
  output_preview?: string;
  variables?: Record<string, string>;
  long_variables?: string[];
  content_shown: boolean;
  cost_usd?: string;
  cost_state?: string;
  latency_ms?: number;
  judge_trace_id?: string;
  // A code evaluator's run, for a content reader: what
  // evaluate(data) read, what it printed, its metadata; a decision model's
  // probabilities.
  data?: unknown;
  logs?: string[];
  metadata?: unknown;
  value_json?: Record<string, unknown>;
};

// CodeRun shows what one code run read and printed, and a decision
// model's probabilities.
function CodeRun({ row }: { row: TestRow }) {
  const probs = row.value_json?.probabilities as
    Record<string, number> | undefined;
  const yes = row.value_json?.probability as number | undefined;
  return (
    <>
      {probs && (
        <ul className="evaluator-bars" aria-label="Probabilities">
          {Object.entries(probs)
            .sort((a, b) => b[1] - a[1])
            .map(([label, p]) => (
              <li key={label}>
                <span className="evaluator-bar-label">{label}</span>
                <span className="evaluator-bar-track" aria-hidden="true">
                  <span style={{ width: `${p * 100}%` }} />
                </span>
                <span className="data-num">{Math.round(p * 100)}%</span>
              </li>
            ))}
        </ul>
      )}
      {yes !== undefined && (
        <p className="muted" aria-label="Probability">
          yes ({Math.round(yes * 100)}%)
        </p>
      )}
      {!!row.logs?.length && (
        <details open>
          <summary>Console output</summary>
          <pre className="evaluator-spec" aria-label="Console output">
            {row.logs.join("\n")}
          </pre>
        </details>
      )}
      {row.metadata !== undefined && (
        <details>
          <summary>Metadata</summary>
          <pre className="evaluator-spec" aria-label="Metadata">
            {JSON.stringify(row.metadata, null, 2)}
          </pre>
        </details>
      )}
      {row.data !== undefined && (
        <details>
          <summary>Data the code read</summary>
          <pre className="evaluator-spec" aria-label="Code data">
            {JSON.stringify(row.data, null, 2)}
          </pre>
        </details>
      )}
    </>
  );
}
type TestAnswer = {
  mode: string;
  dry_run: boolean;
  rows: TestRow[];
  counts: Record<string, number>;
  categories: Record<string, number>;
  origin: string;
  content_shown: boolean;
  pass_rate?: number;
  cost?: { state: string; known_usd: string; requests: number };
};

function verdictOf(row: TestRow): [string, string] {
  if (row.status === "error") return ["is-error", "Error"];
  if (row.status === "skipped") return ["is-skipped", "Skipped"];
  if (row.assessment === "pass") return ["is-pass", "Pass"];
  if (row.assessment === "fail") return ["is-fail", "Fail"];
  return ["is-none", "No assessment"];
}

function scoreOf(row: TestRow): string {
  if (row.status !== "ok") return "";
  if (row.string_value) return row.string_value;
  return row.value === undefined ? "" : String(Number(row.value.toFixed(4)));
}

function costOf(row: TestRow): string {
  if (!row.cost_state) return "";
  return row.cost_usd === undefined || row.cost_state === "unknown"
    ? "cost unknown"
    : usdText(row.cost_usd);
}

const contentNote =
  "Previews and variables are captured content: reading them needs the content permission of this team (content_sent:read).";

export function EvaluatorTestPane({
  evaluatorID,
  payload,
  problem,
  scope,
  targets,
  maxTargets,
  canTest,
  canListTargets = true,
  csrf,
  onOpenTrace,
  sample,
}: {
  // A span to test on first (Create evaluator from a span): the
  // pane opens in manual mode with it.
  sample?: { trace_id: string; span_id: string };
  // The saved evaluator's ID, or "draft" for one not saved yet.
  evaluatorID: string;
  // The definition as the form has it now.
  payload: Record<string, unknown>;
  // Why the draft cannot run yet; empty when it can.
  problem: string;
  scope: EvaluatorScope;
  // The newest targets the filter matches, from the live preview.
  targets: TestTarget[];
  maxTargets: number;
  canTest: boolean;
  // Listing the matching targets reads the span store (logs:read); a
  // session without it pastes IDs.
  canListTargets?: boolean;
  csrf: string;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
}) {
  const [mode, setMode] = useState<"auto" | "manual">(
    sample ? "manual" : "auto",
  );
  const [n, setN] = useState(Math.min(5, maxTargets));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [auto, setAuto] = useState<TestAnswer | null>(null);
  // Manual: the chosen target, its resolved variables and the edits.
  const [picked, setPicked] = useState("");
  const [ids, setIDs] = useState({
    trace_id: sample?.trace_id ?? "",
    span_id: sample?.span_id ?? "",
    session_id: "",
  });
  const [resolved, setResolved] = useState<TestRow | null>(null);
  const [edits, setEdits] = useState<Record<string, string>>({});
  const [manual, setManual] = useState<TestAnswer | null>(null);

  const send = (body: Record<string, unknown>) =>
    api<TestAnswer>(
      `/evals/evaluators/${encodeURIComponent(evaluatorID || "draft")}/test`,
      { method: "POST", body: JSON.stringify({ ...body, evaluator: payload }) },
      csrf,
    );
  async function run<T>(action: () => Promise<T>): Promise<T | undefined> {
    setBusy(true);
    setError("");
    try {
      return await action();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const target = () => {
    const chosen = targets.find((t) => targetKey(t) === picked);
    return targetOf(
      scope,
      chosen
        ? {
            trace_id: chosen.trace_id ?? "",
            span_id: chosen.span_id ?? "",
            session_id: chosen.session_id ?? "",
          }
        : ids,
    );
  };
  const resolve = async () => {
    const t = target();
    if (t.error) return setError(t.error);
    const r = await run(() =>
      send({ mode: "manual", target: t.target, dry_run: true }),
    );
    if (!r) return;
    setResolved(r.rows[0] ?? null);
    setEdits({ ...(r.rows[0]?.variables ?? {}) });
    setManual(null);
  };
  const runManual = async () => {
    const t = target();
    if (t.error) return setError(t.error);
    // Only what was edited is sent: the server resolves the rest itself.
    const variables: Record<string, string> = {};
    for (const [name, value] of Object.entries(edits))
      if (value !== (resolved?.variables ?? {})[name]) variables[name] = value;
    const r = await run(() =>
      send({
        mode: "manual",
        target: t.target,
        ...(Object.keys(variables).length ? { variables } : {}),
      }),
    );
    if (r) setManual(r);
  };
  const warnings = variableWarnings(resolved?.variables ?? {});
  const blocked = !canTest
    ? "Running a test needs the evaluators:test permission."
    : problem;

  return (
    <aside className="panel evaluator-test" aria-label="Test pane">
      <div className="evaluator-test-content">
        <div className="evaluator-panel-head">
          <h3>Test on real traffic</h3>
          <div
            className="evaluator-segments"
            role="group"
            aria-label="Test mode"
          >
            <button
              type="button"
              aria-pressed={mode === "auto"}
              onClick={() => setMode("auto")}
            >
              Auto test
            </button>
            <button
              type="button"
              aria-pressed={mode === "manual"}
              onClick={() => setMode("manual")}
            >
              Test manually
            </button>
          </div>
        </div>
        {blocked && (
          <p className="evaluator-note" role="note">
            {blocked}
          </p>
        )}
        {error && (
          <p className="identity-message" role="alert">
            {error}
          </p>
        )}
        {mode === "auto" ? (
          <>
            <p className="muted">
              Judges the newest {scope}s the filter matches in the last 7 days
              with the draft as it is now.
            </p>
            <div className="evaluator-test-controls">
              <label>
                Targets (1–{maxTargets})
                <input
                  aria-label="Number of targets"
                  type="number"
                  min={1}
                  max={maxTargets}
                  value={n}
                  onChange={(e) => setN(Number(e.target.value))}
                />
              </label>
              <button
                type="button"
                className="identity-button primary"
                disabled={busy || !!blocked || !(n >= 1 && n <= maxTargets)}
                onClick={async () => {
                  const r = await run(() => send({ mode: "auto", n }));
                  if (r) setAuto(r);
                }}
              >
                <FlaskConical size={15} aria-hidden="true" />
                {busy ? "Running…" : "Run auto test"}
              </button>
            </div>
            {auto && <AutoResult answer={auto} onOpenTrace={onOpenTrace} />}
          </>
        ) : (
          <div
            className="evaluator-manual"
            onKeyDown={(e) => {
              if (
                e.key === "Enter" &&
                (e.ctrlKey || e.metaKey) &&
                resolved &&
                !busy &&
                !blocked
              ) {
                e.preventDefault();
                void runManual();
              }
            }}
          >
            <p className="muted">
              Pick one target, look at what the prompt&apos;s variables resolve
              to, change them if you want, and run the judge.
            </p>
            {!targets.length && (
              <p className="evaluator-note" role="note" aria-label="No targets">
                {canListTargets
                  ? "No target is listed: the filter matched nothing in the last 7 days, or the preview has not answered yet. You can paste the IDs of a target below."
                  : "Listing the matching targets needs the logs:read permission. You can still paste the IDs of a target below."}
              </p>
            )}
            <label>
              Target
              <select
                aria-label="Test target"
                value={picked}
                onChange={(e) => {
                  setPicked(e.target.value);
                  setResolved(null);
                  setManual(null);
                }}
              >
                <option value="">Paste IDs below</option>
                {targets.map((t) => (
                  <option key={targetKey(t)} value={targetKey(t)}>
                    {targetLabel(t)}
                    {t.started_at ? ` · ${localTime(t.started_at)}` : ""}
                  </option>
                ))}
              </select>
            </label>
            {!picked && (
              <div className="evaluator-test-controls">
                {scope === "session" ? (
                  <label>
                    Session ID
                    <input
                      aria-label="Session ID"
                      value={ids.session_id}
                      onChange={(e) =>
                        setIDs({ ...ids, session_id: e.target.value })
                      }
                    />
                  </label>
                ) : (
                  <label>
                    Trace ID
                    <input
                      aria-label="Trace ID"
                      value={ids.trace_id}
                      spellCheck={false}
                      onChange={(e) =>
                        setIDs({ ...ids, trace_id: e.target.value })
                      }
                    />
                  </label>
                )}
                {scope === "span" && (
                  <label>
                    Span ID
                    <input
                      aria-label="Span ID"
                      value={ids.span_id}
                      spellCheck={false}
                      onChange={(e) =>
                        setIDs({ ...ids, span_id: e.target.value })
                      }
                    />
                  </label>
                )}
              </div>
            )}
            <div className="identity-actions">
              <button
                type="button"
                className="identity-button"
                disabled={busy || !!blocked}
                onClick={() => void resolve()}
              >
                Resolve
              </button>
              <button
                type="button"
                className="identity-button primary"
                disabled={busy || !!blocked || !resolved}
                title="Ctrl+Enter or ⌘+Enter"
                onClick={() => void runManual()}
              >
                <Play size={14} aria-hidden="true" />
                {busy ? "Running…" : "Run"}
              </button>
            </div>
            {resolved && (
              <section aria-label="Resolved variables">
                <h4>Resolved variables</h4>
                {resolved.status !== "ok" && (
                  <p className="evaluation-reason">
                    {resolved.status}
                    {resolved.status_reason
                      ? `: ${reasonText(resolved.status_reason)}`
                      : ""}
                    {resolved.message ? ` — ${resolved.message}` : ""}
                  </p>
                )}
                {warnings.same.map((names) => (
                  <p
                    key={names.join(",")}
                    className="evaluator-warning"
                    role="note"
                  >
                    {names.map((n) => `{{${n}}}`).join(" and ")} resolved to the
                    same value on this target: check that each reads what it
                    should.
                  </p>
                ))}
                {!resolved.content_shown ? (
                  <p className="evaluator-note" role="note">
                    {contentNote}
                  </p>
                ) : Object.keys(edits).length ? (
                  Object.keys(edits)
                    .sort()
                    .map((name) => (
                      <label key={name} className="evaluator-variable">
                        <code>{`{{${name}}}`}</code>
                        <textarea
                          aria-label={`Value of ${name}`}
                          rows={3}
                          value={edits[name]}
                          onChange={(e) =>
                            setEdits({ ...edits, [name]: e.target.value })
                          }
                        />
                        {warnings.empty.includes(name) && (
                          <small
                            className="evaluator-field-warning"
                            role="note"
                          >
                            {`{{${name}}}`} resolved to nothing on this target.
                          </small>
                        )}
                      </label>
                    ))
                ) : (
                  <p className="muted">The prompt uses no variable.</p>
                )}
              </section>
            )}
            {manual?.rows[0] && (
              <ManualResult
                row={manual.rows[0]}
                origin={manual.origin}
                onOpenTrace={onOpenTrace}
              />
            )}
          </div>
        )}
      </div>
    </aside>
  );
}

const targetKey = (t: TestTarget) =>
  `${t.trace_id ?? ""}/${t.span_id ?? ""}/${t.session_id ?? ""}`;

function TraceLinks({
  row,
  onOpenTrace,
}: {
  row: TestRow;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
}) {
  const t = row.target;
  if (!onOpenTrace) return null;
  return (
    <>
      {t.trace_id && (
        <button
          type="button"
          className="link-button"
          aria-label={`View trace ${t.trace_id}`}
          onClick={() => onOpenTrace(t.trace_id!, t.span_id)}
        >
          View trace
        </button>
      )}
      {row.judge_trace_id && (
        <button
          type="button"
          className="link-button"
          aria-label={`View judge trace ${row.judge_trace_id}`}
          onClick={() =>
            onOpenTrace(row.judge_trace_id!, row.judge_trace_id!.slice(0, 16))
          }
        >
          View judge trace
        </button>
      )}
    </>
  );
}

function AutoResult({
  answer,
  onOpenTrace,
}: {
  answer: TestAnswer;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
}) {
  const c = answer.counts;
  const categories = Object.entries(answer.categories).sort(
    (a, b) => b[1] - a[1] || a[0].localeCompare(b[0]),
  );
  const most = Math.max(1, ...categories.map(([, count]) => count));
  const hist = valueHistogram(answer.rows);
  const histMost = Math.max(1, ...hist.bars.map((b) => b.count));
  return (
    <section aria-label="Auto test result" className="evaluator-test-result">
      <div className="evaluator-stats">
        <div>
          <span>Batch pass rate</span>
          <strong>{percentText(answer.pass_rate)}</strong>
        </div>
        <div>
          <span>Pass / fail</span>
          <strong>
            {c.pass ?? 0} / {c.fail ?? 0}
          </strong>
        </div>
        <div>
          <span>Errors / skipped</span>
          <strong>
            {c.error ?? 0} / {c.skipped ?? 0}
          </strong>
        </div>
      </div>
      {hist.bars.length > 0 && !categories.length && (
        <ul className="evaluator-bars" aria-label="Values">
          {hist.bars.map((b) => (
            <li key={b.label} className={`is-${b.assessment}`}>
              <span className="evaluator-bar-label">{b.label}</span>
              <span className="evaluator-bar-track" aria-hidden="true">
                <span style={{ width: `${(b.count / histMost) * 100}%` }} />
              </span>
              <span className="data-num">{b.count}</span>
            </li>
          ))}
          {hist.notEvaluated > 0 && (
            <li className="is-none">
              <span className="evaluator-bar-label">Not evaluated</span>
              <span className="evaluator-bar-track" aria-hidden="true" />
              <span className="data-num">{hist.notEvaluated}</span>
            </li>
          )}
        </ul>
      )}
      {categories.length > 0 && (
        <ul className="evaluator-bars" aria-label="Categories">
          {categories.map(([label, count]) => (
            <li key={label}>
              <span className="evaluator-bar-label">{label}</span>
              <span className="evaluator-bar-track" aria-hidden="true">
                <span style={{ width: `${(count / most) * 100}%` }} />
              </span>
              <span className="data-num">{count}</span>
            </li>
          ))}
        </ul>
      )}
      {!answer.rows.length && (
        <p className="muted">The filter matched nothing in the last 7 days.</p>
      )}
      {!answer.content_shown && answer.rows.length > 0 && (
        <p className="evaluator-note" role="note">
          {contentNote}
        </p>
      )}
      <ul className="evaluator-test-rows" aria-label="Auto test rows">
        {answer.rows.map((row, i) => {
          const [cls, label] = verdictOf(row);
          const id =
            row.target.session_id ||
            row.target.span_id ||
            row.target.trace_id ||
            "";
          return (
            <li key={i} className={cls}>
              <div className="evaluator-result-main">
                <span className={`evaluation-state ${cls}`}>{label}</span>
                {scoreOf(row) && <strong>{scoreOf(row)}</strong>}
                <span className="muted">
                  {row.target.name || row.target.model || row.target.scope}
                </span>
                {id && <Identifier value={id} max={16} copy={false} />}
                {costOf(row) && <span className="muted">{costOf(row)}</span>}
              </div>
              {row.status !== "ok" && (
                <p className="evaluation-reason">
                  {row.status_reason ? reasonText(row.status_reason) : ""}
                  {row.message ? ` — ${row.message}` : ""}
                </p>
              )}
              {row.input_preview && (
                <p className="evaluator-preview-text">
                  <b>Input</b> {row.input_preview}
                </p>
              )}
              {row.output_preview && (
                <p className="evaluator-preview-text">
                  <b>Output</b> {row.output_preview}
                </p>
              )}
              {row.explanation && (
                <p className="evaluation-comment">{row.explanation}</p>
              )}
              {!!row.logs?.length && (
                <pre className="evaluator-spec" aria-label="Console output">
                  {row.logs.join("\n")}
                </pre>
              )}
              <div className="evaluator-result-links">
                <TraceLinks row={row} onOpenTrace={onOpenTrace} />
              </div>
            </li>
          );
        })}
      </ul>
      <p className="muted" aria-label="Test cost">
        Total cost:{" "}
        {answer.cost
          ? answer.cost.state === "unknown"
            ? "unknown"
            : `${usdText(answer.cost.known_usd)}${answer.cost.state === "partial" ? " (partial)" : ""} over ${answer.cost.requests} judge ${answer.cost.requests === 1 ? "request" : "requests"}`
          : "not shown to this session"}{" "}
        · origin: {answer.origin} (test runs write no result)
      </p>
    </section>
  );
}

function ManualResult({
  row,
  origin,
  onOpenTrace,
}: {
  row: TestRow;
  origin: string;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
}) {
  const [cls, label] = verdictOf(row);
  return (
    <section
      aria-label="Manual test result"
      className={`evaluator-test-result evaluator-verdict ${cls}`}
    >
      <h4>Verdict</h4>
      <div className="evaluator-result-main">
        <span className={`evaluation-state ${cls}`}>{label}</span>
        {scoreOf(row) && <strong>{scoreOf(row)}</strong>}
        {row.latency_ms ? (
          <span className="muted">{row.latency_ms} ms</span>
        ) : null}
        {costOf(row) && <span className="muted">Cost {costOf(row)}</span>}
      </div>
      {row.status !== "ok" && (
        <p className="evaluation-reason">
          {row.status_reason ? reasonText(row.status_reason) : ""}
          {row.message ? ` — ${row.message}` : ""}
        </p>
      )}
      {row.explanation && (
        <p className="evaluation-comment">{row.explanation}</p>
      )}
      <CodeRun row={row} />
      {row.raw && (
        <details>
          <summary>Raw answer</summary>
          <pre className="evaluator-spec" aria-label="Raw judge answer">
            {row.raw}
          </pre>
        </details>
      )}
      {!row.content_shown && (
        <p className="evaluator-note" role="note">
          {contentNote}
        </p>
      )}
      <div className="evaluator-result-links">
        <TraceLinks row={row} onOpenTrace={onOpenTrace} />
        <span className="muted">origin: {origin}</span>
      </div>
    </section>
  );
}
