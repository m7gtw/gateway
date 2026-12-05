// The Topics screen's model (flag topics): what the admin API
// answers, the screen's address, and the pure steps from those answers to
// what the screen draws (sorted rows, shares, the change against the
// previous window, the treemap and the scatter). No DOM and no fetch, so it
// is tested without a browser.
import { formatTokens, formatUSD } from "./format.ts";
import { formatMicros } from "./traceModel.ts";

// --- what the API answers ---

export type TopicFacet = {
  key: string;
  name: string;
  version: number;
  prompt?: string;
  labels?: string[];
  model_free?: boolean;
  builtin: boolean;
  always?: boolean;
  id?: string;
  team_id?: string;
  updated_at?: string;
};

export type TopicUnitCounts = {
  pending: number;
  done: number;
  skipped: number;
  failed: number;
  reasons?: Record<string, number>;
};

export type TopicFacetCounts = {
  assigned: number;
  outliers: number;
  mapped: number;
  online: number;
};

export type TopicLedgerCost = {
  state: "known" | "partial" | "unknown";
  known_usd: string;
  requests: number;
  unvalued_requests: number;
};

export type TopicMap = {
  id: string;
  scope: "team" | "organization";
  organization_id?: string;
  team_id?: string;
  name: string;
  kind: "live" | "snapshot";
  unit: string;
  filter: string;
  sample_rate: number;
  facets: string[];
  window_from?: string;
  window_to?: string;
  small_sample: boolean;
  summarise_new: number;
  budget_usd_per_day?: string;
  status: string;
  status_reason?: string;
  selected_until?: string;
  fit_requested_at?: string;
  fit_kind?: string;
  last_fit_at?: string;
  last_refresh_at?: string;
  next_refit_at?: string;
  new_summaries: number;
  created_at: string;
  updated_at: string;
  can_manage: boolean;
  // Only on GET /topics/maps/{id}.
  units?: TopicUnitCounts;
  assignments?: Record<string, TopicFacetCounts>;
  spend?: TopicLedgerCost & { by_stage?: Record<string, TopicLedgerCost> };
};

export type TopicMapList = {
  maps: TopicMap[];
  max_maps_per_team: number;
  models_configured: boolean;
  units: string[];
};

export type TopicMetric = {
  topic_id: string;
  units: number;
  traces: number;
  // Absent when no trace of the topic has a known amount: unknown, not 0.
  cost_usd?: string;
  duration_p50_us: number;
  duration_p95_us: number;
  errors: number;
  input_tokens: number;
  output_tokens: number;
  eval_passed: number;
  eval_failed: number;
};

export type TopicRow = {
  id: string;
  map_id: string;
  facet: string;
  kind: string;
  label?: string;
  parent_id?: string;
  name: string;
  description: string;
  name_pinned: boolean;
  named: boolean;
  member_count: number;
  findings_muted: boolean;
  first_seen_at: string;
  updated_at: string;
  retired_at?: string;
  merged_into?: string;
  metrics?: TopicMetric;
  previous?: TopicMetric;
  share: number;
  new: boolean;
  pass_rate?: number;
};

export type TopicList = {
  map_id: string;
  facet: string;
  from: string;
  to: string;
  topics: TopicRow[];
  unassigned?: TopicMetric | null;
  counts?: TopicFacetCounts;
  cost_shown: boolean;
  min_topic_members: number;
};

export type TopicSummary = {
  team_id: string;
  unit_id: string;
  unit_type: string;
  facet: string;
  state: string;
  label?: string;
  summary?: string;
  content_hidden?: boolean;
  topic_id?: string;
  assigned: boolean;
  origin?: string;
  distance?: number;
  unit_start: string;
};

export type TopicDeployment = {
  model: string;
  provider: string;
  requests: number;
  cost_usd?: string;
  avg_cost_usd?: string;
  duration_p95_us: number;
  errors: number;
};

export type TopicDetail = {
  topic: TopicRow;
  map: TopicMap;
  query: string;
  trend?: { day: string; units: number }[];
  representatives?: TopicSummary[];
  deployments?: TopicDeployment[];
  parent?: { id: string; name: string };
  children?: { id: string; name: string; member_count: number }[];
};

export type TopicPoint = {
  team_id: string;
  unit_id: string;
  topic_id: string;
  x: number;
  y: number;
};

export type TopicPoints = {
  facet: string;
  points: TopicPoint[];
  truncated: boolean;
  projection: string;
};

export type TopicRunFacet = {
  cohort: number;
  topics: number;
  new_topics: number;
  retired: number;
  outliers: number;
  k?: number;
  silhouette?: number;
  min_members?: number;
  small_sample?: boolean;
  truncated?: boolean;
  naming_calls?: number;
  skipped?: string;
  fit_ms: number;
};

export type TopicRun = {
  id: string;
  map_id: string;
  kind: string;
  status: string;
  detail?: { facets?: Record<string, TopicRunFacet> } | null;
  error?: string;
  started_at: string;
  finished_at?: string;
};

export type TopicEstimate = {
  window_from: string;
  window_to: string;
  matching_units: number;
  sampled_units: number;
  sample_size: number;
  per_unit: {
    transcript_tokens: number;
    instruction_tokens: number;
    output_tokens: number;
    embedding_tokens: number;
  };
  model_free: boolean;
  cost: {
    per_unit_usd: number;
    per_unit_with_cache_reads_usd: number;
    total_usd: number;
    total_with_cache_reads_usd: number;
    budget_usd_per_day: number;
    basis: string;
  } | null;
  note: string;
};

export type UnitTopic = {
  map_id: string;
  map_name: string;
  facet: string;
  topic_id?: string;
  topic_name?: string;
  outlier?: boolean;
};

export type TopicFindingKinds = {
  enabled: boolean;
  kinds: { kind: string; source: string; impact: string; summary: string }[];
  thresholds: Record<string, unknown>;
  alerts: string;
};

// --- the screen's address ---

export const topicsHash = /^#\/topics(?:[/?]|$)/;

export type TopicsTab = "explore" | "facets" | "findings" | "settings";
export type TopicsView = "table" | "treemap" | "scatter";
export type TopicsAddress = {
  tab: TopicsTab;
  map: string;
  facet: string;
  view: TopicsView;
  // One topic's detail (#/topics/<topic_id>).
  topic: string;
};

const tabs: TopicsTab[] = ["explore", "facets", "findings", "settings"];
const views: TopicsView[] = ["table", "treemap", "scatter"];

// parseTopicsHash reads #/topics?tab=&map=&facet=&view= and
// #/topics/<topic_id>?map=&facet=&view= (the list a detail goes back to).
export function parseTopicsHash(hash: string): TopicsAddress {
  const match = /^#\/topics(?:\/([^?/]+))?(?:\?(.*))?$/.exec(hash);
  const p = new URLSearchParams(match?.[2] ?? "");
  const tab = p.get("tab") as TopicsTab;
  const view = p.get("view") as TopicsView;
  let topic = "";
  try {
    topic = match?.[1] ? decodeURIComponent(match[1]) : "";
  } catch {
    topic = "";
  }
  return {
    tab: tabs.includes(tab) ? tab : "explore",
    map: p.get("map") ?? "",
    facet: p.get("facet") ?? "",
    view: views.includes(view) ? view : "table",
    topic,
  };
}

export function topicsHref(a: Partial<TopicsAddress>): string {
  const p = new URLSearchParams();
  if (a.tab && a.tab !== "explore") p.set("tab", a.tab);
  if (a.map) p.set("map", a.map);
  if (a.facet) p.set("facet", a.facet);
  if (a.view && a.view !== "table") p.set("view", a.view);
  const query = p.toString();
  return (
    "#/topics" +
    (a.topic ? "/" + encodeURIComponent(a.topic) : "") +
    (query ? "?" + query : "")
  );
}

// The explorer's topic term, as the query language writes it.
export function topicTerm(
  facet: string,
  mode: "name" | "outlier" | "none" | "any",
  name = "",
): string {
  if (mode === "outlier") return `topic.${facet}:outlier`;
  if (mode === "none") return `topic.${facet}:none`;
  if (mode === "any") return `topic.${facet}:*`;
  return `topic.${facet}:"${name.replace(/(["\\])/g, "\\$1")}"`;
}

// --- maps ---

export type Tone = "ok" | "info" | "warning" | "danger" | "muted";

// mapStatus words a map's state; the reason the server kept (a refused
// model call, the budget) is shown next to it, never dropped.
export function mapStatus(m: Pick<TopicMap, "status" | "status_reason">): {
  label: string;
  tone: Tone;
  detail: string;
} {
  const reason = m.status_reason ?? "";
  switch (m.status) {
    case "active":
      return { label: "Active", tone: "ok", detail: reason };
    case "paused":
      return {
        label: "Paused",
        tone: "muted",
        detail: reason || "Paused by an operator",
      };
    case "paused_budget":
      return {
        label: "Paused: budget",
        tone: "warning",
        detail: reason || "The daily budget was reached",
      };
    case "paused_provider":
      return {
        label: "Paused: provider",
        tone: "danger",
        detail: reason || "A model call was refused",
      };
    case "complete":
      return { label: "Complete", tone: "info", detail: reason };
    case "failed":
      return {
        label: "Failed",
        tone: "danger",
        detail: reason || "The fit could not run",
      };
    default:
      return { label: m.status, tone: "muted", detail: reason };
  }
}

export function mapScope(m: TopicMap): string {
  return m.scope === "organization"
    ? `Organization ${m.organization_id ?? ""}`.trim()
    : `Team ${m.team_id ?? ""}`.trim();
}

export function sampleRateText(rate: number): string {
  return percent(rate, rate < 0.1 ? 1 : 0);
}

export function unitCountsText(u: TopicUnitCounts | undefined): string {
  if (!u) return "—";
  return `${count(u.done)} summarised · ${count(u.pending)} pending · ${count(u.skipped)} skipped · ${count(u.failed)} failed`;
}

// A manager may pause an active map and resume a paused one; a snapshot is
// fitted once and frozen.
export function mapActions(m: TopicMap): {
  refresh: boolean;
  pause: boolean;
  resume: boolean;
} {
  const live = m.kind === "live";
  return {
    refresh: live && m.status === "active",
    pause: live && m.status === "active",
    resume: live && m.status.startsWith("paused"),
  };
}

// --- formatting ---

export function count(n: number): string {
  return Math.round(n).toLocaleString("en");
}

// percent prints a 0..1 share: "12.3%", "<0.1%" for a share that rounds to
// nothing but is not nothing, and a dash for no value.
export function percent(v: number | null | undefined, digits = 1): string {
  if (v === null || v === undefined || !Number.isFinite(v)) return "—";
  const floor = 1 / 10 ** digits;
  const p = v * 100;
  if (p > 0 && p < floor) return `<${floor.toFixed(digits)}%`;
  return `${p.toFixed(digits)}%`;
}

const decimal = /^(\d+)(?:\.(\d+))?$/;

// divideDecimal divides an exact decimal amount by a count without going
// through a float: the average cost of a topic's units. null when the
// amount cannot be read or the count is not positive.
export function divideDecimal(
  amount: string | undefined | null,
  n: number,
  digits = 8,
): string | null {
  const m = decimal.exec((amount ?? "").trim());
  if (!m || !Number.isInteger(n) || n <= 0) return null;
  const scale = 18;
  const units = BigInt(m[1] + (m[2] ?? "").slice(0, scale).padEnd(scale, "0"));
  const step = BigInt(10) ** BigInt(scale - digits);
  const exact = units / BigInt(n);
  const rounded = (exact + step / BigInt(2)) / step;
  const text = rounded.toString().padStart(digits + 1, "0");
  return `${text.slice(0, -digits)}.${text.slice(-digits)}`;
}

export function money(amount: string | undefined | null): string {
  return amount === undefined || amount === null
    ? "Unknown"
    : formatUSD(amount);
}

export function duration(us: number | undefined | null): string {
  return typeof us === "number" && us > 0 ? formatMicros(us) : "—";
}

export function errorRate(m: TopicMetric | undefined | null): number | null {
  return m && m.traces > 0 ? m.errors / m.traces : null;
}

export function totalTokens(m: TopicMetric | undefined | null): number | null {
  return m ? m.input_tokens + m.output_tokens : null;
}

// --- change against the previous window ---

export type TopicChange =
  | { kind: "new" }
  | { kind: "none" }
  | { kind: "delta"; ratio: number };

// topicChange compares a topic's units with the window of the same length
// before it. A topic first seen in the window is new; one with no figures
// before (a snapshot has no previous window) has no change to show.
export function topicChange(
  row: Pick<TopicRow, "metrics" | "previous" | "new">,
): TopicChange {
  if (row.new) return { kind: "new" };
  const now = row.metrics?.units ?? 0;
  const was = row.previous?.units ?? 0;
  if (!row.previous || was <= 0) return { kind: "none" };
  return { kind: "delta", ratio: (now - was) / was };
}

// "+25%", "−10%" (a minus sign), "0%", "new", and a dash for no change.
export function changeText(c: TopicChange): string {
  if (c.kind === "new") return "new";
  if (c.kind === "none") return "—";
  const p = Math.round(c.ratio * 100);
  if (p === 0) return "0%";
  return `${p > 0 ? "+" : "−"}${count(Math.abs(p))}%`;
}

// --- the table ---

export type TopicColumn =
  | "name"
  | "units"
  | "share"
  | "spend"
  | "avg_cost"
  | "p50"
  | "p95"
  | "error_rate"
  | "pass_rate"
  | "tokens"
  | "change";

export const topicColumnLabels: Record<TopicColumn, string> = {
  name: "Topic",
  units: "Units",
  share: "Share",
  spend: "Spend",
  avg_cost: "Avg cost",
  p50: "p50",
  p95: "p95",
  error_rate: "Error rate",
  pass_rate: "Pass rate",
  tokens: "Tokens",
  change: "Change",
};

// Cost columns exist only for a reader the server shows costs to.
export function topicColumns(costShown: boolean): TopicColumn[] {
  const all: TopicColumn[] = [
    "name",
    "units",
    "share",
    "spend",
    "avg_cost",
    "p50",
    "p95",
    "error_rate",
    "pass_rate",
    "tokens",
    "change",
  ];
  return costShown ? all : all.filter((c) => c !== "spend" && c !== "avg_cost");
}

// The value a column sorts by; null sorts last in either direction. Money
// is compared as a number here (an order, never a displayed amount).
export function columnValue(
  row: TopicRow,
  column: TopicColumn,
): number | string | null {
  const m = row.metrics;
  switch (column) {
    case "name":
      return row.name.toLowerCase();
    case "units":
      return m ? m.units : null;
    case "share":
      return m ? row.share : null;
    case "spend":
      return m?.cost_usd !== undefined ? Number(m.cost_usd) : null;
    case "avg_cost":
      return m?.cost_usd !== undefined && m.units > 0
        ? Number(m.cost_usd) / m.units
        : null;
    case "p50":
      return m && m.duration_p50_us > 0 ? m.duration_p50_us : null;
    case "p95":
      return m && m.duration_p95_us > 0 ? m.duration_p95_us : null;
    case "error_rate":
      return errorRate(m);
    case "pass_rate":
      return row.pass_rate ?? null;
    case "tokens":
      return totalTokens(m);
    case "change": {
      const c = topicChange(row);
      // A new topic grew from nothing: it sorts above any ratio.
      return c.kind === "new"
        ? Number.POSITIVE_INFINITY
        : c.kind === "delta"
          ? c.ratio
          : null;
    }
  }
}

export type SortDir = "asc" | "desc";

function compareRows(column: TopicColumn, dir: SortDir) {
  return (a: TopicRow, b: TopicRow) => {
    const va = columnValue(a, column);
    const vb = columnValue(b, column);
    if (va === null && vb === null) return a.name.localeCompare(b.name);
    if (va === null) return 1;
    if (vb === null) return -1;
    const order =
      typeof va === "string" || typeof vb === "string"
        ? String(va).localeCompare(String(vb))
        : va === vb
          ? 0
          : va < vb
            ? -1
            : 1;
    if (order === 0) return a.name.localeCompare(b.name);
    return dir === "asc" ? order : -order;
  };
}

export type TopicTableRow = { row: TopicRow; depth: number };

// sortTopics orders the rows by a column and keeps each child right under
// its parent, sorted the same way among its siblings. A child whose parent
// is not listed (retired, filtered) is listed as a top-level row.
export function sortTopics(
  rows: TopicRow[],
  column: TopicColumn,
  dir: SortDir,
): TopicTableRow[] {
  const ids = new Set(rows.map((r) => r.id));
  const children = new Map<string, TopicRow[]>();
  const roots: TopicRow[] = [];
  for (const r of rows) {
    if (r.parent_id && r.parent_id !== r.id && ids.has(r.parent_id)) {
      const list = children.get(r.parent_id) ?? [];
      list.push(r);
      children.set(r.parent_id, list);
    } else roots.push(r);
  }
  const compare = compareRows(column, dir);
  const out: TopicTableRow[] = [];
  const seen = new Set<string>();
  const walk = (list: TopicRow[], depth: number) => {
    for (const r of [...list].sort(compare)) {
      if (seen.has(r.id)) continue;
      seen.add(r.id);
      out.push({ row: r, depth });
      walk(children.get(r.id) ?? [], depth + 1);
    }
  };
  walk(roots, 0);
  return out;
}

// The share the units outside every topic hold of the window's units.
export function unassignedShare(list: TopicList): number | null {
  const outside = list.unassigned?.units ?? 0;
  const inside = list.topics.reduce((n, t) => n + (t.metrics?.units ?? 0), 0);
  return outside + inside > 0 ? outside / (outside + inside) : null;
}

export type TopicCells = Record<TopicColumn, string>;

export function topicCells(row: TopicRow): TopicCells {
  const m = row.metrics;
  return {
    name: row.name,
    units: m ? count(m.units) : "—",
    share: m ? percent(row.share) : "—",
    spend: m ? money(m.cost_usd) : "—",
    avg_cost: m
      ? m.cost_usd === undefined
        ? "Unknown"
        : money(divideDecimal(m.cost_usd, m.units))
      : "—",
    p50: duration(m?.duration_p50_us),
    p95: duration(m?.duration_p95_us),
    error_rate: percent(errorRate(m)),
    pass_rate: percent(row.pass_rate),
    tokens: m ? formatTokens(totalTokens(m)) : "—",
    change: changeText(topicChange(row)),
  };
}

// --- colors ---

// The validated categorical palette has five colors in a fixed order and a
// neutral one. The five largest topics take them in order of size; every
// other topic and the units outside a topic are neutral, so a color always
// means the same topic in the treemap, the scatter and their legend.
export const topicPaletteSize = 5;
export const topicNeutral = 5;

export function topicColors(rows: TopicRow[]): Map<string, number> {
  const leaves = rows.filter((r) => r.kind !== "group");
  const ranked = [...leaves].sort(
    (a, b) =>
      (b.metrics?.units ?? 0) - (a.metrics?.units ?? 0) ||
      b.member_count - a.member_count ||
      a.name.localeCompare(b.name),
  );
  const out = new Map<string, number>();
  ranked.forEach((r, i) =>
    out.set(r.id, i < topicPaletteSize ? i : topicNeutral),
  );
  return out;
}

// --- treemap ---

export type TreemapItem = { id: string; value: number };
export type TreemapRect = {
  id: string;
  value: number;
  x: number;
  y: number;
  w: number;
  h: number;
};

// What a topic weighs in the treemap: its units, or its spend (a float is
// fine for an area; the amount shown stays the exact decimal).
export function treemapItems(
  rows: TopicRow[],
  by: "units" | "spend",
): TreemapItem[] {
  return rows
    .filter((r) => r.kind !== "group")
    .map((r) => ({
      id: r.id,
      value:
        by === "units"
          ? (r.metrics?.units ?? 0)
          : Number(r.metrics?.cost_usd ?? 0) || 0,
    }))
    .filter((i) => i.value > 0);
}

function worst(row: number[], side: number): number {
  const sum = row.reduce((a, b) => a + b, 0);
  const max = Math.max(...row);
  const min = Math.min(...row);
  const s2 = side * side;
  return Math.max((s2 * max) / (sum * sum), (sum * sum) / (s2 * min));
}

// treemap lays the items out as a squarified treemap in a width × height
// box: areas are proportional to the values and the rectangles tile the box
// exactly. Items without a positive value are left out.
export function treemap(
  items: TreemapItem[],
  width: number,
  height: number,
): TreemapRect[] {
  const list = items
    .filter((i) => i.value > 0 && Number.isFinite(i.value))
    .sort((a, b) => b.value - a.value);
  const total = list.reduce((n, i) => n + i.value, 0);
  if (!list.length || total <= 0 || width <= 0 || height <= 0) return [];
  const scale = (width * height) / total;
  const out: TreemapRect[] = [];
  let x = 0;
  let y = 0;
  let w = width;
  let h = height;
  let at = 0;
  while (at < list.length) {
    const side = Math.min(w, h);
    const row = [list[at].value * scale];
    let end = at + 1;
    while (end < list.length) {
      const next = [...row, list[end].value * scale];
      if (worst(next, side) > worst(row, side)) break;
      row.push(list[end].value * scale);
      end++;
    }
    const area = row.reduce((a, b) => a + b, 0);
    const last = end === list.length;
    if (w >= h) {
      // A column on the left, as wide as its area asks.
      const cw = last ? w : area / h;
      let cy = y;
      row.forEach((a, i) => {
        const ch = i === row.length - 1 ? y + h - cy : a / cw;
        out.push({ ...list[at + i], x, y: cy, w: cw, h: ch });
        cy += ch;
      });
      x += cw;
      w -= cw;
    } else {
      const rh = last ? h : area / w;
      let cx = x;
      row.forEach((a, i) => {
        const rw = i === row.length - 1 ? x + w - cx : a / rh;
        out.push({ ...list[at + i], x: cx, y, w: rw, h: rh });
        cx += rw;
      });
      y += rh;
      h -= rh;
    }
    at = end;
  }
  return out;
}

// --- scatter ---

export type ScatterDot = {
  key: string;
  topic: string;
  cx: number;
  cy: number;
  color: number;
  outlier: boolean;
};

// scatterDots places the fit's points (x and y in [-1, 1], y up) in a
// size × size box with a margin. A point outside the range is clamped to
// the edge instead of being drawn off the plot.
export function scatterDots(
  points: TopicPoint[],
  colors: Map<string, number>,
  size: number,
  margin = 8,
): ScatterDot[] {
  const span = size - 2 * margin;
  const clamp = (v: number) => Math.max(-1, Math.min(1, v));
  return points.map((p) => ({
    key: `${p.team_id}:${p.unit_id}`,
    topic: p.topic_id,
    cx: margin + ((clamp(p.x) + 1) / 2) * span,
    cy: margin + ((1 - clamp(p.y)) / 2) * span,
    color: p.topic_id ? (colors.get(p.topic_id) ?? topicNeutral) : topicNeutral,
    outlier: !p.topic_id,
  }));
}

// --- summaries ---

const stateWording: Record<string, string> = {
  applicable: "No summary text was kept",
  not_applicable: "Not applicable to this facet",
  insufficient_input: "Too little input to summarise",
  input_too_large: "Input too large to summarise (never truncated)",
  content_not_captured: "Content was not captured for this unit",
  failed: "The summary call failed",
};

// summaryText says what a summary cell shows: the text for a reader with
// content_sent:read of the unit's team, a clear marker when the server
// withheld it, and the unit's state when there was nothing to summarise.
// Never an empty cell.
export function summaryText(s: TopicSummary): {
  text: string;
  hidden: boolean;
  content: boolean;
} {
  if (s.content_hidden)
    return {
      text: "Content hidden: reading it needs content_sent:read of this team",
      hidden: true,
      content: false,
    };
  if (s.summary) return { text: s.summary, hidden: false, content: true };
  return {
    text: stateWording[s.state] ?? s.state.replaceAll("_", " "),
    hidden: false,
    content: false,
  };
}

// --- runs ---

export function runFacets(
  run: TopicRun,
): ({ facet: string } & TopicRunFacet)[] {
  const facets = run.detail?.facets ?? {};
  return Object.keys(facets)
    .sort()
    .map((facet) => ({ facet, ...facets[facet] }));
}

export function runFacetNotes(f: TopicRunFacet): string[] {
  const notes: string[] = [];
  if (f.skipped) notes.push(`skipped: ${f.skipped.replaceAll("_", " ")}`);
  if (f.small_sample) notes.push("small sample");
  if (f.truncated) notes.push("truncated to the newest summaries");
  return notes;
}

// --- estimate ---

export function estimateRows(e: TopicEstimate): [string, string][] {
  const rows: [string, string][] = [
    ["Matching units", count(e.matching_units)],
    ["Units to summarise", count(e.sampled_units)],
    [
      "Tokens per unit",
      e.model_free
        ? "None: no model is called"
        : `${count(e.per_unit.transcript_tokens)} transcript + ${count(e.per_unit.instruction_tokens)} instructions in, ${count(e.per_unit.output_tokens)} out, ${count(e.per_unit.embedding_tokens)} embedded`,
    ],
  ];
  if (e.cost) {
    rows.push(
      ["Cost per unit", approxUSD(e.cost.per_unit_usd)],
      [
        "Estimated total",
        `${approxUSD(e.cost.total_usd)} (${approxUSD(e.cost.total_with_cache_reads_usd)} with prompt-cache reads)`,
      ],
      ["Gateway budget per day", approxUSD(e.cost.budget_usd_per_day)],
    );
  } else if (!e.model_free) {
    rows.push([
      "Cost",
      "Not shown: the summary model has no manual price, or your role does not see costs",
    ]);
  }
  return rows;
}

// An estimate is a float the server computed: shown with a tilde, to at
// most six decimals, never as an exact ledger amount.
export function approxUSD(v: number): string {
  if (!Number.isFinite(v)) return "Unknown";
  return "~" + formatUSD(v.toFixed(6));
}

// --- settings ---

export type TopicsFindingsBlock = {
  interval: string;
  window: string;
  min_units: number;
  spike_ratio: number;
  negative_share: number;
  pass_rate_drop: number;
  cache_prefix_tokens: number;
  large_tool_result_tokens: number;
  verbose_ratio: number;
  tool_error_min: number;
  retry_loop_min: number;
  min_impact_usd: number;
  severity: string;
  channels: string[];
};

export type TopicsBlock = {
  summary_model: string;
  embedding_model: string;
  embedding_dimensions: number;
  naming_model: string;
  readiness_idle: string;
  refit: { schedule: string; window_days: number; min_summaries: number };
  budget_usd_per_day: number;
  max_input_chars: number;
  max_maps_per_team: number;
  max_topics_per_facet: number;
  min_topic_members: number;
  retention_days: number;
  fit_max_summaries: number;
  setup_backfill: number;
  snapshot_max_new_summaries: number;
  refresh_cooldown: string;
  label_split_min: number;
  metric_topic_labels: number;
  worker: { interval: string; batch_size: number; concurrency: number };
  findings: TopicsFindingsBlock;
};

export type TopicsSettings = {
  version: number;
  source: string;
  topics: TopicsBlock;
  yaml?: unknown;
  restart_required: boolean;
  applies_to: string;
  embedding_lock: {
    locked: boolean;
    model: string;
    dimensions: number;
    summaries: number;
  };
  flags: Record<string, boolean>;
};

export type SettingKind =
  | "model"
  | "int"
  | "float"
  | "duration"
  | "cron"
  | "severity"
  | "list";

export type SettingField = {
  // The YAML path under topics: the control's name and its row header.
  name: string;
  group: "Models" | "Schedule" | "Bounds" | "Worker" | "Findings";
  kind: SettingKind;
  // What the gateway uses when the YAML leaves the key out.
  fallback: string;
  bounds: string;
  min?: number;
  max?: number;
  note: string;
};

// Every key of the YAML block `topics`, in the order of the block, with
// the default and the bounds the server validates.
export const settingFields: SettingField[] = [
  {
    name: "summary_model",
    group: "Models",
    kind: "model",
    fallback: "none",
    bounds: "a chat model alias, at most 128 characters",
    note: "Writes the facet summaries. Needed by every facet but Signals.",
  },
  {
    name: "embedding_model",
    group: "Models",
    kind: "model",
    fallback: "none",
    bounds: "an embeddings model alias, at most 128 characters",
    note: "Embeds the summaries. Locked once summaries are embedded.",
  },
  {
    name: "embedding_dimensions",
    group: "Models",
    kind: "int",
    fallback: "0 (the model's own size)",
    bounds: "0, or 64 to 2048",
    min: 0,
    max: 2048,
    note: "The size asked of the embedding model. Locked with the model.",
  },
  {
    name: "naming_model",
    group: "Models",
    kind: "model",
    fallback: "summary_model",
    bounds: "a chat model alias, at most 128 characters",
    note: "Names the topics. Empty uses summary_model.",
  },
  {
    name: "readiness_idle",
    group: "Schedule",
    kind: "duration",
    fallback: "5m",
    bounds: "1m to 1h",
    note: "How long after its last span a unit is treated as finished.",
  },
  {
    name: "refit.schedule",
    group: "Schedule",
    kind: "cron",
    fallback: "0 4 * * *",
    bounds: "a five-field cron expression, UTC",
    note: "When a live map is fitted again.",
  },
  {
    name: "refit.window_days",
    group: "Schedule",
    kind: "int",
    fallback: "30",
    bounds: "1 to 30",
    min: 1,
    max: 30,
    note: "How far back a fit reads.",
  },
  {
    name: "refit.min_summaries",
    group: "Schedule",
    kind: "int",
    fallback: "100",
    bounds: "10 to 100000",
    min: 10,
    max: 100000,
    note: "The fewest applicable summaries a standard fit takes.",
  },
  {
    name: "refresh_cooldown",
    group: "Schedule",
    kind: "duration",
    fallback: "15m",
    bounds: "1m to 24h",
    note: "The shortest time between two manual refreshes of a map.",
  },
  {
    name: "budget_usd_per_day",
    group: "Bounds",
    kind: "float",
    fallback: "1",
    bounds: "0 to 100000",
    min: 0,
    max: 100000,
    note: "Helper spend of one organization per UTC day; its maps pause when it is reached.",
  },
  {
    name: "max_input_chars",
    group: "Bounds",
    kind: "int",
    fallback: "200000",
    bounds: "1000 to 2000000",
    min: 1000,
    max: 2000000,
    note: "The longest transcript summarised; a longer one is recorded as too large, never truncated.",
  },
  {
    name: "max_maps_per_team",
    group: "Bounds",
    kind: "int",
    fallback: "5",
    bounds: "1 to 50",
    min: 1,
    max: 50,
    note: "Maps one team (or organization) may hold.",
  },
  {
    name: "max_topics_per_facet",
    group: "Bounds",
    kind: "int",
    fallback: "50",
    bounds: "2 to 200",
    min: 2,
    max: 200,
    note: "The most topics a fit publishes for one facet.",
  },
  {
    name: "min_topic_members",
    group: "Bounds",
    kind: "int",
    fallback: "15",
    bounds: "3 to 1000, at most fit_max_summaries",
    min: 3,
    max: 1000,
    note: "The fewest units a topic holds.",
  },
  {
    name: "retention_days",
    group: "Bounds",
    kind: "int",
    fallback: "30",
    bounds: "1 to 365",
    min: 1,
    max: 365,
    note: "How long summaries and assignments are kept.",
  },
  {
    name: "fit_max_summaries",
    group: "Bounds",
    kind: "int",
    fallback: "20000",
    bounds: "100 to 100000",
    min: 100,
    max: 100000,
    note: "The most summaries one fit reads; the newest are taken.",
  },
  {
    name: "setup_backfill",
    group: "Bounds",
    kind: "int",
    fallback: "500",
    bounds: "0 to 5000",
    min: 0,
    max: 5000,
    note: "Past units a new live map summarises at once.",
  },
  {
    name: "snapshot_max_new_summaries",
    group: "Bounds",
    kind: "int",
    fallback: "1000",
    bounds: "0 to 5000",
    min: 0,
    max: 5000,
    note: "The most new summaries one snapshot writes.",
  },
  {
    name: "label_split_min",
    group: "Bounds",
    kind: "int",
    fallback: "200",
    bounds: "0 to 100000 (0 never splits)",
    min: 0,
    max: 100000,
    note: "A label of a fixed-label facet is clustered inside from this many units.",
  },
  {
    name: "metric_topic_labels",
    group: "Bounds",
    kind: "int",
    fallback: "0 (no topic label)",
    bounds: "0 to 50",
    min: 0,
    max: 50,
    note: "The largest N topics of each facet become a metric label.",
  },
  {
    name: "worker.interval",
    group: "Worker",
    kind: "duration",
    fallback: "15s",
    bounds: "1s to 10m",
    note: "How often the worker looks for work.",
  },
  {
    name: "worker.batch_size",
    group: "Worker",
    kind: "int",
    fallback: "20",
    bounds: "1 to 500",
    min: 1,
    max: 500,
    note: "Units one map summarises per tick.",
  },
  {
    name: "worker.concurrency",
    group: "Worker",
    kind: "int",
    fallback: "4",
    bounds: "1 to 32",
    min: 1,
    max: 32,
    note: "Summary calls in flight at once.",
  },
  {
    name: "findings.interval",
    group: "Findings",
    kind: "duration",
    fallback: "15m",
    bounds: "1m to 24h",
    note: "How often findings are looked for.",
  },
  {
    name: "findings.window",
    group: "Findings",
    kind: "duration",
    fallback: "24h",
    bounds: "1h to 168h",
    note: "The period a finding looks at, compared with the one before it.",
  },
  {
    name: "findings.min_units",
    group: "Findings",
    kind: "int",
    fallback: "20",
    bounds: "1 to 100000",
    min: 1,
    max: 100000,
    note: "The fewest units a topic needs before a finding about it.",
  },
  {
    name: "findings.spike_ratio",
    group: "Findings",
    kind: "float",
    fallback: "2",
    bounds: "1.1 to 100",
    min: 1.1,
    max: 100,
    note: "Share, spend, p95 or error rate at least this many times the previous window's.",
  },
  {
    name: "findings.negative_share",
    group: "Findings",
    kind: "float",
    fallback: "0.3",
    bounds: "0 to 1",
    min: 0,
    max: 1,
    note: "The share of Negative units of Sentiment above which a finding is raised.",
  },
  {
    name: "findings.pass_rate_drop",
    group: "Findings",
    kind: "float",
    fallback: "0.2",
    bounds: "0 to 1",
    min: 0,
    max: 1,
    note: "An evaluation pass rate falling by at least this much.",
  },
  {
    name: "findings.cache_prefix_tokens",
    group: "Findings",
    kind: "int",
    fallback: "1024",
    bounds: "64 to 1000000",
    min: 64,
    max: 1000000,
    note: "A repeated prompt prefix of this many input tokens, billed uncached.",
  },
  {
    name: "findings.large_tool_result_tokens",
    group: "Findings",
    kind: "int",
    fallback: "4000",
    bounds: "64 to 1000000",
    min: 64,
    max: 1000000,
    note: "Input tokens a tool result adds to the next call.",
  },
  {
    name: "findings.verbose_ratio",
    group: "Findings",
    kind: "float",
    fallback: "4",
    bounds: "1.5 to 100",
    min: 1.5,
    max: 100,
    note: "Output tokens this many times the median of the model and operation.",
  },
  {
    name: "findings.tool_error_min",
    group: "Findings",
    kind: "int",
    fallback: "5",
    bounds: "1 to 100000",
    min: 1,
    max: 100000,
    note: "Failed calls of one tool.",
  },
  {
    name: "findings.retry_loop_min",
    group: "Findings",
    kind: "int",
    fallback: "3",
    bounds: "2 to 1000",
    min: 2,
    max: 1000,
    note: "Consecutive repeated calls of one tool in a trace.",
  },
  {
    name: "findings.min_impact_usd",
    group: "Findings",
    kind: "float",
    fallback: "0.01",
    bounds: "0 to 100000",
    min: 0,
    max: 100000,
    note: "The smallest spend a cost finding is raised for.",
  },
  {
    name: "findings.severity",
    group: "Findings",
    kind: "severity",
    fallback: "warning",
    bounds: "info, warning or critical",
    note: "The severity of the alerts.",
  },
  {
    name: "findings.channels",
    group: "Findings",
    kind: "list",
    fallback: "none",
    bounds: "at most 16 alert channel IDs",
    note: "Alert channels the findings are delivered to, comma separated.",
  },
];

// The form holds every value as the text of its control.
export type SettingsDraft = Record<string, string>;

function text(v: unknown): string {
  return v === undefined || v === null ? "" : String(v);
}

// settingsDraft turns the effective block into the form's values. The
// naming model the server filled in from summary_model stays empty, so a
// save keeps "follows summary_model" instead of pinning today's alias.
export function settingsDraft(topics: TopicsBlock): SettingsDraft {
  const { refit, worker, findings } = topics;
  return {
    summary_model: text(topics.summary_model),
    embedding_model: text(topics.embedding_model),
    embedding_dimensions: text(topics.embedding_dimensions),
    naming_model:
      topics.naming_model === topics.summary_model
        ? ""
        : text(topics.naming_model),
    readiness_idle: text(topics.readiness_idle),
    "refit.schedule": text(refit?.schedule),
    "refit.window_days": text(refit?.window_days),
    "refit.min_summaries": text(refit?.min_summaries),
    budget_usd_per_day: text(topics.budget_usd_per_day),
    max_input_chars: text(topics.max_input_chars),
    max_maps_per_team: text(topics.max_maps_per_team),
    max_topics_per_facet: text(topics.max_topics_per_facet),
    min_topic_members: text(topics.min_topic_members),
    retention_days: text(topics.retention_days),
    fit_max_summaries: text(topics.fit_max_summaries),
    setup_backfill: text(topics.setup_backfill),
    snapshot_max_new_summaries: text(topics.snapshot_max_new_summaries),
    refresh_cooldown: text(topics.refresh_cooldown),
    label_split_min: text(topics.label_split_min),
    metric_topic_labels: text(topics.metric_topic_labels),
    "worker.interval": text(worker?.interval),
    "worker.batch_size": text(worker?.batch_size),
    "worker.concurrency": text(worker?.concurrency),
    "findings.interval": text(findings?.interval),
    "findings.window": text(findings?.window),
    "findings.min_units": text(findings?.min_units),
    "findings.spike_ratio": text(findings?.spike_ratio),
    "findings.negative_share": text(findings?.negative_share),
    "findings.pass_rate_drop": text(findings?.pass_rate_drop),
    "findings.cache_prefix_tokens": text(findings?.cache_prefix_tokens),
    "findings.large_tool_result_tokens": text(
      findings?.large_tool_result_tokens,
    ),
    "findings.verbose_ratio": text(findings?.verbose_ratio),
    "findings.tool_error_min": text(findings?.tool_error_min),
    "findings.retry_loop_min": text(findings?.retry_loop_min),
    "findings.min_impact_usd": text(findings?.min_impact_usd),
    "findings.severity": text(findings?.severity),
    "findings.channels": (findings?.channels ?? []).join(", "),
  };
}

const goDuration = /^(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+$/;

// validateSettings checks the form before a save: a number where one is
// asked, inside the bounds the server enforces. The server stays the
// authority; this only spares a round trip and names the field.
export function validateSettings(draft: SettingsDraft): Record<string, string> {
  const errors: Record<string, string> = {};
  for (const f of settingFields) {
    const raw = (draft[f.name] ?? "").trim();
    if (f.kind === "model") {
      if (raw.length > 128 || /\s/.test(raw))
        errors[f.name] =
          "A model alias has no spaces and at most 128 characters";
    } else if (f.kind === "duration") {
      if (!goDuration.test(raw))
        errors[f.name] = `A duration such as ${f.fallback}`;
    } else if (f.kind === "cron") {
      if (raw.split(/\s+/).filter(Boolean).length !== 5)
        errors[f.name] = "Five cron fields: minute hour day month weekday";
    } else if (f.kind === "severity") {
      if (!["info", "warning", "critical"].includes(raw))
        errors[f.name] = "info, warning or critical";
    } else if (f.kind === "list") {
      const items = listItems(raw);
      if (items.length > 16 || items.some((i) => i.length > 128))
        errors[f.name] = "At most 16 channel IDs of at most 128 characters";
    } else {
      const n = Number(raw);
      if (
        raw === "" ||
        !Number.isFinite(n) ||
        (f.kind === "int" && !Number.isInteger(n))
      )
        errors[f.name] = f.kind === "int" ? "A whole number" : "A number";
      else if (
        (f.min !== undefined && n < f.min) ||
        (f.max !== undefined && n > f.max) ||
        (f.name === "embedding_dimensions" && n !== 0 && n < 64)
      )
        errors[f.name] = `Allowed: ${f.bounds}`;
    }
  }
  if (
    !errors.min_topic_members &&
    !errors.fit_max_summaries &&
    Number(draft.min_topic_members) > Number(draft.fit_max_summaries)
  )
    errors.min_topic_members = "Must not exceed fit_max_summaries";
  return errors;
}

function listItems(raw: string): string[] {
  return raw
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean);
}

// settingsBlock builds the whole `topics` block a save sends (PUT takes
// the block whole, never a patch).
export function settingsBlock(draft: SettingsDraft): TopicsBlock {
  const s = (name: string) => (draft[name] ?? "").trim();
  const n = (name: string) => Number(s(name));
  const topics: TopicsBlock = {
    summary_model: s("summary_model"),
    embedding_model: s("embedding_model"),
    embedding_dimensions: n("embedding_dimensions"),
    naming_model: s("naming_model"),
    readiness_idle: s("readiness_idle"),
    refit: {
      schedule: s("refit.schedule"),
      window_days: n("refit.window_days"),
      min_summaries: n("refit.min_summaries"),
    },
    budget_usd_per_day: n("budget_usd_per_day"),
    max_input_chars: n("max_input_chars"),
    max_maps_per_team: n("max_maps_per_team"),
    max_topics_per_facet: n("max_topics_per_facet"),
    min_topic_members: n("min_topic_members"),
    retention_days: n("retention_days"),
    fit_max_summaries: n("fit_max_summaries"),
    setup_backfill: n("setup_backfill"),
    snapshot_max_new_summaries: n("snapshot_max_new_summaries"),
    refresh_cooldown: s("refresh_cooldown"),
    label_split_min: n("label_split_min"),
    metric_topic_labels: n("metric_topic_labels"),
    worker: {
      interval: s("worker.interval"),
      batch_size: n("worker.batch_size"),
      concurrency: n("worker.concurrency"),
    },
    findings: {
      interval: s("findings.interval"),
      window: s("findings.window"),
      min_units: n("findings.min_units"),
      spike_ratio: n("findings.spike_ratio"),
      negative_share: n("findings.negative_share"),
      pass_rate_drop: n("findings.pass_rate_drop"),
      cache_prefix_tokens: n("findings.cache_prefix_tokens"),
      large_tool_result_tokens: n("findings.large_tool_result_tokens"),
      verbose_ratio: n("findings.verbose_ratio"),
      tool_error_min: n("findings.tool_error_min"),
      retry_loop_min: n("findings.retry_loop_min"),
      min_impact_usd: n("findings.min_impact_usd"),
      severity: s("findings.severity"),
      channels: listItems(s("findings.channels")),
    },
  };
  return topics;
}

// The embedding model and its size cannot change while embedded summaries
// exist; the form says so before the server refuses.
export function embeddingLockText(
  lock: TopicsSettings["embedding_lock"],
): string {
  if (!lock.locked) return "";
  return `${count(lock.summaries)} summaries are embedded with ${lock.model} at ${count(lock.dimensions)} dimensions. embedding_model and embedding_dimensions are locked until Topics is reset.`;
}

export function embeddingChanged(
  draft: SettingsDraft,
  lock: TopicsSettings["embedding_lock"],
): boolean {
  if (!lock.locked) return false;
  const model = (draft.embedding_model ?? "").trim();
  const dims = Number(draft.embedding_dimensions);
  return (
    model !== "" &&
    (model !== lock.model || (dims !== 0 && dims !== lock.dimensions))
  );
}

// --- roles ---

// What each Topics permission lets a role do, for the roles screen.
export const topicsPermissionLabels: Record<string, string> = {
  "topics:read":
    "Topics: see the maps, topics and figures of your teams (summary text also needs the content permission)",
  "topics:manage":
    "Topics: create and change maps, rename, merge and mute topics, and edit a team's own facets",
  "topics:configure":
    "Topics: change the gateway-wide Topics settings and reset the stored summaries",
};
