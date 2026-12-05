// Evaluation monitors: types of the /monitors API and the pure
// helpers of the Monitors screen. Nothing here touches the page.

export type MonitorType =
  | "evaluation_pass_rate"
  | "evaluation_count"
  | "evaluation_judge_cost"
  | "span_query"
  | "trace_latency"
  | "evaluator_health";

export type MonitorState = {
  state: "ok" | "warn" | "alert";
  no_data: boolean;
  value?: number;
  count: number;
  step_at?: string;
  state_since?: string;
  evaluated_at?: string;
  error_class?: string;
  read_store?: string;
  notified_at?: string;
  notifications: number;
  next_due_at?: string;
  muted_until?: string;
  muted_by?: string;
};

export type MonitorApplied = {
  comparison: string;
  threshold: number;
  warning_threshold?: number;
  window: string;
  window_seconds: number;
  every: string;
  every_seconds: number;
  min_count: number;
  no_data: string;
  renotify?: string;
  severity: string;
  assessment?: string;
  value?: string;
  // What a span_query monitor counts: spans or traces.
  counts?: "spans" | "traces";
};

export type Monitor = {
  id: string;
  name: string;
  description?: string;
  team_id: string;
  type: MonitorType;
  evaluation?: string;
  evaluator_id?: string;
  assessment?: string;
  value?: string;
  query?: string;
  counts?: "spans" | "traces";
  comparison?: string;
  threshold: number;
  warning_threshold?: number;
  window?: string;
  every?: string;
  min_count?: number;
  no_data?: string;
  renotify?: string;
  severity?: string;
  channels?: string[];
  disabled?: boolean;
  source?: "yaml" | "console";
  version?: number;
  evaluation_name?: string;
  applied: MonitorApplied;
  state: MonitorState;
  link?: string;
  traces_query?: string;
  can_manage: boolean;
  can_mute: boolean;
};

export type MonitorList = {
  monitors: Monitor[];
  summary: { ok: number; warn: number; alert: number; paused: number };
  types: MonitorType[];
  can_manage: boolean;
  manage_all: boolean;
  manage_teams: string[];
  limits: {
    max_per_team: number;
    backtest_days: number;
    window_min: string;
    window_max: string;
    every_min: string;
    every_max: string;
    max_channels: number;
    query_bytes: number;
  };
  features: {
    span_query: boolean;
    // The average-latency monitor (trace_latency_monitors).
    trace_latency?: boolean;
    alert_channels: boolean;
    alert_rules: boolean;
  };
  console_url?: string;
};

export type MonitorChannel = {
  id: string;
  name: string;
  kind: string;
  alert: boolean;
  recovered: boolean;
};

export type MonitorTransition = {
  id: string;
  kind: "alert" | "warn" | "recovered" | "renotify" | "test";
  from: string;
  to: string;
  at: string;
  value?: number | null;
  count: number;
  window_from: string;
  window_to: string;
  channels: string[];
  deliveries?: {
    channel_id: string;
    status: "pending" | "delivered" | "failed";
    attempts: number;
    last_http_status?: number;
    last_error_class?: string;
  }[];
  muted: boolean;
  link?: string;
  severity?: string;
};

// transitionDeliveryText says where a transition went and how each
// delivery ended.
export function transitionDeliveryText(t: MonitorTransition): string {
  if (t.deliveries?.length)
    return t.deliveries
      .map(
        (d) =>
          `${d.channel_id}: ${d.status}${d.status === "failed" && d.last_error_class ? ` (${d.last_error_class.replace(/_/g, " ")})` : ""}${d.attempts > 1 ? `, ${d.attempts} attempts` : ""}`,
      )
      .join("; ");
  if (t.muted && !t.channels.length) return "muted";
  return t.channels.length ? t.channels.join(", ") : "no channel";
}

export type MonitorBacktest = {
  from: string;
  to: string;
  every_seconds: number;
  alerts: number;
  warnings: number;
  recoveries: number;
  no_data_steps: number;
  steps: number;
  read_store?: string;
  transitions: {
    at: string;
    from: string;
    to: string;
    value?: number | null;
    count: number;
  }[];
  points: {
    at: string;
    value?: number | null;
    count: number;
    state: string;
    no_data: boolean;
  }[];
  points_seconds: number;
  note?: string;
};

export const monitorTypeLabels: Record<MonitorType, string> = {
  evaluation_pass_rate: "Pass rate",
  evaluation_count: "Result count",
  evaluation_judge_cost: "Judge spend",
  span_query: "Span query",
  trace_latency: "Trace latency",
  evaluator_health: "Evaluator health",
};

export const monitorTypeHelp: Record<MonitorType, string> = {
  evaluation_pass_rate:
    "The share of pass among the results with a pass or fail assessment.",
  evaluation_count:
    "How many results have an assessment, or one label of a categorical evaluation.",
  evaluation_judge_cost:
    "What the judge runs of the evaluation cost, from the ledger, in US dollars.",
  span_query: "How many spans match a query of the trace explorer.",
  trace_latency:
    "The average duration of the traces that match a query (every trace without one), in milliseconds.",
  evaluator_health:
    "Whether the evaluator is degraded (judge errors) or blocked (paused).",
};

export const comparisonSymbols: Record<string, string> = {
  lt: "<",
  lte: "≤",
  gt: ">",
  gte: "≥",
};

export const comparisonWords: Record<string, string> = {
  lt: "is below",
  lte: "is at or below",
  gt: "is above",
  gte: "is at or above",
};

export const windowChoices = [
  "5m",
  "15m",
  "30m",
  "1h",
  "3h",
  "6h",
  "12h",
  "24h",
];
export const everyChoices = ["1m", "5m", "15m", "30m", "1h"];
export const renotifyChoices: [string, string][] = [
  ["", "Once"],
  ["30m", "Every 30 minutes"],
  ["1h", "Every hour"],
  ["6h", "Every 6 hours"],
  ["24h", "Every day"],
];
export const muteChoices: [string, string][] = [
  ["1h", "1 hour"],
  ["8h", "8 hours"],
  ["24h", "1 day"],
  ["168h", "7 days"],
];

const durationUnits: Record<string, number> = { s: 1, m: 60, h: 3600 };

// durationSeconds reads a duration as the gateway writes one (5m, 1h,
// 1h30m, 90m, 3600s); 0 for anything else.
export function durationSeconds(v: string): number {
  const text = v.trim();
  if (!/^(\d+[hms])+$/.test(text)) return 0;
  let total = 0;
  for (const m of text.matchAll(/(\d+)([hms])/g))
    total += Number(m[1]) * durationUnits[m[2]];
  return total;
}

export type MonitorDraft = {
  id: string;
  version: number;
  name: string;
  description: string;
  team_id: string;
  type: MonitorType;
  evaluation: string;
  evaluator_id: string;
  assessment: string;
  value: string;
  query: string;
  // counts is a span_query monitor's choice: "" lets the query decide
  // (traces when it names a trace aggregate), spans or traces.
  counts: "" | "spans" | "traces";
  comparison: string;
  // threshold and warning are what the reader types: a percentage for a
  // pass rate, a number otherwise.
  threshold: string;
  warning: string;
  window: string;
  every: string;
  min_count: string;
  no_data: string;
  renotify: string;
  severity: string;
  channels: string[];
  disabled: boolean;
};

export type MonitorSeed = Partial<
  Pick<
    MonitorDraft,
    "type" | "team_id" | "evaluation" | "evaluator_id" | "name" | "query"
  >
>;

const typeDefaults: Record<
  MonitorType,
  Pick<
    MonitorDraft,
    "comparison" | "threshold" | "window" | "every" | "min_count"
  >
> = {
  evaluation_pass_rate: {
    comparison: "lt",
    threshold: "80",
    window: "1h",
    every: "5m",
    min_count: "20",
  },
  evaluation_count: {
    comparison: "gt",
    threshold: "10",
    window: "1h",
    every: "5m",
    min_count: "",
  },
  evaluation_judge_cost: {
    comparison: "gt",
    threshold: "5",
    window: "24h",
    every: "1h",
    min_count: "",
  },
  span_query: {
    comparison: "gt",
    threshold: "50",
    window: "15m",
    every: "5m",
    min_count: "",
  },
  trace_latency: {
    comparison: "gt",
    threshold: "2000",
    window: "15m",
    every: "5m",
    min_count: "5",
  },
  evaluator_health: {
    comparison: "gte",
    threshold: "",
    window: "",
    every: "5m",
    min_count: "",
  },
};

// newMonitorDraft is an empty form of a type, optionally started from an
// evaluator (its team and name filled in) or from a query.
export function newMonitorDraft(
  type: MonitorType,
  seed: MonitorSeed = {},
): MonitorDraft {
  const d = typeDefaults[type];
  const subject = seed.evaluation || "";
  const names: Record<MonitorType, string> = {
    evaluation_pass_rate: subject ? `${subject} pass rate` : "",
    evaluation_count: subject ? `${subject} failures` : "",
    evaluation_judge_cost: subject ? `${subject} judge spend` : "",
    span_query: "",
    trace_latency: "",
    evaluator_health: subject ? `${subject} health` : "",
  };
  return {
    id: "",
    version: 0,
    name: seed.name ?? names[type],
    description: "",
    team_id: seed.team_id ?? "",
    type,
    evaluation: subject,
    evaluator_id: seed.evaluator_id ?? "",
    assessment: type === "evaluation_count" ? "fail" : "",
    value: type === "evaluator_health" ? "degraded" : "",
    query: seed.query ?? "",
    counts: "",
    ...d,
    warning: "",
    no_data: "keep",
    renotify: "",
    severity: "warning",
    channels: [],
    disabled: false,
  };
}

// withMonitorType switches a draft's type, keeping what both types share
// and resetting what the new one reads differently.
export function withMonitorType(
  d: MonitorDraft,
  type: MonitorType,
): MonitorDraft {
  const fresh = newMonitorDraft(type, {
    team_id: d.team_id,
    evaluation: traceMonitorType(type) ? "" : d.evaluation,
    evaluator_id: traceMonitorType(type) ? "" : d.evaluator_id,
  });
  return {
    ...fresh,
    id: d.id,
    version: d.version,
    name: d.name || fresh.name,
    description: d.description,
    renotify: d.renotify,
    severity: d.severity,
    channels: d.channels,
    disabled: d.disabled,
  };
}

// traceMonitorType is a type that reads traces and spans, not evaluation
// results: it names no evaluation.
export function traceMonitorType(type: MonitorType): boolean {
  return type === "span_query" || type === "trace_latency";
}

function trimNumber(v: number): string {
  return String(Math.round(v * 1e6) / 1e6);
}

// draftOfMonitor opens a stored monitor in the form.
export function draftOfMonitor(m: Monitor): MonitorDraft {
  const rate = m.type === "evaluation_pass_rate";
  const shown = (v: number | undefined) =>
    v === undefined ? "" : trimNumber(rate ? v * 100 : v);
  return {
    id: m.id,
    version: m.version ?? 0,
    name: m.name,
    description: m.description ?? "",
    team_id: m.team_id,
    type: m.type,
    evaluation: m.evaluation ?? "",
    evaluator_id: m.evaluator_id ?? "",
    assessment: m.assessment ?? (m.type === "evaluation_count" ? "fail" : ""),
    value: m.value ?? (m.type === "evaluator_health" ? "degraded" : ""),
    query: m.query ?? "",
    counts: m.counts ?? "",
    comparison: m.comparison ?? m.applied.comparison,
    threshold: m.type === "evaluator_health" ? "" : shown(m.threshold),
    warning: shown(m.warning_threshold),
    window: m.type === "evaluator_health" ? "" : (m.window ?? m.applied.window),
    every: m.every ?? m.applied.every,
    min_count: m.min_count ? String(m.min_count) : "",
    no_data: m.no_data ?? "keep",
    renotify: m.renotify ?? "",
    severity: m.severity ?? "warning",
    channels: m.channels ?? [],
    disabled: !!m.disabled,
  };
}

// monitorPayload is the body of a create, an update or a backtest.
export function monitorPayload(d: MonitorDraft): Record<string, unknown> {
  const rate = d.type === "evaluation_pass_rate";
  const number = (v: string) => (rate ? Number(v) / 100 : Number(v));
  const out: Record<string, unknown> = {
    name: d.name.trim(),
    team_id: d.team_id,
    type: d.type,
  };
  if (d.id) out.id = d.id;
  if (d.version) out.version = d.version;
  if (d.description.trim()) out.description = d.description.trim();
  if (!traceMonitorType(d.type)) {
    if (d.evaluator_id) out.evaluator_id = d.evaluator_id;
    if (d.evaluation && d.type !== "evaluator_health")
      out.evaluation = d.evaluation;
  }
  if (d.type === "evaluation_count") {
    out.assessment = d.assessment || "fail";
    if (d.value.trim()) out.value = d.value.trim();
  }
  if (d.type === "evaluator_health") out.value = d.value || "degraded";
  if (d.query.trim() && d.type !== "evaluator_health")
    out.query = d.query.trim();
  if (d.type === "span_query" && d.counts) out.counts = d.counts;
  if (d.type !== "evaluator_health") {
    out.comparison = d.comparison;
    out.threshold = number(d.threshold);
    if (d.warning.trim()) out.warning_threshold = number(d.warning);
    out.window = d.window;
    out.no_data = d.no_data;
  }
  out.every = d.every;
  if ((rate || d.type === "trace_latency") && d.min_count.trim())
    out.min_count = Number(d.min_count);
  if (d.renotify) out.renotify = d.renotify;
  out.severity = d.severity;
  out.channels = d.channels;
  if (d.disabled) out.disabled = true;
  return out;
}

// monitorProblem is what stops a draft from being sent, or "" when it can
// be; the server validates again.
export function monitorProblem(d: MonitorDraft): string {
  if (!d.name.trim()) return "Give the monitor a name.";
  if (!d.team_id) return "Choose the team the monitor belongs to.";
  if (d.type === "span_query") {
    if (!d.query.trim())
      return "Write the query that selects the spans to count.";
  } else if (d.type === "trace_latency") {
    // The query is optional: every trace of the team without one.
  } else if (d.type === "evaluator_health") {
    if (!d.evaluator_id) return "Choose the evaluator to watch.";
  } else if (!d.evaluation && !d.evaluator_id) {
    return "Choose the evaluation to watch.";
  }
  if (d.type !== "evaluator_health") {
    const t = Number(d.threshold);
    if (d.threshold.trim() === "" || !Number.isFinite(t) || t < 0)
      return "The threshold is a number, zero or more.";
    if (d.type === "evaluation_pass_rate" && t > 100)
      return "A pass rate threshold is a percentage from 0 to 100.";
    if (d.warning.trim()) {
      const w = Number(d.warning);
      if (!Number.isFinite(w) || w < 0)
        return "The warning threshold is a number, zero or more.";
      const below = d.comparison === "lt" || d.comparison === "lte";
      if (below ? w <= t : w >= t)
        return below
          ? "The warning threshold is crossed first: set it above the alert threshold."
          : "The warning threshold is crossed first: set it below the alert threshold.";
    }
    const w = durationSeconds(d.window);
    const e = durationSeconds(d.every);
    if (!w || !e) return "Choose the window and how often to check.";
    if (w < e || w % e !== 0)
      return "The window must be a whole number of checks: choose a window that every divides.";
  }
  if (d.min_count.trim()) {
    const n = Number(d.min_count);
    if (!Number.isInteger(n) || n < 0)
      return "The minimum count is a whole number.";
  }
  return "";
}

// monitorValueText prints a monitor's value in the unit of its type.
export function monitorValueText(
  type: MonitorType,
  v: number | null | undefined,
): string {
  if (v === null || v === undefined) return "no data";
  switch (type) {
    case "evaluation_pass_rate":
      return `${trimNumber(Math.round(v * 1000) / 10)}%`;
    case "evaluation_judge_cost":
      return `$${trimNumber(v)}`;
    case "evaluator_health":
      return ["healthy", "degraded", "blocked"][Math.min(2, Math.max(0, v))];
    case "trace_latency":
      return `${trimNumber(v)} ms`;
    default:
      return trimNumber(v);
  }
}

function subjectText(m: {
  type: MonitorType;
  evaluation?: string;
  evaluation_name?: string;
  assessment?: string;
  value?: string;
  query?: string;
  counts?: "" | "spans" | "traces";
}): string {
  const name = m.evaluation_name || m.evaluation || "the evaluation";
  switch (m.type) {
    case "evaluation_pass_rate":
      return `the pass rate of ${name}`;
    case "evaluation_count":
      if (m.value) return `the count of "${m.value}" results of ${name}`;
      return m.assessment === "any"
        ? `the count of results of ${name}`
        : `the count of ${m.assessment || "fail"} results of ${name}`;
    case "evaluation_judge_cost":
      return `the judge spend of ${name}`;
    case "evaluator_health":
      return `the health of ${name}`;
    case "trace_latency":
      return m.query
        ? `the average latency of traces matching ${m.query}`
        : "the average trace latency";
    default:
      return `the count of ${spanMonitorCounts({ counts: m.counts ?? "", query: m.query ?? "" })} matching ${m.query || "the query"}`;
  }
}

// monitorSentence says what a stored monitor does, in one sentence.
export function monitorSentence(m: Monitor): string {
  if (m.type === "evaluator_health")
    return `Alerts when ${m.evaluation_name || m.evaluation || "the evaluator"} is ${m.applied.value === "blocked" ? "blocked" : "degraded or blocked"}, checked every ${m.applied.every}.`;
  const a = m.applied;
  let s = `Alerts when ${subjectText({ ...m, counts: m.applied.counts ?? m.counts })} ${comparisonWords[a.comparison] ?? a.comparison} ${monitorValueText(m.type, a.threshold)} over ${a.window}, checked every ${a.every}`;
  if (m.type === "evaluation_pass_rate" && a.min_count > 1)
    s += `, with at least ${a.min_count} results`;
  if (a.warning_threshold !== undefined)
    s += `; warns at ${monitorValueText(m.type, a.warning_threshold)}`;
  return s + ".";
}

// draftSentence is the same sentence for the form being filled in.
export function draftSentence(d: MonitorDraft, evaluatorName = ""): string {
  const rate = d.type === "evaluation_pass_rate";
  const unit = (v: string) =>
    v.trim() === ""
      ? "…"
      : rate
        ? `${v.trim()}%`
        : d.type === "evaluation_judge_cost"
          ? `$${v.trim()}`
          : v.trim();
  if (d.type === "evaluator_health")
    return `Alert when ${evaluatorName || "the evaluator"} is ${d.value === "blocked" ? "blocked" : "degraded or blocked"}, checked every ${d.every}.`;
  let s = `Alert when ${subjectText({ ...d, evaluation_name: evaluatorName || d.evaluation })} ${comparisonWords[d.comparison] ?? d.comparison} ${unit(d.threshold)} over ${d.window}, checked every ${d.every}`;
  if (rate && Number(d.min_count) > 1)
    s += `, with at least ${d.min_count} results`;
  if (d.warning.trim()) s += `; warn at ${unit(d.warning)}`;
  return s + ".";
}

const plainName = /^[A-Za-z0-9_-]+$/;

// evaluationQueryOf writes the sentence builder's choice as a span query
// (evaluation.<name>.assessment:fail), the form a span_query monitor
// takes; "" when the name cannot be written in the query language.
export function evaluationQueryOf(
  evaluation: string,
  assessment: string,
  value: string,
): string {
  if (!plainName.test(evaluation) || evaluation === "any") return "";
  if (value && plainName.test(value))
    return `evaluation.${evaluation}.value:${value}`;
  if (assessment === "any" || !assessment) return `evaluation.${evaluation}:*`;
  return `evaluation.${evaluation}.assessment:${assessment}`;
}

// evaluationOfQuery reads the builder's choice back from such a query;
// null when the query is anything else.
export function evaluationOfQuery(
  query: string,
): { evaluation: string; assessment: string; value: string } | null {
  const q = query.trim();
  let m = /^evaluation\.([A-Za-z0-9_-]+)\.assessment:(pass|fail|none)$/.exec(q);
  if (m) return { evaluation: m[1], assessment: m[2], value: "" };
  m = /^evaluation\.([A-Za-z0-9_-]+)\.value:([A-Za-z0-9_-]+)$/.exec(q);
  if (m) return { evaluation: m[1], assessment: "any", value: m[2] };
  m = /^evaluation\.([A-Za-z0-9_-]+):\*$/.exec(q);
  if (m) return { evaluation: m[1], assessment: "any", value: "" };
  return null;
}

export const monitorStateLabels: Record<string, string> = {
  ok: "OK",
  warn: "Warning",
  alert: "Alert",
  paused: "Paused",
};

// monitorStateOf is the state a list shows: paused before anything else.
export function monitorStateOf(m: Monitor): "ok" | "warn" | "alert" | "paused" {
  return m.disabled ? "paused" : m.state.state;
}

// monitorStatusText is the line under a monitor's state.
export function monitorStatusText(m: Monitor): string {
  if (m.disabled) return "Paused: not checked.";
  const s = m.state;
  if (s.error_class) {
    const why: Record<string, string> = {
      plan: "the team's plan does not include monitors",
      query_disabled: "the query language is off",
      span_store_off: "the span store is off",
      query_truncated: "the query matches too many traces",
      evaluator_missing: "the evaluator no longer exists",
      analytics_store_unavailable: "the analytics store is unavailable",
      timeout: "the read ran past its time limit",
      invalid_query: "the query is no longer valid",
    };
    return `Last check failed: ${why[s.error_class] ?? "the read failed"}. The state is kept.`;
  }
  if (!s.evaluated_at) return "Not checked yet.";
  const value = monitorValueText(m.type, s.value);
  if (s.no_data)
    return `Not enough results in the last window (${s.count} counted): ${m.applied.no_data === "keep" ? "the state is kept" : m.applied.no_data === "alert" ? "read as an alert" : "read as OK"}.`;
  return m.type === "evaluator_health"
    ? `The evaluator is ${value}.`
    : `${value} over the last ${m.applied.window} (${s.count} counted).`;
}

// monitorCounts folds monitors by state, for the strips that summarize
// them.
export function monitorCounts(list: Monitor[]) {
  const out = { ok: 0, warn: 0, alert: 0, paused: 0 };
  for (const m of list) out[monitorStateOf(m)]++;
  return out;
}

// worstState is the state a group of monitors shows as one.
export function worstState(
  list: Monitor[],
): "ok" | "warn" | "alert" | "paused" {
  const c = monitorCounts(list);
  if (c.alert) return "alert";
  if (c.warn) return "warn";
  if (c.ok) return "ok";
  return "paused";
}

// monitorsOfEvaluator are the monitors that watch an evaluator: by its ID,
// or by its name within its team.
export function monitorsOfEvaluator(
  list: Monitor[],
  ev: { id: string; team_id: string; name: string },
): Monitor[] {
  return list.filter(
    (m) =>
      m.team_id === ev.team_id &&
      (m.evaluator_id === ev.id ||
        (!m.evaluator_id && !!m.evaluation && m.evaluation === ev.name)),
  );
}

// consolePath turns a monitor's link into the address of this console: a
// link under another origin (evaluation.monitors.console_url) keeps only
// its hash.
export function consoleHash(link: string | undefined): string {
  if (!link) return "";
  const i = link.indexOf("#/");
  return i >= 0 ? link.slice(i) : "";
}

// traceAggregate matches a trace aggregate field of the traces scope.
const traceAggregate =
  /(^|[\s(])-?trace\.(spans|llm_calls|tool_calls|errors|tokens)\b/;

// spanMonitorCounts is what a span_query monitor will count: the explicit
// choice, else traces when the query names a trace aggregate (as the
// gateway decides), else spans.
export function spanMonitorCounts(
  d: Pick<MonitorDraft, "counts" | "query">,
): "spans" | "traces" {
  if (d.counts) return d.counts;
  return traceAggregate.test(d.query) ? "traces" : "spans";
}
