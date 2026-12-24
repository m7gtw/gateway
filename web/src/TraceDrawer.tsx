import { useEffect, useMemo, useState } from "react";
import { ExternalLink, X } from "lucide-react";
import { CostStateChip, RequestIdentityFields } from "./RequestLogDetails";
import { api, type RequestIdentity } from "./api";
import { Identifier } from "./Identifier";
import { formatUSD, localTime, utcTitle } from "./format";
import { EvaluationList, type EvaluationResult } from "./Evaluations";
import { pendingLabel } from "./evaluators.ts";
import "./evaluators.css";
import "./traceDrawer.css";

// The span store's trace drawer (span_store): the gateway's own
// spans of one trace as a tree, each with its duration bar and cost, and
// the selected span's timing, status, model, tokens and attributes. A
// read-only view; the trace explorer with a waterfall comes later.

export type TraceSpan = {
  trace_id: string;
  span_id: string;
  parent_span_id?: string;
  trace_source: string;
  caller_trace_id?: string;
  caller_parent_span_id?: string;
  request_id?: string;
  attempt?: number;
  kind: string;
  subkind?: string;
  name: string;
  origin: string;
  started_at: string;
  duration_us: number;
  status: "ok" | "error" | "unset";
  http_status?: number;
  error_code?: string;
  model?: string;
  provider?: string;
  provider_model?: string;
  input_tokens?: number;
  output_tokens?: number;
  cache_read_tokens?: number;
  cache_write_tokens?: number;
  reasoning_tokens?: number;
  cost_state?: string;
  cost_usd?: string;
  key_id?: string;
  principal?: string;
  session_id?: string;
  end_user?: string;
  organization_id?: string;
  attributes?: Record<string, unknown>;
  events?: SpanEvent[];
  links?: { trace_id: string; span_id?: string; relation: string }[];
};
// What a judge request or a judge trace judged (evaluation_tracing):
// the evaluator and the evaluated span, trace or session.
export type JudgeOf = {
  evaluation_id?: string;
  evaluator_id?: string;
  evaluator_name?: string;
  evaluator_version?: number;
  scope?: string;
  trace_id?: string;
  span_id?: string;
  request_id?: string;
  session_id?: string;
  run_id?: string;
  status?: string;
};

// judgeTarget names what was judged: the request, else the trace or the
// session.
export function judgeTarget(j: JudgeOf): string {
  return j.request_id || j.trace_id || j.session_id || "an unknown target";
}

// evaluatorLabel is "name v3", with the ID when the name is unknown.
export function evaluatorLabel(j: JudgeOf): string {
  const name = j.evaluator_name || j.evaluator_id || "unknown";
  return j.evaluator_version !== undefined
    ? `${name} v${j.evaluator_version}`
    : name;
}

const originLabels: Record<string, string> = {
  evaluation: "Evaluation traffic",
  experiment: "Experiment traffic",
  playground: "Playground traffic",
  helper: "Helper call",
  shadow: "Shadow copy",
  replay: "Replay",
};

const relationLabels: Record<string, string> = {
  evaluates: "Evaluates",
  evaluated_by: "Evaluated by",
  caller: "Caller",
};
// A stored span event: a failure cause, a retry or fallback reason, a
// refusal (gateway facts, never content).
export type SpanEvent = {
  name: string;
  time: string;
  attributes?: Record<string, unknown>;
};
export type TraceSummary = {
  trace_id: string;
  first_at: string;
  last_at: string;
  root_name?: string;
  spans: number;
  requests: number;
  llm_calls: number;
  tool_calls: number;
  errors: number;
  fell_back: boolean;
  cache_hits: number;
  guardrail_flags: number;
  dropped_spans: number;
  cost_state?: string;
  cost_usd?: string;
  input_tokens?: number;
  output_tokens?: number;
  models: string[];
  session_id?: string;
  end_user?: string;
};
export type TraceView = {
  trace_id: string;
  summary?: TraceSummary;
  root_identity?: RequestIdentity;
  spans: TraceSpan[];
  truncated: boolean;
  retained: boolean;
  valuation_shown: boolean;
  links: { logs?: string; apm?: string };
  // database, or analytics_store past the database's retention.
  source?: string;
  // The trace's evaluation results (evaluation_results).
  evaluations?: EvaluationResult[];
  // On a judge run's trace: what the run judged.
  judge_of?: JudgeOf;
  // Evaluator runs the trace or its session still waits for
  // (evaluators).
  pending_evaluations?: PendingEvaluation[];
};
// A copied trace can lack a summary. For a complete single-request trace
// its request span supplies the cost. Multiple requests need a trace total.
export function TraceSummaryCost({
  trace,
  unavailableTitle,
}: {
  trace: TraceView;
  unavailableTitle?: string;
}) {
  const requests = trace.spans.filter((span) => span.kind === "request");
  const cost =
    trace.summary ??
    (!trace.truncated && requests.length === 1 ? requests[0] : undefined);
  const state = cost?.cost_state;
  if (!state || state === "none") return null;
  return (
    <div className="trace-counter-cost">
      <dt>{trace.summary ? "Cost" : "Request cost"}</dt>
      <dd>
        {cost?.cost_usd !== undefined
          ? formatUSD(cost.cost_usd)
          : "Unavailable"}{" "}
        {state === "partial" || state === "unknown" ? (
          <span
            className="trace-partial"
            title={
              unavailableTitle ?? "Some provider attempts have no known price"
            }
          >
            {state === "partial" ? "partial cost" : "unpriced"}
          </span>
        ) : (
          <CostStateChip state={state} />
        )}
      </dd>
    </div>
  );
}

export type PendingEvaluation = {
  evaluator_id: string;
  evaluator_version: number;
  name: string;
  scope: string;
  span_id?: string;
  status: string;
  due_at: string;
};

// spanPending are the pending runs shown on a span: the ones that name
// it, and on the root span the ones of the whole trace or session.
export function spanPending(
  trace: TraceView,
  span: TraceSpan,
): PendingEvaluation[] {
  const ids = new Set(trace.spans.map((s) => s.span_id));
  const root = trace.spans.find((s) => !s.parent_span_id) ?? trace.spans[0];
  return (trace.pending_evaluations ?? []).filter((p) =>
    p.span_id && ids.has(p.span_id)
      ? p.span_id === span.span_id
      : span.span_id === root?.span_id,
  );
}

// PendingEvaluations says which evaluators have not judged yet and how
// long that may still take: a trace or session evaluator waits for its
// target to go idle.
export function PendingEvaluations({
  pending,
}: {
  pending: PendingEvaluation[];
}) {
  if (!pending.length) return null;
  return (
    <section className="evaluation-pending" aria-label="Pending evaluations">
      <h4>
        Pending evaluations
        {pending.length > 1 ? ` · ${pending.length}` : ""}
      </h4>
      <ul>
        {pending.map((p, i) => (
          <li key={`${p.evaluator_id}-${p.span_id ?? ""}-${i}`}>
            <span className="evaluation-name">{p.name}</span>
            <span className="evaluation-pending-state">
              {p.status === "running" ? "Running" : pendingLabel(p.due_at)}
            </span>
            <span className="evaluation-note">
              on the {p.scope} · version {p.evaluator_version}
            </span>
          </li>
        ))}
      </ul>
    </section>
  );
}

// spanResults are the results that judged a span: its own span ID, else
// its request (for the request's span), else the trace's root for results
// that name only the trace.
export function spanResults(
  trace: TraceView,
  span: TraceSpan,
): EvaluationResult[] {
  const all = trace.evaluations ?? [];
  const ids = new Set(trace.spans.map((s) => s.span_id));
  const requestSpans = new Set(
    trace.spans
      .filter((s) => s.kind === "request" && s.request_id)
      .map((s) => s.request_id),
  );
  const root = trace.spans.find((s) => !s.parent_span_id) ?? trace.spans[0];
  return all.filter((r) => {
    if (r.scope === "session" || r.scope === "run") return false;
    if (r.scope === "trace") return span.span_id === root?.span_id;
    if (r.span_id && ids.has(r.span_id)) return r.span_id === span.span_id;
    if (r.request_id && requestSpans.has(r.request_id))
      return span.kind === "request" && span.request_id === r.request_id;
    return span.span_id === root?.span_id;
  });
}

export const fetchTrace = (id: string, signal?: AbortSignal) =>
  api<TraceView>(`/traces/${encodeURIComponent(id)}`, { signal });

// RequestTrace offers "Open trace" only for a request whose spans can be
// read (in the database or the analytics store copy); otherwise it says
// why there are none: expired, sampled out or not stored.
export function RequestTrace({
  requestID,
  traceID,
  onOpen,
}: {
  requestID: string;
  traceID: string;
  onOpen: (traceID: string, spanID: string) => void;
}) {
  const [state, setState] = useState<
    | { kind: "loading" }
    | { kind: "stored"; trace: string; span: string; source?: string }
    | { kind: "absent"; text: string }
  >({ kind: "loading" });
  useEffect(() => {
    const controller = new AbortController();
    setState({ kind: "loading" });
    api<{ trace_id: string; span_id: string; source?: string }>(
      `/requests/${encodeURIComponent(requestID)}/trace`,
      { signal: controller.signal },
    )
      .then(async (t) => {
        if (controller.signal.aborted) return;
        if (t.trace_id === traceID) {
          setState({
            kind: "stored",
            trace: t.trace_id,
            span: t.span_id,
            source: t.source,
          });
          return;
        }
        // The request lookup follows the newest visible use of a client ID.
        // A log row holds the trace for the record the reader actually opened.
        const exact = await fetchTrace(traceID, controller.signal);
        if (controller.signal.aborted) return;
        const request = exact.spans.find(
          (span) => span.kind === "request" && span.request_id === requestID,
        );
        if (request) {
          setState({
            kind: "stored",
            trace: traceID,
            span: request.span_id,
            source: exact.source,
          });
        } else {
          setState({
            kind: "absent",
            text: "No stored request span for this record.",
          });
        }
      })
      .catch(
        (
          e: Error & {
            status?: number;
            body?: { error?: { code?: string } };
          },
        ) => {
          if (controller.signal.aborted) return;
          setState({
            kind: "absent",
            text:
              e.status === 404
                ? traceAbsence(e.body?.error?.code, e.message)
                : e.message,
          });
        },
      );
    return () => controller.abort();
  }, [requestID, traceID]);
  if (state.kind === "loading") return null;
  if (state.kind === "absent")
    return (
      <p className="drawer-intro trace-absent" role="note">
        {state.text}
      </p>
    );
  return (
    <button
      type="button"
      className="secondary trace-open"
      onClick={() => onOpen(state.trace, state.span)}
    >
      Open trace
      {state.source === "analytics_store" ? " (analytics store copy)" : ""}
    </button>
  );
}

const kindLabels: Record<string, string> = {
  request: "Request",
  routing: "Routing",
  provider_attempt: "Provider attempt",
  cache: "Cache",
  guardrail: "Guardrail",
  tool: "Tool",
  judge: "Judge",
  helper: "Helper",
  app: "Application",
};

const eventLabels: Record<string, string> = {
  attempt_failed: "Attempt failed",
  retry: "Retried",
  fallback: "Fell back",
  target_skipped: "Target skipped",
  refused: "Refused",
  quota_refused: "Quota refused",
  traceparent_ignored: "Traceparent ignored",
  "gen_ai.evaluation.result": "Evaluation",
};

// traceType says what kind of trace this is, from its spans: one request,
// the requests of an agent run, a chain of requests sharing a caller's
// trace, or an application's own spans around gateway requests.
export function traceType(spans: TraceSpan[]): string {
  const requests = spans.filter(
    (s) => s.kind === "request" && s.origin !== "helper",
  );
  if (spans.some((s) => s.kind === "app")) return "Application trace";
  if (spans.some((s) => s.kind === "judge")) return "Judge trace";
  if (
    requests.some((s) => s.attributes?.agent || s.attributes?.parent_session_id)
  )
    return "Agent run";
  if (requests.some((s) => s.origin === "evaluation")) return "Judge trace";
  if (requests.length > 1) return "Request chain";
  return "Single request";
}

// The trace's error message by the code a read answered with: spans
// expired by retention, sampled out, or none stored.
function traceAbsence(code: string | undefined, message: string) {
  switch (code) {
    case "spans_expired":
      return `Spans expired: ${message}.`;
    case "spans_sampled_out":
      return `Spans sampled out: ${message}.`;
    case "trace_not_found":
      return "The gateway stored no spans of this trace that you can see: requests older than the span store or of another team have none, and dropped spans are counted in gateway_span_store_spans_total.";
  }
  return message;
}

const costLabels: Record<string, string> = {
  known: "Known",
  partial: "Partial",
  unknown: "Unknown",
  none: "No cost",
};

// Durations from microseconds to the unit a person reads.
export function formatDuration(us: number) {
  if (us < 1000) return `${us} µs`;
  if (us < 1_000_000) return `${(us / 1000).toFixed(us < 10_000 ? 2 : 1)} ms`;
  return `${(us / 1_000_000).toFixed(2)} s`;
}

type Node = { span: TraceSpan; depth: number };

// orderTree lists spans depth-first, children by start time; a span whose
// parent is not in the trace (the caller's span, another team's) is a root.
export function orderTree(spans: TraceSpan[]): Node[] {
  const ids = new Set(spans.map((s) => s.span_id));
  const children = new Map<string, TraceSpan[]>();
  const roots: TraceSpan[] = [];
  for (const s of spans) {
    if (
      s.parent_span_id &&
      ids.has(s.parent_span_id) &&
      s.parent_span_id !== s.span_id
    ) {
      children.set(s.parent_span_id, [
        ...(children.get(s.parent_span_id) ?? []),
        s,
      ]);
    } else roots.push(s);
  }
  const byStart = (a: TraceSpan, b: TraceSpan) =>
    a.started_at.localeCompare(b.started_at) ||
    a.span_id.localeCompare(b.span_id);
  const out: Node[] = [];
  const seen = new Set<string>();
  const walk = (s: TraceSpan, depth: number) => {
    if (seen.has(s.span_id)) return;
    seen.add(s.span_id);
    out.push({ span: s, depth });
    for (const c of (children.get(s.span_id) ?? []).sort(byStart))
      walk(c, depth + 1);
  };
  for (const r of roots.sort(byStart)) walk(r, 0);
  return out;
}

function micros(iso: string) {
  // Date keeps milliseconds; the microseconds of the RFC 3339 text are added.
  const ms = Date.parse(iso);
  const frac = /\.(\d+)/.exec(iso)?.[1] ?? "";
  const extra = frac.length > 3 ? Number(frac.slice(3, 6).padEnd(3, "0")) : 0;
  return ms * 1000 + extra;
}

function SpanCost({ span, shown }: { span: TraceSpan; shown: boolean }) {
  if (!shown || !span.cost_state || span.cost_state === "none") return null;
  if (span.cost_usd !== undefined)
    return (
      <span
        className={`trace-cost trace-cost-${span.cost_state}`}
        title={costLabels[span.cost_state]}
      >
        {formatUSD(span.cost_usd)}
        {span.cost_state === "estimated"
          ? " (estimated)"
          : span.cost_state === "partial"
            ? " (partial)"
            : ""}
      </span>
    );
  return <span className="trace-cost trace-cost-unknown">Unknown cost</span>;
}

// Whether content capture kept the request's content, and for what
// (content_capture_evaluation). The span never holds content.
const captureStateLabels: Record<string, string> = {
  not_captured: "Not captured",
  audit_only: "Captured for audit only",
  evaluation: "Captured for evaluation",
};

// The structural items of a request span (span_structural_items):
// the shape of the conversation, never its text. Shown to readers with
// content_structure:read; the server leaves it out for anyone else.
const roleInitials: Record<string, string> = {
  s: "system",
  d: "developer",
  u: "user",
  a: "assistant",
  t: "tool",
  o: "other",
};

export function structureRows(raw: unknown): [string, string][] {
  if (!raw || typeof raw !== "object") return [];
  const st = raw as {
    messages?: number;
    roles?: string;
    tools_declared?: number;
    tool_names?: string[];
    tool_calls?: number;
    tool_call_names?: string[];
    attachments?: Record<string, number>;
    // File parts that named a slice or a resolution.
    file_slices?: number;
    tokens?: Record<string, number>;
  };
  const rows: [string, string][] = [];
  if (typeof st.messages === "number") {
    const shape = (st.roles ?? "")
      .split("")
      .map((c) => (c === "+" ? "…" : (roleInitials[c] ?? c)))
      .join(" → ");
    rows.push([
      "Conversation",
      `${st.messages} message${st.messages === 1 ? "" : "s"}${shape ? `: ${shape}` : ""}`,
    ]);
  }
  if (st.tools_declared)
    rows.push([
      "Tools declared",
      `${st.tools_declared}${st.tool_names?.length ? ` (${st.tool_names.join(", ")})` : ""}`,
    ]);
  if (st.tool_calls)
    rows.push([
      "Tool calls in the conversation",
      `${st.tool_calls}${st.tool_call_names?.length ? ` (${st.tool_call_names.join(", ")})` : ""}`,
    ]);
  const attachments = Object.entries(st.attachments ?? {});
  if (attachments.length)
    rows.push([
      "Attachments",
      attachments.map(([kind, n]) => `${n} ${kind}`).join(", "),
    ]);
  if (st.file_slices) rows.push(["File slices", `${st.file_slices}`]);
  const tokens = Object.entries(st.tokens ?? {});
  if (tokens.length)
    rows.push([
      "Token split",
      tokens.map(([name, n]) => `${name.replace(/_/g, " ")} ${n}`).join(", "),
    ]);
  return rows;
}

function attributeValue(v: unknown) {
  if (typeof v === "string") return v;
  if (typeof v === "boolean") return v ? "Yes" : "No";
  return JSON.stringify(v);
}

export function TraceDrawer({
  traceID,
  focusSpanID,
  onClose,
  onOpenRequest,
  onOpenTrace,
  onOpenEvaluators,
}: {
  traceID: string;
  focusSpanID?: string;
  onClose: () => void;
  onOpenRequest?: (requestID: string) => void;
  // Opens another trace in this drawer: a judge trace, or the trace a
  // judge run evaluated (evaluation_tracing).
  onOpenTrace?: (traceID: string, spanID?: string) => void;
  // Opens the Evaluations screen, where the evaluators are listed.
  onOpenEvaluators?: () => void;
}) {
  const [trace, setTrace] = useState<TraceView | null>(null);
  const [error, setError] = useState("");
  const [selected, setSelected] = useState(focusSpanID ?? "");
  useEffect(() => {
    const controller = new AbortController();
    setTrace(null);
    setError("");
    fetchTrace(traceID, controller.signal)
      .then((t) => {
        setTrace(t);
        setSelected((current) =>
          current && t.spans.some((s) => s.span_id === current)
            ? current
            : (t.spans[0]?.span_id ?? ""),
        );
      })
      .catch(
        (
          e: Error & {
            status?: number;
            body?: { error?: { code?: string } };
          },
        ) => {
          if (controller.signal.aborted) return;
          setError(
            e.status === 404
              ? traceAbsence(e.body?.error?.code, e.message)
              : e.message,
          );
        },
      );
    return () => controller.abort();
  }, [traceID]);
  const nodes = useMemo(() => orderTree(trace?.spans ?? []), [trace]);
  const range = useMemo(() => {
    if (!nodes.length) return { start: 0, total: 1 };
    let start = Infinity;
    let end = -Infinity;
    for (const { span } of nodes) {
      const s = micros(span.started_at);
      start = Math.min(start, s);
      end = Math.max(end, s + span.duration_us);
    }
    return { start, total: Math.max(1, end - start) };
  }, [nodes]);
  const span = nodes.find((n) => n.span.span_id === selected)?.span;
  const move = (step: number) => {
    const i = nodes.findIndex((n) => n.span.span_id === selected);
    const next = nodes[Math.min(nodes.length - 1, Math.max(0, i + step))];
    if (next) setSelected(next.span.span_id);
  };
  const sum = trace?.summary;
  const judgeOf = trace?.judge_of;
  const rootOrigin =
    (trace?.spans.find((s) => !s.parent_span_id) ?? trace?.spans[0])?.origin ??
    "";
  const kinds = useMemo(
    () => [...new Set((trace?.spans ?? []).map((s) => s.kind))],
    [trace],
  );
  return (
    <div className="modal-backdrop trace-backdrop" onClick={onClose}>
      <div
        className="drawer trace-drawer"
        role="dialog"
        aria-label="Trace"
        onClick={(e) => e.stopPropagation()}
        onKeyDown={(e) => {
          if (e.key === "Escape") onClose();
        }}
      >
        <button
          className="close-button"
          aria-label="Close trace"
          onClick={onClose}
        >
          <X size={20} />
        </button>
        <div className="eyebrow violet">TRACE</div>
        <h2>{sum?.root_name || nodes[0]?.span.name || "Trace"}</h2>
        <div className="trace-id-line">
          <span>Trace ID</span> <Identifier value={traceID} max={22} />
        </div>
        {error && (
          <div className="journey-error" role="alert">
            {error}
          </div>
        )}
        {!trace && !error && (
          <div className="journey" aria-busy="true">
            Loading trace…
          </div>
        )}
        {trace && (
          <>
            <dl className="trace-summary" aria-label="Trace summary">
              <div>
                <dt>Duration</dt>
                <dd>{formatDuration(range.total)}</dd>
              </div>
              <div>
                <dt>Spans</dt>
                <dd>{sum?.spans ?? trace.spans.length}</dd>
              </div>
              {sum && (
                <>
                  <div>
                    <dt>Requests</dt>
                    <dd>{sum.requests}</dd>
                  </div>
                  <div>
                    <dt>LLM calls</dt>
                    <dd>{sum.llm_calls}</dd>
                  </div>
                  <div>
                    <dt>Errors</dt>
                    <dd className={sum.errors ? "trace-bad" : undefined}>
                      {sum.errors}
                    </dd>
                  </div>
                  {(sum.input_tokens !== undefined ||
                    sum.output_tokens !== undefined) && (
                    <div>
                      <dt>Tokens</dt>
                      <dd>
                        {sum.input_tokens ?? "?"} in /{" "}
                        {sum.output_tokens ?? "?"} out
                      </dd>
                    </div>
                  )}
                </>
              )}
              {trace.valuation_shown && <TraceSummaryCost trace={trace} />}
            </dl>
            {trace.root_identity && (
              <RequestIdentityFields
                identity={trace.root_identity}
                label="Trace root identity"
              />
            )}
            <div className="trace-type-line">
              <span className="trace-type">{traceType(trace.spans)}</span>
              <ul className="trace-legend" aria-label="Span kinds">
                {kinds.map((k) => (
                  <li key={k}>
                    <span
                      className={`trace-legend-swatch trace-kind-fill-${k}`}
                      aria-hidden="true"
                    />
                    {kindLabels[k] ?? k}
                  </li>
                ))}
              </ul>
            </div>
            {judgeOf && (
              <section className="trace-judge-of" aria-label="Judge of">
                <p>
                  <strong>Judge of</strong>{" "}
                  <Identifier value={judgeTarget(judgeOf)} max={28} />
                  {judgeOf.status && judgeOf.status !== "ok" && (
                    <span className="trace-error">{judgeOf.status}</span>
                  )}
                  {judgeOf.trace_id && onOpenTrace && (
                    <button
                      type="button"
                      className="link-button"
                      onClick={() =>
                        onOpenTrace(judgeOf.trace_id!, judgeOf.span_id)
                      }
                    >
                      View evaluated trace
                    </button>
                  )}
                </p>
                <p>
                  <strong>Evaluator</strong>{" "}
                  <span title={judgeOf.evaluator_id}>
                    {evaluatorLabel(judgeOf)}
                  </span>
                  {onOpenEvaluators && (
                    <button
                      type="button"
                      className="link-button"
                      title="Opens Evaluations, where the evaluator is listed under Evaluators"
                      onClick={onOpenEvaluators}
                    >
                      View evaluator
                    </button>
                  )}
                </p>
              </section>
            )}
            <div className="trace-chips">
              {rootOrigin && rootOrigin !== "app" && (
                <span
                  className="trace-chip"
                  title="How this traffic entered the gateway; it is left out of the application's totals"
                >
                  Origin: {originLabels[rootOrigin] ?? rootOrigin}
                </span>
              )}
              {trace.source === "analytics_store" && (
                <span
                  className="trace-chip"
                  title="The database's span retention removed these spans; the analytics store copy still holds them"
                >
                  From the analytics store copy
                </span>
              )}
              {sum?.fell_back && <span className="trace-chip">Fell back</span>}
              {!!sum?.cache_hits && (
                <span className="trace-chip">Cache hit</span>
              )}
              {!!sum?.guardrail_flags && (
                <span className="trace-chip">Guardrail flagged</span>
              )}
              {trace.retained && (
                <span className="trace-chip">
                  Kept past retention (annotated)
                </span>
              )}
              {!!sum?.dropped_spans && (
                <span className="trace-chip">
                  {sum.dropped_spans} spans not stored
                </span>
              )}
              {trace.links.logs && (
                <a
                  className="trace-link"
                  href={trace.links.logs}
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  <ExternalLink size={13} /> Open in logs
                </a>
              )}
              {trace.links.apm && (
                <a
                  className="trace-link"
                  href={trace.links.apm}
                  target="_blank"
                  rel="noopener noreferrer"
                >
                  <ExternalLink size={13} /> Open in APM
                </a>
              )}
            </div>
            {trace.truncated && (
              <p className="drawer-intro" role="note">
                This trace has more spans than one view shows; the earliest
                2,000 are listed.
              </p>
            )}
            {!sum && (
              <p className="drawer-intro" role="note">
                No summary: the spans you can see belong to more than one team.
              </p>
            )}
            <div className="trace-body">
              <ul
                className="trace-tree"
                role="tree"
                aria-label="Spans"
                onKeyDown={(e) => {
                  if (e.key === "ArrowDown") {
                    e.preventDefault();
                    move(1);
                  } else if (e.key === "ArrowUp") {
                    e.preventDefault();
                    move(-1);
                  }
                }}
              >
                {nodes.map(({ span: s, depth }) => {
                  const offset =
                    ((micros(s.started_at) - range.start) / range.total) * 100;
                  const width = Math.max(
                    0.6,
                    (s.duration_us / range.total) * 100,
                  );
                  return (
                    <li
                      key={s.span_id}
                      role="treeitem"
                      aria-level={depth + 1}
                      aria-selected={s.span_id === selected}
                      tabIndex={s.span_id === selected ? 0 : -1}
                      className={`trace-row${s.span_id === selected ? " trace-row-selected" : ""}`}
                      data-kind={s.kind}
                      data-span-id={s.span_id}
                      style={{
                        paddingLeft: `${8 + Math.min(depth, 8) * 14}px`,
                      }}
                      onClick={() => setSelected(s.span_id)}
                    >
                      <div className="trace-row-head">
                        <span className={`trace-kind trace-kind-${s.kind}`}>
                          {kindLabels[s.kind] ?? s.kind}
                        </span>
                        <span className="trace-name" title={s.name}>
                          {s.name}
                        </span>
                        {s.status === "error" && (
                          <span className="trace-error" aria-label="Error">
                            Error
                          </span>
                        )}
                        {Number(s.attributes?.["gateway.evaluation.count"]) >
                          0 && (
                          <span
                            className="trace-evals"
                            title="Evaluation results on this span"
                          >
                            {String(s.attributes?.["gateway.evaluation.count"])}{" "}
                            eval
                          </span>
                        )}
                      </div>
                      <div className="trace-row-meta">
                        <span className="trace-bar" aria-hidden="true">
                          <span
                            className={`trace-bar-fill trace-kind-fill-${s.kind}${s.status === "error" ? " trace-bar-error" : ""}`}
                            style={{
                              left: `${Math.min(offset, 99.4)}%`,
                              width: `${Math.min(width, 100 - Math.min(offset, 99.4))}%`,
                            }}
                          />
                        </span>
                        <span className="trace-duration">
                          {formatDuration(s.duration_us)}
                        </span>
                        <SpanCost span={s} shown={trace.valuation_shown} />
                      </div>
                    </li>
                  );
                })}
              </ul>
              {span && (
                <section className="trace-panel" aria-label="Span details">
                  <h3>
                    <span className={`trace-kind trace-kind-${span.kind}`}>
                      {kindLabels[span.kind] ?? span.kind}
                    </span>{" "}
                    {span.name}
                  </h3>
                  <dl className="journey-facts trace-facts">
                    <div>
                      <dt>Status</dt>
                      <dd
                        className={
                          span.status === "error" ? "trace-bad" : undefined
                        }
                      >
                        {span.status}
                        {span.http_status ? ` · HTTP ${span.http_status}` : ""}
                        {span.error_code ? ` · ${span.error_code}` : ""}
                      </dd>
                    </div>
                    <div>
                      <dt>Started</dt>
                      <dd>
                        <time
                          dateTime={span.started_at}
                          title={utcTitle(span.started_at)}
                        >
                          {localTime(span.started_at)}
                        </time>{" "}
                        (+
                        {formatDuration(
                          Math.max(0, micros(span.started_at) - range.start),
                        )}
                        )
                      </dd>
                    </div>
                    <div>
                      <dt>Duration</dt>
                      <dd>{formatDuration(span.duration_us)}</dd>
                    </div>
                    <div>
                      <dt>Span ID</dt>
                      <dd>
                        <Identifier value={span.span_id} max={18} />
                      </dd>
                    </div>
                    {span.parent_span_id && (
                      <div>
                        <dt>Parent span</dt>
                        <dd>
                          <Identifier value={span.parent_span_id} max={18} />
                        </dd>
                      </div>
                    )}
                    {span.request_id && (
                      <div>
                        <dt>Request</dt>
                        <dd>
                          {onOpenRequest ? (
                            <button
                              type="button"
                              className="link-button"
                              onClick={() => onOpenRequest(span.request_id!)}
                            >
                              {span.request_id}
                            </button>
                          ) : (
                            <Identifier value={span.request_id} max={22} />
                          )}
                        </dd>
                      </div>
                    )}
                    <div>
                      <dt>Origin</dt>
                      <dd>
                        {span.origin}
                        {span.trace_source === "caller"
                          ? " · caller's trace"
                          : ""}
                      </dd>
                    </div>
                    {span.caller_trace_id && (
                      <div>
                        <dt>Caller trace</dt>
                        <dd>
                          <Identifier value={span.caller_trace_id} max={18} />
                        </dd>
                      </div>
                    )}
                    {span.attempt !== undefined && (
                      <div>
                        <dt>Attempt</dt>
                        <dd>{span.attempt}</dd>
                      </div>
                    )}
                    {span.model && (
                      <div>
                        <dt>Model</dt>
                        <dd>{span.model}</dd>
                      </div>
                    )}
                    {span.provider && (
                      <div>
                        <dt>Provider</dt>
                        <dd>
                          {span.provider}
                          {span.provider_model
                            ? ` · ${span.provider_model}`
                            : ""}
                        </dd>
                      </div>
                    )}
                    {(span.input_tokens !== undefined ||
                      span.output_tokens !== undefined) && (
                      <div>
                        <dt>Tokens</dt>
                        <dd>
                          {span.input_tokens ?? "?"} in /{" "}
                          {span.output_tokens ?? "?"} out
                          {span.cache_read_tokens
                            ? ` · ${span.cache_read_tokens} cached`
                            : ""}
                        </dd>
                      </div>
                    )}
                    {trace.valuation_shown &&
                      span.cost_state &&
                      span.cost_state !== "none" && (
                        <div>
                          <dt>Cost</dt>
                          <dd>
                            {span.cost_usd !== undefined
                              ? `${formatUSD(span.cost_usd)} · ${costLabels[span.cost_state] ?? span.cost_state}`
                              : "Unknown (no price for this send)"}
                          </dd>
                        </div>
                      )}
                    {typeof span.attributes?.capture_state === "string" && (
                      <div>
                        <dt>Content</dt>
                        <dd>
                          {captureStateLabels[span.attributes.capture_state] ??
                            span.attributes.capture_state}
                        </dd>
                      </div>
                    )}
                    {structureRows(span.attributes?.structure).map(
                      ([label, value]) => (
                        <div key={`structure-${label}`}>
                          <dt>{label}</dt>
                          <dd>{value}</dd>
                        </div>
                      ),
                    )}
                    {Object.entries(span.attributes ?? {})
                      .filter(
                        ([k]) => k !== "capture_state" && k !== "structure",
                      )
                      .map(([k, v]) => (
                        <div key={k}>
                          <dt>{k.replace(/_/g, " ")}</dt>
                          <dd>{attributeValue(v)}</dd>
                        </div>
                      ))}
                  </dl>
                  {!!span.links?.filter((l) => l.relation !== "caller")
                    .length && (
                    <section className="trace-links" aria-label="Span links">
                      <h4>Links</h4>
                      <ul>
                        {span.links
                          .filter((l) => l.relation !== "caller")
                          .map((l, i) => (
                            <li key={i}>
                              <strong>
                                {relationLabels[l.relation] ?? l.relation}
                              </strong>{" "}
                              <Identifier value={l.trace_id} max={18} />
                              {onOpenTrace && (
                                <button
                                  type="button"
                                  className="link-button"
                                  onClick={() =>
                                    onOpenTrace(l.trace_id, l.span_id)
                                  }
                                >
                                  {l.relation === "evaluated_by"
                                    ? "View judge trace"
                                    : l.relation === "evaluates"
                                      ? "View evaluated trace"
                                      : "Open trace"}
                                </button>
                              )}
                            </li>
                          ))}
                      </ul>
                    </section>
                  )}
                  <PendingEvaluations pending={spanPending(trace, span)} />
                  <EvaluationList
                    results={spanResults(trace, span)}
                    onOpenTrace={onOpenTrace}
                  />
                  {!!span.events?.filter(
                    (ev) => ev.name !== "gen_ai.evaluation.result",
                  ).length && (
                    <section className="trace-events" aria-label="Span events">
                      <h4>Events</h4>
                      <ol>
                        {span.events
                          .filter(
                            (ev) => ev.name !== "gen_ai.evaluation.result",
                          )
                          .map((ev, i) => (
                            <li key={i}>
                              <strong>{eventLabels[ev.name] ?? ev.name}</strong>{" "}
                              <time
                                dateTime={ev.time}
                                title={utcTitle(ev.time)}
                              >
                                {localTime(ev.time)}
                              </time>
                              {Object.entries(ev.attributes ?? {}).map(
                                ([k, v]) => (
                                  <span key={k} className="trace-event-attr">
                                    {k.replace(/_/g, " ")}: {attributeValue(v)}
                                  </span>
                                ),
                              )}
                            </li>
                          ))}
                      </ol>
                    </section>
                  )}
                  <p className="drawer-intro">
                    Spans hold identifiers, timing and cost, never request or
                    response content.
                  </p>
                </section>
              )}
            </div>
          </>
        )}
      </div>
    </div>
  );
}
