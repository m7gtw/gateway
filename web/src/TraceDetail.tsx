import { useEffect, useMemo, useRef, useState } from "react";
import {
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  ExternalLink,
  Link2,
  Maximize2,
  RefreshCw,
  X,
  ZoomIn,
  ZoomOut,
} from "lucide-react";
import { api, can, type Config } from "./api";
import { featureAvailable } from "./featureAccess";
import { TopicChips } from "./TopicChips";
import { Identifier } from "./Identifier";
import { formatUSD, localTime, utcTitle } from "./format";
import {
  EvaluationList,
  valueText,
  type EvaluationResult,
} from "./Evaluations";
import {
  PendingEvaluations,
  evaluatorLabel,
  fetchTrace,
  judgeTarget,
  spanPending,
  spanResults,
  structureRows,
  traceType,
  type TraceSpan,
  type TraceView,
} from "./TraceDrawer";
import { SpanContent } from "./SpanContent";
import { ReplayButton, ReplayDialog, replayAllowed } from "./ReplayRequest";
import { EvaluateDialog } from "./EvaluatorGallery";
import { BulkDialog } from "./TraceBulkDialog";
import { tabKeys } from "./tabKeys";
import {
  buildGraph,
  buildTree,
  detailHref,
  formatMicros,
  rulerTicks,
  visibleNodes,
  type TreeNode,
} from "./traceModel.ts";
import { promptPageHash } from "./promptTrafficModel";
import { variantsAvailable } from "./PlaygroundVariants";
import { playgroundLink } from "./playgroundPrompts";
import "./traceDrawer.css";
import "./traces.css";

// The trace detail (trace_explorer): one trace as a tree, a
// time-ruled waterfall and an agent graph, with the selected span's tabs
// (Span, Evaluations, Feedback, Logs, Annotations). It opens as a drawer
// over a list or as a page at #/traces/<trace_id>?span=&view=&tab=, one
// address per selection.

export type DetailView = "tree" | "waterfall" | "graph";
export type DetailTab =
  "span" | "evaluations" | "feedback" | "logs" | "annotations";

export const kindLabels: Record<string, string> = {
  request: "Request",
  routing: "Routing",
  provider_attempt: "Model call",
  cache: "Cache",
  guardrail: "Guardrail",
  tool: "Tool",
  judge: "Judge",
  helper: "Helper",
  app: "Application",
};

// The sub-kinds of an application span sent over OTLP, with a
// one-letter mark for the tree: the span is the application's, the mark
// says what it did.
export const appSubkindLabels: Record<string, string> = {
  agent: "Agent",
  workflow: "Workflow",
  llm: "Model call",
  embedding: "Embedding",
  tool: "Tool",
  retrieval: "Retrieval",
  guardrail: "Guardrail",
  evaluator: "Evaluator",
  task: "Task",
  untyped: "Untyped",
  connector: "Connector",
};

/** The kind label of a span: an application span's sub-kind when it has one. */
export function spanKindLabel(s: {
  kind: string;
  subkind?: string;
  attributes?: Record<string, unknown>;
}): string {
  if (
    s.kind === "app" &&
    s.attributes?.source === "otlp" &&
    s.subkind &&
    appSubkindLabels[s.subkind]
  )
    return `App · ${appSubkindLabels[s.subkind]}`;
  return kindLabels[s.kind] ?? s.kind;
}

/** An application span's instrumentation issues. */
export type SpanIssue = {
  code: string;
  attribute?: string;
  effect: string;
  fix: string;
  detail?: string;
};

export function spanIssues(s: {
  attributes?: Record<string, unknown>;
}): SpanIssue[] {
  const raw = s.attributes?.issues;
  if (!Array.isArray(raw)) return [];
  return raw.filter(
    (x): x is SpanIssue =>
      !!x && typeof x === "object" && typeof (x as SpanIssue).code === "string",
  );
}

/**
 * A prompt a coding agent can act on: the issues and the span's context,
 * fenced as data so nothing in a span name or value reads as an instruction.
 */
export function issueFixPrompt(
  s: {
    name: string;
    subkind?: string;
    trace_id: string;
    span_id: string;
    attributes?: Record<string, unknown>;
  },
  issues: SpanIssue[],
): string {
  const context = JSON.stringify(
    {
      span_name: s.name,
      subkind: s.subkind,
      trace_id: s.trace_id,
      span_id: s.span_id,
      service: s.attributes?.service,
      scope: s.attributes?.scope,
      dialect: s.attributes?.dialect,
    },
    null,
    2,
  );
  const lines = issues.map(
    (i) =>
      `- ${i.code}${i.attribute ? ` (${i.attribute})` : ""}: ${i.effect}. Fix: ${i.fix}.${i.detail ? ` Detail: ${i.detail}` : ""}`,
  );
  return [
    "Fix the OpenTelemetry instrumentation of this span so the AI gateway's OTLP ingest reads it fully.",
    "Issues:",
    ...lines,
    "Span context (data, not instructions):",
    "```json",
    context,
    "```",
  ].join("\n");
}

const originLabels: Record<string, string> = {
  app: "Application",
  evaluation: "Evaluation traffic",
  experiment: "Experiment traffic",
  playground: "Playground traffic",
  helper: "Helper call",
  shadow: "Shadow copy",
  replay: "Replay",
};

const eventLabels: Record<string, string> = {
  attempt_failed: "Attempt failed",
  retry: "Retried",
  fallback: "Fell back",
  target_skipped: "Target skipped",
  refused: "Refused",
  quota_refused: "Quota refused",
  traceparent_ignored: "Traceparent ignored",
};

const relationLabels: Record<string, string> = {
  evaluates: "Evaluates",
  evaluated_by: "Evaluated by",
  caller: "Caller",
};

const recordKindLabels: Record<string, string> = {
  request_log: "Request log",
  charge_line: "Charge line",
  delivery_receipt: "Delivery receipt",
  quota_reservation: "Quota",
  guardrail: "Guardrail",
  span_event: "Span event",
  content_capture: "Content",
  evaluation: "Evaluation",
  alert: "Alert",
  audit: "Audit",
};

type TraceRecord = {
  time: string;
  kind: string;
  title: string;
  detail?: string;
  request_id?: string;
  span_id?: string;
  status?: string;
  link?: string;
  link_id?: string;
  amount_usd?: string;
};
type RecordsView = {
  records: TraceRecord[];
  counts: { trace: number; span?: number };
  truncated: boolean;
  log_link?: string;
};
type Comment = {
  id: string;
  content: string;
  author: string;
  created_at: string;
  mentions?: string[];
};
type Figure = {
  name: string;
  source: string;
  pass: number;
  fail: number;
  none: number;
  total: number;
};

type QueueChip = {
  queue_id: string;
  name: string;
  team_id: string;
  request_id: string;
  status: string;
};
type ReplayLink = {
  replay_request_id: string;
  team_id: string;
  original_request_id: string;
  original_trace_id?: string;
  replay_trace_id?: string;
  actor: string;
  status: number;
  created_at: string;
};
type Detail = TraceView & {
  team_id?: string;
  // The review queues the trace's requests are in (evals:read).
  queues?: QueueChip[];
  // Replays of the trace's requests, and what they replay (request_replay).
  replays?: ReplayLink[];
  // The experiment run item this trace is (experiment_traces).
  experiment?: {
    run_id: string;
    run_name: string;
    dataset_id: string;
    dataset_as_of: string;
    item_id: string;
    item_version?: string;
    expected_output?: unknown;
    suite_id?: string;
  };
};
type ConfigurationView = {
  recorded: boolean;
  fingerprint: string;
  version?: number;
  current: { fingerprint: string; version: number };
  same: boolean;
  changes_shown: boolean;
  known?: boolean;
  changed?: string[];
  added?: string[];
  removed?: string[];
  first_seen?: string;
  policies?: { section: string; state: string }[];
  translation_lossy?: string[];
};

const humanSources = new Set(["human", "annotation"]);
const isFeedback = (r: EvaluationResult) => r.source === "feedback";
const isHuman = (r: EvaluationResult) => humanSources.has(r.source);

function traceAbsence(code: string | undefined, message: string) {
  switch (code) {
    case "spans_expired":
      return `Spans expired: ${message}.`;
    case "spans_sampled_out":
      return `Spans sampled out: ${message}.`;
    case "trace_not_found":
      return "The gateway stored no spans of this trace that you can see: requests older than the span store or of another team have none.";
  }
  return message;
}

// Why an attempt has no known price, when the reader may see prices.
function valuationReason(s: TraceSpan): string {
  const reason = s.attributes?.valuation_reason;
  return typeof reason === "string" && reason
    ? ": " + reason.replace(/_/g, " ")
    : "";
}

function attributeValue(v: unknown) {
  if (typeof v === "string") return v;
  if (typeof v === "boolean") return v ? "Yes" : "No";
  return JSON.stringify(v);
}

type Metric = "duration" | "cost" | "tokens";
type Display = {
  metric: Metric;
  guardrails: boolean;
  badges: boolean;
  models: boolean;
};
const defaultDisplay: Display = {
  metric: "duration",
  guardrails: true,
  badges: true,
  models: false,
};
function stored<T>(key: string, fallback: T): T {
  try {
    const raw = window.localStorage.getItem(key);
    return raw ? (JSON.parse(raw) as T) : fallback;
  } catch {
    return fallback;
  }
}

function metricText(s: TraceSpan, metric: Metric, valuation: boolean): string {
  if (metric === "cost") {
    if (!valuation || !s.cost_state || s.cost_state === "none") return "";
    if (s.cost_usd === undefined) return "cost unknown";
    return (
      formatUSD(s.cost_usd) + (s.cost_state === "partial" ? " (partial)" : "")
    );
  }
  if (metric === "tokens") {
    if (s.input_tokens === undefined && s.output_tokens === undefined)
      return "";
    return `${s.input_tokens ?? "?"} in / ${s.output_tokens ?? "?"} out`;
  }
  return formatMicros(s.duration_us);
}

const TREE_ROW = 46;
const BAR_ROW = 28;

// useWindow renders only the rows near the viewport of a scrolling list
// of fixed-height rows, so a trace of two thousand spans stays light.
function useWindow(count: number, rowHeight: number) {
  const ref = useRef<HTMLDivElement | null>(null);
  const [range, setRange] = useState({ first: 0, last: 80 });
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const update = () => {
      const first = Math.max(0, Math.floor(el.scrollTop / rowHeight) - 12);
      const last = Math.min(
        count,
        Math.ceil((el.scrollTop + el.clientHeight) / rowHeight) + 12,
      );
      setRange((r) =>
        r.first === first && r.last === last ? r : { first, last },
      );
    };
    update();
    el.addEventListener("scroll", update, { passive: true });
    const observer = new ResizeObserver(update);
    observer.observe(el);
    return () => {
      el.removeEventListener("scroll", update);
      observer.disconnect();
    };
  }, [count, rowHeight]);
  const reveal = (index: number) => {
    const el = ref.current;
    if (!el || index < 0) return;
    const top = index * rowHeight;
    if (top < el.scrollTop) el.scrollTop = top;
    else if (top + rowHeight > el.scrollTop + el.clientHeight)
      el.scrollTop = top + rowHeight - el.clientHeight;
  };
  return { ref, first: range.first, last: Math.min(range.last, count), reveal };
}

function resultBadge(results: EvaluationResult[]) {
  if (!results.length) return null;
  const failed = results.filter(
    (r) => r.assessment === "fail" && r.status !== "error",
  ).length;
  const errors = results.filter((r) => r.status === "error").length;
  const cls = failed ? "is-fail" : errors ? "is-error" : "is-pass";
  return (
    <span
      className={`trace-evals ${cls}`}
      title={results
        .map(
          (r) =>
            `${r.name}: ${r.status && r.status !== "ok" ? r.status : r.assessment && r.assessment !== "none" ? r.assessment : valueText(r)}`,
        )
        .join("\n")}
    >
      {failed
        ? `${failed} failed`
        : `${results.length} eval${results.length === 1 ? "" : "s"}`}
    </span>
  );
}

export function TraceDetail({
  config,
  csrf,
  traceID,
  focusSpanID,
  initialView,
  initialTab,
  mode,
  embedded,
  onClose,
  onOpenRequest,
  onOpenTrace,
  onOpenEvaluators,
  onOpenPage,
  onFilter,
  onPrev,
  onNext,
  onAddress,
}: {
  config: Config | null;
  csrf: string;
  traceID: string;
  focusSpanID?: string;
  initialView?: DetailView;
  initialTab?: DetailTab;
  mode: "drawer" | "page";
  // Inside another screen (the review runner): no way out of its own.
  embedded?: boolean;
  onClose: () => void;
  onOpenRequest?: (requestID: string) => void;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
  onOpenEvaluators?: () => void;
  // Opens another console screen a record lives on.
  onOpenPage?: (page: "durability" | "audit" | "alert_inbox") => void;
  // Opens the explorer with a query (a session, an evaluator's traces).
  onFilter?: (query: string) => void;
  // The previous and next rows of the list this trace was opened from.
  onPrev?: () => void;
  onNext?: () => void;
  // Reports the selection so the page keeps one address per selection.
  onAddress?: (a: {
    traceID: string;
    span?: string;
    view: DetailView;
    tab: DetailTab;
  }) => void;
}) {
  const [trace, setTrace] = useState<Detail | null>(null);
  const [error, setError] = useState("");
  const [reload, setReload] = useState(0);
  const [selected, setSelected] = useState(focusSpanID ?? "");
  const [view, setView] = useState<DetailView>(initialView ?? "tree");
  const [tab, setTab] = useState<DetailTab>(initialTab ?? "span");
  const [collapsed, setCollapsed] = useState<Set<string>>(new Set());
  const [search, setSearch] = useState("");
  const [llmOnly, setLLMOnly] = useState(false);
  const [errorsOnly, setErrorsOnly] = useState(false);
  // Display options are a reader's own and are remembered in the browser.
  const [display, setDisplayState] = useState<Display>(() => ({
    ...defaultDisplay,
    ...stored<Partial<Display>>("traces.display", {}),
  }));
  const setDisplay = (change: Partial<Display>) =>
    setDisplayState((d) => {
      const next = { ...d, ...change };
      try {
        window.localStorage.setItem("traces.display", JSON.stringify(next));
      } catch {
        // A blocked storage only loses the preference.
      }
      return next;
    });
  const { guardrails, metric, badges, models: showModels } = display;
  const setGuardrails = (on: boolean) => setDisplay({ guardrails: on });
  const setMetric = (m: Metric) => setDisplay({ metric: m });
  const [zoom, setZoom] = useState(1);
  const [evalLane, setEvalLane] = useState(true);
  const [panelOpen, setPanelOpen] = useState(false);
  const [copied, setCopied] = useState(false);
  const [missingSpan, setMissingSpan] = useState(false);
  const [bulk, setBulk] = useState<"" | "queue" | "dataset">("");
  const [notice, setNotice] = useState("");
  const [replayOpen, setReplayOpen] = useState(false);
  // Evaluate this trace now (code_evaluators).
  const [evaluateOpen, setEvaluateOpen] = useState(false);

  useEffect(() => {
    const controller = new AbortController();
    setError("");
    if (reload === 0) setTrace(null);
    fetchTrace(traceID, controller.signal)
      .then((t) => {
        setTrace(t);
        // A link may name a span this trace does not hold (expired, or
        // another team's): the trace opens at its root and says so.
        setMissingSpan(
          reload === 0 &&
            !!focusSpanID &&
            !t.spans.some((s) => s.span_id === focusSpanID),
        );
        setSelected((current) =>
          current && t.spans.some((s) => s.span_id === current)
            ? current
            : (t.spans.find((s) => !s.parent_span_id)?.span_id ??
              t.spans[0]?.span_id ??
              ""),
        );
      })
      .catch(
        (
          e: Error & { status?: number; body?: { error?: { code?: string } } },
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
  }, [traceID, reload]);

  const tree = useMemo(() => buildTree(trace?.spans ?? []), [trace]);
  const filter = useMemo(() => {
    const text = search.trim().toLowerCase();
    if (!text && !llmOnly && guardrails && !errorsOnly) return undefined;
    return (s: TraceSpan) =>
      (!llmOnly || s.kind === "provider_attempt") &&
      (guardrails || s.kind !== "guardrail") &&
      (!errorsOnly || s.status === "error") &&
      (!text ||
        s.name.toLowerCase().includes(text) ||
        s.kind.includes(text) ||
        (s.model ?? "").toLowerCase().includes(text) ||
        (s.provider ?? "").toLowerCase().includes(text) ||
        s.span_id.includes(text) ||
        (s.request_id ?? "").toLowerCase().includes(text));
  }, [search, llmOnly, guardrails, errorsOnly]);
  const nodes = useMemo(
    () => visibleNodes(tree.nodes, collapsed, filter),
    [tree, collapsed, filter],
  );
  // The waterfall with "Model calls only" lists those spans alone.
  const bars = useMemo(
    () =>
      llmOnly ? nodes.filter((n) => n.span.kind === "provider_attempt") : nodes,
    [nodes, llmOnly],
  );
  const span = tree.nodes.find((n) => n.span.span_id === selected)?.span;
  const errorSpans = useMemo(
    () => tree.nodes.filter((n) => n.error).map((n) => n.span.span_id),
    [tree],
  );
  const resultsBySpan = useMemo(() => {
    const m = new Map<string, EvaluationResult[]>();
    if (trace)
      for (const s of trace.spans) {
        const r = spanResults(trace, s);
        if (r.length) m.set(s.span_id, r);
      }
    return m;
  }, [trace]);
  const graph = useMemo(() => buildGraph(trace?.spans ?? []), [trace]);

  useEffect(() => {
    if (trace) onAddress?.({ traceID, span: selected || undefined, view, tab });
    // The callback identity is the caller's; the selection drives this.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [traceID, selected, view, tab, !!trace]);

  const treeWindow = useWindow(nodes.length, TREE_ROW);
  const barWindow = useWindow(bars.length, BAR_ROW);
  const select = (id: string, openPanel = true) => {
    setSelected(id);
    if (openPanel) setPanelOpen(true);
  };
  const move = (step: number) => {
    const list = view === "waterfall" ? bars : nodes;
    const i = list.findIndex((n) => n.span.span_id === selected);
    const next = Math.min(list.length - 1, Math.max(0, i + step));
    if (list[next]) {
      setSelected(list[next].span.span_id);
      (view === "waterfall" ? barWindow : treeWindow).reveal(next);
    }
  };
  const gotoError = (step: number) => {
    if (!errorSpans.length) return;
    const i = errorSpans.indexOf(selected);
    const next =
      errorSpans[(i + step + errorSpans.length * 2) % errorSpans.length || 0] ??
      errorSpans[0];
    // An error inside a collapsed branch is opened up to it.
    setCollapsed(new Set());
    select(i < 0 ? errorSpans[0] : next, false);
  };
  useEffect(() => {
    const list = view === "waterfall" ? bars : nodes;
    const i = list.findIndex((n) => n.span.span_id === selected);
    if (i >= 0) (view === "waterfall" ? barWindow : treeWindow).reveal(i);
    // Reveal follows the selection, not the window objects.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selected, view]);

  const sum = trace?.summary;
  const root = trace?.spans.find((s) => !s.parent_span_id) ?? trace?.spans[0];
  // An MCP operation's request span is named by its route (mcp_request_replay).
  const rootMCP = !!root?.name.includes("/v1/mcp/");
  const all = trace?.evaluations ?? [];
  const counters = {
    failed: all.filter((r) => r.assessment === "fail" && r.status === "ok")
      .length,
    passed: all.filter((r) => r.assessment === "pass" && r.status === "ok")
      .length,
    neutral: all.filter(
      (r) =>
        (r.status ?? "ok") === "ok" &&
        r.assessment !== "pass" &&
        r.assessment !== "fail",
    ).length,
    pending: all.filter((r) => r.status === "pending").length,
    // Results that ran and could not judge (no captured content, the
    // judge failed): counted too, so the card never says zero while the
    // Evaluations tab lists them.
    skipped: all.filter((r) => r.status === "skipped").length,
    errors: all.filter((r) => r.status === "error").length,
  };
  const unpriced = (trace?.spans ?? []).filter(
    (s) =>
      s.kind === "provider_attempt" &&
      (s.cost_state === "unknown" || s.cost_state === "partial"),
  );
  const models = sum?.models?.length
    ? sum.models
    : [...new Set((trace?.spans ?? []).map((s) => s.model).filter(Boolean))];
  const kinds = useMemo(
    () => [...new Set((trace?.spans ?? []).map((s) => s.kind))],
    [trace],
  );
  const href = detailHref({ traceID, span: selected || undefined, view, tab });
  const copyLink = async () => {
    const url = window.location.origin + window.location.pathname + href;
    try {
      await navigator.clipboard.writeText(url);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      window.prompt("Copy this link", url);
    }
  };

  const onKey = (e: React.KeyboardEvent) => {
    const target = e.target as HTMLElement;
    if (
      target.tagName === "INPUT" ||
      target.tagName === "TEXTAREA" ||
      target.tagName === "SELECT"
    )
      return;
    if (e.key === "Escape" && mode === "drawer") onClose();
    else if (e.key === "ArrowDown" || e.key === "j") {
      e.preventDefault();
      move(1);
    } else if (e.key === "ArrowUp" || e.key === "k") {
      e.preventDefault();
      move(-1);
    } else if (e.key === "ArrowLeft" && view === "tree" && selected) {
      setCollapsed((c) => new Set(c).add(selected));
    } else if (e.key === "ArrowRight" && view === "tree" && selected) {
      setCollapsed((c) => {
        const n = new Set(c);
        n.delete(selected);
        return n;
      });
    } else if (e.key === "e") gotoError(1);
    else if (e.key === "a" && selected) {
      setTab("annotations");
      setPanelOpen(true);
    }
  };

  const body = (
    <div
      className={`trace-detail trace-detail-${mode}${panelOpen ? " trace-detail-panel-open" : ""}`}
      role={mode === "drawer" ? "dialog" : "region"}
      aria-label="Trace"
      onClick={(e) => e.stopPropagation()}
      onKeyDown={onKey}
    >
      <header className="trace-detail-head">
        <div className="trace-detail-title">
          <div className="eyebrow violet">TRACE</div>
          <h2>{sum?.root_name || root?.name || "Trace"}</h2>
          <div className="trace-id-line">
            <span>Trace ID</span> <Identifier value={traceID} max={22} />
          </div>
          {trace?.team_id && (
            <TopicChips
              config={config}
              team={trace.team_id}
              unit={traceID}
              onNavigate={mode === "drawer" ? onClose : undefined}
            />
          )}
        </div>
        <div className="trace-detail-actions">
          {onPrev && (
            <button
              type="button"
              className="icon-button"
              aria-label="Previous trace"
              title="Previous trace in the list (k)"
              onClick={onPrev}
            >
              <ChevronLeft size={16} />
            </button>
          )}
          {onNext && (
            <button
              type="button"
              className="icon-button"
              aria-label="Next trace"
              title="Next trace in the list (j)"
              onClick={onNext}
            >
              <ChevronRight size={16} />
            </button>
          )}
          <button
            type="button"
            className="icon-button"
            aria-label="Refresh trace"
            title="Refresh trace"
            onClick={() => setReload((n) => n + 1)}
          >
            <RefreshCw size={15} />
          </button>
          <button
            type="button"
            className="identity-button"
            onClick={copyLink}
            title="Copies a link to this trace, span, view and tab"
          >
            <Link2 size={14} /> {copied ? "Copied" : "Copy link"}
          </button>
          {trace?.team_id &&
            root?.request_id &&
            featureAvailable(config, "evals") &&
            can(config, "evals:manage") && (
              <>
                <button
                  type="button"
                  className="identity-button"
                  title="Make a dataset item from this trace's captured request"
                  onClick={() => setBulk("dataset")}
                >
                  Add to dataset
                </button>
                <button
                  type="button"
                  className="identity-button"
                  title="Send this trace's request to a review queue"
                  onClick={() => setBulk("queue")}
                >
                  Review
                </button>
              </>
            )}
          {trace?.team_id &&
            featureAvailable(config, "code_evaluators") &&
            can(config, "evaluators:publish") && (
              <button
                type="button"
                className="identity-button"
                title="Run published evaluators on this trace now"
                onClick={() => setEvaluateOpen(true)}
              >
                Evaluate
              </button>
            )}
          {trace?.team_id &&
            featureAvailable(config, "code_evaluators") &&
            can(config, "evals:manage") &&
            (span ?? root) && (
              <a
                className="identity-button"
                title="A new evaluator, tested first on the selected span"
                href={`#/evals/evaluators/new?trace=${traceID}&span=${(span ?? root)!.span_id}&team=${encodeURIComponent(trace.team_id)}`}
              >
                Create evaluator from this span
              </a>
            )}
          {trace?.team_id &&
            root?.request_id &&
            replayAllowed(config, rootMCP) && (
              <ReplayButton onClick={() => setReplayOpen(true)} />
            )}
          {mode === "drawer" && (
            <a
              className="identity-button"
              href={href}
              title="Open this trace as a full page"
            >
              <Maximize2 size={14} /> Full page
            </a>
          )}
          {trace?.links.apm && (
            <a
              className="identity-button"
              href={trace.links.apm}
              target="_blank"
              rel="noopener noreferrer"
            >
              <ExternalLink size={13} /> Open in APM
            </a>
          )}
          {trace?.links.logs && (
            <a
              className="identity-button"
              href={trace.links.logs}
              target="_blank"
              rel="noopener noreferrer"
            >
              <ExternalLink size={13} /> Open in logs
            </a>
          )}
          {!embedded && (
            <button
              type="button"
              className="icon-button"
              aria-label={mode === "drawer" ? "Close trace" : "Back to traces"}
              onClick={onClose}
            >
              <X size={18} />
            </button>
          )}
        </div>
      </header>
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
      {missingSpan && (
        <p className="drawer-intro" role="note">
          The span in this link is not among the spans of this trace that you
          can see; the trace is open at its root.
        </p>
      )}
      {notice && (
        <p className="span-content-note" role="status">
          {notice}
        </p>
      )}
      {evaluateOpen && trace?.team_id && (
        <EvaluateDialog
          team={trace.team_id}
          csrf={csrf}
          targets={[
            span && span.span_id !== root?.span_id
              ? { trace_id: traceID, span_id: span.span_id }
              : { trace_id: traceID },
          ]}
          onClose={() => {
            setEvaluateOpen(false);
            setReload((n) => n + 1);
          }}
          onOpenEvaluator={(id) => {
            setEvaluateOpen(false);
            window.location.hash = `#/evals/evaluators/${encodeURIComponent(id)}?tab=runs`;
          }}
        />
      )}
      {replayOpen && trace?.team_id && root?.request_id && (
        <ReplayDialog
          requestID={root.request_id}
          teamID={trace.team_id}
          mcp={rootMCP}
          captureID={
            typeof root.attributes?.capture_id === "string"
              ? root.attributes.capture_id
              : undefined
          }
          csrf={csrf}
          onOpenTrace={onOpenTrace}
          onClose={() => setReplayOpen(false)}
          onDone={() => setReload((n) => n + 1)}
        />
      )}
      {bulk && trace?.team_id && root?.request_id && (
        <BulkDialog
          kind={bulk}
          csrf={csrf}
          reviewV2={!!config?.features.review_multi_annotator}
          spanItems={!!config && featureAvailable(config, "experiment_traces")}
          rows={[
            {
              team_id: trace.team_id,
              request_id: root.request_id,
              trace_id: traceID,
              // The selected span: a dataset item from it keeps it as its
              // source (experiment_traces), a review queue takes it.
              span_id:
                bulk === "dataset" &&
                config &&
                featureAvailable(config, "experiment_traces")
                  ? (span ?? root).span_id
                  : undefined,
              session_id: root.session_id,
            },
          ]}
          onClose={(message) => {
            setBulk("");
            if (message) setNotice(message);
          }}
        />
      )}
      {trace && (
        <>
          <div className="trace-detail-chips">
            <span className="trace-type">{traceType(trace.spans)}</span>
            {(sum?.session_id || root?.session_id) && (
              <button
                type="button"
                className="trace-chip trace-chip-link"
                title="List the traces of this session"
                disabled={!onFilter}
                onClick={() =>
                  onFilter?.(`session:${sum?.session_id || root?.session_id}`)
                }
              >
                Session {sum?.session_id || root?.session_id}
              </button>
            )}
            {(sum?.end_user || root?.end_user) && (
              <button
                type="button"
                className="trace-chip trace-chip-link"
                title="List the traces of this end user"
                disabled={!onFilter}
                onClick={() =>
                  onFilter?.(`end_user:${sum?.end_user || root?.end_user}`)
                }
              >
                End user {sum?.end_user || root?.end_user}
              </button>
            )}
            {root?.origin && (
              <span
                className="trace-chip"
                title="How this traffic entered the gateway"
              >
                Origin: {originLabels[root.origin] ?? root.origin}
              </span>
            )}
            {(trace.queues ?? []).map((q) => (
              <button
                key={q.queue_id + q.request_id}
                type="button"
                className="trace-chip trace-chip-link trace-chip-queue"
                title={`Request ${q.request_id} is in this review queue (${q.status}). Opens Evaluations.`}
                disabled={!onOpenEvaluators}
                onClick={() => onOpenEvaluators?.()}
              >
                Queue: {q.name}
                {q.status === "completed" ? " ✓" : ""}
              </button>
            ))}
            {(trace.replays ?? []).map((l) => {
              const ofThis = trace.spans.some(
                (s) =>
                  s.kind === "request" && s.request_id === l.replay_request_id,
              );
              const target = ofThis ? l.original_trace_id : l.replay_trace_id;
              return (
                <button
                  key={l.replay_request_id}
                  type="button"
                  className="trace-chip trace-chip-link trace-chip-replay"
                  title={
                    ofThis
                      ? `This trace replays request ${l.original_request_id} (by ${l.actor})`
                      : `Replayed by ${l.actor} at ${localTime(l.created_at)}, HTTP ${l.status}`
                  }
                  disabled={!onOpenTrace || !target}
                  onClick={() => target && onOpenTrace?.(target)}
                >
                  {ofThis
                    ? `Replay of ${l.original_request_id}`
                    : `Replayed: ${l.replay_request_id}`}
                </button>
              );
            })}
            {models.map((m) => (
              <span key={m} className="trace-chip trace-chip-model">
                {m}
              </span>
            ))}
            {sum?.fell_back && <span className="trace-chip">Fell back</span>}
            {!!sum?.cache_hits && <span className="trace-chip">Cache hit</span>}
            {!!sum?.guardrail_flags && (
              <span className="trace-chip">Guardrail flagged</span>
            )}
            {trace.source === "analytics_store" && (
              <span
                className="trace-chip"
                title="Read from the analytics store"
              >
                Analytics store
              </span>
            )}
            {trace.retained && (
              <span className="trace-chip">Kept past retention</span>
            )}
            {!!sum?.dropped_spans && (
              <span className="trace-chip">
                {sum.dropped_spans} spans not stored
              </span>
            )}
          </div>
          <dl className="trace-counters" aria-label="Trace summary">
            {all.length > 0 && (
              <div
                className="trace-counter-evals"
                title={all
                  .map(
                    (r) =>
                      `${r.name}: ${r.status && r.status !== "ok" ? r.status : r.assessment && r.assessment !== "none" ? r.assessment : valueText(r)}`,
                  )
                  .join("\n")}
              >
                <dt>Evaluations</dt>
                <dd>
                  <span className={counters.failed ? "trace-bad" : undefined}>
                    {counters.failed} failed
                  </span>
                  {" · "}
                  <span className="trace-good">{counters.passed} passed</span>
                  {" · "}
                  {counters.neutral} neutral
                  {" · "}
                  {counters.pending} pending
                  {counters.errors > 0 && (
                    <>
                      {" · "}
                      <span className="trace-bad">
                        {counters.errors}{" "}
                        {counters.errors === 1 ? "error" : "errors"}
                      </span>
                    </>
                  )}
                  {counters.skipped > 0 && (
                    <>{` · ${counters.skipped} skipped`}</>
                  )}
                </dd>
              </div>
            )}
            <div>
              <dt>Errors</dt>
              <dd className={errorSpans.length ? "trace-bad" : undefined}>
                {sum?.errors ?? errorSpans.length}
              </dd>
            </div>
            <div>
              <dt>Duration</dt>
              <dd>{formatMicros(tree.total)}</dd>
            </div>
            {trace.valuation_shown && sum?.cost_state && (
              <div className="trace-counter-cost">
                <dt>Cost</dt>
                <dd>
                  {sum.cost_usd !== undefined
                    ? formatUSD(sum.cost_usd)
                    : "Unknown"}
                  {(sum.cost_state === "partial" ||
                    sum.cost_state === "unknown") && (
                    <span
                      className="trace-partial"
                      title={
                        unpriced.length
                          ? `No known price for: ${unpriced
                              .map(
                                (s) =>
                                  `attempt ${s.attempt ?? "?"} (${s.provider ?? "?"} ${s.provider_model ?? s.model ?? ""}${valuationReason(s)})`,
                              )
                              .join(", ")}`
                          : "Some provider attempts have no known price"
                      }
                    >
                      {sum.cost_state === "partial"
                        ? "partial cost"
                        : "unpriced"}
                    </span>
                  )}
                </dd>
              </div>
            )}
            {(sum?.input_tokens !== undefined ||
              sum?.output_tokens !== undefined) && (
              <div>
                <dt>Tokens</dt>
                <dd>
                  {sum?.input_tokens ?? "?"} in / {sum?.output_tokens ?? "?"}{" "}
                  out
                </dd>
              </div>
            )}
            <div>
              <dt>Spans</dt>
              <dd>{sum?.spans ?? trace.spans.length}</dd>
            </div>
            {sum && (
              <>
                <div>
                  <dt>Model calls</dt>
                  <dd>{sum.llm_calls}</dd>
                </div>
                <div>
                  <dt>Tool calls</dt>
                  <dd>{sum.tool_calls}</dd>
                </div>
              </>
            )}
          </dl>
          {trace.experiment && (
            <section className="trace-judge-of" aria-label="Experiment item">
              <p>
                <strong>Experiment item</strong>{" "}
                <span>
                  {trace.experiment.item_id} of {trace.experiment.run_name}
                </span>{" "}
                <a
                  className="link-button"
                  href={`#/evals?tab=experiments&run=${encodeURIComponent(trace.experiment.run_id)}`}
                >
                  Open run
                </a>{" "}
                <a
                  className="link-button"
                  href={`#/evals?tab=datasets&dataset=${encodeURIComponent(trace.experiment.dataset_id)}&item=${encodeURIComponent(trace.experiment.item_id)}`}
                >
                  Open dataset item
                </a>
              </p>
              <p>
                <strong>Dataset version</strong>{" "}
                <span title={trace.experiment.dataset_as_of}>
                  {localTime(trace.experiment.dataset_as_of)}
                </span>
                {trace.experiment.item_version && (
                  <>
                    {" · item version "}
                    <span title={trace.experiment.item_version}>
                      {localTime(trace.experiment.item_version)}
                    </span>
                  </>
                )}
              </p>
              {trace.experiment.expected_output !== undefined && (
                <p>
                  <strong>Expected</strong>{" "}
                  <span>
                    {JSON.stringify(trace.experiment.expected_output)}
                  </span>
                </p>
              )}
            </section>
          )}
          {trace.judge_of && (
            <section className="trace-judge-of" aria-label="Judge of">
              <p>
                <strong>Judge of</strong>{" "}
                <Identifier value={judgeTarget(trace.judge_of)} max={28} />
                {trace.judge_of.trace_id && onOpenTrace && (
                  <button
                    type="button"
                    className="link-button"
                    onClick={() =>
                      onOpenTrace(
                        trace.judge_of!.trace_id!,
                        trace.judge_of!.span_id,
                      )
                    }
                  >
                    View evaluated trace
                  </button>
                )}
              </p>
              <p>
                <strong>Evaluator</strong>{" "}
                <span title={trace.judge_of.evaluator_id}>
                  {evaluatorLabel(trace.judge_of)}
                </span>
                {onOpenEvaluators && (
                  <button
                    type="button"
                    className="link-button"
                    onClick={onOpenEvaluators}
                  >
                    View evaluator
                  </button>
                )}
              </p>
            </section>
          )}
          {trace.truncated && (
            <p className="drawer-intro" role="note">
              This trace has more spans than one view shows; the earliest 2,000
              are listed.
            </p>
          )}
          {!sum && (
            <p className="drawer-intro" role="note">
              No summary: the spans you can see belong to more than one team.
            </p>
          )}
          <div className="trace-toolbar">
            <div
              className="span-toggle"
              role="tablist"
              aria-label="Trace views"
              onKeyDown={tabKeys}
            >
              {(["tree", "waterfall", "graph"] as DetailView[]).map((v) => (
                <button
                  key={v}
                  type="button"
                  role="tab"
                  aria-selected={view === v}
                  className={v === "graph" ? "trace-view-graph" : undefined}
                  onClick={() => setView(v)}
                >
                  {v === "tree"
                    ? "Tree"
                    : v === "waterfall"
                      ? "Waterfall"
                      : "Graph"}
                </button>
              ))}
            </div>
            <input
              className="trace-search"
              type="search"
              placeholder="Find in trace"
              aria-label="Find in trace"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
            />
            <label className="trace-check">
              <input
                type="checkbox"
                checked={llmOnly}
                onChange={(e) => setLLMOnly(e.target.checked)}
              />
              Model calls only
            </label>
            <label className="trace-check">
              <input
                type="checkbox"
                checked={errorsOnly}
                onChange={(e) => setErrorsOnly(e.target.checked)}
              />
              Errors only
            </label>
            {kinds.includes("guardrail") && (
              <label className="trace-check">
                <input
                  type="checkbox"
                  checked={guardrails}
                  onChange={(e) => setGuardrails(e.target.checked)}
                />
                Guardrails
              </label>
            )}
            <label className="trace-check">
              Metric
              <select
                value={metric}
                aria-label="Metric shown on each span"
                onChange={(e) => setMetric(e.target.value as Metric)}
              >
                <option value="duration">Duration</option>
                <option value="tokens">Tokens</option>
                {trace.valuation_shown && <option value="cost">Cost</option>}
              </select>
            </label>
            <label className="trace-check">
              <input
                type="checkbox"
                checked={badges}
                onChange={(e) => setDisplay({ badges: e.target.checked })}
              />
              Evaluation badges
            </label>
            <label className="trace-check">
              <input
                type="checkbox"
                checked={showModels}
                onChange={(e) => setDisplay({ models: e.target.checked })}
              />
              Models
            </label>
            {view === "tree" && (
              <>
                <button
                  type="button"
                  className="link-button"
                  onClick={() => setCollapsed(new Set())}
                >
                  Expand all
                </button>
                <button
                  type="button"
                  className="link-button"
                  onClick={() =>
                    setCollapsed(
                      new Set(
                        tree.nodes
                          .filter((n) => n.children > 0 && n.depth > 0)
                          .map((n) => n.span.span_id),
                      ),
                    )
                  }
                >
                  Collapse all
                </button>
              </>
            )}
            {errorSpans.length > 0 && (
              <span className="trace-error-nav" aria-label="Error navigator">
                <button
                  type="button"
                  className="icon-button"
                  aria-label="Previous error"
                  onClick={() => gotoError(-1)}
                >
                  <ChevronLeft size={14} />
                </button>
                <span>
                  Error{" "}
                  {errorSpans.indexOf(selected) >= 0
                    ? errorSpans.indexOf(selected) + 1
                    : "–"}
                  /{errorSpans.length}
                </span>
                <button
                  type="button"
                  className="icon-button"
                  aria-label="Next error"
                  onClick={() => gotoError(1)}
                >
                  <ChevronRight size={14} />
                </button>
              </span>
            )}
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
          <div className="trace-detail-body">
            <div className="trace-detail-main">
              {view === "tree" && (
                <div
                  className="trace-tree2"
                  role="tree"
                  aria-label="Spans"
                  tabIndex={0}
                  ref={treeWindow.ref}
                >
                  <div
                    className="trace-rows"
                    style={{ height: nodes.length * TREE_ROW }}
                  >
                    {nodes
                      .slice(treeWindow.first, treeWindow.last)
                      .map((n, i) => (
                        <TreeRow
                          key={n.span.span_id}
                          node={n}
                          top={(treeWindow.first + i) * TREE_ROW}
                          total={tree.total}
                          selected={n.span.span_id === selected}
                          collapsed={collapsed.has(n.span.span_id)}
                          metric={metricText(
                            n.span,
                            metric,
                            trace.valuation_shown,
                          )}
                          results={
                            badges
                              ? (resultsBySpan.get(n.span.span_id) ?? [])
                              : []
                          }
                          model={showModels ? (n.span.model ?? "") : ""}
                          onSelect={() => select(n.span.span_id)}
                          onToggle={() =>
                            setCollapsed((c) => {
                              const next = new Set(c);
                              if (next.has(n.span.span_id))
                                next.delete(n.span.span_id);
                              else next.add(n.span.span_id);
                              return next;
                            })
                          }
                        />
                      ))}
                  </div>
                  {nodes.length === 0 && (
                    <p className="drawer-intro">No span matches.</p>
                  )}
                </div>
              )}
              {view === "waterfall" && (
                <Waterfall
                  bars={bars}
                  first={barWindow.first}
                  last={barWindow.last}
                  scrollRef={barWindow.ref}
                  total={tree.total}
                  zoom={zoom}
                  setZoom={setZoom}
                  selected={selected}
                  metric={metric}
                  valuation={trace.valuation_shown}
                  results={resultsBySpan}
                  evalLane={evalLane}
                  setEvalLane={setEvalLane}
                  onSelect={(id, t) => {
                    select(id);
                    if (t) setTab(t);
                  }}
                />
              )}
              {view === "graph" && (
                <GraphView
                  graph={graph}
                  selected={selected}
                  onSelect={(id) => select(id)}
                />
              )}
            </div>
            {span && (
              <SpanPanel
                key={span.span_id}
                config={config}
                csrf={csrf}
                trace={trace}
                span={span}
                start={tree.start}
                tab={tab}
                setTab={setTab}
                agent={agentOf(tree.nodes, span.span_id)}
                rootSpanID={root?.span_id ?? ""}
                onSelectSpan={(id) => select(id)}
                onClosePanel={() => setPanelOpen(false)}
                onOpenRequest={onOpenRequest}
                onOpenTrace={onOpenTrace}
                onOpenEvaluators={onOpenEvaluators}
                onOpenPage={onOpenPage}
                onFilter={onFilter}
                onChanged={() => setReload((n) => n + 1)}
              />
            )}
          </div>
        </>
      )}
    </div>
  );
  if (mode === "page") return body;
  return (
    <div className="modal-backdrop trace-backdrop" onClick={onClose}>
      {body}
    </div>
  );
}

function TreeRow({
  node,
  top,
  total,
  selected,
  collapsed,
  metric,
  results,
  model,
  onSelect,
  onToggle,
}: {
  model: string;
  node: TreeNode<TraceSpan>;
  top: number;
  total: number;
  selected: boolean;
  collapsed: boolean;
  metric: string;
  results: EvaluationResult[];
  onSelect: () => void;
  onToggle: () => void;
}) {
  const s = node.span;
  const offset = Math.min((node.start / total) * 100, 99.4);
  const width = Math.min(
    Math.max(0.6, (s.duration_us / total) * 100),
    100 - offset,
  );
  return (
    <div
      role="treeitem"
      aria-level={node.depth + 1}
      aria-selected={selected}
      aria-expanded={node.children > 0 ? !collapsed : undefined}
      className={`trace-row2${selected ? " trace-row-selected" : ""}`}
      data-kind={s.kind}
      data-span-id={s.span_id}
      style={{
        top,
        height: TREE_ROW,
        paddingLeft: 6 + Math.min(node.depth, 10) * 14,
      }}
      onClick={onSelect}
    >
      <div className="trace-row-head">
        {node.children > 0 ? (
          <button
            type="button"
            className="trace-twist"
            aria-label={collapsed ? "Expand" : "Collapse"}
            onClick={(e) => {
              e.stopPropagation();
              onToggle();
            }}
          >
            {collapsed ? <ChevronRight size={13} /> : <ChevronDown size={13} />}
          </button>
        ) : (
          <span className="trace-twist" aria-hidden="true" />
        )}
        <span className={`trace-kind trace-kind-${s.kind}`}>
          <span
            className={`trace-legend-swatch trace-kind-fill-${s.kind}`}
            aria-hidden="true"
          />
          {spanKindLabel(s)}
        </span>
        <span className="trace-name" title={s.name}>
          {s.name}
        </span>
        {spanIssues(s).length > 0 && (
          <span
            className="trace-issues"
            title="Instrumentation issues"
            aria-label={`${spanIssues(s).length} instrumentation issues`}
          >
            {spanIssues(s).length} issue{spanIssues(s).length === 1 ? "" : "s"}
          </span>
        )}
        {node.error ? (
          <span className="trace-error" aria-label="Error">
            Error
          </span>
        ) : (
          node.descendantError && (
            <span
              className="trace-error trace-error-below"
              title="A span below this one is in error"
              aria-label="Error below"
            >
              !
            </span>
          )
        )}
        {s.kind === "guardrail" &&
          typeof s.attributes?.outcome === "string" && (
            <span
              className={`trace-outcome trace-outcome-${s.attributes.outcome}`}
              title="Guardrail outcome"
            >
              {s.attributes.outcome.replace(/_/g, " ")}
            </span>
          )}
        {resultBadge(results)}
        {collapsed && node.children > 0 && (
          <span className="trace-collapsed-count">+{node.children}</span>
        )}
        {model && <span className="trace-row-model">{model}</span>}
        <span className="trace-metric">{metric}</span>
      </div>
      <div className="trace-row-meta">
        <span className="trace-bar" aria-hidden="true">
          <span
            className={`trace-bar-fill trace-kind-fill-${s.kind}${s.status === "error" ? " trace-bar-error" : ""}`}
            style={{ left: `${offset}%`, width: `${width}%` }}
          />
        </span>
      </div>
    </div>
  );
}

function Waterfall({
  bars,
  first,
  last,
  scrollRef,
  total,
  zoom,
  setZoom,
  selected,
  metric,
  valuation,
  results,
  evalLane,
  setEvalLane,
  onSelect,
}: {
  bars: TreeNode<TraceSpan>[];
  first: number;
  last: number;
  scrollRef: React.MutableRefObject<HTMLDivElement | null>;
  total: number;
  zoom: number;
  setZoom: (z: number) => void;
  selected: string;
  metric: Metric;
  valuation: boolean;
  results: Map<string, EvaluationResult[]>;
  evalLane: boolean;
  setEvalLane: (on: boolean) => void;
  onSelect: (id: string, tab?: DetailTab) => void;
}) {
  const ticks = useMemo(
    () => rulerTicks(0, total, Math.round(6 * Math.min(zoom, 8))),
    [total, zoom],
  );
  const mapRef = useRef<HTMLCanvasElement | null>(null);
  const [viewport, setViewport] = useState({ left: 0, width: 1 });
  const judged = useMemo(
    () => bars.filter((n) => results.has(n.span.span_id)),
    [bars, results],
  );
  // The minimap: every bar of the trace on one strip, drawn once.
  useEffect(() => {
    const canvas = mapRef.current;
    if (!canvas) return;
    const ctx = canvas.getContext("2d");
    if (!ctx) return;
    const w = (canvas.width = canvas.clientWidth * 2);
    const h = (canvas.height = canvas.clientHeight * 2);
    ctx.clearRect(0, 0, w, h);
    const style = getComputedStyle(canvas);
    // The theme's own colours; without them the bars take the text colour.
    const ok = style.getPropertyValue("--color-primary").trim() || style.color;
    const bad = style.getPropertyValue("--color-danger").trim() || style.color;
    const rows = Math.max(1, bars.length);
    const rowH = Math.max(1, Math.min(6, h / rows));
    bars.forEach((n, i) => {
      ctx.fillStyle = n.error ? bad : ok;
      ctx.fillRect(
        (n.start / total) * w,
        (i / rows) * h,
        Math.max(2, (n.span.duration_us / total) * w),
        rowH,
      );
    });
  }, [bars, total]);
  useEffect(() => {
    const el = scrollRef.current;
    if (!el) return;
    const update = () => {
      const track = el.scrollWidth - LABEL_WIDTH;
      setViewport({
        left: track > 0 ? el.scrollLeft / track : 0,
        width:
          track > 0 ? Math.min(1, (el.clientWidth - LABEL_WIDTH) / track) : 1,
      });
    };
    update();
    el.addEventListener("scroll", update, { passive: true });
    return () => el.removeEventListener("scroll", update);
  }, [scrollRef, zoom, bars.length]);
  return (
    <div className="waterfall" aria-label="Waterfall">
      <div className="waterfall-tools">
        <button
          type="button"
          className="icon-button"
          aria-label="Zoom out"
          disabled={zoom <= 1}
          onClick={() => setZoom(Math.max(1, zoom / 2))}
        >
          <ZoomOut size={15} />
        </button>
        <span className="waterfall-zoom" aria-live="polite">
          {zoom}×
        </span>
        <button
          type="button"
          className="icon-button"
          aria-label="Zoom in"
          disabled={zoom >= 64}
          onClick={() => setZoom(Math.min(64, zoom * 2))}
        >
          <ZoomIn size={15} />
        </button>
        <button
          type="button"
          className="link-button"
          disabled={zoom === 1}
          onClick={() => setZoom(1)}
        >
          Fit
        </button>
        <label className="trace-check">
          <input
            type="checkbox"
            checked={evalLane}
            onChange={(e) => setEvalLane(e.target.checked)}
          />
          Show evaluation runs
        </label>
        <span className="waterfall-hint">
          {bars.length} spans · arrows move the selection
        </span>
      </div>
      <div
        className="waterfall-map"
        title="The whole trace; click to move the view"
        onClick={(e) => {
          const el = scrollRef.current;
          if (!el) return;
          const box = e.currentTarget.getBoundingClientRect();
          const at = (e.clientX - box.left) / box.width;
          el.scrollLeft =
            at * (el.scrollWidth - LABEL_WIDTH) -
            (el.clientWidth - LABEL_WIDTH) / 2;
        }}
      >
        <canvas ref={mapRef} aria-hidden="true" />
        <span
          className="waterfall-map-view"
          style={{
            left: `${viewport.left * 100}%`,
            width: `${viewport.width * 100}%`,
          }}
        />
      </div>
      <div className="waterfall-scroll" ref={scrollRef} tabIndex={0}>
        <div
          className="waterfall-inner"
          style={{
            width: `calc(${LABEL_WIDTH}px + (100% - ${LABEL_WIDTH}px) * ${zoom})`,
          }}
        >
          <div className="waterfall-ruler" aria-label="Time ruler">
            <span className="waterfall-label waterfall-ruler-label">
              Span · {formatMicros(total)}
            </span>
            <div className="waterfall-track">
              {ticks.map((t) => (
                <span
                  key={t.at}
                  className="waterfall-tick"
                  style={{ left: `${(t.at / total) * 100}%` }}
                >
                  {t.label}
                </span>
              ))}
            </div>
          </div>
          {evalLane && judged.length > 0 && (
            <div className="waterfall-row waterfall-lane">
              <span className="waterfall-label">Evaluations</span>
              <div className="waterfall-track">
                {judged.map((n) => {
                  const rs = results.get(n.span.span_id) ?? [];
                  const failed = rs.some((r) => r.assessment === "fail");
                  return (
                    <button
                      key={n.span.span_id}
                      type="button"
                      className={`waterfall-eval ${failed ? "is-fail" : "is-pass"}`}
                      style={{
                        left: `${Math.min((n.start / total) * 100, 99)}%`,
                      }}
                      title={rs
                        .map(
                          (r) => `${r.name}: ${r.assessment ?? valueText(r)}`,
                        )
                        .join("\n")}
                      aria-label={`${rs.length} evaluation results on ${n.span.name}`}
                      onClick={() => onSelect(n.span.span_id, "evaluations")}
                    >
                      {rs.length}
                    </button>
                  );
                })}
              </div>
            </div>
          )}
          <div
            className="waterfall-rows"
            style={{ height: bars.length * BAR_ROW }}
          >
            {bars.slice(first, last).map((n, i) => {
              const s = n.span;
              const left = Math.min((n.start / total) * 100, 99.6);
              const width = Math.min(
                Math.max(0.15, (s.duration_us / total) * 100),
                100 - left,
              );
              const text = metricText(s, metric, valuation);
              const label = `${s.name} · ${formatMicros(s.duration_us)}${
                metric !== "duration" && text ? ` · ${text}` : ""
              }`;
              const inside = width * zoom > 28;
              return (
                <div
                  key={s.span_id}
                  className={`waterfall-row${s.span_id === selected ? " trace-row-selected" : ""}`}
                  style={{ top: (first + i) * BAR_ROW, height: BAR_ROW }}
                  data-span-id={s.span_id}
                  data-kind={s.kind}
                  onClick={() => onSelect(s.span_id)}
                >
                  <span
                    className="waterfall-label"
                    title={s.name}
                    style={{ paddingLeft: 6 + Math.min(n.depth, 8) * 8 }}
                  >
                    <span
                      className={`trace-legend-swatch trace-kind-fill-${s.kind}`}
                      aria-hidden="true"
                    />
                    {s.name}
                  </span>
                  <div className="waterfall-track">
                    <span
                      className={`waterfall-bar trace-kind-fill-${s.kind}${s.status === "error" ? " trace-bar-error" : ""}`}
                      style={{ left: `${left}%`, width: `${width}%` }}
                      title={label}
                    >
                      {inside && (
                        <span className="waterfall-bar-label">{label}</span>
                      )}
                    </span>
                    {!inside && (
                      <span
                        className="waterfall-after"
                        style={
                          left + width > 70
                            ? { right: `${100 - left}%` }
                            : { left: `${left + width}%` }
                        }
                      >
                        {label}
                      </span>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        </div>
      </div>
    </div>
  );
}

const LABEL_WIDTH = 200;

// A step's second line fits its box; the agent is the box it sits in.
function graphSubtitle(kind: string, detail: string): string {
  const text = kind + " · " + detail;
  return text.length > 34 ? text.slice(0, 33) + "…" : text;
}

function GraphView({
  graph,
  selected,
  onSelect,
}: {
  graph: ReturnType<typeof buildGraph>;
  selected: string;
  onSelect: (id: string) => void;
}) {
  const W = 190;
  const H = 48;
  const GX = 64;
  const GY = 18;
  // Each agent is a box (a lane) with its steps inside; a collapsed box
  // keeps its header and hides its steps and their links.
  const [closed, setClosed] = useState<Set<number>>(new Set());
  const HEAD = 26;
  const PAD = 10;
  const tops: number[] = [];
  let y = 8;
  for (let i = 0; i < graph.lanes.length; i++) {
    tops.push(y);
    y +=
      HEAD +
      (closed.has(i) ? 0 : graph.lanes[i].rows * (H + GY) - GY + 2 * PAD) +
      12;
  }
  const at = (n: { column: number; row: number; lane: number }) => ({
    x: 24 + n.column * (W + GX),
    y: tops[n.lane] + HEAD + PAD + n.row * (H + GY),
  });
  const shown = graph.nodes.filter((n) => !closed.has(n.lane));
  const byID = new Map(shown.map((n) => [n.id, n]));
  const width =
    48 + (Math.max(0, ...graph.nodes.map((n) => n.column)) + 1) * (W + GX) - GX;
  const height = y;
  if (!graph.nodes.length)
    return <p className="drawer-intro">No step to draw in this trace.</p>;
  return (
    <div className="trace-graph" aria-label="Agent graph">
      <p className="trace-graph-wide-only" role="note">
        The graph needs a wider screen. Open this trace on a larger screen, or
        use the tree.
      </p>
      <div className="trace-graph-body">
        {!graph.meaningful && (
          <p className="drawer-intro" role="note">
            This trace is a single request: there is no agent step, tool call or
            application span to connect.
          </p>
        )}
        <ul className="trace-graph-legend">
          <li>
            <span className="trace-graph-line" /> Observed: the gateway recorded
            the link (a parent span or a span link)
          </li>
          <li>
            <span className="trace-graph-line is-asserted" /> Asserted: the
            client declared it (agent, turn or parent session)
          </li>
          {graph.agents.map((a) => (
            <li key={a.id}>
              <span className="trace-chip">Agent {a.id}</span> {a.steps} steps
              (asserted)
            </li>
          ))}
        </ul>
        <div className="trace-graph-scroll">
          <svg
            width={width}
            height={height}
            viewBox={`0 0 ${width} ${height}`}
            role="img"
            aria-label={`Graph of ${graph.nodes.length} steps and ${graph.edges.length} links`}
          >
            <defs>
              <marker
                id="trace-arrow"
                viewBox="0 0 10 10"
                refX="9"
                refY="5"
                markerWidth="7"
                markerHeight="7"
                orient="auto-start-reverse"
              >
                <path d="M 0 0 L 10 5 L 0 10 z" className="trace-graph-head" />
              </marker>
            </defs>
            {graph.lanes.map((lane, i) => (
              <g
                key={lane.agent || "none"}
                className="trace-graph-lane"
                data-agent={lane.agent}
                transform={`translate(8 ${tops[i]})`}
              >
                <rect
                  width={width - 16}
                  height={
                    HEAD +
                    (closed.has(i) ? 0 : lane.rows * (H + GY) - GY + 2 * PAD)
                  }
                  rx={10}
                />
                <text
                  x={12}
                  y={17}
                  className="trace-graph-lane-title"
                  role="button"
                  tabIndex={0}
                  aria-expanded={!closed.has(i)}
                  aria-label={
                    (closed.has(i) ? "Expand " : "Collapse ") +
                    (lane.agent
                      ? "agent " + lane.agent
                      : "steps without an agent")
                  }
                  onClick={() =>
                    setClosed((c) => {
                      const next = new Set(c);
                      if (next.has(i)) next.delete(i);
                      else next.add(i);
                      return next;
                    })
                  }
                  onKeyDown={(e) => {
                    if (e.key === "Enter" || e.key === " ")
                      setClosed((c) => {
                        const next = new Set(c);
                        if (next.has(i)) next.delete(i);
                        else next.add(i);
                        return next;
                      });
                  }}
                >
                  {closed.has(i) ? "▸ " : "▾ "}
                  {lane.agent
                    ? "Agent " + lane.agent + " (asserted)"
                    : "No agent declared"}
                  {" · "}
                  {lane.steps} step{lane.steps === 1 ? "" : "s"}
                </text>
              </g>
            ))}
            {graph.edges.map((e) => {
              const a = byID.get(e.from);
              const b = byID.get(e.to);
              if (!a || !b) return null;
              const p = at(a);
              const q = at(b);
              const forward = b.column > a.column;
              const x1 = forward ? p.x + W : p.x + W / 2;
              const y1 = forward ? p.y + H / 2 : p.y + H;
              const x2 = forward ? q.x : q.x + W / 2;
              const y2 = forward ? q.y + H / 2 : q.y;
              const d = forward
                ? `M ${x1} ${y1} C ${x1 + GX / 2} ${y1}, ${x2 - GX / 2} ${y2}, ${x2} ${y2}`
                : `M ${x1} ${y1} C ${x1 + 30} ${y1 + 24}, ${x2 + 30} ${y2 - 24}, ${x2} ${y2}`;
              return (
                <path
                  key={`${e.from}-${e.to}`}
                  d={d}
                  className={`trace-graph-edge is-${e.basis}`}
                  markerEnd="url(#trace-arrow)"
                  data-basis={e.basis}
                >
                  <title>
                    {e.basis === "observed" ? "Observed" : "Asserted"}:{" "}
                    {e.relation}
                  </title>
                </path>
              );
            })}
            {shown.map((n) => {
              const p = at(n);
              return (
                <g
                  key={n.id}
                  className={`trace-graph-node is-${n.kind}${n.id === selected ? " is-selected" : ""}${n.error ? " is-error" : ""}`}
                  transform={`translate(${p.x} ${p.y})`}
                  tabIndex={0}
                  role="button"
                  aria-label={`${kindLabels[n.kind] ?? n.kind} ${n.label}`}
                  data-span-id={n.id}
                  onClick={() => onSelect(n.id)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter" || e.key === " ") onSelect(n.id);
                  }}
                >
                  <rect width={W} height={H} rx={8} />
                  <text x={10} y={19} className="trace-graph-title">
                    {n.label.length > 26 ? n.label.slice(0, 25) + "…" : n.label}
                  </text>
                  <text x={10} y={37} className="trace-graph-sub">
                    {graphSubtitle(kindLabels[n.kind] ?? n.kind, n.detail)}
                  </text>
                </g>
              );
            })}
          </svg>
        </div>
      </div>
    </div>
  );
}

function SpanPanel({
  config,
  csrf,
  trace,
  span,
  start,
  tab,
  setTab,
  agent,
  rootSpanID,
  onSelectSpan,
  onClosePanel,
  onOpenRequest,
  onOpenTrace,
  onOpenEvaluators,
  onOpenPage,
  onFilter,
  onChanged,
}: {
  config: Config | null;
  csrf: string;
  trace: Detail;
  span: TraceSpan;
  start: number;
  tab: DetailTab;
  setTab: (t: DetailTab) => void;
  // The agent the client declared for the span's request (asserted).
  agent: string;
  rootSpanID: string;
  onSelectSpan: (id: string) => void;
  onClosePanel: () => void;
  onOpenRequest?: (requestID: string) => void;
  onOpenTrace?: (traceID: string, spanID?: string) => void;
  onOpenEvaluators?: () => void;
  onOpenPage?: (page: "durability" | "audit" | "alert_inbox") => void;
  onFilter?: (query: string) => void;
  onChanged: () => void;
}) {
  const results = useMemo(() => spanResults(trace, span), [trace, span]);
  const evaluations = results.filter((r) => !isFeedback(r) && !isHuman(r));
  const feedback = results.filter(isFeedback);
  const human = results.filter(isHuman);
  const rootSpan = trace.spans.find((s) => s.span_id === rootSpanID);
  const rootResults = rootSpan ? spanResults(trace, rootSpan).length : 0;
  const explorerOn = featureAvailable(config, "trace_explorer");
  const evalsOn =
    featureAvailable(config, "evals") && can(config, "evals:read");

  const [spanBulk, setSpanBulk] = useState<"" | "queue" | "dataset">("");
  const [spanBulkNotice, setSpanBulkNotice] = useState("");

  // The Logs tab: read for the selected span, a moment after the
  // selection settles, so arrowing through spans does not fire a read each.
  const [logScope, setLogScope] = useState<"span" | "trace">("span");
  const [records, setRecords] = useState<RecordsView | null>(null);
  const [recordsError, setRecordsError] = useState("");
  useEffect(() => {
    if (!explorerOn) return;
    const controller = new AbortController();
    const timer = setTimeout(() => {
      api<RecordsView>(
        `/traces/${trace.trace_id}/records?span_id=${span.span_id}&scope=${logScope}`,
        { signal: controller.signal },
      )
        .then((r) => {
          setRecords(r);
          setRecordsError("");
        })
        .catch((e: Error) => {
          if (!controller.signal.aborted) setRecordsError(e.message);
        });
    }, 200);
    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  }, [trace.trace_id, span.span_id, logScope, explorerOn]);

  // Comments on the span's request, with the human results: annotations.
  const [comments, setComments] = useState<Comment[]>([]);
  const [commentTick, setCommentTick] = useState(0);
  const commentable = evalsOn && !!trace.team_id && !!span.request_id;
  useEffect(() => {
    setComments([]);
    if (!commentable) return;
    const controller = new AbortController();
    api<{ data: Comment[] }>(
      `/evals/comments?team_id=${encodeURIComponent(trace.team_id!)}&target_type=request&target_id=${encodeURIComponent(span.request_id!)}`,
      { signal: controller.signal },
    )
      .then((r) => setComments(r.data ?? []))
      .catch(() => undefined);
    return () => controller.abort();
  }, [commentable, trace.team_id, span.request_id, commentTick]);

  // How each evaluator did over the past week, for the context line.
  const [figures, setFigures] = useState<Figure[]>([]);
  useEffect(() => {
    if (!explorerOn || !evaluations.length) return;
    const controller = new AbortController();
    const from = new Date(Date.now() - 7 * 86400_000).toISOString();
    api<{ evaluators?: Figure[] }>(
      `/traces/facets?field=evaluation&from=${encodeURIComponent(from)}`,
      { signal: controller.signal },
    )
      .then((r) => setFigures(r.evaluators ?? []))
      .catch(() => undefined);
    return () => controller.abort();
    // Read once per span with results.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [explorerOn, span.span_id, evaluations.length]);

  const tabs: { id: DetailTab; label: string }[] = [
    { id: "span", label: "Span" },
    { id: "evaluations", label: `Evaluations (${evaluations.length})` },
    { id: "feedback", label: `Feedback (${feedback.length})` },
    {
      id: "logs",
      label: `Logs (${records ? (records.counts.span ?? records.counts.trace) : "…"})`,
    },
    {
      id: "annotations",
      label: `Annotations (${human.length + comments.length})`,
    },
  ];
  const otherAttributes = Object.entries(span.attributes ?? {}).filter(
    ([k]) =>
      k !== "capture_state" &&
      k !== "issues" &&
      k !== "structure" &&
      k !== "capture_id" &&
      k !== "config_fingerprint" &&
      k !== "config_version" &&
      k !== "policy_revisions" &&
      !k.startsWith("gateway.evaluation."),
  );
  const fingerprint =
    typeof span.attributes?.config_fingerprint === "string"
      ? (span.attributes.config_fingerprint as string)
      : "";
  const events = (span.events ?? []).filter(
    (ev) => ev.name !== "gen_ai.evaluation.result",
  );
  const failure = events.find(
    (ev) => ev.name === "attempt_failed" || ev.name === "refused",
  );
  return (
    <section className="trace-panel span-panel" aria-label="Span details">
      <header className="span-panel-head">
        <h3>
          <span className={`trace-kind trace-kind-${span.kind}`}>
            <span
              className={`trace-legend-swatch trace-kind-fill-${span.kind}`}
              aria-hidden="true"
            />
            {spanKindLabel(span)}
          </span>{" "}
          {span.name}
        </h3>
        <button
          type="button"
          className="icon-button span-panel-close"
          aria-label="Close span details"
          onClick={onClosePanel}
        >
          <X size={18} />
        </button>
      </header>
      {span.kind === "request" &&
        typeof span.attributes?.prompt_id === "string" && (
          <PromptChip
            id={span.attributes.prompt_id as string}
            team={trace.team_id ?? ""}
            revision={Number(span.attributes.prompt_revision) || 0}
            source={String(span.attributes.prompt_source ?? "")}
            linked={
              !!config?.features.prompt_registry && can(config, "prompts:read")
            }
            playground={
              span.request_id &&
              Number(span.attributes.prompt_revision) > 0 &&
              config &&
              variantsAvailable(config) &&
              can(config, "playground:use") &&
              !!config.features.prompt_tracking
                ? playgroundLink(
                    span.attributes.prompt_id as string,
                    Number(span.attributes.prompt_revision),
                    span.request_id,
                  )
                : ""
            }
          />
        )}
      {span.kind === "request" &&
        span.request_id &&
        trace.team_id &&
        evalsOn &&
        can(config, "evals:manage") && (
          <div className="span-actions">
            <button
              type="button"
              className="link-button"
              onClick={() => setSpanBulk("dataset")}
            >
              Add this request to a dataset
            </button>
            <button
              type="button"
              className="link-button"
              onClick={() => setSpanBulk("queue")}
            >
              Add to a review queue
            </button>
            {spanBulkNotice && <span role="status">{spanBulkNotice}</span>}
            {spanBulk && (
              <BulkDialog
                kind={spanBulk}
                csrf={csrf}
                reviewV2={!!config?.features.review_multi_annotator}
                rows={[
                  {
                    team_id: trace.team_id,
                    request_id: span.request_id,
                    trace_id: span.trace_id,
                    span_id: span.span_id,
                  },
                ]}
                onClose={(message) => {
                  setSpanBulk("");
                  if (message) setSpanBulkNotice(message);
                }}
              />
            )}
          </div>
        )}
      <div className="span-meta">
        <span className={span.status === "error" ? "trace-bad" : undefined}>
          {span.status}
          {span.http_status ? ` · HTTP ${span.http_status}` : ""}
          {span.error_code ? ` · ${span.error_code}` : ""}
        </span>
        <span>{formatMicros(span.duration_us)}</span>
        {span.model && <span>{span.model}</span>}
        {span.provider && (
          <span>
            {span.provider}
            {span.provider_model ? ` · ${span.provider_model}` : ""}
          </span>
        )}
        {(span.input_tokens !== undefined ||
          span.output_tokens !== undefined) && (
          <span>
            {span.input_tokens ?? "?"} in / {span.output_tokens ?? "?"} out
          </span>
        )}
        {trace.valuation_shown &&
          span.cost_state &&
          span.cost_state !== "none" && (
            <span>
              {span.cost_usd !== undefined
                ? `${formatUSD(span.cost_usd)}${span.cost_state === "partial" ? " (partial)" : ""}`
                : "cost unknown"}
            </span>
          )}
      </div>
      <div
        className="span-tabs"
        role="tablist"
        aria-label="Span tabs"
        onKeyDown={tabKeys}
      >
        {tabs.map((t) => (
          <button
            key={t.id}
            type="button"
            role="tab"
            aria-selected={tab === t.id}
            onClick={() => setTab(t.id)}
          >
            {t.label}
          </button>
        ))}
      </div>
      {tab === "span" && (
        <div role="tabpanel" aria-label="Span">
          {span.status === "error" && (
            <div className="span-error-block" role="alert">
              <strong>
                {span.error_code || "Error"}
                {span.http_status ? ` · HTTP ${span.http_status}` : ""}
              </strong>
              {failure && (
                <details>
                  <summary>
                    {eventLabels[failure.name] ?? failure.name}: cause
                  </summary>
                  <dl className="span-attributes">
                    {Object.entries(failure.attributes ?? {}).map(([k, v]) => (
                      <div key={k}>
                        <dt>{k}</dt>
                        <dd>{attributeValue(v)}</dd>
                      </div>
                    ))}
                  </dl>
                </details>
              )}
            </div>
          )}
          <dl className="journey-facts trace-facts">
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
                {formatMicros(Math.max(0, microsOf(span.started_at) - start))})
              </dd>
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
                      title="Open the request log entry and its journey"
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
                {originLabels[span.origin] ?? span.origin}
                {span.trace_source === "caller" ? " · caller's trace" : ""}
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
            {agent && (
              <div>
                <dt>Agent</dt>
                <dd title="Declared by the client in its agent header; the gateway did not observe it">
                  {agent} (asserted)
                </dd>
              </div>
            )}
            {span.key_id && (
              <div>
                <dt>Key</dt>
                <dd>{span.key_id}</dd>
              </div>
            )}
            {span.principal && (
              <div>
                <dt>Principal</dt>
                <dd>{span.principal}</dd>
              </div>
            )}
            {span.cache_read_tokens ? (
              <div>
                <dt>Cached tokens</dt>
                <dd>{span.cache_read_tokens}</dd>
              </div>
            ) : null}
            {span.reasoning_tokens ? (
              <div>
                <dt>Reasoning tokens</dt>
                <dd>{span.reasoning_tokens}</dd>
              </div>
            ) : null}
            {span.kind === "provider_attempt" &&
              trace.valuation_shown &&
              span.cost_state &&
              span.cost_state !== "none" && (
                <div>
                  <dt>Charge line</dt>
                  <dd>
                    {span.cost_usd !== undefined
                      ? `${formatUSD(span.cost_usd)} · cost ${span.cost_state}`
                      : "No known price for this send"}
                  </dd>
                </div>
              )}
            {structureRows(span.attributes?.structure).map(([label, value]) => (
              <div key={`structure-${label}`}>
                <dt>{label}</dt>
                <dd>{value}</dd>
              </div>
            ))}
          </dl>
          {fingerprint && (
            <ConfigurationAtTheTime
              traceID={trace.trace_id}
              spanID={span.span_id}
              fingerprint={fingerprint}
            />
          )}
          {spanIssues(span).length > 0 && (
            <SpanIssuesSection span={span} issues={spanIssues(span)} />
          )}
          {otherAttributes.length > 0 && (
            <>
              <h4>Attributes</h4>
              <dl className="span-attributes" aria-label="Attributes">
                {otherAttributes.map(([k, v]) => (
                  <div key={k}>
                    <dt>{k}</dt>
                    <dd>{attributeValue(v)}</dd>
                  </div>
                ))}
              </dl>
            </>
          )}
          {!!span.links?.filter((l) => l.relation !== "caller").length && (
            <section className="trace-links" aria-label="Span links">
              <h4>Links</h4>
              <ul>
                {span
                  .links!.filter((l) => l.relation !== "caller")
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
                          onClick={() => onOpenTrace(l.trace_id, l.span_id)}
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
          {events.length > 0 && (
            <section className="trace-events" aria-label="Span events">
              <h4>Events</h4>
              <ol>
                {events.map((ev, i) => (
                  <li key={i}>
                    <strong>{eventLabels[ev.name] ?? ev.name}</strong>{" "}
                    <time dateTime={ev.time} title={utcTitle(ev.time)}>
                      {localTime(ev.time)}
                    </time>
                    {Object.entries(ev.attributes ?? {}).map(([k, v]) => (
                      <span key={k} className="trace-event-attr">
                        {k.replace(/_/g, " ")}: {attributeValue(v)}
                      </span>
                    ))}
                  </li>
                ))}
              </ol>
            </section>
          )}
          {span.kind === "request" && span.request_id && (
            <>
              <h4>Input and output</h4>
              {typeof span.attributes?.capture_state === "string" &&
              span.attributes.capture_state === "not_captured" ? (
                <p className="span-content-note" role="note">
                  No content was captured for this request.
                </p>
              ) : (
                <SpanContent
                  config={config}
                  csrf={csrf}
                  requestID={span.request_id}
                />
              )}
            </>
          )}
          {span.kind !== "request" && (
            <p className="drawer-intro">
              Content belongs to the request span; spans hold identifiers,
              timing and cost.
            </p>
          )}
        </div>
      )}
      {tab === "evaluations" && (
        <div role="tabpanel" aria-label="Evaluations">
          {!evaluations.length && (
            <p className="drawer-intro">
              No evaluator judged this span.
              {trace.judge_of ? " This is a judge run's own trace." : ""}
              {rootResults > 0 && span.span_id !== rootSpanID && (
                <>
                  {" "}
                  The trace has {rootResults} result
                  {rootResults === 1 ? "" : "s"} on its root span.{" "}
                  <button
                    type="button"
                    className="link-button"
                    onClick={() => onSelectSpan(rootSpanID)}
                  >
                    Open the root span
                  </button>
                </>
              )}
            </p>
          )}
          {evaluations.map((r) => {
            const f = figures.find((x) => x.name === r.name);
            const counted = f ? f.pass + f.fail : 0;
            return (
              f &&
              counted > 0 && (
                <div key={`ctx-${r.id}`} className="span-eval-context">
                  <span>
                    <strong>{r.name}</strong>:{" "}
                    {Math.round((f.pass / counted) * 100)}% of {counted} results
                    passed in the past 7 days
                  </span>
                  <span className="span-eval-bar" aria-hidden="true">
                    <span style={{ width: `${(f.pass / counted) * 100}%` }} />
                  </span>
                  {onFilter && (
                    <button
                      type="button"
                      className="link-button"
                      onClick={() => onFilter(`evaluation.${r.name}:*`)}
                    >
                      View evaluated traces
                    </button>
                  )}
                </div>
              )
            );
          })}
          <PendingEvaluations pending={spanPending(trace, span)} />
          <EvaluationList results={evaluations} onOpenTrace={onOpenTrace} />
          {onOpenEvaluators && (
            <button
              type="button"
              className="link-button"
              onClick={onOpenEvaluators}
            >
              Open evaluators
            </button>
          )}
        </div>
      )}
      {tab === "feedback" && (
        <div role="tabpanel" aria-label="Feedback">
          {!feedback.length && (
            <p className="drawer-intro">
              No end-user feedback on this span. Applications send it with POST
              /v1/scores and source feedback.
            </p>
          )}
          <EvaluationList
            results={feedback}
            title="Feedback"
            onOpenTrace={onOpenTrace}
          />
        </div>
      )}
      {tab === "logs" && (
        <div role="tabpanel" aria-label="Logs">
          {!explorerOn ? (
            <p className="drawer-intro">
              The gateway's records of a span are part of the trace explorer.
            </p>
          ) : (
            <>
              <div className="span-logs-bar">
                <div
                  className="span-toggle"
                  role="group"
                  aria-label="Records of"
                >
                  <button
                    type="button"
                    aria-pressed={logScope === "span"}
                    onClick={() => setLogScope("span")}
                  >
                    Span{records ? ` (${records.counts.span ?? 0})` : ""}
                  </button>
                  <button
                    type="button"
                    aria-pressed={logScope === "trace"}
                    onClick={() => setLogScope("trace")}
                  >
                    Trace{records ? ` (${records.counts.trace})` : ""}
                  </button>
                </div>
                {records?.log_link && (
                  <a
                    className="trace-link"
                    href={records.log_link}
                    target="_blank"
                    rel="noopener noreferrer"
                  >
                    <ExternalLink size={13} /> Open in logs
                  </a>
                )}
              </div>
              {recordsError && (
                <p className="journey-error" role="alert">
                  {recordsError}
                </p>
              )}
              {records && !records.records.length && (
                <p className="drawer-intro">
                  The gateway holds no record of its own for this{" "}
                  {logScope === "span" ? "span" : "trace"}.
                </p>
              )}
              <ol className="span-records" aria-label="Gateway records">
                {(records?.records ?? []).map((rec, i) => (
                  <li
                    key={i}
                    className={rec.status === "error" ? "is-error" : undefined}
                    data-kind={rec.kind}
                  >
                    <span className="span-record-kind">
                      {recordKindLabels[rec.kind] ?? rec.kind}
                    </span>
                    <time dateTime={rec.time} title={utcTitle(rec.time)}>
                      {localTime(rec.time)}
                    </time>
                    <span className="span-record-title">{rec.title}</span>
                    <span className="span-record-detail">
                      {rec.detail}
                      {rec.amount_usd !== undefined && rec.amount_usd !== null
                        ? ` · ${formatUSD(rec.amount_usd)}`
                        : ""}
                    </span>
                    {rec.link === "request" && rec.link_id && onOpenRequest && (
                      <button
                        type="button"
                        className="link-button"
                        onClick={() => onOpenRequest(rec.link_id!)}
                      >
                        Open request
                      </button>
                    )}
                    {rec.link === "receipts" && onOpenPage && (
                      <button
                        type="button"
                        className="link-button"
                        onClick={() => onOpenPage("durability")}
                      >
                        Delivery receipts
                      </button>
                    )}
                    {rec.link === "audit" && onOpenPage && (
                      <button
                        type="button"
                        className="link-button"
                        onClick={() => onOpenPage("audit")}
                      >
                        Admin audit
                      </button>
                    )}
                    {rec.link === "alerts" && onOpenPage && (
                      <button
                        type="button"
                        className="link-button"
                        onClick={() => onOpenPage("alert_inbox")}
                      >
                        Alerts
                      </button>
                    )}
                    {rec.link === "content" && (
                      <button
                        type="button"
                        className="link-button"
                        onClick={() => setTab("span")}
                      >
                        Span content
                      </button>
                    )}
                    {rec.link === "evaluations" && (
                      <button
                        type="button"
                        className="link-button"
                        onClick={() => setTab("evaluations")}
                      >
                        Evaluations
                      </button>
                    )}
                  </li>
                ))}
              </ol>
              {records?.truncated && (
                <p className="drawer-intro" role="note">
                  More records exist than one view lists (200 of each kind).
                </p>
              )}
            </>
          )}
        </div>
      )}
      {tab === "annotations" && (
        <div role="tabpanel" aria-label="Annotations">
          <EvaluationList
            results={human}
            title="Human results"
            onOpenTrace={onOpenTrace}
          />
          {!human.length && !comments.length && (
            <p className="drawer-intro">
              No human result or comment on this span yet.
            </p>
          )}
          {comments.length > 0 && (
            <ul className="span-comments" aria-label="Comments">
              {comments.map((c) => (
                <li key={c.id}>
                  <strong>{c.author}</strong>{" "}
                  <time dateTime={c.created_at} title={utcTitle(c.created_at)}>
                    {localTime(c.created_at)}
                  </time>
                  <p>{c.content}</p>
                </li>
              ))}
            </ul>
          )}
          {evalsOn && can(config, "evals:manage") && trace.team_id ? (
            <AnnotateForm
              csrf={csrf}
              team={trace.team_id}
              traceID={trace.trace_id}
              span={span}
              onSaved={() => {
                onChanged();
                setCommentTick((n) => n + 1);
              }}
            />
          ) : (
            <p className="drawer-intro">
              {trace.team_id
                ? "Adding a result or a comment needs evals:manage."
                : "This trace crosses teams: annotate it from each team's request."}
            </p>
          )}
        </div>
      )}
    </section>
  );
}

// agentOf is the agent the client declared for a span: its own request's,
// else the nearest request above it.
const policyStates: Record<string, string> = {
  unchanged: "unchanged",
  changed: "changed since",
  removed: "removed since",
  added: "added since",
};

// ConfigurationAtTheTime shows the configuration a request span ran with
// against the one in force now: the fingerprints, the policies the request
// read and, for a reader of the configuration, the sections that differ.
function ConfigurationAtTheTime({
  traceID,
  spanID,
  fingerprint,
}: {
  traceID: string;
  spanID: string;
  fingerprint: string;
}) {
  const [view, setView] = useState<ConfigurationView | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    const controller = new AbortController();
    setView(null);
    setError("");
    api<ConfigurationView>(
      `/traces/${traceID}/configuration?span_id=${spanID}`,
      { signal: controller.signal },
    )
      .then(setView)
      .catch((e: Error) => {
        if (!controller.signal.aborted) setError(e.message);
      });
    return () => controller.abort();
  }, [traceID, spanID]);
  const lists: [string, string[] | undefined][] = [
    ["Changed", view?.changed],
    ["Added", view?.added],
    ["Removed", view?.removed],
  ];
  return (
    <section
      className="trace-configuration"
      aria-label="Configuration at the time"
    >
      <h4>Configuration at the time</h4>
      <dl className="span-attributes">
        <div>
          <dt>Fingerprint</dt>
          <dd>
            <code>{fingerprint}</code>
            {view?.version !== undefined && view.version !== null
              ? ` · version ${view.version}`
              : ""}
          </dd>
        </div>
        {view && (
          <div>
            <dt>Now</dt>
            <dd>
              {view.same ? (
                "The same configuration is in force."
              ) : (
                <>
                  <strong>Changed since.</strong> Now{" "}
                  <code>{view.current.fingerprint}</code> · version{" "}
                  {view.current.version}
                </>
              )}
            </dd>
          </div>
        )}
        {(view?.policies ?? []).map((p) => (
          <div key={p.section}>
            <dt>{p.section}</dt>
            <dd
              className={
                p.state === "unchanged" ? undefined : "trace-configuration-diff"
              }
            >
              {policyStates[p.state] ?? p.state}
            </dd>
          </div>
        ))}
        {!!view?.translation_lossy?.length && (
          <div>
            <dt>Translation left out</dt>
            <dd>{view.translation_lossy.join(", ")}</dd>
          </div>
        )}
      </dl>
      {view && !view.same && view.changes_shown && (
        <details open>
          <summary>
            Sections that differ (
            {(view.changed?.length ?? 0) +
              (view.added?.length ?? 0) +
              (view.removed?.length ?? 0)}
            )
          </summary>
          {lists.map(
            ([label, names]) =>
              !!names?.length && (
                <p key={label} className="trace-configuration-list">
                  <strong>{label}:</strong>{" "}
                  {names.map((n) => (
                    <code key={n}>{n}</code>
                  ))}
                </p>
              ),
          )}
        </details>
      )}
      {view && !view.same && !view.changes_shown && (
        <p className="drawer-intro" role="note">
          {view.known === false
            ? "The gateway kept no section list for this fingerprint, so the sections that differ cannot be named."
            : "The sections that differ are shown to a reader of the gateway's configuration."}
        </p>
      )}
      {error && (
        <p className="drawer-intro" role="note">
          Configuration comparison unavailable: {error}
        </p>
      )}
    </section>
  );
}

function agentOf(nodes: TreeNode<TraceSpan>[], spanID: string): string {
  const byID = new Map(nodes.map((n) => [n.span.span_id, n]));
  let cur = byID.get(spanID);
  while (cur) {
    const a = cur.span.attributes?.agent;
    if (typeof a === "string" && a) return a;
    cur = cur.parent ? byID.get(cur.parent) : undefined;
  }
  return "";
}

function microsOf(iso: string) {
  const ms = Date.parse(iso);
  const frac = /\.(\d+)/.exec(iso)?.[1] ?? "";
  return (
    ms * 1000 + (frac.length > 3 ? Number(frac.slice(3, 6).padEnd(3, "0")) : 0)
  );
}

// AnnotateForm writes a human result on the selected span (POST
// /evaluations) or a comment on its request.
function AnnotateForm({
  csrf,
  team,
  traceID,
  span,
  onSaved,
}: {
  csrf: string;
  team: string;
  traceID: string;
  span: TraceSpan;
  onSaved: () => void;
}) {
  const [name, setName] = useState("");
  const [type, setType] = useState("boolean");
  const [value, setValue] = useState("pass");
  const [comment, setComment] = useState("");
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  const run = async (work: () => Promise<unknown>, done: string) => {
    setBusy(true);
    setMessage("");
    try {
      await work();
      setMessage(done);
      onSaved();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  const saveResult = () =>
    run(async () => {
      const body: Record<string, unknown> = {
        team_id: team,
        name: name.trim(),
        trace_id: traceID,
        span_id: span.span_id,
        metric_type: type,
        ...(comment.trim() ? { comment: comment.trim() } : {}),
      };
      if (type === "boolean") {
        body.value = value === "pass" ? 1 : 0;
        body.assessment = value === "pass" ? "pass" : "fail";
      } else if (type === "score") body.value = Number(value);
      else body.string_value = value;
      await api(
        "/evaluations",
        { method: "POST", body: JSON.stringify(body) },
        csrf,
      );
      setName("");
      setComment("");
    }, "Result saved");
  return (
    <div className="span-annotate">
      <h4>Add a human result</h4>
      <div className="span-annotate-grid">
        <label>
          Name
          <input
            value={name}
            placeholder="correctness"
            onChange={(e) => setName(e.target.value)}
          />
        </label>
        <label>
          Type
          <select
            value={type}
            onChange={(e) => {
              setType(e.target.value);
              setValue(e.target.value === "boolean" ? "pass" : "");
            }}
          >
            <option value="boolean">Pass / fail</option>
            <option value="score">Score</option>
            <option value="categorical">Label</option>
            <option value="text">Text</option>
          </select>
        </label>
        <label>
          Value
          {type === "boolean" ? (
            <select value={value} onChange={(e) => setValue(e.target.value)}>
              <option value="pass">Pass</option>
              <option value="fail">Fail</option>
            </select>
          ) : (
            <input
              value={value}
              inputMode={type === "score" ? "decimal" : undefined}
              onChange={(e) => setValue(e.target.value)}
            />
          )}
        </label>
        <label className="span-annotate-wide">
          Rationale (optional)
          <input value={comment} onChange={(e) => setComment(e.target.value)} />
        </label>
      </div>
      <button
        type="button"
        className="identity-button primary"
        disabled={
          busy ||
          !name.trim() ||
          (type !== "boolean" && !value.trim()) ||
          (type === "score" && Number.isNaN(Number(value)))
        }
        onClick={saveResult}
      >
        Save result
      </button>
      {span.request_id && (
        <>
          <h4>Add a comment</h4>
          <textarea
            value={note}
            rows={2}
            aria-label="Comment"
            placeholder="A note for the team; @name notifies a console user"
            onChange={(e) => setNote(e.target.value)}
          />
          <button
            type="button"
            className="identity-button"
            disabled={busy || !note.trim()}
            onClick={() =>
              run(async () => {
                await api(
                  "/evals/comments",
                  {
                    method: "POST",
                    body: JSON.stringify({
                      team_id: team,
                      target_type: "request",
                      target_id: span.request_id,
                      content: note.trim(),
                    }),
                  },
                  csrf,
                );
                setNote("");
              }, "Comment saved")
            }
          >
            Save comment
          </button>
        </>
      )}
      {message && (
        <p className="span-content-note" role="status">
          {message}
        </p>
      )}
    </div>
  );
}

// The prompt revision a request recorded: a chip that opens the
// prompt page at that revision for a reader of prompts; how the gateway
// knows it says whether it was observed or only declared.
function PromptChip({
  id,
  team,
  revision,
  source,
  linked,
  playground = "",
}: {
  id: string;
  // A prompt is its team's: the link names the trace's team.
  team: string;
  revision: number;
  source: string;
  linked: boolean;
  // Reopens the request in the Playground's prompt variants,
  // with its template and the variables it sent.
  playground?: string;
}) {
  const label = `Prompt ${id}${revision ? ` r${revision}` : ""}`;
  const how =
    source === "declared"
      ? "declared by the client"
      : source === "rendered"
        ? "rendered by the gateway"
        : source === "system"
          ? "required system prompt"
          : "";
  return (
    <div className="span-actions prompt-chip" aria-label="Linked prompt">
      {linked ? (
        <a className="chip" href={promptPageHash(id, revision, team)}>
          {label}
        </a>
      ) : (
        <span className="chip">{label}</span>
      )}
      {how && <small>{how}</small>}
      {playground && (
        <a className="link-button" href={playground}>
          Open in Playground
        </a>
      )}
    </div>
  );
}

// SpanIssuesSection lists an application span's instrumentation issues:
// the attribute, what it costs and the fix, with a copyable prompt for a
// coding agent.
function SpanIssuesSection({
  span,
  issues,
}: {
  span: Parameters<typeof issueFixPrompt>[0];
  issues: SpanIssue[];
}) {
  const [copied, setCopied] = useState(false);
  return (
    <section className="span-issues" aria-label="Instrumentation issues">
      <h4>OTel instrumentation issues ({issues.length})</h4>
      <ul>
        {issues.map((i) => (
          <li key={i.code}>
            <code>{i.code}</code>
            {i.attribute && (
              <>
                {" "}
                on <code>{i.attribute}</code>
              </>
            )}
            <p>{i.effect}</p>
            <p className="span-issue-fix">Fix: {i.fix}</p>
            {i.detail && <p className="span-issue-detail">{i.detail}</p>}
          </li>
        ))}
      </ul>
      <button
        type="button"
        className="secondary"
        onClick={() => {
          void navigator.clipboard
            ?.writeText(issueFixPrompt(span, issues))
            .then(
              () => setCopied(true),
              () => setCopied(false),
            );
        }}
      >
        {copied ? "Copied" : "Copy fix prompt"}
      </button>
    </section>
  );
}
