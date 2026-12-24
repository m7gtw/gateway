import { Help } from "./Help";
import { useEffect, useMemo, useState } from "react";
import { api, time } from "./api";
import { Dialog } from "./EvaluatorParts";
import {
  YOURS,
  categoryCounts,
  copyTemplate,
  filterTemplates,
  formatCode,
  kindLabels,
  lineNumbers,
  outcomeRows,
  progressPercent,
  progressText,
  queryRunBody,
  runSourceLabels,
  runnable,
  scratchKinds,
  stateFields,
  stateKeysOf,
  stateText,
  unfilled,
  type LibraryTemplate,
  type OnDemandRun,
  type RunTarget,
  type TemplateCategory,
} from "./evaluatorLibrary.ts";
import {
  reasonText,
  type EvaluatorRecord,
  type EvaluatorType,
} from "./evaluators.ts";

// Evaluators, part two (flag code_evaluators): the template
// library, the code editor, the decision model's question builder, the
// on-demand runs of an evaluator and the Evaluate dialog of the Traces
// screens. The server decides and checks everything.

// --- the template library ---

export function TemplateGallery({
  templates,
  categories,
  own,
  codeOn,
  onPick,
  onScratch,
  onClose,
}: {
  templates: LibraryTemplate[];
  categories: TemplateCategory[];
  // The team's own evaluators, to start a new one from.
  own: EvaluatorRecord[];
  codeOn: boolean;
  onPick: (t: LibraryTemplate) => void;
  onScratch: (kind: EvaluatorType) => void;
  onClose: () => void;
}) {
  const [category, setCategory] = useState("");
  const [search, setSearch] = useState("");
  const all = useMemo(
    () => [
      ...templates.filter((t) => codeOn || t.kind !== "code"),
      ...own.map(copyTemplate),
    ],
    [templates, own, codeOn],
  );
  const counts = categoryCounts(all);
  const shown = filterTemplates(all, category, search);
  const rail: TemplateCategory[] = [
    { id: "", label: "All" },
    ...(own.length ? [{ id: YOURS, label: "Your evaluators" }] : []),
    ...categories,
  ];
  return (
    <Dialog label="Add an evaluator" onClose={onClose}>
      <p className="muted">Pick a template or start from scratch.</p>
      <ul className="evaluator-scratch" aria-label="Start from scratch">
        {scratchKinds
          .filter((k) => codeOn || k.kind !== "code")
          .map((k) => (
            <li key={k.kind}>
              <button
                type="button"
                className="identity-button"
                onClick={() => onScratch(k.kind)}
              >
                {k.label}
              </button>
              <small>{k.help}</small>
            </li>
          ))}
      </ul>
      <div className="evaluator-gallery">
        <nav
          className="evaluator-gallery-rail"
          aria-label="Template categories"
        >
          {rail.map((c) => (
            <button
              key={c.id || "all"}
              type="button"
              className={`trace-chip${category === c.id ? " is-active" : ""}`}
              aria-pressed={category === c.id}
              onClick={() => setCategory(c.id)}
            >
              {c.label} <span className="data-num">{counts[c.id] ?? 0}</span>
            </button>
          ))}
        </nav>
        <div className="evaluator-gallery-main">
          <input
            type="search"
            aria-label="Search templates"
            placeholder="Search templates"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
          {!shown.length ? (
            <p className="muted">No template matches.</p>
          ) : (
            <ul className="evaluator-gallery-cards" aria-label="Templates">
              {shown.map((t) => (
                <li key={t.id}>
                  <button
                    type="button"
                    className="evaluator-gallery-card"
                    aria-label={`Use template ${t.name}`}
                    onClick={() => onPick(t)}
                  >
                    <span className="evaluator-gallery-head">
                      <strong>{t.name}</strong>
                      <span
                        className={`evaluator-chip is-type-${t.kind ?? "llm_judge"}`}
                      >
                        {kindLabels[t.kind ?? "llm_judge"]}
                      </span>
                      {t.scope && t.scope !== "span" && (
                        <span className="evaluator-chip is-scope">
                          {t.scope}
                        </span>
                      )}
                    </span>
                    <small>{t.description}</small>
                    {t.example_output && (
                      <code
                        className="evaluator-example"
                        aria-label="Example output"
                      >
                        {t.example_output}
                      </code>
                    )}
                    {!!t.placeholders?.length && (
                      <small className="evaluator-field-warning">
                        Fill before publishing: {t.placeholders.join(", ")}
                      </small>
                    )}
                  </button>
                </li>
              ))}
            </ul>
          )}
        </div>
      </div>
    </Dialog>
  );
}

// RecommendedTemplates is the empty Evaluators page's starting points.
export function RecommendedTemplates({
  templates,
  onPick,
  onBrowse,
}: {
  templates: LibraryTemplate[];
  onPick: (t: LibraryTemplate) => void;
  onBrowse: () => void;
}) {
  return (
    <section
      className="evaluator-recommended"
      aria-label="Recommended starting points"
    >
      <h3>Recommended starting points</h3>
      <ul className="evaluator-templates">
        {templates.map((t) => (
          <li key={t.id}>
            <button
              type="button"
              className="identity-button"
              onClick={() => onPick(t)}
            >
              {t.name}
            </button>
            <small>
              {kindLabels[t.kind ?? "llm_judge"]} · {t.description}
            </small>
          </li>
        ))}
      </ul>
      <button type="button" className="link-button" onClick={onBrowse}>
        Browse all templates or start from scratch
      </button>
    </section>
  );
}

// --- the code editor ---

type Builtins = {
  signature: string;
  returns: { type: string; meaning: string }[];
  builtins: { name: string; returns: string; description: string }[];
  data: Record<string, string[]>;
  limits: Record<string, number>;
  sandbox: string;
};

export function CodeField({
  code,
  scope,
  onChange,
}: {
  code: string;
  scope: string;
  onChange: (code: string) => void;
}) {
  const [builtins, setBuiltins] = useState<Builtins | null>(null);
  useEffect(() => {
    let live = true;
    api<Builtins>("/evals/code-builtins")
      .then((b) => live && setBuiltins(b))
      .catch(() => live && setBuiltins(null));
    return () => {
      live = false;
    };
  }, []);
  const holes = unfilled(code);
  return (
    <div className="evaluator-code" aria-label="Code">
      <div className="evaluator-code-head">
        <span>
          JavaScript · <code>function evaluate(data)</code>
        </span>
        <button
          type="button"
          className="identity-button"
          onClick={() => onChange(formatCode(code))}
          title="Format (Shift+Alt+F)"
        >
          Format
        </button>
      </div>
      <div className="evaluator-code-body">
        <pre className="evaluator-code-gutter" aria-hidden="true">
          {lineNumbers(code)}
        </pre>
        <textarea
          aria-label="Code"
          spellCheck={false}
          rows={Math.min(24, Math.max(10, code.split("\n").length + 1))}
          value={code}
          onChange={(e) => onChange(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "F" && e.shiftKey && e.altKey) {
              e.preventDefault();
              onChange(formatCode(code));
            }
          }}
        />
      </div>
      {holes.length > 0 && (
        <p className="evaluator-field-warning" role="note">
          Replace before publishing: {holes.join(", ")}
        </p>
      )}
      <details className="evaluator-paths">
        <summary>What data holds, what evaluate returns, built-ins</summary>
        {!builtins ? (
          <p className="muted">Loading the runtime…</p>
        ) : (
          <>
            <p className="muted">
              <code>data</code> of a {scope} evaluator:{" "}
              {(builtins.data[scope] ?? []).map((f) => (
                <code key={f} className="evaluator-field">
                  {f}
                </code>
              ))}
              . A span holds {(builtins.data.span_fields ?? []).join(", ")}.
            </p>
            <ul aria-label="What evaluate returns">
              {builtins.returns.map((r) => (
                <li key={r.type}>
                  <code>{r.type}</code> — {r.meaning}
                </li>
              ))}
            </ul>
            <ul aria-label="Built-ins">
              {builtins.builtins.map((b) => (
                <li key={b.name}>
                  <code>{b.name}</code> → {b.returns}: {b.description}
                </li>
              ))}
            </ul>
            <p className="muted">
              {builtins.sandbox}. Limits: {builtins.limits.timeout_ms} ms,{" "}
              {Math.round(builtins.limits.heap_bytes / 1048576)} MiB heap,{" "}
              {Math.round(builtins.limits.max_program_bytes / 1024)} KiB of
              code.
            </p>
          </>
        )}
      </details>
    </div>
  );
}

// --- the decision model's question builder ---

export function DecisionBuilder({
  question,
  options,
  categories,
  prompt,
  onChange,
}: {
  question: string;
  options: Record<string, string>;
  categories: string[];
  prompt: string;
  onChange: (patch: {
    question?: string;
    options?: Record<string, string>;
    prompt?: string;
  }) => void;
}) {
  const keys = stateKeysOf(prompt);
  const sample: Record<string, string> = {
    input: '{"messages":[…]}',
    output: "the answer",
    "span.model": "chat-default",
    "span.status": "ok",
    "span.duration_ms": "820",
    "span.tags": '{"env":"prod"}',
  };
  let text = prompt;
  for (const [path, value] of Object.entries(sample))
    text = text.split(`{{${path}}}`).join(value);
  return (
    <fieldset
      className="evaluator-decision"
      aria-label="Decision model question"
    >
      <legend>The state and the question</legend>
      <div className="evaluator-choices" role="group" aria-label="State fields">
        {stateFields.map((f) => (
          <label key={f.key} className="identity-check-inline">
            <input
              type="checkbox"
              checked={keys.includes(f.key)}
              onChange={(e) => {
                const next = e.target.checked
                  ? [...keys, f.key]
                  : keys.filter((k) => k !== f.key);
                onChange({ prompt: stateText(next) || prompt });
              }}
            />
            {f.label}
          </label>
        ))}
      </div>
      <p className="muted" aria-label="State preview">
        Sent to the model: {keys.length} field{keys.length === 1 ? "" : "s"} ·
        about {text.length.toLocaleString("en")} characters before the content
        is filled in.
      </p>
      <div className="field-with-help identity-wide">
        <label className="identity-wide">
          Question
          <textarea
            aria-label="Question"
            rows={2}
            maxLength={1000}
            placeholder="Is the request in `input` within scope?"
            value={question}
            onChange={(e) => onChange({ question: e.target.value })}
          />
        </label>
        <Help>
          A yes/no question for a boolean result (the probability of yes, pass
          at 0.5 or more), or which category applies for a categorical one. Name
          the state fields in backticks.
        </Help>
      </div>
      {categories.length > 0 && (
        <div className="identity-grid" aria-label="Options">
          {categories.map((c) => (
            <label key={c}>
              What <code>{c}</code> covers
              <input
                aria-label={`What ${c} covers`}
                maxLength={300}
                value={options[c] ?? ""}
                onChange={(e) =>
                  onChange({ options: { ...options, [c]: e.target.value } })
                }
              />
            </label>
          ))}
        </div>
      )}
    </fieldset>
  );
}

// --- on-demand runs ---

export function RunsPanel({
  evaluator,
  csrf,
  canRun,
  narrow,
  onChanged,
}: {
  evaluator: EvaluatorRecord;
  csrf: string;
  canRun: boolean;
  narrow: boolean;
  onChanged: () => void;
}) {
  const [runs, setRuns] = useState<OnDemandRun[] | null>(null);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [tick, setTick] = useState(0);
  const path = `/evals/evaluators/${encodeURIComponent(evaluator.id)}`;
  useEffect(() => {
    let live = true;
    api<{ data: OnDemandRun[] }>(path + "/runs")
      .then((r) => {
        if (!live) return;
        setRuns(r.data || []);
        setError("");
      })
      .catch((e: Error) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [path, tick]);
  // A run that has not finished is read again every 3 seconds; the run
  // goes on on the server whether this page stays open or not.
  const open = runs?.some((r) => !r.progress.finished);
  useEffect(() => {
    if (!open) return;
    const t = window.setTimeout(() => setTick((n) => n + 1), 3000);
    return () => window.clearTimeout(t);
  }, [open, tick]);
  const [q, setQ] = useState("");
  const [scope, setScope] = useState<"traces" | "spans">("traces");
  const [hours, setHours] = useState(24);
  const [limit, setLimit] = useState(100);
  const [dry, setDry] = useState<{
    matched: number;
    cost?: { weekly_usd?: string; per_run_usd?: string };
  } | null>(null);
  const [busy, setBusy] = useState(false);
  async function send(dryRun: boolean) {
    setBusy(true);
    setNotice("");
    setError("");
    try {
      const out = await api<{
        matched: number;
        queued?: number;
        run?: OnDemandRun;
        cost?: { per_run_usd?: string };
      }>(
        path + "/run",
        {
          method: "POST",
          body: JSON.stringify(queryRunBody(scope, q, hours, limit, dryRun)),
        },
        csrf,
      );
      if (dryRun) setDry(out);
      else {
        setDry(null);
        setNotice(`Queued ${out.queued ?? 0} of ${out.matched} targets.`);
        setTick((n) => n + 1);
        onChanged();
      }
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function cancel(run: OnDemandRun) {
    try {
      await api(
        `${path}/runs/${encodeURIComponent(run.id)}/cancel`,
        { method: "POST", body: "{}" },
        csrf,
      );
      setTick((n) => n + 1);
    } catch (e) {
      setError((e as Error).message);
    }
  }
  const runnableNow =
    evaluator.published_version !== undefined &&
    (evaluator.status === "active" || evaluator.status === "paused");
  return (
    <section className="panel evaluator-panel" aria-label="On-demand runs">
      <h3 aria-label="Runs on chosen traffic">
        Runs on chosen traffic
        <Help>
          Run the published version on traces you choose: from the Traces screen
          (select, then Evaluate), from a trace (Evaluate), or here over a query
          of past traffic. Each target is judged again, whatever the filter and
          sampling say; the run goes on on the server.
        </Help>
      </h3>

      {canRun && !narrow && runnableNow && (
        <div className="identity-form" aria-label="Run over a query">
          <div className="identity-grid">
            <label className="identity-wide">
              Query (the Traces screen&apos;s language)
              <input
                aria-label="Run query"
                value={q}
                placeholder="tag.env:prod status:error"
                onChange={(e) => setQ(e.target.value)}
              />
            </label>
            <label>
              Over
              <select
                aria-label="Run scope"
                value={scope}
                onChange={(e) => setScope(e.target.value as "traces" | "spans")}
              >
                <option value="traces">traces</option>
                <option value="spans">spans</option>
              </select>
            </label>
            <label>
              Window
              <select
                aria-label="Run window"
                value={hours}
                onChange={(e) => setHours(Number(e.target.value))}
              >
                <option value={24}>Last 24 hours</option>
                <option value={168}>Last 7 days</option>
                <option value={720}>Last 30 days</option>
              </select>
            </label>
            <label>
              At most
              <input
                aria-label="Run limit"
                type="number"
                min={1}
                max={1000}
                value={limit}
                onChange={(e) => setLimit(Number(e.target.value))}
              />
            </label>
          </div>
          <div className="identity-actions">
            <button
              type="button"
              className="identity-button"
              disabled={busy}
              onClick={() => void send(true)}
            >
              Count and cost
            </button>
            <button
              type="button"
              className="identity-button primary"
              disabled={busy}
              onClick={() => void send(false)}
            >
              Run
            </button>
          </div>
          {dry && (
            <p role="status" aria-label="Run estimate">
              {dry.matched.toLocaleString("en")} targets
              {dry.cost?.per_run_usd
                ? ` · about US$${dry.cost.per_run_usd} each`
                : ""}
              .
            </p>
          )}
        </div>
      )}
      {!runnableNow && (
        <p className="evaluator-note" role="note">
          Publish the evaluator to run it on chosen traffic.
        </p>
      )}
      {notice && (
        <div className="success-banner" role="status">
          {notice}
        </div>
      )}
      {error && (
        <p className="identity-message" role="alert">
          {error}
        </p>
      )}
      {!runs ? (
        <p className="muted">Loading the runs…</p>
      ) : !runs.length ? (
        <p className="muted">No run yet.</p>
      ) : (
        <ul className="evaluator-runs" aria-label="Runs">
          {runs.map((run) => (
            <li key={run.id}>
              <div className="evaluator-run-head">
                <strong>{runSourceLabels[run.source] ?? run.source}</strong>
                <span className="muted">
                  {time(run.created_at)} · {run.created_by} · version{" "}
                  {run.evaluator_version}
                  {run.status === "cancelled" ? " · cancelled" : ""}
                </span>
              </div>
              {run.query && (
                <code className="evaluator-filter">{run.query}</code>
              )}
              <div
                className="evaluator-progress"
                role="progressbar"
                aria-label={`Progress of run ${run.id}`}
                aria-valuemin={0}
                aria-valuemax={100}
                aria-valuenow={progressPercent(run.progress)}
              >
                <span style={{ width: `${progressPercent(run.progress)}%` }} />
              </div>
              <small>{progressText(run)}</small>
              {outcomeRows(run.progress).length > 0 && (
                <ul className="evaluator-facts" aria-label="Outcomes">
                  {outcomeRows(run.progress).map(([o, n]) => (
                    <li key={o}>
                      <span>{reasonText(o)}</span>
                      <span className="data-num">{n}</span>
                    </li>
                  ))}
                </ul>
              )}
              {canRun && !run.progress.finished && run.progress.pending > 0 && (
                <button
                  type="button"
                  className="identity-button"
                  onClick={() => void cancel(run)}
                >
                  Cancel the targets not started
                </button>
              )}
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

// EvaluateDialog runs one or more published evaluators of a team on the
// chosen traces (Evaluate selection, or Evaluate on one trace).
export function EvaluateDialog({
  team,
  targets,
  csrf,
  onClose,
  onOpenEvaluator,
}: {
  team: string;
  targets: RunTarget[];
  csrf: string;
  onClose: () => void;
  onOpenEvaluator?: (id: string) => void;
}) {
  const [list, setList] = useState<EvaluatorRecord[] | null>(null);
  const [error, setError] = useState("");
  const [chosen, setChosen] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState<
    { id: string; name: string; queued: number; error?: string }[]
  >([]);
  useEffect(() => {
    let live = true;
    api<{ data: EvaluatorRecord[] }>("/evals/evaluators")
      .then((r) => {
        if (!live) return;
        const ok = runnable(r.data || [], team);
        setList(ok);
        setChosen(ok.length === 1 ? [ok[0].id] : []);
      })
      .catch((e: Error) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [team]);
  async function evaluate() {
    setBusy(true);
    const out: typeof done = [];
    for (const id of chosen) {
      const ev = list?.find((e) => e.id === id);
      try {
        const r = await api<{ queued: number }>(
          `/evals/evaluators/${encodeURIComponent(id)}/run`,
          { method: "POST", body: JSON.stringify({ targets }) },
          csrf,
        );
        out.push({ id, name: ev?.name ?? id, queued: r.queued });
      } catch (e) {
        out.push({
          id,
          name: ev?.name ?? id,
          queued: 0,
          error: (e as Error).message,
        });
      }
    }
    setDone(out);
    setBusy(false);
  }
  const what = targets.length === 1 ? "this trace" : `${targets.length} traces`;
  return (
    <Dialog label={`Evaluate ${what}`} onClose={onClose}>
      {error && (
        <p className="identity-message" role="alert">
          {error}
        </p>
      )}
      {!list ? (
        <p className="muted">Loading the evaluators…</p>
      ) : done.length ? (
        <>
          <ul className="evaluator-facts" aria-label="Evaluation runs">
            {done.map((d) => (
              <li key={d.id}>
                <strong>{d.name}</strong>
                <span className={d.error ? "identity-message" : ""}>
                  {d.error ? d.error : `${d.queued} queued`}
                </span>
                {!d.error && onOpenEvaluator && (
                  <button
                    type="button"
                    className="link-button"
                    onClick={() => onOpenEvaluator(d.id)}
                  >
                    View progress
                  </button>
                )}
              </li>
            ))}
          </ul>
          <p className="muted">
            Results land on the traces as they are judged; the runs go on on the
            server.
          </p>
          <div className="evaluator-dialog-foot">
            <button
              type="button"
              className="identity-button primary"
              onClick={onClose}
            >
              Close
            </button>
          </div>
        </>
      ) : !list.length ? (
        <p className="muted">
          No published evaluator of this team can run. Publish one under
          Evaluations → Evaluators.
        </p>
      ) : (
        <>
          <p className="muted">
            Each chosen evaluator judges {what} with its published version and
            writes a result on each, whatever its filter and sampling select.
          </p>
          <ul className="evaluator-choices" aria-label="Evaluators to run">
            {list.map((ev) => (
              <li key={ev.id}>
                <label className="identity-check-inline">
                  <input
                    type="checkbox"
                    checked={chosen.includes(ev.id)}
                    onChange={(e) =>
                      setChosen((c) =>
                        e.target.checked
                          ? [...c, ev.id]
                          : c.filter((x) => x !== ev.id),
                      )
                    }
                  />
                  <span>
                    <strong>{ev.name}</strong>{" "}
                    <small>
                      {
                        kindLabels[
                          ev.code
                            ? "code"
                            : ev.rule
                              ? "rule"
                              : (ev.type ?? "llm_judge")
                        ]
                      }{" "}
                      · {ev.scope ?? "span"}
                      {ev.status === "paused" ? " · paused" : ""}
                    </small>
                  </span>
                </label>
              </li>
            ))}
          </ul>
          <div className="evaluator-dialog-foot">
            <button type="button" className="identity-button" onClick={onClose}>
              Cancel
            </button>
            <button
              type="button"
              className="identity-button primary"
              disabled={busy || !chosen.length}
              onClick={() => void evaluate()}
            >
              Evaluate
            </button>
          </div>
        </>
      )}
    </Dialog>
  );
}
