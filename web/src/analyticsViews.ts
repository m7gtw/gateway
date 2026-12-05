import type { Breakdown, Report } from "./api";
import type { AnalyticsFilters } from "./analyticsQuery";
import { ratio } from "./analyticsQuery.ts";

// Saved analytics views. The console only presents: the server
// validates the definition schema, owns sharing and recomputes the data with
// the reader's own authorization whenever a view is loaded.
export type ViewMeasure = "requests" | "tokens" | "error_rate" | "latency";
export type ViewGroup =
  | "time"
  | "model"
  | "provider"
  | "team"
  | "principal"
  | "key"
  | "operation";
export type ViewChart = "line" | "bar" | "table";
export type ViewWidget = {
  title: string;
  measure: ViewMeasure;
  group_by: ViewGroup;
  chart: ViewChart;
  limit?: number;
};
export type ViewFilters = Partial<
  Omit<AnalyticsFilters, "range" | "from" | "to">
> & { range: string; from?: string; to?: string };
export type ViewDefinition = {
  schema: 1;
  filters: ViewFilters;
  widgets: ViewWidget[];
};
export type SavedView = {
  id: string;
  name: string;
  description: string;
  owner: string;
  own: boolean;
  team: string | null;
  share_effective: boolean;
  definition: ViewDefinition;
  version: number;
  created_at: string;
  updated_at: string;
  can_edit: boolean;
  can_delete: boolean;
};
export type SavedViewPage = {
  items: SavedView[];
  truncated: boolean;
  own_count: number;
  own_limit: number;
  total_limit: number;
};

export const measureLabels: Record<ViewMeasure, string> = {
  requests: "Requests",
  tokens: "Reported tokens",
  error_rate: "Error rate",
  latency: "P95 latency",
};
export const groupLabels: Record<ViewGroup, string> = {
  time: "Over time",
  model: "Model",
  provider: "Provider",
  team: "Team",
  principal: "Principal",
  key: "Virtual key",
  operation: "Operation",
};
const groupFields: Record<Exclude<ViewGroup, "time">, keyof Report> = {
  model: "by_model",
  provider: "by_provider",
  team: "by_team",
  principal: "by_principal",
  key: "by_key",
  operation: "by_operation",
};
// The analytics filter that drills a group down to its requests.
export const groupFilter: Record<
  Exclude<ViewGroup, "time">,
  keyof AnalyticsFilters
> = {
  model: "model",
  provider: "provider",
  team: "team",
  principal: "principal",
  key: "key_id",
  operation: "operation",
};
export const maxWidgets = 8;
const filterKeys = [
  "principal",
  "model",
  "team",
  "provider",
  "key_id",
  "operation",
  "end_user",
  "tags",
  "tag_dimension",
] as const;

// implicitTeam is the team a team role queries by default. It is not saved:
// every reader of a shared view gets its own default instead, so a view
// shared with team B does not pin the owner's first team A.
export function definitionFromFilters(
  filters: AnalyticsFilters,
  widgets: ViewWidget[],
  implicitTeam = "",
): ViewDefinition {
  const out: ViewFilters = { range: filters.range };
  if (filters.range === "custom") {
    out.from = new Date(filters.from).toISOString().replace(".000Z", "Z");
    out.to = new Date(filters.to).toISOString().replace(".000Z", "Z");
  }
  for (const key of filterKeys) {
    const value = (filters[key] || "").trim();
    if (value) out[key] = value;
  }
  if (implicitTeam && out.team === implicitTeam) delete out.team;
  return {
    schema: 1,
    filters: out,
    widgets: widgets.map((w) =>
      w.group_by === "time"
        ? {
            title: w.title.trim(),
            measure: w.measure,
            group_by: "time",
            chart: "line",
          }
        : {
            title: w.title.trim(),
            measure: w.measure,
            group_by: w.group_by,
            chart: w.chart === "table" ? "table" : "bar",
            limit: w.limit || 10,
          },
    ),
  };
}

// The form keeps local datetime text for custom ranges.
function localInput(iso: string) {
  const d = new Date(iso);
  if (!Number.isFinite(d.getTime())) return "";
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function filtersFromDefinition(
  definition: ViewDefinition,
  base: AnalyticsFilters,
): AnalyticsFilters {
  const f = definition.filters;
  const out: AnalyticsFilters = {
    ...base,
    range: f.range,
    from: f.range === "custom" && f.from ? localInput(f.from) : "",
    to: f.range === "custom" && f.to ? localInput(f.to) : "",
  };
  for (const key of filterKeys) out[key] = f[key] || "";
  // A team-scoped reader keeps its own default team when the view has none;
  // the server still decides which teams the reader may query.
  if (!f.team) out.team = base.team;
  return out;
}

export function validSavedView(value: unknown): value is SavedView {
  if (!value || typeof value !== "object") return false;
  const v = value as Record<string, unknown>;
  const def = v.definition as Record<string, unknown> | undefined;
  return (
    typeof v.id === "string" &&
    /^av_[a-f0-9]{24}$/.test(v.id) &&
    typeof v.name === "string" &&
    typeof v.description === "string" &&
    typeof v.owner === "string" &&
    typeof v.own === "boolean" &&
    (v.team === null || typeof v.team === "string") &&
    typeof v.share_effective === "boolean" &&
    Number.isSafeInteger(v.version) &&
    (v.version as number) > 0 &&
    typeof v.can_edit === "boolean" &&
    typeof v.can_delete === "boolean" &&
    !!def &&
    def.schema === 1 &&
    !!def.filters &&
    typeof (def.filters as Record<string, unknown>).range === "string" &&
    Array.isArray(def.widgets) &&
    def.widgets.length >= 1 &&
    def.widgets.length <= maxWidgets &&
    def.widgets.every(
      (w) =>
        w &&
        typeof w.title === "string" &&
        Object.hasOwn(measureLabels, w.measure) &&
        Object.hasOwn(groupLabels, w.group_by) &&
        ["line", "bar", "table"].includes(w.chart),
    )
  );
}

export function validSavedViewPage(value: unknown): value is SavedViewPage {
  if (!value || typeof value !== "object") return false;
  const p = value as Record<string, unknown>;
  return (
    Array.isArray(p.items) &&
    p.items.every(validSavedView) &&
    typeof p.truncated === "boolean" &&
    Number.isSafeInteger(p.own_count) &&
    Number.isSafeInteger(p.own_limit)
  );
}

// measureValue returns null for a value the report did not measure, never
// zero: tokens need token reports, latency a non-merged P95, error rate
// requests.
export function measureValue(item: Breakdown, measure: ViewMeasure) {
  switch (measure) {
    case "requests":
      return item.requests;
    case "tokens":
      return item.token_reports ? item.input_tokens + item.output_tokens : null;
    case "error_rate":
      return ratio(item.errors, item.requests);
    case "latency":
      return item.p95_unavailable ||
        item.p95_latency_ms === undefined ||
        !Number.isFinite(item.p95_latency_ms) ||
        !item.requests
        ? null
        : item.p95_latency_ms;
  }
}

export type WidgetRow = { name: string; value: number | null };
// widgetRows ranks the report's returned groups (the top groups of the
// selection) by the widget measure; unmeasured groups sort last.
export function widgetRows(report: Report, widget: ViewWidget): WidgetRow[] {
  if (widget.group_by === "time") return [];
  const items = (report[groupFields[widget.group_by]] || []) as Breakdown[];
  return items
    .map((item) => ({
      name: item.name,
      value: measureValue(item, widget.measure),
    }))
    .sort(
      (a, b) =>
        (b.value ?? -1) - (a.value ?? -1) || a.name.localeCompare(b.name),
    )
    .slice(0, widget.limit || 10);
}

export function groupTruncated(report: Report, widget: ViewWidget) {
  return (
    widget.group_by !== "time" &&
    !!report.truncated_dimensions?.includes(groupFields[widget.group_by])
  );
}

export const defaultWidgets = (): ViewWidget[] => [
  {
    title: "Requests over time",
    measure: "requests",
    group_by: "time",
    chart: "line",
  },
  {
    title: "Top models by requests",
    measure: "requests",
    group_by: "model",
    chart: "bar",
    limit: 10,
  },
];
