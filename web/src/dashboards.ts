// Custom dashboards: the model behind the Dashboards screen. A
// dashboard is a time range and a list of widgets; a widget is a time
// series, a single figure or a Markdown note. Everything here is pure, so
// the unit tests read it without a browser.

export type WidgetType = "time_series" | "single_metric" | "table" | "markdown";
export type WidgetSource = "usage" | "traces" | "experiments";
export type WidgetSize = "small" | "medium" | "large" | "full";

export type Widget = {
  id: string;
  type: WidgetType;
  title: string;
  description?: string;
  size?: WidgetSize;
  source?: WidgetSource;
  metric?: string;
  group_by?: string;
  filters?: Record<string, string[]>;
  bucket?: string;
  chart?: "line" | "bar";
  scope?: "traces" | "spans";
  query?: string;
  text?: string;
  // The columns and the rows of a table.
  metrics?: string[];
  limit?: number;
  // A link to a widget of the library: what it shows is the library's.
  library?: string;
};

// A widget of the library: definition is what it shows, without an id, a
// size or a link.
export type LibraryWidget = {
  id: string;
  name: string;
  owner: string;
  own: boolean;
  visibility: Visibility;
  team?: string;
  organization?: string;
  definition: Omit<Widget, "id">;
  version: number;
  updated_at: string;
  updated_by: string;
  can_edit: boolean;
  can_delete: boolean;
};

export type Library = Record<string, LibraryWidget>;

export type Definition = {
  schema: 1;
  range: string;
  from?: string;
  to?: string;
  timezone?: string;
  widgets: Widget[];
};

export type Visibility = "private" | "team" | "organization";

export type Dashboard = {
  id: string;
  name: string;
  description: string;
  owner: string;
  own: boolean;
  visibility: Visibility;
  team?: string;
  organization?: string;
  definition?: Definition;
  widgets: number;
  version: number;
  created_at: string;
  updated_at: string;
  updated_by: string;
  can_edit: boolean;
  can_delete: boolean;
  // A dashboard the product maintains: read-only, copied to be changed.
  builtin?: boolean;
  // The library widgets the definition links, as its audience reads them.
  library?: Library;
};

export type DashboardAccess = {
  save: boolean;
  share_all: boolean;
  share_teams: string[];
  share_organization: string;
  organizations: boolean;
};

export type DashboardPage = {
  items: Dashboard[];
  builtin?: Dashboard[];
  truncated: boolean;
  own_count: number;
  own_limit: number;
  total_limit: number;
  access: DashboardAccess;
};

export type DashboardVersion = {
  version: number;
  name: string;
  description: string;
  definition?: Definition;
  widgets: number;
  restored_from?: number;
  saved_at: string;
  saved_by: string;
  current: boolean;
  library?: Library;
};

export type DashboardSettings = {
  dashboards: {
    per_owner: number;
    total: number;
    widgets_per_dashboard: number;
    versions_kept: number;
    library_per_owner: number;
    library_total: number;
  };
  sources: Record<string, string>;
  applies: string;
  widget: {
    series: number;
    experiments?: boolean;
    usage: {
      metrics: string[];
      dimensions: string[];
      evaluation_metrics: string[];
      evaluation_dimensions: string[];
      tags: boolean;
    };
    traces: {
      available: boolean;
      query_language: boolean;
      scopes: string[];
      metrics: string[];
      group_by: string[];
    };
  };
};

export type Point = { at: string; value: number | string | null };
export type Series = {
  key: string;
  total: number | string | null;
  points: Point[];
};

export type WidgetData = {
  widget: string;
  type: WidgetType;
  source: WidgetSource;
  metric: string;
  unit: string;
  from: string;
  to: string;
  timezone: string;
  value?: number | string | null;
  bucket?: string;
  step_seconds?: number;
  group_by?: string;
  series?: Series[];
  groups_total?: number;
  groups_shown?: number;
  more_groups?: boolean;
  truncated?: boolean;
  query?: string;
  // A table: its columns (the group first), its rows and each metric's
  // unit.
  columns?: string[];
  rows?: (number | string | null)[][];
  units?: Record<string, string>;
  reads: string[];
};

export const ranges: { id: string; label: string }[] = [
  { id: "1h", label: "Last hour" },
  { id: "6h", label: "Last 6 hours" },
  { id: "24h", label: "Last 24 hours" },
  { id: "7d", label: "Last 7 days" },
  { id: "30d", label: "Last 30 days" },
  { id: "90d", label: "Last 90 days" },
];

export const sizes: { id: WidgetSize; label: string }[] = [
  { id: "small", label: "Small (a third)" },
  { id: "medium", label: "Medium (half)" },
  { id: "large", label: "Large (two thirds)" },
  { id: "full", label: "Full width" },
];

export const widgetTypes: { id: WidgetType; label: string; help: string }[] = [
  {
    id: "time_series",
    label: "Time series",
    help: "A metric over time, as lines or bars.",
  },
  {
    id: "single_metric",
    label: "Single metric",
    help: "One figure for the whole range.",
  },
  {
    id: "table",
    label: "Table",
    help: "Several metrics side by side, one row per group.",
  },
  {
    id: "markdown",
    label: "Markdown",
    help: "A note: headings, lists, links and code.",
  },
];

// Names shown for the metrics and dimensions; a name not listed is shown
// as written, with its underscores as spaces.
const labels: Record<string, string> = {
  requests: "Requests",
  calls: "Calls (every attempt)",
  success: "Successful requests",
  errors: "Errors",
  error_rate: "Error rate",
  input_tokens: "Input tokens",
  output_tokens: "Output tokens",
  total_tokens: "Total tokens",
  cached_input_tokens: "Cached input tokens",
  token_reports: "Calls with token counts",
  prompt_tokens: "Prompt tokens (cache included)",
  cache_read_tokens: "Prompt cache reads",
  cache_write_tokens: "Prompt cache writes",
  prompt_token_reports: "Calls with a proven prompt split",
  cost_usd: "Cost",
  p50_cost_usd: "Cost per request, median",
  p95_cost_usd: "Cost per request, p95",
  p99_cost_usd: "Cost per request, p99",
  max_cost_usd: "Cost per request, largest",
  avg_cost_usd: "Cost per request, mean",
  priced_requests: "Priced requests",
  unpriced_requests: "Unpriced requests",
  avg_latency_ms: "Latency, mean",
  p50_latency_ms: "Latency, median",
  p95_latency_ms: "Latency, p95",
  p99_latency_ms: "Latency, p99",
  avg_ttfb_ms: "Time to first byte, mean",
  cache_hits: "Cache hits",
  saved_cost_usd: "Cache savings, cost",
  saved_cost_hits: "Cache hits with a known saved cost",
  saved_input_tokens: "Cache savings, input tokens",
  saved_output_tokens: "Cache savings, output tokens",
  saved_latency_ms: "Cache savings, time",
  saved_latency_hits: "Cache hits with a known saved time",
  evaluations: "Evaluation results",
  evaluation_pass: "Passed evaluations",
  evaluation_fail: "Failed evaluations",
  pass_rate: "Pass rate",
  mean_score: "Mean score",
  feedback_count: "Feedback",
  judge_cost_usd: "Judge cost",
  evaluation_errors: "Evaluation errors",
  evaluation_skipped: "Skipped evaluations",
  count: "Count",
  duration: "Duration, mean",
  tokens: "Tokens",
  cost: "Cost",
  key_id: "Key",
  end_user: "End user",
  session_id: "Session",
  requested_model: "Requested model",
  status_class: "Status class",
  error_code: "Error code",
  experiment_run: "Experiment run",
};

export function label(name: string): string {
  if (labels[name]) return labels[name];
  if (name.startsWith("tag:") || name.startsWith("tag."))
    return `Tag ${name.slice(4)}`;
  const text = name.replaceAll("_", " ");
  return text.charAt(0).toUpperCase() + text.slice(1);
}

export function newWidgetID(random: () => number = Math.random): string {
  let id = "w_";
  for (let i = 0; i < 10; i++)
    id += "abcdefghijklmnopqrstuvwxyz0123456789"[Math.floor(random() * 36)];
  return id;
}

export function newWidget(type: WidgetType, id = newWidgetID()): Widget {
  if (type === "markdown")
    return { id, type, title: "Note", size: "full", text: "" };
  if (type === "table")
    return {
      id,
      type,
      title: "Models",
      size: "medium",
      source: "usage",
      metrics: ["requests", "errors"],
      group_by: "model",
      limit: 10,
    };
  if (type === "single_metric")
    return {
      id,
      type,
      title: "Requests",
      size: "small",
      source: "usage",
      metric: "requests",
    };
  return {
    id,
    type,
    title: "Requests over time",
    size: "medium",
    source: "usage",
    metric: "requests",
    chart: "line",
  };
}

// retype keeps what the new type still reads and drops the rest, so the
// server never refuses a field left over from the previous type.
export function retype(w: Widget, type: WidgetType): Widget {
  const base = { id: w.id, title: w.title, description: w.description };
  if (type === "markdown")
    return { ...base, type, size: "full", text: w.text ?? "" };
  const source = w.source ?? "usage";
  const metric =
    w.metric ?? w.metrics?.[0] ?? (source === "traces" ? "count" : "requests");
  const data = {
    ...base,
    type,
    source,
    filters: w.filters,
    scope: w.scope,
    query: w.query,
  } as Widget;
  if (type === "table") {
    const group = w.group_by || (source === "traces" ? "model" : "model");
    return source === "traces"
      ? { ...data, size: "medium", metric, group_by: group, limit: 8 }
      : {
          ...data,
          size: "medium",
          metrics: w.metrics?.length ? w.metrics : [metric],
          group_by: group,
          limit: w.limit ?? 10,
        };
  }
  if (type === "single_metric") return { ...data, metric, size: "small" };
  return {
    ...data,
    metric,
    size: "medium",
    group_by: w.group_by,
    bucket: w.bucket,
    chart: w.chart ?? "line",
  };
}

// resource moves a data widget to another source with that source's
// defaults.
export function resource(w: Widget, source: WidgetSource): Widget {
  const base = {
    id: w.id,
    type: w.type,
    title: w.title,
    description: w.description,
    size: w.size,
    chart: w.chart,
  };
  const table = w.type === "table";
  if (source === "traces")
    return {
      ...base,
      source,
      metric: "count",
      scope: "traces",
      query: "",
      // The trace chart keeps its eight largest groups.
      ...(table ? { group_by: "model", limit: Math.min(w.limit ?? 8, 8) } : {}),
    };
  const metric = source === "experiments" ? "evaluations" : "requests";
  const group = source === "experiments" ? "experiment_run" : "model";
  return table
    ? {
        ...base,
        source,
        metrics:
          source === "experiments" ? ["evaluations", "pass_rate"] : [metric],
        group_by: group,
        limit: w.limit ?? 10,
      }
    : { ...base, source, metric };
}

// clean is the widget as it is sent: empty optional fields left out.
export function clean(w: Widget): Widget {
  if (w.library)
    return {
      id: w.id,
      library: w.library,
      ...(w.size ? { size: w.size } : {}),
    } as Widget;
  const out: Record<string, unknown> = {
    id: w.id,
    type: w.type,
    title: w.title.trim(),
  };
  if (w.description?.trim()) out.description = w.description.trim();
  if (w.size) out.size = w.size;
  if (w.type === "markdown") {
    out.text = w.text ?? "";
    return out as Widget;
  }
  out.source = w.source ?? "usage";
  const table = w.type === "table";
  if (table && out.source !== "traces")
    out.metrics = (w.metrics ?? []).filter(Boolean);
  else out.metric = w.metric ?? "";
  if (w.type !== "single_metric" && w.group_by) out.group_by = w.group_by;
  if (w.type === "time_series") out.chart = w.chart ?? "line";
  if (table) out.limit = w.limit ?? 10;
  if (out.source === "traces") {
    out.scope = w.scope ?? "traces";
    out.query = w.query ?? "";
    return out as Widget;
  }
  if (w.type === "time_series" && w.bucket) out.bucket = w.bucket;
  const filters: Record<string, string[]> = {};
  for (const [name, values] of Object.entries(w.filters ?? {})) {
    const kept = [...new Set(values.map((v) => v.trim()).filter(Boolean))];
    if (name && kept.length) filters[name] = kept;
  }
  if (Object.keys(filters).length) out.filters = filters;
  return out as Widget;
}

// content is what a widget shows: itself, or for a link the library's
// widget with the link's id and size; null when the link does not hold.
export function content(
  w: Widget,
  library: Library | undefined,
): Widget | null {
  if (!w.library) return w;
  const entry = library?.[w.library];
  if (!entry) return null;
  return {
    ...entry.definition,
    id: w.id,
    library: w.library,
    size: w.size ?? entry.definition.size,
  } as Widget;
}

// linkable says whether a dashboard's whole audience reads a library
// widget: a private dashboard takes any its owner sees, a team's the
// team's and an organization's, an organization's dashboard its own.
export function linkable(
  entry: LibraryWidget,
  place: { visibility: Visibility; team?: string; organization?: string },
): boolean {
  if (place.visibility === "private") return true;
  if (place.visibility === "team")
    return (
      (entry.visibility === "team" && entry.team === place.team) ||
      entry.visibility === "organization"
    );
  return (
    entry.visibility === "organization" &&
    entry.organization === place.organization
  );
}

// problems lists what keeps a widget from being saved, in the reader's
// words; the server checks again.
export function problems(w: Widget): string[] {
  const out: string[] = [];
  if (!w.title.trim()) out.push("Give the widget a title.");
  if (w.title.trim().length > 80)
    out.push("The title is at most 80 characters.");
  if ((w.description ?? "").length > 300)
    out.push("The description is at most 300 characters.");
  if (w.type === "markdown") {
    if (!(w.text ?? "").trim()) out.push("Write the note.");
    if ((w.text ?? "").length > 4000)
      out.push("The note is at most 4,000 characters.");
    return out;
  }
  if (w.type === "table") {
    if (!w.group_by) out.push("Choose what the rows are.");
    if (w.source !== "traces" && !(w.metrics ?? []).filter(Boolean).length)
      out.push("Choose at least one column.");
    if ((w.metrics ?? []).length > 6)
      out.push("A table takes at most 6 columns.");
    if (w.source === "traces" && !w.metric) out.push("Choose a metric.");
  } else if (!w.metric) out.push("Choose a metric.");
  for (const [name, values] of Object.entries(w.filters ?? {})) {
    if (!name) out.push("Choose the dimension of each filter.");
    else if (!values.some((v) => v.trim()))
      out.push(`Give the filter on ${label(name)} at least one value.`);
    else if (values.length > 20)
      out.push(`The filter on ${label(name)} takes at most 20 values.`);
  }
  if (Object.keys(w.filters ?? {}).length > 8)
    out.push("A widget takes at most 8 filters.");
  return out;
}

export function emptyDefinition(): Definition {
  return { schema: 1, range: "24h", widgets: [] };
}

// move shifts a widget one place earlier or later.
export function move(widgets: Widget[], id: string, by: -1 | 1): Widget[] {
  const at = widgets.findIndex((w) => w.id === id);
  const to = at + by;
  if (at < 0 || to < 0 || to >= widgets.length) return widgets;
  const out = [...widgets];
  [out[at], out[to]] = [out[to], out[at]];
  return out;
}

// moveTo puts a widget in the place of another (a drop): before it when
// it comes from later in the order, after it when it comes from earlier.
export function moveTo(
  widgets: Widget[],
  id: string,
  target: string,
): Widget[] {
  const from = widgets.findIndex((w) => w.id === id);
  const to = widgets.findIndex((w) => w.id === target);
  if (from < 0 || to < 0 || from === to) return widgets;
  const out = [...widgets];
  const [moved] = out.splice(from, 1);
  out.splice(to, 0, moved);
  return out;
}

// The sizes in the order a resize walks them, with the columns each takes
// of the page's six.
export const sizeColumns: Record<WidgetSize, number> = {
  small: 2,
  medium: 3,
  large: 4,
  full: 6,
};

// sizeForWidth is the size whose width is nearest to a fraction of the
// page (a resize by dragging).
export function sizeForWidth(fraction: number): WidgetSize {
  const columns = Math.max(0, Math.min(1, fraction)) * 6;
  let best: WidgetSize = "small";
  for (const size of ["small", "medium", "large", "full"] as WidgetSize[])
    if (
      Math.abs(sizeColumns[size] - columns) <
      Math.abs(sizeColumns[best] - columns)
    )
      best = size;
  return best;
}

// resized steps a size one place narrower or wider.
export function resized(size: WidgetSize | undefined, by: -1 | 1): WidgetSize {
  const order: WidgetSize[] = ["small", "medium", "large", "full"];
  const at = order.indexOf(size ?? "medium");
  return order[Math.max(0, Math.min(order.length - 1, at + by))];
}

export function sameDefinition(a: Definition, b: Definition): boolean {
  return JSON.stringify(a) === JSON.stringify(b);
}

// Dashboard addresses: #/dashboards, #/dashboards/<id> and
// #/dashboards/<id>/edit, with ?range= for a range of the reader's own.
export type Route = { id: string; edit: boolean; range: string };

export function parseRoute(hash: string): Route {
  const m =
    /^#\/dashboards(?:\/(db_[0-9a-f]{24}|dbb_[a-z]{2,24})(\/edit)?)?(?:\?(.*))?$/.exec(
      hash,
    );
  if (!m) return { id: "", edit: false, range: "" };
  const range = new URLSearchParams(m[3] ?? "").get("range") ?? "";
  return {
    id: m[1] ?? "",
    edit: !!m[2],
    range: ranges.some((r) => r.id === range) ? range : "",
  };
}

export function routeHash(r: Partial<Route>): string {
  if (!r.id) return "#/dashboards";
  return `#/dashboards/${r.id}${r.edit ? "/edit" : ""}${r.range ? `?range=${r.range}` : ""}`;
}

// toNumber reads a figure as the API writes it: a number, an exact decimal
// string (money), or nothing.
export function toNumber(v: number | string | null | undefined): number | null {
  if (v === null || v === undefined || v === "") return null;
  const n = typeof v === "number" ? v : Number(v);
  return Number.isFinite(n) ? n : null;
}

function trimmed(n: number, digits: number): string {
  return new Intl.NumberFormat("en", { maximumFractionDigits: digits }).format(
    n,
  );
}

// figure writes a value in its unit. Unknown is never zero: no value reads
// "No data".
export function figure(
  v: number | string | null | undefined,
  unit: string,
  compact = false,
): string {
  const n = toNumber(v);
  if (n === null) return "No data";
  switch (unit) {
    case "usd": {
      if (n !== 0 && Math.abs(n) < 0.01) return `$${trimmed(n, 6)}`;
      return `$${new Intl.NumberFormat("en", { minimumFractionDigits: 2, maximumFractionDigits: 2 }).format(n)}`;
    }
    case "ratio":
      return `${trimmed(n * 100, 1)}%`;
    case "ms":
      return n >= 10000 ? `${trimmed(n / 1000, 1)} s` : `${trimmed(n, 0)} ms`;
    case "us":
      return n >= 1e6
        ? `${trimmed(n / 1e6, 2)} s`
        : `${trimmed(n / 1000, n < 10000 ? 1 : 0)} ms`;
    case "score":
      return trimmed(n, 3);
  }
  if (compact && Math.abs(n) >= 10000)
    return new Intl.NumberFormat("en", {
      notation: "compact",
      maximumFractionDigits: 1,
    }).format(n);
  return trimmed(n, 2);
}

// A round axis top: 1, 2 or 5 times a power of ten; a ratio tops at 1.
export function axisTop(max: number, unit: string): number {
  if (unit === "ratio") return 1;
  if (!(max > 0)) return 1;
  const p = 10 ** Math.floor(Math.log10(max));
  return [1, 2, 5, 10].map((m) => m * p).find((m) => m >= max) ?? max;
}

export type Chart = {
  times: number[];
  series: { key: string; name: string; values: (number | null)[] }[];
  top: number;
  empty: boolean;
};

// chartOf lays the series of an answer on one time axis. A series is named
// by its group; a widget without a breakdown by its metric.
export function chartOf(data: WidgetData): Chart {
  const series = data.series ?? [];
  const times = [
    ...new Set(series.flatMap((s) => s.points.map((p) => Date.parse(p.at)))),
  ]
    .filter((t) => Number.isFinite(t))
    .sort((a, b) => a - b);
  const index = new Map(times.map((t, i) => [t, i]));
  let max = 0;
  let any = false;
  const out = series.map((s) => {
    const values: (number | null)[] = times.map(() => null);
    for (const p of s.points) {
      const i = index.get(Date.parse(p.at));
      const n = toNumber(p.value);
      if (i === undefined || n === null) continue;
      values[i] = n;
      if (n !== 0) any = true;
      if (n > max) max = n;
    }
    return {
      key: s.key,
      name: data.group_by ? s.key || "(none)" : label(data.metric),
      values,
    };
  });
  return {
    times,
    series: out,
    top: axisTop(max, data.unit),
    empty: !any,
  };
}

// groupsNote says how many groups a breakdown left out.
export function groupsNote(data: WidgetData): string {
  if (!data.group_by) return "";
  const shown = data.groups_shown ?? data.series?.length ?? 0;
  const total = Number(data.groups_total ?? shown);
  if (total > shown)
    return `The ${shown} largest of ${total} groups by ${label(data.group_by)}.`;
  if (data.more_groups)
    return `The ${shown} largest groups by ${label(data.group_by)}; there are more.`;
  return "";
}

// failureText turns a refused widget into what the reader can do about it.
export function failureText(status: number, code: string, message: string) {
  if (status === 403)
    return {
      tone: "warning",
      title: "You may not read this widget",
      text:
        message || "Your role or your team's plan does not include its data.",
    };
  if (code === "widget_source_disabled")
    return {
      tone: "warning",
      title: "This widget's source is turned off",
      text: message,
    };
  if (code === "query_too_costly")
    return {
      tone: "warning",
      title: "The query ran past its time limit",
      text: "Choose a shorter range, or narrow the widget's filters.",
    };
  if (status === 422 || status === 400)
    return {
      tone: "warning",
      title: "The widget's query was refused",
      text: message,
    };
  return {
    tone: "error",
    title: "Could not load this widget",
    text: message || "The gateway did not answer. Refresh to try again.",
  };
}

export function sharedWith(d: {
  visibility: Visibility;
  team?: string;
  organization?: string;
}): string {
  if (d.visibility === "team") return `Team ${d.team ?? ""}`.trim();
  if (d.visibility === "organization")
    return `Organization ${d.organization ?? ""}`.trim();
  return "Only me";
}

// scopeNote says what a dashboard's place narrows its widgets to.
export function scopeNote(d: {
  visibility: Visibility;
  team?: string;
  organization?: string;
}): string {
  if (d.visibility === "team")
    return `Every widget reads team ${d.team} alone, as far as each reader may read it.`;
  if (d.visibility === "organization")
    return `Every widget reads the teams of organization ${d.organization}, as far as each reader may read them.`;
  return "Every widget reads what you may read.";
}
