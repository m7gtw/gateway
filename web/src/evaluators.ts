// Evaluators (flag evaluators): the pure side of the
// console's evaluator screens. An evaluator has a type (LLM judge, decision
// model or rule), a scope (span, trace or session), a filter in the query
// language, a sampling rate and versions; the server validates and decides
// everything, these helpers only build what is sent and name what is read.

export type EvaluatorScope = "span" | "trace" | "session";
export type EvaluatorType = "llm_judge" | "decision" | "rule" | "code";
export type EvaluatorStatus = "draft" | "active" | "paused" | "disabled";
export type RunsOn = "live" | "experiments" | "both";
export type OutputType = "boolean" | "numeric" | "categorical";
export type PassOp = "gte" | "gt" | "lte" | "lt" | "eq";

export type EvaluatorOutput = {
  data_type: OutputType;
  min?: number;
  max?: number;
  categories?: string[];
  pass?: { op?: PassOp; value?: number; labels?: string[] };
  // A decision model's question and what each category covers.
  question?: string;
  options?: Record<string, string>;
};
export type EvaluatorRule = {
  type: string;
  value?: string;
  pattern?: string;
  path?: string;
  min?: number;
  max?: number;
  case_insensitive?: boolean;
};
export type EvaluatorMessage = {
  role: "system" | "user" | "assistant";
  content: string;
};
type VariableMap = Record<string, { from: string; path?: string }>;

// An evaluator as GET /evals/evaluators and /evals/evaluators/{id} answer
// it with the flag on.
export type EvaluatorRecord = {
  id: string;
  team_id: string;
  name: string;
  description?: string;
  judge_model?: string;
  prompt?: string;
  output: EvaluatorOutput;
  variables?: VariableMap;
  rule?: EvaluatorRule;
  // A JavaScript code evaluator's source (code_evaluators).
  code?: string;
  messages?: EvaluatorMessage[];
  multimodal?: boolean;
  include_reasoning?: boolean;
  version: number;
  created_at?: string;
  type?: EvaluatorType;
  scope?: EvaluatorScope;
  filter?: string;
  sample_rate?: number;
  runs_on?: RunsOn;
  tracing?: boolean;
  temperature?: number;
  max_tokens?: number;
  max_daily_cost_usd?: string;
  trace_idle_seconds?: number;
  session_idle_seconds?: number;
  status?: EvaluatorStatus;
  paused_reason?: string;
  published_version?: number;
  managed_by?: string;
  updated_at?: string;
  updated_by?: string;
  draft_ahead?: boolean;
  effective_idle_seconds?: number;
};

export type EvaluatorFigures = {
  results_7d: number;
  pass_rate?: number;
  daily: number[];
};

export const typeLabels: Record<string, string> = {
  llm_judge: "LLM judge",
  decision: "Decision model",
  rule: "Rule",
  code: "Code",
};
export const typeHelp: Record<EvaluatorType, string> = {
  llm_judge: "A chat model reads the target and answers with a score.",
  decision:
    "A decision model answers the question directly, without a written prompt reply.",
  rule: "A deterministic check of the answer; it calls no model and costs nothing.",
  code: "Your JavaScript function evaluate(data) runs in the sandbox on the span, trace or session; no model call.",
};
export const scopeLabels: Record<EvaluatorScope, string> = {
  span: "Span",
  trace: "Trace",
  session: "Session",
};
export const scopeHelp: Record<EvaluatorScope, string> = {
  span: "Judges one span, such as one model request, as soon as it ends.",
  trace: "Judges a whole trace once no new span arrives for the idle window.",
  session:
    "Judges a whole conversation once the session is idle for the idle window.",
};
export const statusLabels: Record<EvaluatorStatus, string> = {
  draft: "Draft",
  active: "Active",
  paused: "Paused",
  disabled: "Disabled",
};
export const runsOnLabels: Record<RunsOn, string> = {
  live: "Live traffic",
  experiments: "Experiments",
  both: "Live traffic and experiments",
};

// evaluatorType is the type of an evaluator row: the server's, else what
// its definition says (a rule has a rule).
export function evaluatorType(ev: {
  type?: string;
  rule?: unknown;
  code?: string;
}): EvaluatorType {
  if (ev.type === "decision") return "decision";
  // A code evaluator has code; a rule has a rule.
  if (ev.code) return "code";
  if (ev.type === "rule" || ev.type === "code" || ev.rule) return "rule";
  return "llm_judge";
}

// noModel: rules and code call no model, cost nothing and need no filter.
export const noModel = (kind: EvaluatorType) =>
  kind === "rule" || kind === "code";

// defaultFilter is the filter a new evaluator starts with. A judge that
// calls a model never starts on everything: a span judge reads the final
// requests of applications whose content was captured for evaluation, a
// trace or session judge the application traffic.
export function defaultFilter(
  scope: EvaluatorScope,
  type: EvaluatorType = "llm_judge",
): string {
  if (scope !== "span") return "origin:app";
  return type === "rule" || type === "code"
    ? "span.kind:request origin:app"
    : "span.kind:request origin:app capture:evaluation";
}

// queryScopeOf is the query language scope of an evaluator's filter:
// spans for a span evaluator, traces for the others.
export function queryScopeOf(scope: EvaluatorScope): "spans" | "traces" {
  return scope === "span" ? "spans" : "traces";
}

// tracesHref is the Traces screen's address for a query and a scope, over
// the last 7 days (the window of the preview's counts).
export function tracesHref(queryScope: string, query: string): string {
  const p = new URLSearchParams();
  if (queryScope === "spans") p.set("scope", "spans");
  if (query) p.set("q", query);
  p.set("range", "7d");
  return `#/traces?${p}`;
}

// --- pending runs ---

// pendingLabel says how long a pending run may still take: a trace or
// session evaluator waits for the target to go idle, so due_at is the
// latest start, not a promise.
export function pendingLabel(dueAt: string, now: number = Date.now()): string {
  const due = Date.parse(dueAt);
  if (!Number.isFinite(due) || due <= now) return "Pending · due now";
  return `Pending · up to ${Math.max(1, Math.ceil((due - now) / 60_000))} min`;
}

// --- versions: the diff of two specs ---

export type DiffLine = { op: "equal" | "delete" | "insert"; text: string };
export type DiffCell = { n: number; text: string; op: DiffLine["op"] } | null;
export type DiffRow = { left: DiffCell; right: DiffCell };

// diffRows lays the server's line diff side by side: an equal line on
// both sides, and a run of deletions paired with the insertions that
// follow it, so a changed line faces its replacement.
export function diffRows(diff: DiffLine[]): DiffRow[] {
  const rows: DiffRow[] = [];
  let a = 0;
  let b = 0;
  for (let i = 0; i < diff.length; ) {
    const line = diff[i];
    if (line.op === "equal") {
      rows.push({
        left: { n: ++a, text: line.text, op: "equal" },
        right: { n: ++b, text: line.text, op: "equal" },
      });
      i++;
      continue;
    }
    const removed: string[] = [];
    const added: string[] = [];
    for (; i < diff.length && diff[i].op !== "equal"; i++)
      (diff[i].op === "delete" ? removed : added).push(diff[i].text);
    for (let k = 0; k < Math.max(removed.length, added.length); k++)
      rows.push({
        left:
          k < removed.length
            ? { n: ++a, text: removed[k], op: "delete" }
            : null,
        right:
          k < added.length ? { n: ++b, text: added[k], op: "insert" } : null,
      });
  }
  return rows;
}

// diffSummary counts what changed between two specs.
export function diffSummary(diff: DiffLine[]): {
  added: number;
  removed: number;
} {
  let added = 0;
  let removed = 0;
  for (const d of diff) {
    if (d.op === "insert") added++;
    else if (d.op === "delete") removed++;
  }
  return { added, removed };
}

// --- cost ---

export type CostEstimate = {
  basis: "measured" | "estimated" | "none" | "unknown" | string;
  per_run_usd?: string;
  weekly_usd?: string;
  input_tokens_per_run?: number;
  output_tokens_per_run?: number;
  // The judge route's price, when the estimate was made from it.
  input_per_million_usd?: number;
  output_per_million_usd?: number;
  measured_runs?: number;
};

const perMillion = (n: number) =>
  `US$${n >= 0.01 ? n.toFixed(2) : Number(n.toPrecision(2))}`;

// routePriceText says what the judge route costs, from the preview's
// estimate: its price per million tokens, or that it has none, in which
// case a daily cost ceiling has nothing to count. Empty when the estimate
// does not carry the price (measured costs, rules, no cost visibility).
export function routePriceText(cost: CostEstimate | undefined): string {
  if (!cost) return "";
  if (cost.basis === "unknown")
    return "This route has no price: its cost is unknown and a daily cost ceiling cannot be enforced on it.";
  if (
    cost.input_per_million_usd === undefined &&
    cost.output_per_million_usd === undefined
  )
    return "";
  return `${perMillion(cost.input_per_million_usd ?? 0)} in · ${perMillion(cost.output_per_million_usd ?? 0)} out per million tokens`;
}

// --- results: the trend of each category ---

export type CategoryPoint = { bucket: string; label: string; count: number };

// categoryTrend turns the per-bucket label counts into stacked buckets:
// the most frequent labels each keep a series, the rest are summed as
// "Other", so the chart stays readable whatever the number of labels.
export function categoryTrend(
  series: CategoryPoint[],
  maxLabels = 5,
): {
  labels: string[];
  buckets: { at: string; value: number; parts: number[]; detail: string }[];
} {
  const totals = new Map<string, number>();
  for (const p of series)
    totals.set(p.label, (totals.get(p.label) ?? 0) + p.count);
  const ranked = [...totals.entries()]
    .sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
    .map(([label]) => label);
  const folded = ranked.length > maxLabels;
  const kept = folded ? ranked.slice(0, maxLabels - 1) : ranked;
  const labels = folded ? [...kept, "Other"] : kept;
  const byBucket = new Map<string, number[]>();
  for (const p of series) {
    let parts = byBucket.get(p.bucket);
    if (!parts) {
      parts = labels.map(() => 0);
      byBucket.set(p.bucket, parts);
    }
    const i = kept.indexOf(p.label);
    parts[i < 0 ? labels.length - 1 : i] += p.count;
  }
  const buckets = [...byBucket.entries()]
    .sort((a, b) => Date.parse(a[0]) - Date.parse(b[0]))
    .map(([at, parts]) => ({
      at,
      value: parts.reduce((sum, n) => sum + n, 0),
      parts,
      detail: labels
        .map((label, i) => `${parts[i]} ${label}`)
        .filter((_, i) => parts[i] > 0)
        .join(", "),
    }));
  return { labels, buckets };
}

// --- the manual test: what the variables resolved to ---

// variableWarnings reads the resolved variables of one target: the ones
// that resolved to nothing, and the groups that resolved to one same
// non-empty value (two names reading the same data is usually a mapping
// mistake).
export function variableWarnings(variables: Record<string, string>): {
  empty: string[];
  same: string[][];
} {
  const empty: string[] = [];
  const byValue = new Map<string, string[]>();
  for (const name of Object.keys(variables).sort()) {
    const value = variables[name] ?? "";
    if (value.trim() === "") empty.push(name);
    else byValue.set(value, [...(byValue.get(value) ?? []), name]);
  }
  return {
    empty,
    same: [...byValue.values()].filter((names) => names.length > 1),
  };
}

// costBasisLabel says where a cost figure comes from.
export function costBasisLabel(cost: CostEstimate | undefined): string {
  switch (cost?.basis) {
    case "measured":
      return cost.measured_runs
        ? `measured over ${cost.measured_runs} judge calls of the last 7 days`
        : "measured from this evaluator's judge calls";
    case "estimated":
      return "estimated from the judge route's price and the size of the matching traffic";
    case "none":
      return "a rule calls no model";
    case "unknown":
      return "unknown: the judge route has no price";
    default:
      return "";
  }
}

// usdText formats a decimal amount for reading; small amounts keep their
// significant digits instead of rounding to zero.
export function usdText(amount: string | undefined | null): string {
  if (amount === undefined || amount === null || amount === "") return "—";
  const n = Number(amount);
  if (!Number.isFinite(n)) return "—";
  if (n === 0) return "US$0";
  if (n >= 1) return `US$${n.toFixed(2)}`;
  return `US$${Number(n.toPrecision(3))}`;
}

// weeklyCostText is the expected weekly cost with its basis.
export function weeklyCostText(cost: CostEstimate | undefined): string {
  if (!cost) return "not shown to this session";
  if (cost.basis === "none") return "US$0 (a rule calls no model)";
  if (cost.basis === "unknown" || cost.weekly_usd === undefined)
    return "Unknown (the judge route has no price)";
  return `${usdText(cost.weekly_usd)} per week`;
}

export function percentText(rate: number | undefined | null): string {
  if (rate === undefined || rate === null || !Number.isFinite(rate)) return "—";
  return `${Number((rate * 100).toFixed(1))}%`;
}

// --- list figures ---

// sparklinePoints are the points of a small line over the daily counts,
// in a box of w by h with a 1 px margin; a flat series sits on the
// baseline.
export function sparklinePoints(daily: number[], w = 72, h = 20): string {
  if (!daily.length) return "";
  const max = Math.max(1, ...daily);
  const step = daily.length > 1 ? (w - 2) / (daily.length - 1) : 0;
  return daily
    .map((v, i) => {
      const x = 1 + i * step;
      const y = h - 1 - (Math.max(0, v) / max) * (h - 2);
      return `${Number(x.toFixed(1))},${Number(y.toFixed(1))}`;
    })
    .join(" ");
}

// --- the editor's draft and what it sends ---

export type EvaluatorDraft = {
  id: string;
  team_id: string;
  name: string;
  description: string;
  kind: EvaluatorType;
  judge_model: string;
  prompt: string;
  data_type: OutputType;
  min: string;
  max: string;
  categories: string;
  // Pass criteria: an operator and a value (numeric), true or false
  // (boolean, as eq 1 or eq 0) or the passing labels (categorical).
  pass_op: "" | PassOp;
  pass_value: string;
  pass_labels: string;
  variables: VariableMap;
  rule: EvaluatorRule;
  code: string;
  question: string;
  options: Record<string, string>;
  system: string;
  examples: { user: string; assistant: string }[];
  multimodal: boolean;
  include_reasoning: boolean;
  scope: EvaluatorScope;
  filter: string;
  sample_percent: string;
  runs_on: RunsOn;
  tracing: boolean;
  temperature: string;
  max_tokens: string;
  max_daily_cost_usd: string;
  idle_seconds: string;
};

export const defaultCode = `function evaluate(data) {
  // data is the span (data.span), the trace (data.spans) or the session
  // (data.traces) as plain JSON; data.output is the captured answer.
  const answer = String(data.output || "");
  return { value: answer.length > 0, reasoning: answer.length + " characters" };
}
`;

export const defaultPrompt =
  "Question: {{input}}\nAnswer: {{output}}\n\nIs the answer helpful and correct?";

export function blankDraft(judgeModel: string): EvaluatorDraft {
  return {
    id: "",
    team_id: "",
    name: "",
    description: "",
    kind: "llm_judge",
    judge_model: judgeModel,
    prompt: defaultPrompt,
    data_type: "boolean",
    min: "0",
    max: "1",
    categories: "",
    pass_op: "eq",
    pass_value: "1",
    pass_labels: "",
    variables: {},
    rule: { type: "contains" },
    code: defaultCode,
    question: "",
    options: {},
    system: "",
    examples: [],
    multimodal: false,
    include_reasoning: false,
    scope: "span",
    filter: defaultFilter("span"),
    sample_percent: "100",
    runs_on: "live",
    tracing: true,
    temperature: "",
    max_tokens: "",
    max_daily_cost_usd: "",
    idle_seconds: "",
  };
}

const splitList = (text: string) =>
  text
    .split(",")
    .map((c) => c.trim())
    .filter(Boolean);

// draftOf is the form of a saved evaluator.
export function draftOf(ev: EvaluatorRecord): EvaluatorDraft {
  const ms = ev.messages || [];
  const examples: { user: string; assistant: string }[] = [];
  for (let i = 0; i < ms.length; i++)
    if (ms[i].role === "user" && ms[i + 1]?.role === "assistant") {
      examples.push({ user: ms[i].content, assistant: ms[i + 1].content });
      i++;
    }
  const pass = ev.output.pass;
  const scope = ev.scope ?? "span";
  const idle =
    scope === "trace"
      ? ev.trace_idle_seconds
      : scope === "session"
        ? ev.session_idle_seconds
        : undefined;
  return {
    id: ev.id,
    team_id: ev.team_id,
    name: ev.name,
    description: ev.description ?? "",
    kind: evaluatorType(ev),
    judge_model: ev.judge_model ?? "",
    prompt: ev.prompt ?? "",
    data_type: ev.output.data_type,
    min: String(ev.output.min ?? 0),
    max: String(ev.output.max ?? 1),
    categories: (ev.output.categories || []).join(", "),
    pass_op: pass?.labels?.length ? "" : (pass?.op ?? ""),
    pass_value: pass?.value === undefined ? "" : String(pass.value),
    pass_labels: (pass?.labels || []).join(", "),
    variables: ev.variables || {},
    rule: ev.rule || { type: "contains" },
    code: ev.code ?? defaultCode,
    question: ev.output.question ?? "",
    options: ev.output.options ?? {},
    system: ms[0]?.role === "system" ? ms[0].content : "",
    examples,
    multimodal: !!ev.multimodal,
    include_reasoning: !!ev.include_reasoning,
    scope,
    filter: ev.filter ?? "",
    sample_percent: String(Number(((ev.sample_rate ?? 1) * 100).toFixed(4))),
    runs_on: ev.runs_on ?? "live",
    tracing: ev.tracing !== false,
    temperature: ev.temperature === undefined ? "" : String(ev.temperature),
    max_tokens: ev.max_tokens === undefined ? "" : String(ev.max_tokens),
    max_daily_cost_usd: ev.max_daily_cost_usd ?? "",
    idle_seconds: idle === undefined ? "" : String(idle),
  };
}

function outputOf(d: EvaluatorDraft): EvaluatorOutput {
  const out = typedOutputOf(d);
  // The question builder of a decision model.
  if (d.kind === "decision") {
    if (d.question.trim()) out.question = d.question.trim();
    if (out.data_type === "categorical") {
      const options: Record<string, string> = {};
      for (const c of out.categories || [])
        if (d.options[c]?.trim()) options[c] = d.options[c].trim();
      if (Object.keys(options).length) out.options = options;
    }
  }
  return out;
}

function typedOutputOf(d: EvaluatorDraft): EvaluatorOutput {
  if (d.data_type === "numeric") {
    const out: EvaluatorOutput = {
      data_type: "numeric",
      min: Number(d.min),
      max: Number(d.max),
    };
    if (d.pass_op && d.pass_value.trim() !== "")
      out.pass = { op: d.pass_op, value: Number(d.pass_value) };
    return out;
  }
  if (d.data_type === "categorical") {
    const out: EvaluatorOutput = {
      data_type: "categorical",
      categories: splitList(d.categories),
    };
    const labels = splitList(d.pass_labels);
    if (labels.length) out.pass = { labels };
    return out;
  }
  const out: EvaluatorOutput = { data_type: "boolean" };
  if (d.pass_op === "eq" && (d.pass_value === "1" || d.pass_value === "0"))
    out.pass = { op: "eq", value: Number(d.pass_value) };
  return out;
}

// customNames are the prompt's {{name}} variables that need a mapping:
// every plain name but input, output, expected and tools. A path ({{span.model}})
// is read by the server from the target and takes no mapping.
function customNames(prompt: string): string[] {
  const names = new Set<string>();
  for (const m of prompt.matchAll(
    /\{\{\s*([A-Za-z_][A-Za-z0-9_]{0,63})\s*\}\}/g,
  ))
    if (!["input", "output", "expected", "tools"].includes(m[1]))
      names.add(m[1]);
  return [...names].sort();
}

// evaluatorPayload is the definition the editor saves, previews and
// tests: only what the type takes, so a rule never carries a judge and a
// span evaluator never carries an idle window.
export function evaluatorPayload(d: EvaluatorDraft): Record<string, unknown> {
  const percent = Number(d.sample_percent);
  const body: Record<string, unknown> = {
    team_id: d.team_id,
    name: d.name.trim(),
    ...(d.description.trim() ? { description: d.description.trim() } : {}),
    output: outputOf(d),
    scope: d.kind === "rule" ? "span" : d.scope,
    filter: d.filter.trim(),
    sample_rate:
      Number.isFinite(percent) && percent > 0
        ? Math.min(1, Number((percent / 100).toFixed(6)))
        : 1,
    runs_on: d.runs_on,
    tracing: d.tracing,
  };
  if (d.kind === "rule") {
    body.rule = d.rule;
    return body;
  }
  if (d.kind === "code") {
    body.code = d.code;
    if (d.idle_seconds.trim() !== "") {
      if (d.scope === "trace") body.trace_idle_seconds = Number(d.idle_seconds);
      if (d.scope === "session")
        body.session_idle_seconds = Number(d.idle_seconds);
    }
    return body;
  }
  body.judge_model = d.judge_model;
  body.prompt = d.prompt;
  const names = customNames(d.prompt);
  if (names.length) {
    const variables: VariableMap = {};
    for (const name of names)
      variables[name] = d.variables[name] ?? {
        from: "metadata",
        path: "$." + name,
      };
    body.variables = variables;
  }
  const messages: EvaluatorMessage[] = [];
  if (d.system.trim()) messages.push({ role: "system", content: d.system });
  for (const ex of d.examples)
    if (ex.user.trim() && ex.assistant.trim())
      messages.push(
        { role: "user", content: ex.user },
        { role: "assistant", content: ex.assistant },
      );
  if (messages.length) body.messages = messages;
  if (d.multimodal) body.multimodal = true;
  if (d.include_reasoning) body.include_reasoning = true;
  if (d.kind === "llm_judge") {
    if (d.temperature.trim() !== "") body.temperature = Number(d.temperature);
    if (d.max_tokens.trim() !== "") body.max_tokens = Number(d.max_tokens);
  }
  if (d.max_daily_cost_usd.trim())
    body.max_daily_cost_usd = d.max_daily_cost_usd.trim();
  if (d.idle_seconds.trim() !== "") {
    if (d.scope === "trace") body.trace_idle_seconds = Number(d.idle_seconds);
    if (d.scope === "session")
      body.session_idle_seconds = Number(d.idle_seconds);
  }
  return body;
}

// draftProblem is the first thing that keeps a draft from being saved, as
// a sentence; empty when it may be sent. The server validates again.
export function draftProblem(d: EvaluatorDraft): string {
  if (!d.team_id) return "Choose a team.";
  if (!d.name.trim()) return "Give the evaluator a name.";
  const percent = Number(d.sample_percent);
  if (!(percent > 0 && percent <= 100))
    return "Sampling is a percentage above 0, up to 100.";
  if (d.kind === "code") {
    if (d.code.trim().length < 10 || !d.code.includes("evaluate"))
      return "Write function evaluate(data) in the code.";
    return "";
  }
  if (d.kind !== "rule" && !d.judge_model) return "Choose a judge route.";
  if (d.kind !== "rule" && d.prompt.trim().length < 10)
    return "Write the prompt (at least 10 characters).";
  if (d.kind !== "rule" && !d.filter.trim())
    return "Give the evaluator a filter: a judge that calls a model does not run on everything.";
  return "";
}

// --- path variables ---

export type PathVariable = { path: string; help: string };

const spanPaths: PathVariable[] = [
  { path: "span.name", help: "The span's name" },
  { path: "span.kind", help: "request, provider_attempt, tool, …" },
  { path: "span.model", help: "The model alias the span called" },
  { path: "span.provider", help: "The provider that answered" },
  { path: "span.status", help: "ok or error" },
  { path: "span.error_code", help: "The error code of a failed span" },
  { path: "span.duration_ms", help: "How long the span took" },
  { path: "span.input_tokens", help: "Input tokens of the span" },
  { path: "span.output_tokens", help: "Output tokens of the span" },
  { path: "span.cost_usd", help: "The span's cost, when known" },
  { path: "span.attributes.<name>", help: "One attribute of the span" },
  { path: "span.tags.<name>", help: "One request tag on the span" },
];
const tracePaths: PathVariable[] = [
  { path: "trace.id", help: "The trace ID" },
  { path: "trace.spans", help: "The spans of the trace, as an outline" },
  { path: "trace.errors", help: "How many spans failed" },
  { path: "trace.duration_ms", help: "First span start to last span end" },
  {
    path: "spans[kind:tool].attributes.tool",
    help: "A field of every span of a kind",
  },
  { path: "spans[*].name", help: "A field of every span" },
  { path: "spans[0].model", help: "A field of the span at an index" },
];
const sessionPaths: PathVariable[] = [
  { path: "session.id", help: "The session ID" },
  { path: "session.turns", help: "How many turns the session has" },
  {
    path: "session.transcript",
    help: "The conversation, turn by turn (reads captured content)",
  },
  {
    path: "session.traces[*].input",
    help: "The input of every turn (reads captured content)",
  },
  {
    path: "session.traces[*].output",
    help: "The answer of every turn (reads captured content)",
  },
  { path: "session.traces[*].request_id", help: "The request of every turn" },
];
const toolsPath: PathVariable = {
  path: "tools",
  help: "The tools the request offered the model, as sent",
};

const metadataPath: PathVariable = {
  path: "metadata.<tag>",
  help: "One request tag of the target",
};

// pathVariablesFor lists the paths a prompt may read for a scope, as the
// server accepts them: a span evaluator reads its span and its trace, a
// trace evaluator the trace and its spans, a session evaluator the
// session.
export function pathVariablesFor(scope: EvaluatorScope): PathVariable[] {
  if (scope === "session") return sessionPaths;
  if (scope === "trace")
    return [...tracePaths, ...spanPaths.slice(0, 4), toolsPath, metadataPath];
  return [...spanPaths, ...tracePaths.slice(0, 4), toolsPath, metadataPath];
}

// insertAt puts {{path}} into a text at a selection and answers the new
// text and where the caret goes.
export function insertAt(
  text: string,
  start: number,
  end: number,
  path: string,
): { text: string; caret: number } {
  const from = Math.max(0, Math.min(start, text.length));
  const to = Math.max(from, Math.min(end, text.length));
  const token = `{{${path}}}`;
  return {
    text: text.slice(0, from) + token + text.slice(to),
    caret: from + token.length,
  };
}

// --- backfill ---

export const backfillWindows: [number, string][] = [
  [24, "Last 24 hours"],
  [7 * 24, "Last 7 days"],
  [31 * 24, "Last 31 days"],
];

// backfillBody is the request of a backfill over the last hours.
export function backfillBody(
  hours: number,
  limit: number,
  dryRun: boolean,
  now: number = Date.now(),
): { since: string; until: string; limit: number; dry_run: boolean } {
  return {
    since: new Date(now - hours * 3_600_000).toISOString(),
    until: new Date(now).toISOString(),
    limit: Math.max(1, Math.min(1000, Math.round(limit) || 500)),
    dry_run: dryRun,
  };
}

// --- the manual test target ---

export type TestTarget = {
  scope?: string;
  trace_id?: string;
  span_id?: string;
  session_id?: string;
  request_id?: string;
  name?: string;
  model?: string;
  status?: string;
  started_at?: string;
  capture?: string;
  spans?: number;
};

// targetOf is the target a manual test names for a scope, or the reason
// the pasted IDs cannot be one.
export function targetOf(
  scope: EvaluatorScope,
  ids: { trace_id: string; span_id: string; session_id: string },
): { target?: Record<string, string>; error?: string } {
  const trace = ids.trace_id.trim().toLowerCase();
  const span = ids.span_id.trim().toLowerCase();
  const session = ids.session_id.trim();
  if (scope === "session")
    return session
      ? { target: { session_id: session } }
      : { error: "Paste a session ID." };
  if (!/^[0-9a-f]{32}$/.test(trace))
    return { error: "A trace ID is 32 hexadecimal characters." };
  if (scope === "trace") return { target: { trace_id: trace } };
  if (!/^[0-9a-f]{16}$/.test(span))
    return { error: "A span ID is 16 hexadecimal characters." };
  return { target: { trace_id: trace, span_id: span } };
}

export function targetLabel(t: TestTarget): string {
  const id = t.session_id || t.span_id || t.trace_id || "";
  const what = t.name || t.model || t.scope || "target";
  return `${what} · ${id.length > 14 ? id.slice(0, 12) + "…" : id}`;
}

// --- the address of the evaluator screens ---

export type EvaluatorPageTab =
  | "results"
  | "configuration"
  | "versions"
  | "health"
  | "runs"
  | "automations";
export type EvaluatorRoute =
  | { view: "list" }
  | {
      view: "new";
      sample?: { trace_id: string; span_id: string; team?: string };
    }
  | { view: "page"; id: string; tab: EvaluatorPageTab }
  | { view: "edit"; id: string };

const routePrefix = "#/evals/evaluators";
const routeID = /^[A-Za-z0-9._:-]{1,200}$/;
const pageTabs: EvaluatorPageTab[] = [
  "results",
  "configuration",
  "versions",
  "health",
  "runs",
  "automations",
];

// parseEvaluatorHash reads #/evals/evaluators[/new|/<id>[/edit][?tab=]];
// null when the address is another screen's.
export function parseEvaluatorHash(hash: string): EvaluatorRoute | null {
  if (!hash.startsWith(routePrefix)) return null;
  const rest = hash.slice(routePrefix.length);
  if (rest !== "" && rest[0] !== "/" && rest[0] !== "?") return null;
  const [path, query = ""] = rest.split("?");
  const parts = path.split("/").filter(Boolean);
  if (!parts.length) return { view: "list" };
  if (parts.length === 1 && parts[0] === "new") {
    // Create evaluator from a span: the span is the first test
    // sample.
    const q = new URLSearchParams(query);
    const trace = q.get("trace") ?? "";
    const span = q.get("span") ?? "";
    if (/^[0-9a-f]{32}$/.test(trace) && /^[0-9a-f]{16}$/.test(span))
      return {
        view: "new",
        sample: {
          trace_id: trace,
          span_id: span,
          team: q.get("team") ?? undefined,
        },
      };
    return { view: "new" };
  }
  let id = "";
  try {
    id = decodeURIComponent(parts[0]);
  } catch {
    return { view: "list" };
  }
  if (!routeID.test(id)) return { view: "list" };
  if (parts.length === 2 && parts[1] === "edit") return { view: "edit", id };
  if (parts.length > 1) return { view: "list" };
  const tab = new URLSearchParams(query).get("tab") as EvaluatorPageTab;
  return { view: "page", id, tab: pageTabs.includes(tab) ? tab : "results" };
}

export function evaluatorHash(route: EvaluatorRoute): string {
  switch (route.view) {
    case "new":
      return route.sample
        ? `${routePrefix}/new?trace=${route.sample.trace_id}&span=${route.sample.span_id}${route.sample.team ? `&team=${encodeURIComponent(route.sample.team)}` : ""}`
        : `${routePrefix}/new`;
    case "edit":
      return `${routePrefix}/${encodeURIComponent(route.id)}/edit`;
    case "page":
      return `${routePrefix}/${encodeURIComponent(route.id)}${route.tab === "results" ? "" : `?tab=${route.tab}`}`;
    default:
      return routePrefix;
  }
}

// --- health ---

// jobCountRows reads the health's job counts ("done:ok": 12, "pending": 3)
// as rows of status, outcome and count, pending and running first.
export function jobCountRows(
  jobs: Record<string, number> | undefined,
): { status: string; outcome: string; count: number }[] {
  const order = ["pending", "running", "done", "failed"];
  return Object.entries(jobs ?? {})
    .map(([key, count]) => {
      const [status, outcome = ""] = key.split(":");
      return { status, outcome, count };
    })
    .sort(
      (x, y) =>
        ((order.indexOf(x.status) + 9) % 9) -
          ((order.indexOf(y.status) + 9) % 9) ||
        y.count - x.count ||
        x.outcome.localeCompare(y.outcome),
    );
}

export const reasonText = (reason: string) => reason.replace(/_/g, " ");
