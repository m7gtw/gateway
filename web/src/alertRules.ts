// Alert rules and alerts (features.alert_rules): the types of the
// admin API and the pure helpers of the Alerts screen.

export type AlertFilterOp = "eq" | "neq" | "gt" | "gte" | "lt" | "lte";
export type AlertRuleFilter = {
  field: string;
  op?: AlertFilterOp | "";
  values: string[];
};
export type AlertDeprecatedModel = { model: string; date?: string };
export type AlertScope = "global" | "organization" | "team";

export type AlertRule = {
  id?: string;
  name: string;
  description?: string;
  scope: AlertScope;
  organization_id?: string;
  team_id?: string;
  disabled: boolean;
  mode?: "realtime" | "scheduled" | "";
  signal?: "requests" | "spans" | "prompts" | "";
  filters?: AlertRuleFilter[];
  // The query language beside the filters (trace_query), scheduled rules.
  query?: string;
  metric?: string;
  operator?: string;
  threshold?: number;
  min_samples?: number;
  window?: string;
  group_by?: string;
  schedule?: string;
  every?: string;
  severity?: string;
  cooldown?: string;
  channels?: string[];
  builtin?: string;
  multiplier?: number;
  minimum_increase?: number;
  baseline_days?: number;
  deprecated_models?: AlertDeprecatedModel[];
  source?: "yaml" | "console";
};

export type AlertRuleState = {
  next_due_at?: string;
  scanning: boolean;
  evaluated_at?: string;
  outcome?: "ok" | "firing" | "no_data" | "error" | "";
  error_class?: string;
  value?: number;
  duration_ms?: number;
  read_store?: string;
  muted_until?: string;
  muted_by?: string;
};

export type AlertRuleApplied = {
  mode: string;
  signal: string;
  metric?: string;
  operator?: string;
  threshold: number;
  window?: string;
  schedule?: string;
  every?: string;
  severity: string;
  cooldown: string;
  multiplier?: number;
  minimum_increase?: number;
  baseline_days?: number;
  min_samples?: number;
};

export type AlertRuleView = AlertRule & {
  id: string;
  version?: number;
  created_by?: string;
  updated_by?: string;
  created_at?: string;
  updated_at?: string;
  applied: AlertRuleApplied;
  state: AlertRuleState;
  can_manage: boolean;
  // Also true for a YAML rule inside the session's scope.
  can_mute: boolean;
};

export type AlertField = { name: string; numeric: boolean; group: boolean };
export type AlertBuiltin = {
  id: string;
  name: string;
  description: string;
  metric?: string;
  multiplier?: number;
  minimum_increase?: number;
  baseline_days?: number;
  min_samples?: number;
  schedule: string;
  cooldown: string;
  severity: string;
};
export type AlertChannelChoice = {
  id: string;
  name: string;
  kind: string;
  global: boolean;
  organization: boolean;
  teams: string[];
  // Sent only to a session with every scope: the channel's owner lists.
  rule_organizations?: string[];
  rule_teams?: string[];
};
export type AlertRuleCatalog = {
  signals: Record<string, { fields: AlertField[]; metrics: string[] }>;
  builtin: AlertBuiltin[];
  operators: string[];
  filter_ops: string[];
  severities: string[];
  limits: {
    filters: number;
    filter_values: number;
    channels: number;
    rules: number;
  };
};
export type AlertRuleList = {
  // The same names as the YAML block alerting.alert_rules.
  alert_rules: { tick: string; items: AlertRuleView[] };
  catalog: AlertRuleCatalog;
  write: {
    scopes: AlertScope[];
    teams: string[];
    organization: string;
    all: boolean;
  };
  delivery: boolean;
  span_store: boolean;
  channels: AlertChannelChoice[];
};

export type AlertSample = {
  at: string;
  request_id?: string;
  trace_id?: string;
  span_id?: string;
  team?: string;
  name?: string;
  model?: string;
  provider?: string;
  status?: number;
  error_code?: string;
  duration_ms: number;
};

export type AlertDetail = {
  kind?: "realtime" | "scheduled" | "spike" | "deprecated_model";
  signal?: string;
  metric?: string;
  operator?: string;
  threshold?: number;
  value?: number;
  rows?: number;
  baseline?: number;
  multiplier?: number;
  minimum_increase?: number;
  baseline_days?: number;
  window_from?: string;
  window_to?: string;
  group_by?: string;
  group?: string;
  filters?: AlertRuleFilter[];
  samples?: AlertSample[];
  series?: {
    from?: string;
    day?: string;
    value?: number;
    rows?: number;
    requests?: number;
  }[];
  read_store?: string;
  deprecation_date?: string;
  deprecation_source?: string;
  upstream_model?: string;
  last_request_at?: string;
  registry?: string;
  detail_dropped?: boolean;
};

export type Alert = {
  id: string;
  rule_id: string;
  rule_name: string;
  source: string;
  scope: AlertScope;
  organization_id?: string;
  team_id?: string;
  group?: string;
  severity: "info" | "warning" | "critical";
  state: "open" | "acknowledged" | "resolved";
  title: string;
  detail: AlertDetail;
  occurrences: number;
  first_seen_at: string;
  last_seen_at: string;
  notified_at?: string;
  notifications: number;
  acknowledged_at?: string;
  acknowledged_by?: string;
  resolved_at?: string;
  resolved_by?: string;
  muted_until?: string;
  muted_by?: string;
};

export type AlertPage = {
  data: Alert[];
  can_manage: boolean[];
  next_cursor?: string;
  counts: { open: number; acknowledged: number; resolved: number };
};

export type AlertPreview = {
  mode: string;
  from: string;
  to: string;
  read_store: string;
  bucket_seconds: number;
  matches: number;
  fired: number;
  windows: {
    from: string;
    group?: string;
    value: number | null;
    rows: number;
    fired: boolean;
  }[];
  samples: AlertSample[];
  truncated: boolean;
  findings?: {
    group?: string;
    title: string;
    value: number;
    detail: AlertDetail;
  }[];
  note?: string;
};

// The editor's working copy: every field as the form holds it.
export type AlertRuleDraft = {
  id: string;
  version: number;
  name: string;
  description: string;
  scope: AlertScope;
  organization_id: string;
  team_id: string;
  disabled: boolean;
  builtin: string;
  mode: "realtime" | "scheduled";
  // prompts (prompt_events): a realtime rule over the prompt
  // events of its team or organization.
  signal: "requests" | "spans" | "prompts";
  filters: { field: string; op: AlertFilterOp; values: string }[];
  query: string;
  metric: string;
  operator: string;
  threshold: string;
  min_samples: string;
  window: string;
  group_by: string;
  timing: "every" | "schedule";
  every: string;
  schedule: string;
  severity: string;
  cooldown: string;
  channels: string[];
  multiplier: string;
  minimum_increase: string;
  baseline_days: string;
  deprecated_models: string;
};

export function newAlertRuleDraft(
  scope: AlertScope,
  team: string,
  organization: string,
  builtin?: AlertBuiltin,
): AlertRuleDraft {
  return {
    id: "",
    version: 0,
    name: builtin?.name ?? "",
    description: "",
    scope,
    organization_id: scope === "organization" ? organization : "",
    team_id: scope === "team" ? team : "",
    disabled: false,
    builtin: builtin?.id ?? "",
    mode: "scheduled",
    signal: "requests",
    filters: builtin ? [] : [{ field: "status", op: "gte", values: "500" }],
    query: "",
    metric: "count",
    operator: "gte",
    threshold: "10",
    min_samples: "",
    window: "5m",
    group_by: "",
    timing: "every",
    every: "",
    schedule: "",
    severity: "",
    cooldown: "",
    channels: [],
    multiplier: "",
    minimum_increase: "",
    baseline_days: "",
    deprecated_models: "",
  };
}

function text(v: number | undefined): string {
  return v === undefined || v === 0 ? "" : String(v);
}

export function alertRuleDraftOf(rule: AlertRuleView): AlertRuleDraft {
  return {
    id: rule.id,
    version: rule.version ?? 0,
    name: rule.name,
    description: rule.description ?? "",
    scope: rule.scope,
    organization_id: rule.organization_id ?? "",
    team_id: rule.team_id ?? "",
    disabled: rule.disabled,
    builtin: rule.builtin ?? "",
    mode: rule.mode === "realtime" ? "realtime" : "scheduled",
    signal:
      rule.signal === "spans" || rule.signal === "prompts"
        ? rule.signal
        : "requests",
    filters: (rule.filters ?? []).map((f) => ({
      field: f.field,
      op: (f.op || "eq") as AlertFilterOp,
      values: f.values.join(", "),
    })),
    query: rule.query ?? "",
    metric: rule.metric || "count",
    operator: rule.operator || "gte",
    threshold: rule.threshold === undefined ? "" : String(rule.threshold),
    min_samples: text(rule.min_samples),
    window: rule.window ?? "",
    group_by: rule.group_by ?? "",
    timing: rule.schedule ? "schedule" : "every",
    every: rule.every ?? "",
    schedule: rule.schedule ?? "",
    severity: rule.severity ?? "",
    cooldown: rule.cooldown ?? "",
    channels: [...(rule.channels ?? [])],
    multiplier: text(rule.multiplier),
    minimum_increase: text(rule.minimum_increase),
    baseline_days: text(rule.baseline_days),
    deprecated_models: (rule.deprecated_models ?? [])
      .map((m) => (m.date ? `${m.model}, ${m.date}` : m.model))
      .join("\n"),
  };
}

function splitValues(raw: string): string[] {
  return raw
    .split(",")
    .map((v) => v.trim())
    .filter(Boolean);
}

function number(raw: string): number | undefined {
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  const n = Number(trimmed);
  return Number.isFinite(n) ? n : undefined;
}

// alertRulePayload builds the rule the API takes from the form: only the
// fields its kind uses, so a scheduled field never rides on a realtime rule.
export function alertRulePayload(d: AlertRuleDraft): AlertRule {
  const rule: AlertRule = {
    name: d.name.trim(),
    scope: d.scope,
    disabled: d.disabled,
  };
  if (d.description.trim()) rule.description = d.description.trim();
  if (d.scope === "organization") rule.organization_id = d.organization_id;
  if (d.scope === "team") rule.team_id = d.team_id;
  const filters = d.filters
    .filter((f) => f.field && splitValues(f.values).length)
    .map((f) => ({ field: f.field, op: f.op, values: splitValues(f.values) }));
  if (filters.length) rule.filters = filters;
  if (d.severity) rule.severity = d.severity;
  if (d.cooldown.trim()) rule.cooldown = d.cooldown.trim();
  if (d.channels.length) rule.channels = [...d.channels];
  const timing = () => {
    if (d.timing === "schedule" && d.schedule.trim())
      rule.schedule = d.schedule.trim();
    else if (d.timing === "every" && d.every.trim())
      rule.every = d.every.trim();
  };
  if (d.builtin) {
    rule.builtin = d.builtin;
    timing();
    if (d.builtin === "deprecated_model_traffic") {
      delete rule.filters;
      const models = d.deprecated_models
        .split("\n")
        .map((line) => splitValues(line))
        .filter((parts) => parts.length)
        .map(([model, date]) => (date ? { model, date } : { model }));
      if (models.length) rule.deprecated_models = models;
      return rule;
    }
    if (d.group_by) rule.group_by = d.group_by;
    const multiplier = number(d.multiplier);
    if (multiplier !== undefined) rule.multiplier = multiplier;
    const increase = number(d.minimum_increase);
    if (increase !== undefined) rule.minimum_increase = increase;
    const days = number(d.baseline_days);
    if (days !== undefined) rule.baseline_days = days;
    const samples = number(d.min_samples);
    if (samples !== undefined) rule.min_samples = samples;
    return rule;
  }
  rule.mode = d.mode;
  rule.signal = d.signal;
  if (d.group_by) rule.group_by = d.group_by;
  if (d.mode === "realtime") return rule;
  if (d.query.trim()) rule.query = d.query.trim();
  rule.metric = d.metric;
  rule.operator = d.operator;
  rule.threshold = number(d.threshold) ?? 0;
  const samples = number(d.min_samples);
  if (samples !== undefined) rule.min_samples = samples;
  if (d.window.trim()) rule.window = d.window.trim();
  timing();
  return rule;
}

const duration = /^(\d+(\.\d+)?(ms|s|m|h))+$/;
const cron = /^\S+\s+\S+\s+\S+\s+\S+\s+\S+$/;

// alertRuleProblem is the first thing that keeps the form from being sent;
// the server stays the authority on every bound.
export function alertRuleProblem(d: AlertRuleDraft): string {
  if (!d.name.trim()) return "Give the rule a name.";
  if (d.name.trim().length > 120) return "The name has at most 120 characters.";
  if (d.scope === "team" && !d.team_id) return "Choose the rule's team.";
  if (d.scope === "organization" && !d.organization_id)
    return "Choose the rule's organization.";
  if (d.signal === "prompts" && d.mode !== "realtime")
    return "A prompt events rule is realtime: it matches each event as it is recorded.";
  for (const [label, value] of [
    ["Cooldown", d.cooldown],
    ["Every", d.timing === "every" ? d.every : ""],
    ["Window", d.builtin ? "" : d.window],
  ])
    if (value.trim() && !duration.test(value.trim()))
      return `${label} is a duration such as 30s, 5m or 1h.`;
  if (
    d.timing === "schedule" &&
    d.schedule.trim() &&
    !cron.test(d.schedule.trim())
  )
    return "A cron schedule has five fields: minute hour day-of-month month day-of-week.";
  if (d.timing === "schedule" && !d.schedule.trim() && !d.builtin)
    return "Type the cron schedule, or choose a fixed interval.";
  for (const f of d.filters)
    if (f.field && !splitValues(f.values).length)
      return `Filter ${f.field} needs a value.`;
  if (d.builtin) {
    for (const [label, value] of [
      ["Multiplier", d.multiplier],
      ["Minimum increase", d.minimum_increase],
      ["Baseline days", d.baseline_days],
    ])
      if (value.trim() && number(value) === undefined)
        return `${label} is a number.`;
    return "";
  }
  if (d.mode === "realtime") {
    if (!d.filters.some((f) => f.field && splitValues(f.values).length))
      return "A realtime rule needs at least one filter.";
    return "";
  }
  if (number(d.threshold) === undefined) return "Type the threshold.";
  if (d.metric === "error_rate" && (number(d.threshold) ?? 0) > 1)
    return "An error rate threshold is a ratio from 0 to 1.";
  if (d.min_samples.trim() && number(d.min_samples) === undefined)
    return "Minimum samples is a number.";
  return "";
}

const opText: Record<string, string> = {
  eq: "is",
  neq: "is not",
  gt: ">",
  gte: "≥",
  lt: "<",
  lte: "≤",
};

export function alertFilterText(filters?: AlertRuleFilter[]): string {
  if (!filters?.length) return "every row";
  return filters
    .map(
      (f) =>
        `${f.field} ${opText[f.op || "eq"]} ${f.values.length > 1 ? f.values.join(" or ") : f.values[0]}`,
    )
    .join(" and ");
}

// alertRuleSummary says in one line what a rule watches.
export function alertRuleSummary(rule: AlertRuleView): string {
  const a = rule.applied;
  const group = rule.group_by ? `, per ${rule.group_by}` : "";
  if (rule.builtin === "deprecated_model_traffic")
    return "Deprecated models that still received requests in the last 30 days";
  if (rule.builtin)
    return `Last 24 h of ${a.metric} at ${a.multiplier}× the ${a.baseline_days}-day daily baseline and ${a.minimum_increase} above it${group}`;
  if (a.mode === "realtime")
    return `Each ${a.signal === "spans" ? "span" : a.signal === "prompts" ? "prompt event" : "request"} where ${alertFilterText(rule.filters)}${group}`;
  return `${a.metric} ${opText[a.operator || "gte"]} ${a.threshold} over ${a.window} of ${a.signal} where ${alertFilterText(rule.filters)}${group}`;
}

export function alertRuleTiming(rule: AlertRuleView): string {
  const a = rule.applied;
  if (a.mode === "realtime") return "As traffic arrives";
  return a.schedule ? `Cron ${a.schedule} (UTC)` : `Every ${a.every}`;
}

export function alertOwner(v: {
  scope: AlertScope;
  team_id?: string;
  organization_id?: string;
}): string {
  if (v.scope === "team") return `Team ${v.team_id}`;
  if (v.scope === "organization") return `Organization ${v.organization_id}`;
  return "Global";
}

// alertChannelsFor lists the channels a rule of the given scope may take.
// A session with every scope gets each channel's owner lists and offers a
// channel to a team or organization rule only when that owner is listed (a
// team also when the channel lists some organization: the server checks
// the team's own); a scoped session gets only what is open to it.
export function alertChannelsFor(
  channels: AlertChannelChoice[],
  scope: AlertScope,
  team: string,
  organization = "",
): AlertChannelChoice[] {
  return channels.filter((ch) => {
    if (scope === "global") return ch.global;
    if (ch.global)
      return scope === "organization"
        ? (ch.rule_organizations ?? []).includes(organization)
        : (ch.rule_teams ?? []).includes(team) ||
            (ch.rule_organizations ?? []).length > 0;
    return scope === "organization" ? ch.organization : ch.teams.includes(team);
  });
}

// alertLogFilters turns an alert into the request log filters that show
// what it matched: its team, its window and the exact filters the log
// page has (model, provider, operation, one status code).
export function alertLogFilters(alert: Alert): Record<string, string> {
  const out: Record<string, string> = {};
  const d = alert.detail;
  if (alert.team_id) out.team = alert.team_id;
  const pick = (field: string, value: string) => {
    if (field === "team" && !out.team) out.team = value;
    if (field === "model" || field === "provider" || field === "operation")
      out[field] = value;
    if (field === "status") out.status_code = value;
    if (field === "key_id") out.key_id = value;
    if (field === "principal") out.principal = value;
  };
  for (const f of d.filters ?? [])
    if ((f.op || "eq") === "eq" && f.values.length === 1)
      pick(f.field, f.values[0]);
  if (d.group_by && d.group) pick(d.group_by, d.group);
  if (d.window_from && d.window_to) {
    out.range = "custom";
    out.from = d.window_from;
    // The log window is half open: include the last matched row.
    out.to = new Date(new Date(d.window_to).getTime() + 1000).toISOString();
  }
  return out;
}

export function alertValueText(metric: string | undefined, v: number): string {
  if (metric === "error_rate") return `${(v * 100).toFixed(1)}%`;
  if (metric === "spend_usd") return `$${v.toFixed(v < 10 ? 4 : 2)}`;
  if (metric?.endsWith("_latency_ms")) return `${Math.round(v)} ms`;
  return Number.isInteger(v) ? String(v) : v.toFixed(2);
}

export const alertMuteChoices = [
  ["1h", "1 hour"],
  ["8h", "8 hours"],
  ["24h", "1 day"],
  ["168h", "7 days"],
] as const;

// The prompts signal's fields when the catalog does not offer it (the
// flag turned off while a stored rule is edited), so the editor still
// shows the rule.
export const promptSignalFallback = {
  fields: [
    { name: "event", numeric: false, group: true },
    { name: "prompt_id", numeric: false, group: true },
    { name: "team", numeric: false, group: true },
    { name: "path", numeric: false, group: true },
    { name: "revision", numeric: true, group: false },
  ],
  metrics: [] as string[],
};
