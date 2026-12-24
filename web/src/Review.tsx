import { Modal } from "./Modal";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ChevronLeft, ChevronRight, CircleHelp, X } from "lucide-react";
import { api, can, time, type Config } from "./api";
import { ChatMessages } from "./ChatMessages";
import { EvalsEmpty } from "./EvalsEmpty";
import { EvaluationList, type EvaluationResult } from "./Evaluations";
import { Identifier } from "./Identifier";
import { ReviewNotes } from "./EvalsReviewNotes";
import { TraceDetail } from "./TraceDetail";
import {
  answersOf,
  finalText,
  itemProgress,
  kappaBand,
  missingRequired,
  optionsOf,
  percent,
  reviewLink,
  stateLabel,
  type ReviewAnswer,
  type ReviewFinal,
  type ReviewItem,
  type ReviewQueue,
  type ScoreField,
} from "./reviewModel";
import "./review.css";

// Human review v2 (review_multi_annotator): the runner that
// shows one item as the trace view does, with the judges' results and the
// queue's form; the item list with every reviewer and the final values;
// the reviewer's own list; calibration; and the automations that fill
// queues and datasets (review_automations).

type Runner = <T>(
  action: () => Promise<T>,
  done: (r: T) => string,
) => Promise<T | undefined>;
type Sender = (
  path: string,
  method: string,
  body?: unknown,
) => Promise<unknown>;

type SessionTurn = {
  request_id: string;
  model: string;
  input: unknown;
  output: string;
};
type NextItem = {
  item: ReviewItem | null;
  content?: {
    model?: string;
    input?: unknown;
    output?: string;
    expected_output?: unknown;
    error?: string;
    trace_id?: string;
    span_id?: string;
    summary?: {
      requests: number;
      errors: number;
      duration_ms: number;
      input_tokens: number;
      output_tokens: number;
      models: string[];
    };
    turns?: SessionTurn[];
    requests?: number;
  };
  score_configs?: ScoreField[];
  queue?: ReviewQueue;
  draft?: ReviewAnswer[];
  progress?: { reviewed: number; skipped: number; remaining: number };
  trace?: { trace_id: string; span_id?: string; request_id?: string };
};

const queuePath = (id: string) => `/evals/queues/${encodeURIComponent(id)}`;

// LabelLegend lists the fields of a form as the reviewer will see them.
export function LabelLegend({ fields }: { fields: ScoreField[] }) {
  return (
    <table className="review-legend" aria-label="Review fields">
      <tbody>
        {fields.map((f) => (
          <tr key={f.name}>
            <th scope="row">{f.name}</th>
            <td>
              {f.data_type === "numeric"
                ? `Number${f.min !== undefined || f.max !== undefined ? ` ${f.min ?? "…"} to ${f.max ?? "…"}` : ""}`
                : f.data_type === "boolean"
                  ? "Yes or No"
                  : f.data_type === "categorical"
                    ? (f.categories || []).join(", ")
                    : "Text"}
              {f.description ? <small>{f.description}</small> : null}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

// FieldControl is the control of one field: buttons for Yes/No and for
// categories, a number with its range, or text.
function FieldControl({
  field,
  value,
  onChange,
  inputRef,
}: {
  field: ScoreField;
  value: string;
  onChange: (v: string) => void;
  inputRef?: (el: HTMLElement | null) => void;
}) {
  const options = optionsOf(field);
  if (options.length)
    return (
      <div
        className="review-options"
        role="group"
        aria-label={`Score ${field.name}`}
      >
        {options.map((o, i) => (
          <button
            key={o.value}
            type="button"
            className={`review-option${value === o.value ? " is-on" : ""}`}
            aria-pressed={value === o.value}
            ref={i === 0 ? inputRef : undefined}
            onClick={() => onChange(value === o.value ? "" : o.value)}
          >
            <kbd>{i + 1}</kbd> {o.label}
          </button>
        ))}
      </div>
    );
  if (field.data_type === "numeric")
    return (
      <span className="review-number">
        <input
          aria-label={`Score ${field.name}`}
          type="number"
          min={field.min}
          max={field.max}
          step="any"
          value={value}
          ref={inputRef}
          onChange={(e) => onChange(e.target.value)}
        />
        {(field.min !== undefined || field.max !== undefined) && (
          <small>
            {field.min ?? "…"} to {field.max ?? "…"}
          </small>
        )}
      </span>
    );
  return (
    <textarea
      aria-label={`Score ${field.name}`}
      rows={2}
      maxLength={2000}
      value={value}
      ref={inputRef}
      onChange={(e) => onChange(e.target.value)}
    />
  );
}

// ReviewRunner works a queue one item at a time, full screen.
export function ReviewRunner({
  config,
  csrf,
  queue,
  start,
  userName,
  onClose,
  onOpenTrace,
}: {
  config: Config;
  csrf: string;
  queue: ReviewQueue;
  // A named item to open first (from the item list or a reviewer's own
  // list); the queue chooses otherwise.
  start?: { target_type: string; target_id: string };
  userName: (id: string) => string;
  onClose: () => void;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
}) {
  const [phase, setPhase] = useState<"welcome" | "item" | "done">(
    queue.instructions && !start ? "welcome" : "item",
  );
  const [next, setNext] = useState<NextItem | null>(null);
  const [values, setValues] = useState<Record<string, string>>({});
  const [notes, setNotes] = useState<Record<string, string>>({});
  const [noteOpen, setNoteOpen] = useState<Record<string, boolean>>({});
  const [active, setActive] = useState(0);
  const [help, setHelp] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [saved, setSaved] = useState<"" | "saving" | "saved" | "failed">("");
  const [results, setResults] = useState<EvaluationResult[]>([]);
  const [done, setDone] = useState(0);
  const controls = useRef<Record<string, HTMLElement | null>>({});
  const dirty = useRef(false);
  const fields = next?.score_configs || [];
  const item = next?.item || null;
  const send = useCallback(
    (path: string, body?: unknown) =>
      api<NextItem | undefined>(
        queuePath(queue.id) + path,
        { method: "POST", ...(body ? { body: JSON.stringify(body) } : {}) },
        csrf,
      ),
    [queue.id, csrf],
  );
  const show = (n: NextItem | undefined) => {
    const got = n || { item: null };
    setNext(got);
    const v: Record<string, string> = {};
    const c: Record<string, string> = {};
    for (const a of got.draft || []) {
      v[a.name] =
        a.string_value ?? (a.value === undefined ? "" : String(a.value));
      if (a.comment) c[a.name] = a.comment;
    }
    setValues(v);
    setNotes(c);
    setNoteOpen(Object.fromEntries(Object.keys(c).map((k) => [k, true])));
    setActive(0);
    setSaved("");
    dirty.current = false;
    setPhase(got.item ? "item" : "done");
  };
  const load = async (target?: { target_type: string; target_id: string }) => {
    setBusy(true);
    setError("");
    try {
      show(await (target ? send("/open", target) : send("/next")));
    } catch (e) {
      setError((e as Error).message);
      if (target) setPhase("done");
    } finally {
      setBusy(false);
    }
  };
  useEffect(() => {
    if (phase === "item" && !next) void load(start);
  }, [phase]);
  // The judges' results on the item, shown beside the form.
  const itemKey = item ? `${item.target_type}/${item.target_id}` : "";
  useEffect(() => {
    setResults([]);
    if (!item || !can(config, "evals:read")) return;
    const q = new URLSearchParams({ limit: "100" });
    if (item.target_type === "request") q.set("request_id", item.target_id);
    else if (item.target_type === "session")
      q.set("session_id", item.target_id);
    else if (next?.trace?.trace_id) q.set("trace_id", next.trace.trace_id);
    else return;
    let live = true;
    api<{ data: EvaluationResult[] }>(`/evaluations?${q}`)
      .then(
        (r) =>
          live &&
          setResults((r.data || []).filter((x) => x.source !== "human")),
      )
      .catch(() => live && setResults([]));
    return () => {
      live = false;
    };
  }, [itemKey]);
  const missing = missingRequired(queue.required_names || [], values);
  const change = (name: string, v: string) => {
    dirty.current = true;
    setValues((old) => ({ ...old, [name]: v }));
  };
  // The draft follows the form a moment after the last change.
  const draftKey = JSON.stringify([values, notes]);
  // The item on screen: a draft answer that arrives after the reviewer
  // moved on says nothing about the next item.
  const shown = useRef("");
  shown.current = itemKey;
  useEffect(() => {
    if (!item || !dirty.current) return;
    setSaved("saving");
    const key = itemKey;
    const timer = window.setTimeout(() => {
      send("/draft", {
        target_type: item.target_type,
        target_id: item.target_id,
        answers: answersOf(fields, values, notes),
      })
        .then(() => shown.current === key && setSaved("saved"))
        .catch(() => shown.current === key && setSaved("failed"));
    }, 700);
    return () => window.clearTimeout(timer);
  }, [draftKey, itemKey]);
  // The item whose review was stored while the next one failed to load: a
  // retry only asks for the next item.
  const stored = useRef("");
  const submit = async () => {
    if (!item || busy || missing.length) return;
    setBusy(true);
    setError("");
    try {
      if (stored.current !== itemKey) {
        dirty.current = false;
        await send("/complete", {
          target_type: item.target_type,
          target_id: item.target_id,
          scores: answersOf(fields, values, notes),
        });
        stored.current = itemKey;
        setDone((n) => n + 1);
      }
      show(await send("/next"));
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  const skip = async () => {
    if (!item || busy) return;
    setBusy(true);
    setError("");
    try {
      await send("/skip", {
        target_type: item.target_type,
        target_id: item.target_id,
      });
      show(await send("/next"));
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  // Keyboard: the whole review without the mouse.
  const keys = useRef({ submit, skip, fields, active, values, phase });
  keys.current = { submit, skip, fields, active, values, phase };
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const k = keys.current;
      if (k.phase !== "item") return;
      if ((e.metaKey || e.ctrlKey) && e.key === "Enter") {
        e.preventDefault();
        void k.submit();
        return;
      }
      const el = e.target as HTMLElement | null;
      const typing =
        !!el &&
        (el.tagName === "INPUT" ||
          el.tagName === "TEXTAREA" ||
          el.tagName === "SELECT" ||
          el.isContentEditable);
      if (e.key === "Escape") {
        setHelp(false);
        if (typing) el!.blur();
        return;
      }
      if (typing || e.metaKey || e.ctrlKey || e.altKey) return;
      // Inside the trace view the arrows belong to its tree.
      if (el?.closest(".trace-detail")) return;
      const field = k.fields[k.active];
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        setActive((i) =>
          Math.max(
            0,
            Math.min(k.fields.length - 1, i + (e.key === "ArrowDown" ? 1 : -1)),
          ),
        );
      } else if (/^[1-9]$/.test(e.key) && field) {
        const option = optionsOf(field)[Number(e.key) - 1];
        if (option) {
          e.preventDefault();
          dirty.current = true;
          setValues((old) => ({
            ...old,
            [field.name]: old[field.name] === option.value ? "" : option.value,
          }));
        }
      } else if (e.key === "Enter" && field) {
        e.preventDefault();
        controls.current[field.name]?.focus();
      } else if (e.key === "ArrowRight" && e.shiftKey) {
        // A skip is the reviewer's last word on the item: it takes two
        // keys.
        e.preventDefault();
        void k.skip();
      } else if (e.key === "?") {
        setHelp((h) => !h);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);
  const progress = next?.progress;
  const total = progress
    ? progress.reviewed + progress.skipped + progress.remaining
    : 0;
  const position = progress ? Math.min(progress.reviewed + 1, total) : 0;
  const content = next?.content;
  const traceShown =
    !!next?.trace?.trace_id &&
    !!config.features.trace_explorer &&
    !!config.features.span_store &&
    can(config, "logs:read");
  return (
    <div
      className="review-runner"
      role="dialog"
      aria-modal="true"
      aria-label={`Review ${queue.name}`}
    >
      <header className="review-runner-head">
        <button
          type="button"
          className="identity-button"
          aria-label="Exit review"
          onClick={onClose}
        >
          <ChevronLeft size={14} /> Exit review
        </button>
        <h2>{queue.name}</h2>
        {progress && phase !== "welcome" && (
          <div
            className="review-progress"
            aria-label="Review progress"
            title={`${progress.reviewed} reviewed, ${progress.skipped} skipped, ${progress.remaining} left for you`}
          >
            <span>
              {progress.reviewed} of {total} reviewed (
              {percent(progress.reviewed, total)})
            </span>
            <span className="review-progress-bar" aria-hidden="true">
              {Array.from({ length: Math.min(total, 40) }, (_, i) => (
                <i
                  key={i}
                  className={
                    i <
                    Math.round(
                      (progress.reviewed / total) * Math.min(total, 40),
                    )
                      ? "is-done"
                      : ""
                  }
                />
              ))}
            </span>
          </div>
        )}
        <button
          type="button"
          className="icon-button"
          aria-label="Keyboard shortcuts"
          aria-expanded={help}
          onClick={() => setHelp((h) => !h)}
        >
          <CircleHelp size={16} />
        </button>
      </header>
      {help && (
        <dl className="review-shortcuts" aria-label="Shortcuts">
          <dt>↑ ↓</dt>
          <dd>Move between fields</dd>
          <dt>1 … 9</dt>
          <dd>Choose an option of the field</dd>
          <dt>Enter</dt>
          <dd>Type in the field</dd>
          <dt>Ctrl/⌘ + Enter</dt>
          <dd>Save and open the next item</dd>
          <dt>Shift + →</dt>
          <dd>Skip this item (it is not offered to you again)</dd>
          <dt>?</dt>
          <dd>Show or hide this list</dd>
        </dl>
      )}
      {error && (
        <div className="identity-message" role="alert">
          {error}
        </div>
      )}
      {phase === "welcome" && (
        <section className="review-welcome" aria-label="Before you start">
          <h3>Before you start</h3>
          {queue.description && <p>{queue.description}</p>}
          <p className="review-instructions">{queue.instructions}</p>
          <button
            type="button"
            className="identity-button primary"
            onClick={() => setPhase("item")}
          >
            Start reviewing
          </button>
        </section>
      )}
      {phase === "done" && (
        <section className="review-welcome" aria-label="Queue done">
          <h3>Nothing left for you in this queue</h3>
          <p>
            {done
              ? `You reviewed ${done} item${done === 1 ? "" : "s"} now. `
              : ""}
            {progress?.skipped
              ? `${progress.skipped} skipped item${progress.skipped === 1 ? " stays" : "s stay"} with the other reviewers.`
              : ""}
          </p>
          <button
            type="button"
            className="identity-button primary"
            onClick={onClose}
          >
            Back to the queues
          </button>
        </section>
      )}
      {phase === "item" && item && (
        <div className="review-runner-body">
          <section className="review-subject" aria-label="Item under review">
            <p className="review-target">
              <b>{item.target_type}</b>{" "}
              <Identifier
                value={item.target_id}
                request={item.target_type === "request"}
                max={40}
              />
              {item.annotators_required > 1 && (
                <span className="review-badge">
                  {item.annotators_required} reviewers
                </span>
              )}
              {item.source === "automation" && (
                <span className="review-badge">Added by an automation</span>
              )}
            </p>
            {queue.instructions && (
              <details className="review-instructions-fold">
                <summary>Instructions</summary>
                <p className="review-instructions">{queue.instructions}</p>
              </details>
            )}
            {content?.error && (
              <p className="review-notice" role="status">
                {content.error}
              </p>
            )}
            {traceShown ? (
              <div className="review-trace">
                <TraceDetail
                  key={next!.trace!.trace_id + (next!.trace!.span_id || "")}
                  config={config}
                  csrf={csrf}
                  traceID={next!.trace!.trace_id}
                  focusSpanID={next!.trace!.span_id}
                  mode="page"
                  embedded
                  onClose={() => undefined}
                  onOpenTrace={onOpenTrace}
                />
              </div>
            ) : content?.summary ? (
              <div className="evals-item" aria-label="Session">
                <p>
                  <b>Session</b> {content.summary.requests} requests ·{" "}
                  {content.summary.errors} errors ·{" "}
                  {Math.round(content.summary.duration_ms / 1000)} s ·{" "}
                  {content.summary.input_tokens}/{content.summary.output_tokens}{" "}
                  tokens · {content.summary.models.join(", ")}
                </p>
                <small>
                  {content.turns?.length || 0} of {content.requests || 0} turns
                  captured
                </small>
                <ol className="evals-turns">
                  {(content.turns || []).map((t) => (
                    <li key={t.request_id}>
                      <Identifier value={t.request_id} request max={40} />
                      <ChatMessages value={t.input} />
                      <p>
                        <b>Output</b> {t.output}
                      </p>
                    </li>
                  ))}
                </ol>
              </div>
            ) : (
              !content?.error && (
                <div className="evals-item">
                  <ChatMessages value={content?.input} />
                  {content?.expected_output !== undefined &&
                    content?.expected_output !== null && (
                      <p>
                        <b>Expected</b> {String(content.expected_output)}
                      </p>
                    )}
                  <p>
                    <b>Output</b> {content?.output}
                  </p>
                </div>
              )
            )}
            {traceShown && content?.summary === undefined && content?.input ? (
              <details className="review-instructions-fold">
                <summary>Captured request and answer</summary>
                <div className="evals-item">
                  <ChatMessages value={content.input} />
                  <p>
                    <b>Output</b> {content.output}
                  </p>
                </div>
              </details>
            ) : null}
          </section>
          <aside className="review-form" aria-label="Review form">
            <EvaluationList
              results={results}
              title="Judges' results on this item"
              onOpenTrace={onOpenTrace}
            />
            {fields.map((f, i) => {
              const required = (queue.required_names || []).includes(f.name);
              return (
                <div
                  key={f.name}
                  className={`review-field${i === active ? " is-active" : ""}`}
                  onFocusCapture={() => setActive(i)}
                  onClick={() => setActive(i)}
                >
                  <div className="review-field-head">
                    <span>
                      {f.name}
                      {required && (
                        <i
                          className={`review-required${values[f.name] ? " is-filled" : ""}`}
                          title="Required"
                          aria-label="required"
                        />
                      )}
                    </span>
                    <button
                      type="button"
                      className="identity-link"
                      onClick={() =>
                        setNoteOpen((o) => ({ ...o, [f.name]: !o[f.name] }))
                      }
                    >
                      {noteOpen[f.name] ? "Hide note" : "Add a note"}
                    </button>
                  </div>
                  {f.description && <small>{f.description}</small>}
                  <FieldControl
                    field={f}
                    value={values[f.name] ?? ""}
                    onChange={(v) => change(f.name, v)}
                    inputRef={(el) => (controls.current[f.name] = el)}
                  />
                  {noteOpen[f.name] && (
                    <input
                      aria-label={`Note on ${f.name}`}
                      placeholder="Why (optional)"
                      maxLength={2000}
                      value={notes[f.name] ?? ""}
                      onChange={(e) => {
                        dirty.current = true;
                        setNotes((n) => ({ ...n, [f.name]: e.target.value }));
                      }}
                    />
                  )}
                </div>
              );
            })}
            {queue.comments_enabled !== false &&
              ["request", "session", "run_item"].includes(item.target_type) && (
                <ReviewNotes
                  key={itemKey}
                  teamId={queue.team_id}
                  targetType={item.target_type}
                  targetId={item.target_id}
                  original={content?.summary ? "" : content?.output || ""}
                  busy={busy}
                  run={async (action) => {
                    try {
                      return await action();
                    } catch (e) {
                      setError((e as Error).message);
                    }
                  }}
                  send={(path, method, body) =>
                    api(
                      path,
                      {
                        method,
                        ...(body === undefined
                          ? {}
                          : { body: JSON.stringify(body) }),
                      },
                      csrf,
                    )
                  }
                />
              )}
            <div className="review-form-foot">
              <span className="review-save" role="status">
                {saved === "saving"
                  ? "Saving…"
                  : saved === "saved"
                    ? "Draft saved"
                    : saved === "failed"
                      ? "Could not save the draft"
                      : ""}
              </span>
              <span className="review-position">
                {position} / {total}
              </span>
              <button
                type="button"
                className="identity-button"
                disabled={busy}
                onClick={() => void skip()}
              >
                Skip <ChevronRight size={14} />
              </button>
              <button
                type="button"
                className="identity-button primary"
                disabled={busy || missing.length > 0}
                title={
                  missing.length
                    ? `Required: ${missing.join(", ")}`
                    : "Ctrl/⌘ + Enter"
                }
                onClick={() => void submit()}
              >
                Save and next
              </button>
            </div>
            {missing.length > 0 && (
              <small className="review-missing">
                Required: {missing.join(", ")}
              </small>
            )}
            <small className="review-reviewers">
              {(item.reviews || [])
                .filter((r) => r.status === "completed")
                .map((r) => userName(r.reviewer))
                .join(", ")
                ? `Already reviewed by ${(item.reviews || [])
                    .filter((r) => r.status === "completed")
                    .map((r) => userName(r.reviewer))
                    .join(", ")}.`
                : ""}
            </small>
          </aside>
        </div>
      )}
    </div>
  );
}

// ReviewQueueItems lists a queue's items with every reviewer, the final
// values and the actions each permission gives.
export function ReviewQueueItems({
  config,
  queue,
  fields,
  people,
  busy,
  run,
  send,
  userName,
  onClose,
  onChange,
  onReview,
  onOpenTrace,
}: {
  config: Config;
  queue: ReviewQueue;
  fields: ScoreField[];
  // Who may be named on an item of this queue's team.
  people: { id: string; name: string }[];
  busy: boolean;
  run: Runner;
  send: Sender;
  userName: (id: string) => string;
  onClose: () => void;
  onChange: () => Promise<void>;
  onReview: (target: { target_type: string; target_id: string }) => void;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
}) {
  const canManage = can(config, "review_queues:manage");
  const canAssign = can(config, "reviews:assign");
  // Export and settling are per team, as the gateway decides them: export
  // for a gateway-wide role or someone who administers the queue's team;
  // settling is a write, so not for the read-only or operator roles.
  const administersTeam =
    config.admin_role === "team_admin" &&
    (config.admin_team_ids || []).includes(queue.team_id);
  const canExport =
    can(config, "reviews:calibrate") &&
    (["admin", "viewer", "operator"].includes(config.admin_role) ||
      administersTeam);
  const canCalibrate =
    can(config, "reviews:calibrate") &&
    (config.admin_role === "admin" || administersTeam);
  type Filter = "all" | "pending" | "completed" | "disagreement";
  const [filter, setFilter] = useState<Filter>("pending");
  const [items, setItems] = useState<ReviewItem[]>([]);
  const [type, setType] = useState(
    queue.scope === "any" ? "request" : queue.scope,
  );
  const [targets, setTargets] = useState("");
  const [assigning, setAssigning] = useState("");
  const [settle, setSettle] = useState<Record<string, string>>({});
  const [reloads, setReloads] = useState(0);
  const [exportError, setExportError] = useState("");
  const latest = useRef(0);
  const base = queuePath(queue.id);
  useEffect(() => {
    const id = ++latest.current;
    const q = new URLSearchParams({ limit: "200" });
    if (filter === "pending" || filter === "completed") q.set("status", filter);
    if (filter === "disagreement") q.set("disagreement", "true");
    api<{ data: ReviewItem[] }>(`${base}/items?${q}`)
      .then((r) => id === latest.current && setItems(r.data || []))
      .catch(() => id === latest.current && setItems([]));
  }, [filter, reloads, queue.pending, queue.completed, queue.disagreements]);
  const reload = async () => {
    setReloads((n) => n + 1);
    await onChange();
  };
  const fieldOf = (name: string) => fields.find((f) => f.name === name);
  async function add() {
    const list = targets
      .split("\n")
      .map((t) => t.trim())
      .filter(Boolean)
      .map((id) => ({ type, id }));
    const r = await run(
      () =>
        send(`${base}/items`, "POST", { targets: list }) as Promise<{
          added: number;
        }>,
      (r) => `${r.added} item(s) added to ${queue.name}`,
    );
    if (r) setTargets("");
    await reload();
  }
  async function download(format: "csv" | "json") {
    setExportError("");
    try {
      const res = await fetch(`/api/v1/admin${base}/export?format=${format}`, {
        credentials: "same-origin",
        cache: "no-store",
        redirect: "error",
      });
      if (!res.ok) throw new Error("The export is unavailable");
      const url = URL.createObjectURL(await res.blob());
      const link = document.createElement("a");
      link.href = url;
      link.download = `review-queue-${queue.name}.${format}`;
      link.click();
      URL.revokeObjectURL(url);
    } catch (e) {
      setExportError((e as Error).message);
    }
  }
  const tabs: [Filter, string, number][] = [
    ["all", "All", queue.pending + queue.completed],
    ["pending", "Needs review", queue.pending],
    ["completed", "Completed", queue.completed],
    ["disagreement", "Disagreements", queue.disagreements || 0],
  ];
  return (
    <div className="panel identity-form review-items" aria-label="Queue items">
      <div className="panel-head">
        <h3>{queue.name}: items</h3>
        <span className="review-items-actions">
          {canExport && (
            <>
              <button
                type="button"
                className="identity-link"
                onClick={() => void download("csv")}
              >
                Export CSV
              </button>
              <button
                type="button"
                className="identity-link"
                onClick={() => void download("json")}
              >
                Export JSON
              </button>
            </>
          )}
          <button
            className="icon-button"
            aria-label="Close items"
            onClick={onClose}
          >
            <X size={16} />
          </button>
        </span>
      </div>
      {exportError && (
        <p className="identity-message" role="alert">
          {exportError}
        </p>
      )}
      <div className="review-tabs" role="tablist" aria-label="Item status">
        {tabs.map(([id, label, count]) => (
          <button
            key={id}
            type="button"
            role="tab"
            aria-selected={filter === id}
            className={filter === id ? "is-on" : ""}
            onClick={() => setFilter(id)}
          >
            {label} <span>{count}</span>
          </button>
        ))}
      </div>
      {!items.length ? (
        <EvalsEmpty
          compact
          title="No items"
          page="human-review"
          anchor="add-items"
        >
          {queue.pending + queue.completed === 0
            ? "This queue is empty. Open Traces, select traces or a span and choose Add to a review queue, or let an automation fill it from live traffic."
            : "No item matches this tab."}
        </EvalsEmpty>
      ) : (
        <ul className="review-item-list" aria-label="Queue item results">
          {items.map((it) => {
            const key = `${it.target_type}/${it.target_id}`;
            const [trace, span] =
              it.target_type === "span"
                ? it.target_id.split("/")
                : it.target_type === "trace"
                  ? [it.target_id, undefined]
                  : ["", undefined];
            const finals = Object.entries(it.finals || {});
            const reviewed = (it.reviews || []).some(
              (r) => r.status === "completed",
            );
            return (
              <li key={key} className="review-item">
                <div className="review-item-main">
                  <strong>
                    <Identifier
                      value={it.target_id}
                      request={it.target_type === "request"}
                      max={34}
                    />
                  </strong>
                  <small>
                    {it.target_type}
                    {it.created_at ? ` · added ${time(it.created_at)}` : ""}
                    {" · "}
                    {it.source === "automation" ? "Automation" : "Manual"}
                  </small>
                  <small>
                    {itemProgress(it)}
                    {(it.reviews || []).length
                      ? ": " +
                        (it.reviews || [])
                          .map(
                            (r) =>
                              `${userName(r.reviewer)} (${r.status === "in_progress" ? "reviewing" : r.status})`,
                          )
                          .join(", ")
                      : ""}
                  </small>
                  {it.former_organization && (
                    <small>
                      Recorded before the team moved to its current
                      organization: listed here, never reviewed.
                    </small>
                  )}
                  {it.assignees?.length ? (
                    <small>
                      Assigned to {it.assignees.map(userName).join(", ")}
                    </small>
                  ) : null}
                </div>
                <div className="review-item-finals">
                  {it.disagreement && (
                    <span className="review-badge is-warn">
                      {it.unresolved
                        ? "Disagreement, not settled"
                        : "Disagreement"}
                    </span>
                  )}
                  {finals.map(([name, f]) => (
                    <FinalRow
                      key={name}
                      name={name}
                      final={f}
                      field={fieldOf(name)}
                      reviews={it.reviews || []}
                      userName={userName}
                      value={settle[key + name] ?? ""}
                      onValue={(v) =>
                        setSettle((s) => ({ ...s, [key + name]: v }))
                      }
                      canSettle={canCalibrate && it.status === "completed"}
                      busy={busy}
                      onSettle={async (v) => {
                        const field = fieldOf(name);
                        const numeric =
                          field?.data_type === "numeric" ||
                          field?.data_type === "boolean";
                        await run(
                          () =>
                            send(`${base}/final`, "POST", {
                              target_type: it.target_type,
                              target_id: it.target_id,
                              name,
                              ...(numeric
                                ? { value: Number(v) }
                                : { string_value: v }),
                            }),
                          () => `Final value of ${name} settled`,
                        );
                        await reload();
                      }}
                    />
                  ))}
                </div>
                <div className="review-item-actions">
                  {trace && onOpenTrace && (
                    <button
                      type="button"
                      className="identity-link"
                      onClick={() => onOpenTrace(trace, span)}
                    >
                      Open trace
                    </button>
                  )}
                  {queue.can_annotate && it.status === "pending" && (
                    <button
                      type="button"
                      className="identity-link"
                      aria-label={`Review ${it.target_id}`}
                      onClick={() =>
                        onReview({
                          target_type: it.target_type,
                          target_id: it.target_id,
                        })
                      }
                    >
                      Review
                    </button>
                  )}
                  {canAssign && it.status === "pending" && (
                    <button
                      type="button"
                      className="identity-link"
                      aria-label={`Assign ${it.target_id}`}
                      onClick={() => setAssigning(assigning === key ? "" : key)}
                    >
                      Assign
                    </button>
                  )}
                  {canManage && it.status === "pending" && !reviewed && (
                    <button
                      className="identity-link danger"
                      aria-label={`Remove ${it.target_id}`}
                      disabled={busy}
                      onClick={async () => {
                        const q = new URLSearchParams({
                          target_type: it.target_type,
                          target_id: it.target_id,
                        });
                        await run(
                          () => send(`${base}/items?${q}`, "DELETE"),
                          () => `${it.target_id} removed`,
                        );
                        await reload();
                      }}
                    >
                      Remove
                    </button>
                  )}
                </div>
                {assigning === key && (
                  <AssignRow
                    people={people}
                    current={it.assignees || []}
                    busy={busy}
                    onSave={async (ids) => {
                      await run(
                        () =>
                          send(`${base}/assign`, "POST", {
                            targets: [
                              { type: it.target_type, id: it.target_id },
                            ],
                            assignees: ids,
                          }),
                        () =>
                          ids.length
                            ? `Assigned to ${ids.map(userName).join(", ")}`
                            : "Given back to the queue's reviewers",
                      );
                      setAssigning("");
                      await reload();
                    }}
                  />
                )}
              </li>
            );
          })}
        </ul>
      )}
      {canManage && (
        <div className="identity-grid">
          <label>
            Target type
            <select
              aria-label="Target type"
              value={type}
              onChange={(e) => setType(e.target.value)}
            >
              {(queue.scope === "any" ||
                queue.scope === "trace" ||
                queue.scope === "span") && (
                <option value="request">Request (captured)</option>
              )}
              {(queue.scope === "any" || queue.scope === "trace") && (
                <option value="trace">Trace (trace ID)</option>
              )}
              {(queue.scope === "any" || queue.scope === "span") && (
                <option value="span">Span (trace ID/span ID)</option>
              )}
              {(queue.scope === "any" || queue.scope === "session") && (
                <option value="session">Session</option>
              )}
              {queue.scope === "any" && (
                <option value="run_item">Experiment item (run/item)</option>
              )}
            </select>
          </label>
          <label className="identity-wide">
            Targets, one per line
            <textarea
              rows={2}
              value={targets}
              onChange={(e) => setTargets(e.target.value)}
            />
          </label>
          <button
            className="identity-button"
            disabled={busy || !targets.trim()}
            onClick={() => void add()}
          >
            Add to {queue.name}
          </button>
        </div>
      )}
    </div>
  );
}

function FinalRow({
  name,
  final,
  field,
  reviews,
  userName,
  value,
  onValue,
  canSettle,
  busy,
  onSettle,
}: {
  name: string;
  final: ReviewFinal;
  field?: ScoreField;
  reviews: ReviewItem["reviews"];
  userName: (id: string) => string;
  value: string;
  onValue: (v: string) => void;
  canSettle: boolean;
  busy: boolean;
  onSettle: (v: string) => Promise<void>;
}) {
  const given = reviews
    .filter((r) => r.status === "completed")
    .map((r) => {
      const a = (r.answers || []).find((x) => x.name === name);
      return a
        ? `${userName(r.reviewer)}: ${finalText(a, field)}${a.comment ? ` (${a.comment})` : ""}`
        : "";
    })
    .filter(Boolean);
  const options = field ? optionsOf(field) : [];
  return (
    <div className="review-final">
      <span>
        <b>{name}</b> {final.state === "tie" ? "—" : finalText(final, field)}{" "}
        <i className={`review-state is-${final.state}`}>
          {stateLabel(final.state)}
        </i>
      </span>
      {given.length > 0 && <small>{given.join(" · ")}</small>}
      {canSettle && final.disagreement && final.state !== "listed" && (
        <span className="review-settle">
          {options.length ? (
            <select
              aria-label={`Final value of ${name}`}
              value={value}
              onChange={(e) => onValue(e.target.value)}
            >
              <option value="">Choose the final value</option>
              {options.map((o) => (
                <option key={o.value} value={o.value}>
                  {o.label}
                </option>
              ))}
            </select>
          ) : (
            <input
              aria-label={`Final value of ${name}`}
              type={field?.data_type === "numeric" ? "number" : "text"}
              step="any"
              value={value}
              onChange={(e) => onValue(e.target.value)}
            />
          )}
          <button
            type="button"
            className="identity-link"
            disabled={busy || value === ""}
            onClick={() => void onSettle(value)}
          >
            {final.state === "tie" ? "Settle" : "Replace"}
          </button>
        </span>
      )}
    </div>
  );
}

function AssignRow({
  people,
  current,
  busy,
  onSave,
}: {
  people: { id: string; name: string }[];
  current: string[];
  busy: boolean;
  onSave: (ids: string[]) => Promise<void>;
}) {
  const [chosen, setChosen] = useState<string[]>(current);
  return (
    <div className="review-assign" aria-label="Assign item">
      {people.length === 0 && (
        <small>Nobody else can review for this team yet.</small>
      )}
      {people.map((p) => (
        <label key={p.id}>
          <input
            type="checkbox"
            checked={chosen.includes(p.id)}
            onChange={(e) =>
              setChosen(
                e.target.checked
                  ? [...chosen, p.id]
                  : chosen.filter((c) => c !== p.id),
              )
            }
          />
          {p.name}
        </label>
      ))}
      <button
        type="button"
        className="identity-button"
        disabled={busy}
        onClick={() => void onSave(chosen)}
      >
        {chosen.length ? "Assign" : "Give back to the queue"}
      </button>
    </div>
  );
}

type Work = {
  queue_id: string;
  name: string;
  team_id: string;
  pending: number;
  assigned: number;
  items: ReviewItem[];
};

// ReviewMyItems is what the queues still hold for the signed-in reviewer.
export function ReviewMyItems({
  queues,
  teamName,
  onReview,
  onCount,
}: {
  queues: ReviewQueue[];
  teamName: (id: string) => string;
  onReview: (
    queue: ReviewQueue,
    target?: { target_type: string; target_id: string },
  ) => void;
  onCount?: (n: number) => void;
}) {
  const [work, setWork] = useState<Work[] | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    api<{ data: Work[]; pending: number }>("/evals/review/my-items")
      .then((r) => {
        setWork(r.data || []);
        onCount?.(r.pending || 0);
      })
      .catch((e: Error) => setError(e.message));
  }, [queues.map((q) => q.id + q.pending).join(",")]);
  if (error)
    return (
      <p className="identity-message" role="alert">
        {error}
      </p>
    );
  if (!work) return null;
  if (!work.length)
    return (
      <EvalsEmpty
        title="Nothing assigned to you"
        page="human-review"
        anchor="#review"
      >
        Items land here when a queue, or one of its items, names you as a
        reviewer. Open queues you may work are under Queues.
      </EvalsEmpty>
    );
  return (
    <div className="panel identity-list" aria-label="My review items">
      {work.map((w) => {
        const queue = queues.find((q) => q.id === w.queue_id);
        return (
          <div className="review-work" key={w.queue_id}>
            <div className="review-work-head">
              <strong>{w.name}</strong>
              <small>
                {teamName(w.team_id)} · {w.pending} to review
                {w.assigned ? ` · ${w.assigned} assigned to you by name` : ""}
              </small>
              {queue?.can_annotate && (
                <button
                  type="button"
                  className="identity-button primary"
                  aria-label={`Start reviewing ${w.name}`}
                  onClick={() => onReview(queue)}
                >
                  Start
                </button>
              )}
            </div>
            <ul>
              {w.items.map((it) => (
                <li key={it.target_type + it.target_id}>
                  <span>{it.target_type}</span>
                  <Identifier
                    value={it.target_id}
                    request={it.target_type === "request"}
                    max={34}
                  />
                  {queue?.can_annotate && (
                    <button
                      type="button"
                      className="identity-link"
                      onClick={() =>
                        onReview(queue, {
                          target_type: it.target_type,
                          target_id: it.target_id,
                        })
                      }
                    >
                      Review
                    </button>
                  )}
                </li>
              ))}
            </ul>
          </div>
        );
      })}
    </div>
  );
}

type JudgeFigures = {
  judge: string;
  pairs: number;
  pearson?: number | null;
  spearman?: number | null;
  mae?: number;
  rmse?: number;
  accuracy?: number;
  kappa?: number | null;
  macro_f1?: number;
  confusion?: Record<string, Record<string, number>>;
  unmatched_human: number;
  unmatched_judge: number;
  truncated?: boolean;
  disagreements?: {
    target_type: string;
    target_id: string;
    trace_id?: string;
    human: string;
    judge: string;
    reviewer: string;
  }[];
};
type CalibrationView = {
  label: string;
  pair_by: string;
  basis: string;
  human_results: number;
  judges: JudgeFigures[];
  reviewers: JudgeFigures & { items: number; unanimous: number };
};

const figure = (v: unknown) =>
  typeof v === "number"
    ? v.toFixed(3)
    : v === null || v === undefined
      ? "—"
      : String(v);

// ReviewCalibration shows how each judge agrees with the reviewers.
export function ReviewCalibration({
  teams,
  userName,
  onTeam,
  onOpenTrace,
}: {
  teams: { id: string; name: string }[];
  userName: (id: string) => string;
  // Tells the page which team's people it will name.
  onTeam?: (team: string) => void;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
}) {
  const [team, setTeam] = useState(teams.length === 1 ? teams[0].id : "");
  const [catalogue, setCatalogue] = useState<{
    labels: string[];
    judges: string[];
  } | null>(null);
  const [label, setLabel] = useState("");
  const [pairBy, setPairBy] = useState("target");
  const [basis, setBasis] = useState("final");
  // The period read: the last 30 days by default, as the API.
  const [days, setDays] = useState("30");
  const [view, setView] = useState<CalibrationView | null>(null);
  const [error, setError] = useState("");
  const [open, setOpen] = useState("");
  useEffect(() => {
    setCatalogue(null);
    setLabel("");
    setView(null);
    setError("");
    if (!team) return;
    onTeam?.(team);
    api<{ labels: string[]; judges: string[] }>(
      `/evals/calibration?team_id=${encodeURIComponent(team)}`,
    )
      .then((r) => {
        setCatalogue(r);
        setLabel(r.labels?.[0] || "");
      })
      .catch((e: Error) => setError(e.message));
  }, [team]);
  useEffect(() => {
    setView(null);
    if (!team || !label) return;
    let live = true;
    const q = new URLSearchParams({
      team_id: team,
      label,
      pair_by: pairBy,
      basis,
      from: new Date(Date.now() - Number(days) * 86400000).toISOString(),
    });
    setError("");
    api<CalibrationView>(`/evals/calibration?${q}`)
      .then((r) => live && setView(r))
      .catch((e: Error) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [team, label, pairBy, basis, days]);
  return (
    <div
      className="panel identity-form review-calibration"
      aria-label="Calibration"
    >
      <div className="identity-grid">
        <label>
          Team
          <select
            aria-label="Calibration team"
            value={team}
            onChange={(e) => setTeam(e.target.value)}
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
          Reviewers' label
          <select
            aria-label="Calibration label"
            value={label}
            disabled={!catalogue}
            onChange={(e) => setLabel(e.target.value)}
          >
            {(catalogue?.labels || []).map((l) => (
              <option key={l} value={l}>
                {l}
              </option>
            ))}
          </select>
        </label>
        <label>
          Pair results on
          <select
            aria-label="Pair by"
            value={pairBy}
            onChange={(e) => setPairBy(e.target.value)}
          >
            <option value="target">The same item</option>
            <option value="trace">The same trace</option>
          </select>
        </label>
        <label>
          Reviewers' value
          <select
            aria-label="Basis"
            value={basis}
            onChange={(e) => setBasis(e.target.value)}
          >
            <option value="final">The final value of each item</option>
            <option value="annotators">Every reviewer's own value</option>
          </select>
        </label>
        <label>
          Period
          <select
            aria-label="Calibration period"
            value={days}
            onChange={(e) => setDays(e.target.value)}
          >
            <option value="7">Last 7 days</option>
            <option value="30">Last 30 days</option>
            <option value="90">Last 90 days</option>
            <option value="365">Last 365 days</option>
          </select>
        </label>
      </div>
      {error && (
        <p className="identity-message" role="alert">
          {error}
        </p>
      )}
      {!team && (
        <p className="review-hint">
          Calibration compares what people answered on a label with what each
          judge said about the same traffic, so you know how far to trust the
          judge. Choose a team to start.
        </p>
      )}
      {view && (
        <>
          <p className="review-hint">
            {view.human_results} human result
            {view.human_results === 1 ? "" : "s"} of {view.label} in the last{" "}
            {days} days.{" "}
            {view.judges.length === 0
              ? "No judge of this team has results to pair with them yet."
              : ""}
          </p>
          <div className="review-judges" aria-label="Judges against reviewers">
            {view.judges.map((j) => (
              <section key={j.judge} className="review-judge">
                <header>
                  <h4>{j.judge}</h4>
                  <span>
                    {j.pairs} matched pair{j.pairs === 1 ? "" : "s"}
                    {j.truncated ? " (first 10000)" : ""} · {j.unmatched_human}{" "}
                    human and {j.unmatched_judge} judge results with no match
                  </span>
                </header>
                <dl className="review-figures">
                  {j.accuracy !== undefined && (
                    <>
                      <div>
                        <dt>Agreement</dt>
                        <dd>{percent(j.accuracy, 1)}</dd>
                      </div>
                    </>
                  )}
                  {j.kappa !== undefined && (
                    <>
                      <div>
                        <dt>Cohen's κ</dt>
                        <dd>
                          {figure(j.kappa)} <i>{kappaBand(j.kappa ?? null)}</i>
                        </dd>
                      </div>
                    </>
                  )}
                  {j.macro_f1 !== undefined && (
                    <>
                      <div>
                        <dt>Macro F1</dt>
                        <dd>{figure(j.macro_f1)}</dd>
                      </div>
                    </>
                  )}
                  {j.pearson !== undefined && (
                    <>
                      <div>
                        <dt>Pearson</dt>
                        <dd>{figure(j.pearson)}</dd>
                      </div>
                      <div>
                        <dt>Spearman</dt>
                        <dd>{figure(j.spearman)}</dd>
                      </div>
                      <div>
                        <dt>Mean absolute error</dt>
                        <dd>{figure(j.mae)}</dd>
                      </div>
                      <div>
                        <dt>RMSE</dt>
                        <dd>{figure(j.rmse)}</dd>
                      </div>
                    </>
                  )}
                </dl>
                {j.confusion && <Confusion matrix={j.confusion} />}
                {(j.disagreements || []).length > 0 && (
                  <>
                    <button
                      type="button"
                      className="identity-link"
                      aria-expanded={open === j.judge}
                      onClick={() => setOpen(open === j.judge ? "" : j.judge)}
                    >
                      {open === j.judge ? "Hide" : "Show"} the{" "}
                      {j.disagreements!.length} item
                      {j.disagreements!.length === 1 ? "" : "s"} where they
                      differ
                    </button>
                    {open === j.judge && (
                      <ul className="review-differ">
                        {j.disagreements!.map((d, i) => (
                          <li key={i}>
                            <span>
                              {d.target_type}{" "}
                              <Identifier
                                value={d.target_id}
                                request={d.target_type === "request"}
                                max={28}
                              />
                            </span>
                            <span>
                              {userName(d.reviewer)}: <b>{d.human}</b> · judge:{" "}
                              <b>{d.judge}</b>
                            </span>
                            {d.trace_id && onOpenTrace && (
                              <button
                                type="button"
                                className="identity-link"
                                onClick={() => onOpenTrace(d.trace_id!)}
                              >
                                Open trace
                              </button>
                            )}
                          </li>
                        ))}
                      </ul>
                    )}
                  </>
                )}
              </section>
            ))}
          </div>
          {view.reviewers.items > 0 && (
            <section className="review-judge" aria-label="Between reviewers">
              <header>
                <h4>Between reviewers</h4>
                <span>
                  {view.reviewers.unanimous} of {view.reviewers.items} items
                  reviewed by several people are unanimous (
                  {percent(view.reviewers.unanimous, view.reviewers.items)})
                </span>
              </header>
              <dl className="review-figures">
                {view.reviewers.accuracy !== undefined && (
                  <>
                    <div>
                      <dt>Pairwise agreement</dt>
                      <dd>{percent(view.reviewers.accuracy, 1)}</dd>
                    </div>
                    <div>
                      <dt>Cohen's κ</dt>
                      <dd>
                        {figure(view.reviewers.kappa)}{" "}
                        <i>{kappaBand(view.reviewers.kappa ?? null)}</i>
                      </dd>
                    </div>
                  </>
                )}
                {view.reviewers.mae !== undefined && (
                  <>
                    <div>
                      <dt>Mean absolute difference</dt>
                      <dd>{figure(view.reviewers.mae)}</dd>
                    </div>
                  </>
                )}
              </dl>
            </section>
          )}
        </>
      )}
    </div>
  );
}

function Confusion({
  matrix,
}: {
  matrix: Record<string, Record<string, number>>;
}) {
  const rows = Object.keys(matrix).sort();
  const cols = [...new Set(rows.flatMap((r) => Object.keys(matrix[r])))].sort();
  return (
    <div className="review-confusion-wrap">
      <table className="review-confusion" aria-label="Confusion matrix">
        <thead>
          <tr>
            <th scope="col">reviewers ↓ / judge →</th>
            {cols.map((c) => (
              <th key={c} scope="col">
                {c}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((r) => (
            <tr key={r}>
              <th scope="row">{r}</th>
              {cols.map((c) => (
                <td key={c} className={r === c ? "is-match" : ""}>
                  {matrix[r][c] || 0}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export type Automation = {
  id: string;
  team_id: string;
  name: string;
  description: string;
  scope: "traces" | "spans";
  query: string;
  destination: "queue" | "dataset";
  destination_id: string;
  sample_rate: number;
  max_items: number;
  daily_cap: number;
  status: "active" | "paused";
  paused_reason?: string;
  added: number;
  added_today: number;
  matched: number;
  last_run_at?: string;
  last_error?: string;
  owner: string;
};

const pauseReasons: Record<string, string> = {
  cap_reached:
    "It added the items it may in all (max items). Raise the cap to resume it.",
  paused_by_user: "Paused by a person.",
  destination_missing: "Its queue or dataset no longer exists.",
  query_invalid: "Its query can no longer be read.",
  owner_inactive:
    "Its owner is no longer an active user; save it again to own it.",
  sweep_failing:
    "Its last sweeps failed (the reason is below). Resume it once the cause is gone.",
  destination_scope_changed:
    "Its queue no longer holds what it adds; change the queue or the automation.",
  evaluation_results_off:
    "Its queue holds traces or spans, which need evaluation results, now off for this team.",
  owner_cannot_read_content:
    "Its owner no longer reads this team's captured content; save it again as someone who does.",
};

type ReviewSettings = {
  review: {
    automations: Record<
      string,
      { value: number; min: number; max: number; default: number }
    >;
  };
};

const emptyAutomation = {
  id: "",
  team_id: "",
  name: "",
  description: "",
  scope: "traces",
  query: "",
  destination: "queue",
  destination_id: "",
  sample: "",
  max_items: "",
  daily_cap: "",
};

// ReviewAutomations manages the rules that fill queues and datasets.
export function ReviewAutomations({
  config,
  teams,
  queues,
  datasets,
  busy,
  seedQuery,
  teamName,
  userName,
  run,
  send,
}: {
  config: Config;
  teams: { id: string; name: string }[];
  queues: ReviewQueue[];
  datasets: { id: string; name: string; team_id: string }[];
  busy: boolean;
  // A query brought from the trace explorer ("Automate this query").
  seedQuery?: { q: string; scope: string } | null;
  teamName: (id: string) => string;
  userName: (id: string) => string;
  run: Runner;
  send: Sender;
}) {
  const canManage = can(config, "review_queues:manage");
  const [items, setItems] = useState<Automation[]>([]);
  const [settings, setSettings] = useState<ReviewSettings | null>(null);
  const [editing, setEditing] = useState(!!seedQuery);
  const [draft, setDraft] = useState(() => ({
    ...emptyAutomation,
    ...(seedQuery ? { query: seedQuery.q, scope: seedQuery.scope } : {}),
  }));
  const [error, setError] = useState("");
  const load = async () => {
    try {
      setItems((await api<{ data: Automation[] }>("/automations")).data || []);
    } catch (e) {
      setError((e as Error).message);
    }
  };
  useEffect(() => {
    void load();
    api<ReviewSettings>("/evals/review/settings")
      .then(setSettings)
      .catch(() => setSettings(null));
  }, []);
  const a = settings?.review.automations;
  const destinations = useMemo(
    () =>
      (draft.destination === "queue" ? queues : datasets).filter(
        (d) => d.team_id === draft.team_id,
      ),
    [draft.destination, draft.team_id, queues, datasets],
  );
  const destinationName = (x: Automation) =>
    (x.destination === "queue" ? queues : datasets).find(
      (d) => d.id === x.destination_id,
    )?.name || x.destination_id;
  async function save() {
    const body = {
      name: draft.name.trim(),
      description: draft.description.trim(),
      scope: draft.scope,
      query: draft.query.trim(),
      destination: draft.destination,
      destination_id: draft.destination_id,
      ...(draft.sample ? { sample_rate: Number(draft.sample) / 100 } : {}),
      ...(draft.max_items ? { max_items: Number(draft.max_items) } : {}),
      ...(draft.daily_cap !== "" ? { daily_cap: Number(draft.daily_cap) } : {}),
    };
    const ok = await run(
      () =>
        draft.id
          ? send(`/automations/${encodeURIComponent(draft.id)}`, "PUT", body)
          : send("/automations", "POST", { ...body, team_id: draft.team_id }),
      () => `${body.name} ${draft.id ? "saved" : "created"}`,
    );
    if (ok) {
      setDraft(emptyAutomation);
      setEditing(false);
    }
    await load();
  }
  const act = async (x: Automation, action: "pause" | "resume" | "delete") => {
    if (
      action === "delete" &&
      !window.confirm(
        `Delete automation ${x.name}? What it added stays where it is.`,
      )
    )
      return;
    await run(
      () =>
        action === "delete"
          ? send(`/automations/${encodeURIComponent(x.id)}`, "DELETE")
          : send(`/automations/${encodeURIComponent(x.id)}/${action}`, "POST"),
      () => `${x.name} ${action === "delete" ? "deleted" : action + "d"}`,
    );
    await load();
  };
  return (
    <>
      {canManage && (
        <button
          className="identity-button primary review-wide-only"
          onClick={() => setEditing(true)}
        >
          New automation
        </button>
      )}
      {canManage && editing && (
        <Modal
          title={draft.id ? "Edit automation" : "New automation"}
          onClose={() => {
            setDraft(emptyAutomation);
            setEditing(false);
          }}
          busy={busy}
          wide
        >
          {error && <p role="alert">{error}</p>}
          <div className="identity-form">
            <div className="identity-grid">
              {draft.id ? (
                <label>
                  Team
                  <input value={teamName(draft.team_id)} disabled />
                </label>
              ) : (
                <label>
                  Team
                  <select
                    aria-label="Automation team"
                    value={draft.team_id}
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        team_id: e.target.value,
                        destination_id: "",
                      })
                    }
                  >
                    <option value="">Choose a team</option>
                    {teams.map((t) => (
                      <option key={t.id} value={t.id}>
                        {t.name}
                      </option>
                    ))}
                  </select>
                </label>
              )}
              <label>
                Automation name
                <input
                  value={draft.name}
                  maxLength={80}
                  onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                />
              </label>
              <label>
                Match
                <select
                  aria-label="Automation scope"
                  value={draft.scope}
                  onChange={(e) =>
                    setDraft({ ...draft, scope: e.target.value })
                  }
                >
                  <option value="traces">Traces</option>
                  <option value="spans">Spans</option>
                </select>
              </label>
              <label className="identity-wide">
                Query
                <input
                  aria-label="Automation query"
                  className="review-query"
                  placeholder="evaluation.helpfulness.assessment:fail fell_back:true"
                  value={draft.query}
                  maxLength={2000}
                  onChange={(e) =>
                    setDraft({ ...draft, query: e.target.value })
                  }
                />
              </label>
              <label>
                Send to
                <select
                  aria-label="Automation destination kind"
                  value={draft.destination}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      destination: e.target.value,
                      destination_id: "",
                    })
                  }
                >
                  <option value="queue">A review queue</option>
                  <option value="dataset">A dataset</option>
                </select>
              </label>
              <label>
                {draft.destination === "queue" ? "Queue" : "Dataset"}
                <select
                  aria-label="Automation destination"
                  value={draft.destination_id}
                  onChange={(e) =>
                    setDraft({ ...draft, destination_id: e.target.value })
                  }
                >
                  <option value="">Choose</option>
                  {destinations.map((d) => (
                    <option key={d.id} value={d.id}>
                      {d.name}
                    </option>
                  ))}
                </select>
              </label>
              <label>
                Sample, %
                <input
                  aria-label="Automation sample"
                  type="number"
                  min={0.01}
                  max={100}
                  step="any"
                  placeholder={a ? String(a.sample_rate.value * 100) : "100"}
                  value={draft.sample}
                  onChange={(e) =>
                    setDraft({ ...draft, sample: e.target.value })
                  }
                />
              </label>
              <label>
                Max items in all
                <input
                  aria-label="Automation max items"
                  type="number"
                  min={1}
                  max={a?.max_items.max ?? 100000}
                  placeholder={a ? String(a.max_items.value) : "1000"}
                  value={draft.max_items}
                  onChange={(e) =>
                    setDraft({ ...draft, max_items: e.target.value })
                  }
                />
              </label>
              <label>
                Max items per day (0: none)
                <input
                  aria-label="Automation daily cap"
                  type="number"
                  min={0}
                  max={a?.daily_cap.max ?? 100000}
                  placeholder={a ? String(a.daily_cap.value) : "0"}
                  value={draft.daily_cap}
                  onChange={(e) =>
                    setDraft({ ...draft, daily_cap: e.target.value })
                  }
                />
              </label>
            </div>
            <div className="identity-form-foot">
              <span>
                An automation adds what its query matches from now on, never
                what was recorded before. It looks every{" "}
                {a?.interval_seconds.value ?? 30} s, samples the matches and
                stops at its caps. It never searches captured text.
                {draft.destination === "dataset"
                  ? " A dataset automation copies the captured request and answer in your name: you need content_sent:read of the team."
                  : ""}
              </span>
              {draft.id && (
                <button
                  className="identity-button"
                  onClick={() => {
                    setDraft(emptyAutomation);
                    setEditing(false);
                  }}
                >
                  Cancel
                </button>
              )}
              <button
                className="identity-button primary"
                disabled={
                  busy ||
                  !draft.team_id ||
                  !draft.name.trim() ||
                  !draft.destination_id
                }
                onClick={() => void save()}
              >
                {draft.id ? "Save automation" : "Create automation"}
              </button>
            </div>
          </div>
        </Modal>
      )}
      {canManage && (
        <p className="review-narrow-only review-hint">
          Edit automations on a wider screen (≥ 768 px). Pausing and resuming
          work here.
        </p>
      )}
      {a && (
        <p className="review-hint" aria-label="Automation settings">
          In force (the <code>review.automations</code> block, read at startup):{" "}
          <code>interval_seconds</code> {a.interval_seconds.value},{" "}
          <code>lookback_seconds</code> {a.lookback_seconds.value},{" "}
          <code>per_team</code> {a.per_team.value},{" "}
          <code>max_matches_per_sweep</code> {a.max_matches_per_sweep.value}.
        </p>
      )}
      {error && (
        <p className="identity-message" role="alert">
          {error}
        </p>
      )}
      {!items.length ? (
        <EvalsEmpty
          title="No automations"
          page="human-review"
          anchor="#automations"
        >
          An automation fills a review queue or a dataset from live traffic: a
          query (failed evaluations, fallbacks, a customer, a tag), a sample
          rate and caps. Create one above, or from Traces with Automate this
          query.
        </EvalsEmpty>
      ) : (
        <div className="panel identity-list" aria-label="Automation results">
          {items.map((x) => (
            <div className="identity-row review-automation" key={x.id}>
              <div>
                <strong>{x.name}</strong>
                <small>
                  {teamName(x.team_id)} · {x.scope} ·{" "}
                  <code>{x.query || "every " + x.scope.slice(0, -1)}</code>
                </small>
                <small>
                  → {x.destination} {destinationName(x)} ·{" "}
                  {percent(x.sample_rate, 1)} sample · {x.added} of{" "}
                  {x.max_items} added
                  {x.daily_cap
                    ? ` · ${x.added_today} of ${x.daily_cap} today`
                    : ""}{" "}
                  · owner {userName(x.owner)}
                </small>
                {x.status === "paused" && (
                  <small className="review-paused">
                    {pauseReasons[x.paused_reason || ""] || "Paused."}
                  </small>
                )}
                {x.last_error && (
                  <small className="review-paused">{x.last_error}</small>
                )}
              </div>
              <span
                className={`review-badge${x.status === "paused" ? " is-warn" : " is-ok"}`}
              >
                {x.status === "active" ? "Active" : "Paused"}
              </span>
              <span>
                {canManage && (
                  <>
                    <button
                      className="identity-link"
                      aria-label={`${x.status === "active" ? "Pause" : "Resume"} ${x.name}`}
                      disabled={busy}
                      onClick={() =>
                        void act(x, x.status === "active" ? "pause" : "resume")
                      }
                    >
                      {x.status === "active" ? "Pause" : "Resume"}
                    </button>
                    <button
                      className="identity-link review-wide-only"
                      aria-label={`Edit ${x.name}`}
                      onClick={() => {
                        setEditing(true);
                        setDraft({
                          id: x.id,
                          team_id: x.team_id,
                          name: x.name,
                          description: x.description,
                          scope: x.scope,
                          query: x.query,
                          destination: x.destination,
                          destination_id: x.destination_id,
                          sample: String(x.sample_rate * 100),
                          max_items: String(x.max_items),
                          daily_cap: String(x.daily_cap),
                        });
                      }}
                    >
                      Edit
                    </button>
                    <button
                      className="identity-link danger"
                      aria-label={`Delete ${x.name}`}
                      disabled={busy}
                      onClick={() => void act(x, "delete")}
                    >
                      Delete
                    </button>
                  </>
                )}
              </span>
            </div>
          ))}
        </div>
      )}
    </>
  );
}

// CopyQueueLink copies the address that opens the runner of one queue.
export function CopyQueueLink({ queue }: { queue: ReviewQueue }) {
  const [copied, setCopied] = useState(false);
  return (
    <button
      type="button"
      className="identity-link"
      aria-label={`Copy the review link of ${queue.name}`}
      title="A link that opens this queue's review for people who may review it"
      onClick={() => {
        void navigator.clipboard
          ?.writeText(
            window.location.origin +
              window.location.pathname +
              reviewLink(queue.id),
          )
          .then(() => {
            setCopied(true);
            window.setTimeout(() => setCopied(false), 1500);
          });
      }}
    >
      {copied ? "Copied" : "Copy link"}
    </button>
  );
}

// AddToQueue sends one target to a review queue from another screen (a
// compared experiment item): the reviewers of the queue then annotate it.
export function AddToQueue({
  target,
  label,
  send,
}: {
  target: { type: string; id: string };
  label: string;
  send: Sender;
}) {
  const [queues, setQueues] = useState<ReviewQueue[] | null>(null);
  const [choice, setChoice] = useState("");
  const [note, setNote] = useState("");
  const open = async () => {
    setNote("");
    try {
      const list = (
        (await api<{ data: ReviewQueue[] }>("/evals/queues")).data || []
      ).filter((q) => !q.scope || q.scope === "any");
      setQueues(list);
      setChoice(list[0]?.id ?? "");
    } catch (e) {
      setNote((e as Error).message);
    }
  };
  if (!queues)
    return (
      <span className="review-add">
        <button
          type="button"
          className="identity-link"
          aria-label={label}
          onClick={() => void open()}
        >
          Annotate
        </button>
        {note && <small role="status">{note}</small>}
      </span>
    );
  if (!queues.length)
    return (
      <small className="review-add" role="status">
        No review queue takes this item yet; create one under Review.
      </small>
    );
  return (
    <span className="review-add">
      <select
        aria-label={`Queue for ${label}`}
        value={choice}
        onChange={(e) => setChoice(e.target.value)}
      >
        {queues.map((q) => (
          <option key={q.id} value={q.id}>
            {q.name}
          </option>
        ))}
      </select>
      <button
        type="button"
        className="identity-link"
        onClick={async () => {
          try {
            const r = (await send(`${queuePath(choice)}/items`, "POST", {
              targets: [target],
            })) as { added: number };
            setNote(r.added ? "Sent to review" : "Already in that queue");
          } catch (e) {
            setNote((e as Error).message);
          }
        }}
      >
        Send to review
      </button>
      {note && <small role="status">{note}</small>}
    </span>
  );
}
