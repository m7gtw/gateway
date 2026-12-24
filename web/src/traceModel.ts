// The trace explorer's pure model: the span tree with errors
// carried up to the ancestors, the waterfall's time ruler and rows, the
// agent graph read from spans, and the query bar's term handling. No DOM
// and no React here, so node tests exercise it directly.

import { topParts } from "./queryLanguage.ts";

export type ModelSpan = {
  span_id: string;
  parent_span_id?: string;
  request_id?: string;
  kind: string;
  name: string;
  origin?: string;
  started_at: string;
  duration_us: number;
  status: string;
  session_id?: string;
  cost_state?: string;
  cost_usd?: string;
  attributes?: Record<string, unknown>;
  links?: { trace_id: string; span_id?: string; relation: string }[];
};

// Microseconds since the epoch of an RFC 3339 time; Date keeps only
// milliseconds, so the rest of the fraction is added.
export function micros(iso: string): number {
  const ms = Date.parse(iso);
  const frac = /\.(\d+)/.exec(iso)?.[1] ?? "";
  const extra = frac.length > 3 ? Number(frac.slice(3, 6).padEnd(3, "0")) : 0;
  return ms * 1000 + extra;
}

// Durations from microseconds to the unit a person reads.
export function formatMicros(us: number): string {
  if (us < 1000) return `${Math.round(us)} µs`;
  if (us < 1_000_000) return `${(us / 1000).toFixed(us < 10_000 ? 2 : 1)} ms`;
  if (us < 60_000_000) return `${(us / 1_000_000).toFixed(2)} s`;
  return `${Math.floor(us / 60_000_000)} min ${Math.round((us % 60_000_000) / 1_000_000)} s`;
}

// exactAmount prints a stored decimal exactly, without the zeros the
// database pads it with: 0.000012600000 reads 0.0000126, never rounded.
export function exactAmount(amount: string): string {
  if (!/^\d+\.\d+$/.test(amount)) return amount;
  return amount.replace(/0+$/, "").replace(/\.$/, "");
}

export type TreeNode<S extends ModelSpan> = {
  span: S;
  depth: number;
  // The node's own position among every node, depth first.
  index: number;
  children: number;
  // An error in the span itself, or in a descendant (shown on ancestors).
  error: boolean;
  descendantError: boolean;
  // Offsets from the start of the trace, in microseconds.
  start: number;
  end: number;
  parent?: string;
};

// buildTree lists spans depth first, children by start time. A span whose
// parent is not in the trace (the caller's span, another team's) is a
// root. Errors propagate to every ancestor.
export function buildTree<S extends ModelSpan>(
  spans: S[],
): {
  nodes: TreeNode<S>[];
  start: number;
  total: number;
} {
  const ids = new Set(spans.map((s) => s.span_id));
  const children = new Map<string, S[]>();
  const roots: S[] = [];
  let start = Infinity;
  let end = -Infinity;
  for (const s of spans) {
    const at = micros(s.started_at);
    start = Math.min(start, at);
    end = Math.max(end, at + s.duration_us);
    if (
      s.parent_span_id &&
      ids.has(s.parent_span_id) &&
      s.parent_span_id !== s.span_id
    ) {
      const list = children.get(s.parent_span_id);
      if (list) list.push(s);
      else children.set(s.parent_span_id, [s]);
    } else roots.push(s);
  }
  if (!spans.length) return { nodes: [], start: 0, total: 1 };
  const byStart = (a: S, b: S) =>
    micros(a.started_at) - micros(b.started_at) ||
    a.span_id.localeCompare(b.span_id);
  const nodes: TreeNode<S>[] = [];
  const seen = new Set<string>();
  const walk = (s: S, depth: number, parent?: string): boolean => {
    if (seen.has(s.span_id)) return false;
    seen.add(s.span_id);
    const at = micros(s.started_at) - start;
    const node: TreeNode<S> = {
      span: s,
      depth,
      index: nodes.length,
      children: 0,
      error: s.status === "error",
      descendantError: false,
      start: at,
      end: at + s.duration_us,
      parent,
    };
    nodes.push(node);
    for (const c of (children.get(s.span_id) ?? []).sort(byStart)) {
      node.children++;
      if (walk(c, depth + 1, s.span_id)) node.descendantError = true;
    }
    return node.error || node.descendantError;
  };
  for (const r of roots.sort(byStart)) walk(r, 0);
  // A cycle leaves spans unvisited: they are listed as roots, never lost.
  for (const s of spans) if (!seen.has(s.span_id)) walk(s, 0);
  return { nodes, start, total: Math.max(1, end - start) };
}

// visibleNodes drops the descendants of collapsed nodes and, with a
// filter, keeps the matching nodes and their ancestors.
export function visibleNodes<S extends ModelSpan>(
  nodes: TreeNode<S>[],
  collapsed: Set<string>,
  keep?: (s: S) => boolean,
): TreeNode<S>[] {
  let kept: Set<string> | null = null;
  if (keep) {
    kept = new Set();
    const byID = new Map(nodes.map((n) => [n.span.span_id, n]));
    for (const n of nodes) {
      if (!keep(n.span)) continue;
      let cur: TreeNode<S> | undefined = n;
      while (cur && !kept.has(cur.span.span_id)) {
        kept.add(cur.span.span_id);
        cur = cur.parent ? byID.get(cur.parent) : undefined;
      }
    }
  }
  const out: TreeNode<S>[] = [];
  let hideBelow = -1;
  for (const n of nodes) {
    if (hideBelow >= 0 && n.depth > hideBelow) continue;
    hideBelow = -1;
    if (kept && !kept.has(n.span.span_id)) continue;
    out.push(n);
    if (collapsed.has(n.span.span_id)) hideBelow = n.depth;
  }
  return out;
}

// rulerTicks picks at most `max` round ticks over [from, to] microseconds:
// steps of 1, 2 or 5 times a power of ten, down to one microsecond, and
// never a tick past the end of the range.
export function rulerTicks(
  from: number,
  to: number,
  max = 8,
): { at: number; label: string }[] {
  const span = Math.max(1, to - from);
  const raw = span / Math.max(1, max);
  const pow = Math.pow(10, Math.floor(Math.log10(Math.max(raw, 1))));
  let step = pow;
  for (const m of [1, 2, 5, 10]) {
    step = m * pow;
    if (step >= raw) break;
  }
  step = Math.max(1, step);
  const ticks: { at: number; label: string }[] = [];
  for (let at = Math.ceil(from / step) * step; at <= to + 1e-6; at += step)
    ticks.push({ at, label: tickLabel(at, step) });
  return ticks;
}

function trim(n: number, digits: number): string {
  const text = n.toFixed(digits);
  return text.includes(".") ? text.replace(/\.?0+$/, "") : text;
}

// A tick reads in the unit of its step, so neighbours differ visibly.
export function tickLabel(at: number, step: number): string {
  if (at === 0) return "0";
  if (step < 1000) return `${trim(at, 0)} µs`;
  if (step < 1_000_000) return `${trim(at / 1000, step < 10_000 ? 2 : 1)} ms`;
  return `${trim(at / 1_000_000, step < 10_000_000 ? 2 : 1)} s`;
}

// --- The agent graph, read from spans ---

export type GraphNode = {
  id: string;
  // agent is a box of an agent; request, tool and app are steps inside.
  kind: "agent" | "request" | "tool" | "app" | "judge";
  label: string;
  detail: string;
  agent?: string;
  spanID?: string;
  error: boolean;
  column: number;
  row: number;
  lane: number;
};

export type GraphEdge = {
  from: string;
  to: string;
  // observed: the gateway saw the link (a parent span, a span link).
  // asserted: the client said so (agent, turn and session headers).
  basis: "observed" | "asserted";
  relation: string;
};

export type TraceGraph = {
  nodes: GraphNode[];
  edges: GraphEdge[];
  agents: { id: string; basis: "asserted"; steps: number }[];
  // The boxes the steps sit in, top to bottom: one per agent in order of
  // its first step, then one for the steps no agent was declared for. Each
  // node's lane is its box and its row is counted inside that box.
  lanes: { agent: string; rows: number; steps: number }[];
  // False when the trace has no agent step, tool call or application
  // span: a single request has no graph worth drawing.
  meaningful: boolean;
};

const graphKinds = new Set(["request", "tool", "app", "judge"]);

// buildGraph reads the agent graph from a trace's spans. Steps are the
// request, tool, judge and application spans. An edge between two steps
// is observed when one is the other's nearest step ancestor by parent
// span (the gateway recorded that parent), and asserted when it only
// follows from what the client declared: two consecutive requests of the
// same agent, or a request whose parent session is another request's
// session. The agent a step belongs to is always asserted.
export function buildGraph(spans: ModelSpan[]): TraceGraph {
  const { nodes: tree } = buildTree(spans);
  const steps = tree.filter(
    (n) => graphKinds.has(n.span.kind) && n.span.origin !== "helper",
  );
  const byID = new Map(tree.map((n) => [n.span.span_id, n]));
  const stepIDs = new Set(steps.map((n) => n.span.span_id));
  const nearestStep = (id?: string): string | undefined => {
    let cur = id ? byID.get(id) : undefined;
    while (cur) {
      if (stepIDs.has(cur.span.span_id)) return cur.span.span_id;
      cur = cur.parent ? byID.get(cur.parent) : undefined;
    }
    return undefined;
  };
  const agentOf = (s: ModelSpan): string | undefined => {
    const a = s.attributes?.agent ?? s.attributes?.["gen_ai.agent.name"];
    return typeof a === "string" && a ? a : undefined;
  };
  const edges: GraphEdge[] = [];
  const seenEdge = new Set<string>();
  const addEdge = (e: GraphEdge) => {
    const key = `${e.from}>${e.to}`;
    if (e.from === e.to || seenEdge.has(key)) return;
    seenEdge.add(key);
    edges.push(e);
  };
  const column = new Map<string, number>();
  const nodes: GraphNode[] = [];
  const agentSteps = new Map<string, number>();
  for (const n of steps) {
    const s = n.span;
    const parent = nearestStep(n.parent);
    if (parent)
      addEdge({
        from: parent,
        to: s.span_id,
        basis: "observed",
        relation: "parent span",
      });
    for (const l of s.links ?? [])
      if (l.span_id && stepIDs.has(l.span_id))
        addEdge({
          from: l.span_id,
          to: s.span_id,
          basis: "observed",
          relation: `span link (${l.relation})`,
        });
    const col = parent ? (column.get(parent) ?? 0) + 1 : 0;
    column.set(s.span_id, col);
    const agent =
      agentOf(s) ?? (parent ? agentOf(byID.get(parent)!.span) : undefined);
    if (agent) agentSteps.set(agent, (agentSteps.get(agent) ?? 0) + 1);
    nodes.push({
      id: s.span_id,
      kind: s.kind as GraphNode["kind"],
      label: s.name,
      // The server leaves the cost out for a reader who may not see it.
      detail:
        formatMicros(s.duration_us) +
        (s.cost_usd !== undefined && s.cost_state !== "none"
          ? " · US$" +
            exactAmount(s.cost_usd) +
            (s.cost_state === "estimated"
              ? " (estimated)"
              : s.cost_state === "partial"
                ? " (partial)"
                : "")
          : ""),
      agent,
      spanID: s.span_id,
      error: n.error || n.descendantError,
      column: col,
      row: 0,
      lane: 0,
    });
  }
  // What only the client's declarations connect.
  const requests = steps.filter((n) => n.span.kind === "request");
  const lastOfAgent = new Map<string, string>();
  const sessionRequest = new Map<string, string>();
  for (const n of requests) {
    const s = n.span;
    const agent = agentOf(s);
    if (agent) {
      const prev = lastOfAgent.get(agent);
      if (prev && !seenEdge.has(`${prev}>${s.span_id}`))
        addEdge({
          from: prev,
          to: s.span_id,
          basis: "asserted",
          relation: "same agent, next call",
        });
      lastOfAgent.set(agent, s.span_id);
    }
    const parentSession = s.attributes?.parent_session_id;
    if (typeof parentSession === "string" && sessionRequest.has(parentSession))
      addEdge({
        from: sessionRequest.get(parentSession)!,
        to: s.span_id,
        basis: "asserted",
        relation: "parent session",
      });
    if (s.session_id && !sessionRequest.has(s.session_id))
      sessionRequest.set(s.session_id, s.span_id);
  }
  // A box per agent, in order of its first step; steps without a declared
  // agent share a last box. Rows: one per node within its box and column,
  // in trace order.
  const laneOf = new Map<string, number>();
  for (const node of nodes)
    if (node.agent && !laneOf.has(node.agent))
      laneOf.set(node.agent, laneOf.size);
  const lanes = [...laneOf.keys()].map((agent) => ({
    agent,
    rows: 0,
    steps: 0,
  }));
  if (nodes.some((n) => !n.agent)) lanes.push({ agent: "", rows: 0, steps: 0 });
  const rows = new Map<string, number>();
  for (const node of nodes) {
    node.lane = node.agent ? laneOf.get(node.agent)! : lanes.length - 1;
    const key = node.lane + ":" + node.column;
    const r = rows.get(key) ?? 0;
    node.row = r;
    rows.set(key, r + 1);
    lanes[node.lane].rows = Math.max(lanes[node.lane].rows, r + 1);
    lanes[node.lane].steps++;
  }
  return {
    nodes,
    edges,
    lanes,
    agents: [...agentSteps].map(([id, n]) => ({
      id,
      basis: "asserted" as const,
      steps: n,
    })),
    meaningful:
      agentSteps.size > 0 ||
      nodes.some((n) => n.kind !== "request") ||
      requests.length > 1,
  };
}

// --- The query bar ---

// splitTerms cuts a query into the parts joined by AND at its top level
// (queryLanguage.topParts): a term, a negated term or a group in
// parentheses, with quotes, lists and ranges kept whole.
export function splitTerms(query: string): string[] {
  return topParts(query);
}

export function quoteValue(value: string): string {
  return /[\s"*()[\]]/.test(value) ||
    value === "" ||
    /^(or|and|to|not)$/i.test(value)
    ? `"${value.replace(/"/g, "")}"`
    : value;
}

// termField is the field a term filters on, without its negation.
export function termField(term: string): string {
  const t = term.startsWith("-") ? term.slice(1) : term;
  const m = /^[A-Za-z0-9_.-]+/.exec(t);
  return m ? m[0].toLowerCase() : "";
}

// hasTerm says whether the query holds exactly field:value.
export function hasTerm(query: string, field: string, value: string): boolean {
  return splitTerms(query).includes(`${field}:${quoteValue(value)}`);
}

// termValue is the value of the query's positive field:value term, or ""
// when it has none (a negated term, a list or a comparison is not one).
export function termValue(query: string, field: string): string {
  for (const term of splitTerms(query)) {
    if (!term.toLowerCase().startsWith(field + ":")) continue;
    const raw = term.slice(field.length + 1);
    const value = /^".*"$/.test(raw) ? raw.slice(1, -1) : raw;
    if (value && `${field}:${quoteValue(value)}` === term) return value;
  }
  return "";
}

// toggleTerm adds field:value, or removes it when it is there. Adding
// replaces any other positive term on the same field: terms are joined by
// AND, so two values of one field would match nothing.
export function toggleTerm(
  query: string,
  field: string,
  value: string,
): string {
  const term = `${field}:${quoteValue(value)}`;
  const terms = splitTerms(query);
  if (terms.includes(term)) return terms.filter((t) => t !== term).join(" ");
  return [
    ...terms.filter((t) => t.startsWith("-") || termField(t) !== field),
    term,
  ].join(" ");
}

// namesOrigin says whether a query filters on origin itself (origin,
// child.origin or parent.origin, negated or not); a quoted value that
// merely contains "origin:" does not count.
export function namesOrigin(query: string): boolean {
  const bare = query.replace(/"[^"]*"/g, '""');
  return /(^|[\s(])(-|NOT\s+)?((child|parent)\.)?origin:/i.test(bare);
}

export function removeTerm(query: string, term: string): string {
  return splitTerms(query)
    .filter((t) => t !== term)
    .join(" ");
}

// --- Time ranges ---

export const rangePresets: { id: string; label: string; seconds: number }[] = [
  { id: "15m", label: "Past 15 minutes", seconds: 900 },
  { id: "1h", label: "Past hour", seconds: 3600 },
  { id: "6h", label: "Past 6 hours", seconds: 21600 },
  { id: "24h", label: "Past 24 hours", seconds: 86400 },
  { id: "7d", label: "Past 7 days", seconds: 604800 },
  { id: "30d", label: "Past 30 days", seconds: 2592000 },
];

export function presetRange(
  id: string,
  now = Date.now(),
): { from: string; to: string } {
  const preset = rangePresets.find((p) => p.id === id) ?? rangePresets[3];
  return {
    from: new Date(now - preset.seconds * 1000).toISOString(),
    to: new Date(now).toISOString(),
  };
}

// --- The detail's address ---

export type DetailAddress = {
  traceID: string;
  span?: string;
  view?: string;
  tab?: string;
};

const detailHash = /^#\/traces\/([0-9a-f]{32})(?:\?(.*))?$/;

// parseDetailHash reads #/traces/<trace_id>?span=&view=&tab=.
export function parseDetailHash(hash: string): DetailAddress | null {
  const m = detailHash.exec(hash);
  if (!m) return null;
  const p = new URLSearchParams(m[2] ?? "");
  const span = p.get("span") ?? "";
  const view = p.get("view") ?? "";
  const tab = p.get("tab") ?? "";
  return {
    traceID: m[1],
    span: /^[0-9a-f]{16}$/.test(span) ? span : undefined,
    view: ["tree", "waterfall", "graph"].includes(view) ? view : undefined,
    tab: ["span", "evaluations", "feedback", "logs", "annotations"].includes(
      tab,
    )
      ? tab
      : undefined,
  };
}

export function detailHref(a: DetailAddress): string {
  const p = new URLSearchParams();
  if (a.span) p.set("span", a.span);
  if (a.view && a.view !== "tree") p.set("view", a.view);
  if (a.tab && a.tab !== "span") p.set("tab", a.tab);
  const q = p.toString();
  return `#/traces/${a.traceID}${q ? `?${q}` : ""}`;
}

// --- Captured content as a conversation ---

export type ChatPart =
  | { type: "text"; text: string }
  | { type: "media"; id: string; label: string }
  | { type: "withheld"; kind: string }
  | { type: "tool"; name: string; text: string }
  | { type: "json"; text: string };

export type ChatMessage = { role: string; parts: ChatPart[] };

const mediaRef = /gateway-media:(cm_[0-9a-f]{32})/;

function partsOf(value: unknown, label = ""): ChatPart[] {
  if (value === null || value === undefined) return [];
  if (typeof value === "string") {
    const m = mediaRef.exec(value);
    if (m) return [{ type: "media", id: m[1], label }];
    return value ? [{ type: "text", text: value }] : [];
  }
  if (Array.isArray(value)) return value.flatMap((v) => partsOf(v, label));
  if (typeof value !== "object") return [{ type: "text", text: String(value) }];
  const o = value as Record<string, unknown>;
  if (o.type === "withheld")
    return [{ type: "withheld", kind: String(o.kind ?? "content") }];
  if (
    typeof o.text === "string" &&
    (o.type === undefined ||
      o.type === "text" ||
      o.type === "input_text" ||
      o.type === "output_text")
  )
    return o.text ? [{ type: "text", text: o.text }] : [];
  // A media reference anywhere inside the part (image_url.url,
  // input_audio.data, source.data, inlineData.data).
  const flat = JSON.stringify(o);
  const m = mediaRef.exec(flat);
  if (m)
    return [
      { type: "media", id: m[1], label: String(o.type ?? label ?? "media") },
    ];
  if (o.type === "tool_use" || o.type === "function_call" || o.function)
    return [
      {
        type: "tool",
        name: String(
          o.name ??
            (o.function as { name?: string } | undefined)?.name ??
            "tool",
        ),
        text: JSON.stringify(
          o.input ??
            o.arguments ??
            (o.function as { arguments?: unknown } | undefined)?.arguments ??
            {},
        ),
      },
    ];
  return [{ type: "json", text: JSON.stringify(o, null, 2) }];
}

// conversationOf turns the list of messages a reveal answers into roles
// and parts a screen can draw: text, tool calls, media references (drawn
// from the media read API) and the marks of what was withheld.
export function conversationOf(input: unknown): ChatMessage[] {
  if (!Array.isArray(input)) return [];
  const out: ChatMessage[] = [];
  for (const raw of input) {
    if (!raw || typeof raw !== "object") continue;
    const m = raw as Record<string, unknown>;
    if (m.type === "withheld") {
      out.push({
        role: "other",
        parts: [{ type: "withheld", kind: String(m.kind ?? "content") }],
      });
      continue;
    }
    const role = String(m.role ?? m.type ?? "other");
    const parts = [
      ...partsOf(m.content ?? m.parts ?? m.output ?? m.text),
      ...(Array.isArray(m.tool_calls)
        ? (m.tool_calls as unknown[]).flatMap((c) => partsOf(c))
        : []),
      ...(m.audio ? partsOf(m.audio, "audio") : []),
    ];
    out.push({ role, parts });
  }
  return out;
}

// --- The explorer's chart ---

export type ChartSeries = {
  key: string;
  // The series that sums the groups past the largest (a group that is
  // itself called "other" is not folded).
  folded?: boolean;
  total: number;
  points: { at: string; value: number }[];
};

export type ChartLayout = {
  // The series drawn, largest first; color is 0..4 for the palette and 5
  // for "other" and for the rows without a value.
  series: {
    key: string;
    label: string;
    total: number;
    color: number;
    // The rest of the groups, summed: not a group to filter by.
    folded?: boolean;
  }[];
  // One entry per interval, with the value of each drawn series.
  buckets: { at: string; parts: { series: number; value: number }[] }[];
  // The largest stacked height (or, for a mean, the largest single value).
  peak: number;
};

// chartLayout keeps the top series, folds the rest into "other" and lays
// the points out by interval. A mean (duration) is not stacked: its peak
// is the largest single value, and "other" is the mean of the folded
// series' totals.
export function chartLayout(
  series: ChartSeries[],
  top: number,
  mean = false,
  // The time axis: every interval of the range, so an interval without
  // rows is an empty place on the axis, not a missing one.
  axis?: { from: string; to: string; stepSeconds: number },
): ChartLayout {
  const sorted = [...series].sort((a, b) => b.total - a.total);
  const named = sorted.filter((s) => !s.folded);
  const kept = named.slice(0, top);
  const rest = [...named.slice(top), ...sorted.filter((s) => s.folded)];
  const out: ChartLayout = { series: [], buckets: [], peak: 0 };
  const at = new Map<number, Map<number, number>>();
  if (axis && axis.stepSeconds > 0) {
    const step = axis.stepSeconds * 1000;
    const end = Date.parse(axis.to);
    let t = Math.floor(Date.parse(axis.from) / step) * step;
    for (let n = 0; t < end && n < 200; t += step, n++) at.set(t, new Map());
  }
  const add = (index: number, s: ChartSeries, weight = 1) => {
    for (const p of s.points) {
      const key = Date.parse(p.at);
      const row = at.get(key) ?? new Map<number, number>();
      row.set(index, (row.get(index) ?? 0) + p.value * weight);
      at.set(key, row);
    }
  };
  kept.forEach((s, i) => {
    out.series.push({
      key: s.key,
      label: s.key === "" ? "(none)" : s.key,
      total: s.total,
      color: s.key === "" ? 5 : Math.min(i, 4),
    });
    add(i, s);
  });
  if (rest.length) {
    const index = out.series.length;
    const sum = rest.reduce((n, s) => n + s.total, 0);
    out.series.push({
      key: "other",
      label:
        rest.length === 1 && rest[0].folded
          ? "other"
          : `other (${rest.length})`,
      folded: true,
      total: mean ? sum / rest.length : sum,
      color: 5,
    });
    for (const s of rest) add(index, s, mean ? 1 / rest.length : 1);
  }
  out.buckets = [...at.keys()]
    .sort((a, b) => a - b)
    .map((key) => ({
      at: new Date(key).toISOString(),
      parts: [...(at.get(key) ?? new Map<number, number>()).entries()]
        .sort((a, b) => a[0] - b[0])
        .map(([i, value]) => ({ series: i, value })),
    }));
  for (const b of out.buckets) {
    const height = mean
      ? Math.max(0, ...b.parts.map((p) => p.value))
      : b.parts.reduce((n, p) => n + p.value, 0);
    if (height > out.peak) out.peak = height;
  }
  if (mean) {
    // Bars side by side would not fit; a mean is drawn as its largest
    // series per interval, the others in the title.
    for (const b of out.buckets)
      b.parts = b.parts.sort((x, y) => y.value - x.value).slice(0, 1);
  }
  if (out.peak <= 0) out.peak = 1;
  return out;
}

// chartTerm is the query field a breakdown's group filters on.
export function chartTerm(by: string): string {
  return ["status", "origin", "team", "model"].includes(by) ? by : "";
}

// --- Usage to Traces ---

// usageTraceQuery turns the slice of a Usage report into the explorer's
// question: the fields a trace row has stay in the Traces scope, and a
// field only spans have (provider, key, principal, operation) moves the
// question to request spans.
export function usageTraceQuery(slice: Record<string, string | undefined>): {
  scope: "traces" | "spans";
  q: string;
} {
  const traceFields: [string, string][] = [
    ["model", "model"],
    ["team", "team"],
    ["origin", "origin"],
    ["end_user", "end_user"],
    ["session_id", "session"],
  ];
  const spanFields: [string, string][] = [
    ["provider", "provider"],
    ["key_id", "key"],
    ["principal", "principal"],
  ];
  const terms: string[] = [];
  let spans = false;
  for (const [from, to] of traceFields)
    if (slice[from]) terms.push(`${to}:${quoteValue(slice[from] as string)}`);
  for (const [from, to] of spanFields)
    if (slice[from]) {
      spans = true;
      terms.push(`${to}:${quoteValue(slice[from] as string)}`);
    }
  if (slice.status === "error" || slice.status === "failed")
    terms.push("status:error");
  if (spans) terms.unshift("span.kind:request");
  return { scope: spans ? "spans" : "traces", q: terms.join(" ") };
}
