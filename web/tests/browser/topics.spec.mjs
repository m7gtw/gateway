import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, openFold } from "./fixtures.mjs";

// The Topics screen. The maps with their states and actions, the
// table, treemap and scatter of a facet, one topic (with summary text
// hidden for a reader without the content permission), the new map dialog
// with its estimate, the facets, the findings, the settings form and the
// topic chips of a trace. Geometry is checked at 1440 and 390 px with an
// overflow probe per container.

const team = fixtures.teams[0].id;
const start = Date.parse("2026-11-25T10:00:00Z");
const at = (ms) => new Date(start + ms).toISOString();
const TRACE = "d".repeat(32);

const map = (id, extra = {}) => ({
  id,
  scope: "team",
  team_id: team,
  name: `Map ${id}`,
  kind: "live",
  unit: "trace",
  filter: "",
  sample_rate: 1,
  facets: ["intent", "sentiment", "signals"],
  small_sample: false,
  summarise_new: 0,
  status: "active",
  last_fit_at: at(-3600000),
  next_refit_at: at(64800000),
  new_summaries: 12,
  created_at: at(-864000000),
  updated_at: at(-3600000),
  can_manage: true,
  ...extra,
});
const maps = [
  map("map-live", {
    name: "Support traffic with a deliberately long name to wrap on a phone",
    filter: 'model:chat* -origin:evaluation tag.env:"production-eu-west"',
    sample_rate: 0.25,
  }),
  map("map-snap", {
    name: "October snapshot",
    kind: "snapshot",
    status: "complete",
    facets: ["intent"],
    window_from: "2026-10-01T00:00:00Z",
    window_to: "2026-10-31T00:00:00Z",
    summarise_new: 1000,
    next_refit_at: undefined,
  }),
  map("map-provider", {
    name: "Agent runs",
    unit: "run",
    status: "paused_provider",
    status_reason: "provider_refused: the naming model call was refused (401)",
    facets: ["intent"],
  }),
  map("map-budget", {
    name: "Sessions",
    unit: "session",
    status: "paused_budget",
    status_reason: "the daily budget of US$1 was reached",
    facets: ["intent"],
    can_manage: false,
  }),
];
const mapDetail = (m) => ({
  ...m,
  units: { pending: 14, done: 4200, skipped: 31, failed: 2 },
  assignments: {
    intent: { assigned: 3900, outliers: 300, mapped: 3600, online: 600 },
  },
  spend: {
    state: "partial",
    known_usd: "0.412300000000",
    requests: 4300,
    unvalued_requests: 12,
  },
});

const metric = (id, units, extra = {}) => ({
  topic_id: id,
  units,
  traces: units,
  cost_usd: (units * 0.0012).toFixed(12),
  duration_p50_us: 800000,
  duration_p95_us: 2400000 + units * 1000,
  errors: Math.round(units / 20),
  input_tokens: units * 900,
  output_tokens: units * 210,
  eval_passed: units,
  eval_failed: Math.round(units / 10),
  ...extra,
});
const topic = (id, name, units, extra = {}) => ({
  id,
  map_id: "map-live",
  facet: "intent",
  facet_version: 1,
  kind: "cluster",
  name,
  description: `Requests about ${name.toLowerCase()}.`,
  name_pinned: false,
  named: true,
  member_count: units,
  run_id: "run-1",
  version: 1,
  findings_muted: false,
  first_seen_at: at(-864000000),
  updated_at: at(-3600000),
  metrics: metric(id, units),
  previous: metric(id, Math.round(units / 2)),
  share: units / 1000,
  new: false,
  pass_rate: 0.9,
  ...extra,
});
// The topic's name is model output over the caller's content: markup in it
// must stay text.
const xssName = 'Refund <img src=x onerror="window.__xss=1"> requests';
const topics = [
  topic("tp_refunds", xssName, 400, { name_pinned: true }),
  topic("tp_billing", "Billing", 300, { kind: "group" }),
  topic("tp_invoices", "Invoice copies", 180, { parent_id: "tp_billing" }),
  topic("tp_cards", "Card declined", 120, { parent_id: "tp_billing" }),
  topic("tp_login", "Login trouble", 150, {
    new: true,
    previous: undefined,
    first_seen_at: at(-3600000),
  }),
  topic("tp_export", "Data export", 90, { pass_rate: undefined }),
  topic("tp_api", "API limits", 40, {
    metrics: metric("tp_api", 40, { cost_usd: undefined }),
  }),
  topic("tp_misc", "Shipping status with an unusually long topic name", 20),
  topic("tp_quiet", "Quiet topic", 0, { metrics: undefined, share: 0 }),
];
const topicList = (costShown) => ({
  map_id: "map-live",
  facet: "intent",
  from: at(-604800000),
  to: at(0),
  topics: costShown
    ? topics
    : topics.map((t) =>
        t.metrics
          ? { ...t, metrics: { ...t.metrics, cost_usd: undefined } }
          : t,
      ),
  unassigned: metric("", 75),
  counts: { assigned: 3900, outliers: 300, mapped: 3600, online: 600 },
  cost_shown: costShown,
  min_topic_members: 15,
});
const points = {
  facet: "intent",
  projection: "pca",
  truncated: false,
  points: [
    ...Array.from({ length: 40 }, (_, i) => ({
      team_id: team,
      unit_id: `unit-${i}`,
      topic_id: ["tp_refunds", "tp_invoices", "tp_login", "tp_misc"][i % 4],
      x: Math.cos(i) * 0.9,
      y: Math.sin(i * 1.7) * 0.9,
    })),
    ...Array.from({ length: 6 }, (_, i) => ({
      team_id: team,
      unit_id: `out-${i}`,
      topic_id: "",
      x: -0.95 + i * 0.3,
      y: 0.95 - i * 0.3,
    })),
  ],
};

const summaryRow = (unit, extra = {}) => ({
  team_id: team,
  unit_id: unit,
  unit_type: "trace",
  facet: "intent",
  state: "applicable",
  topic_id: "tp_refunds",
  assigned: true,
  origin: "fit",
  unit_start: at(-7200000),
  ...extra,
});
const summaryXSS =
  'Asks to refund order <b>4411</b> <img src=x onerror="window.__xss=1"> after a late delivery';
const summaries = (content, n, prefix) =>
  Array.from({ length: n }, (_, i) =>
    content
      ? summaryRow(`${prefix}-${i}`, {
          summary: i === 0 ? summaryXSS : `The user asks for a refund (${i})`,
          origin: i % 2 ? "online" : "fit",
        })
      : summaryRow(`${prefix}-${i}`, { content_hidden: true }),
  );
const detail = (content, costShown) => ({
  topic: {
    ...topics[0],
    description:
      "Customers asking for their money back after a late or wrong delivery.",
    metrics: costShown
      ? topics[0].metrics
      : { ...topics[0].metrics, cost_usd: undefined },
  },
  map: maps[0],
  query: "topic.id:tp_refunds",
  trend: Array.from({ length: 7 }, (_, i) => ({
    day: new Date(
      Date.parse("2026-11-19T00:00:00Z") + i * 86400000,
    ).toISOString(),
    units: 30 + i * 12,
  })),
  representatives: [
    ...summaries(content, 2, "rep"),
    summaryRow("rep-na", { state: "content_not_captured" }),
  ],
  deployments: [
    {
      model: "chat-default-with-a-long-versioned-identifier-2026-11",
      provider: "openai",
      requests: 320,
      ...(costShown
        ? { cost_usd: "0.400000000000", avg_cost_usd: "0.001250000000" }
        : {}),
      duration_p95_us: 2400000,
      errors: 8,
    },
    {
      model: "chat-fallback",
      provider: "anthropic",
      requests: 80,
      ...(costShown
        ? { cost_usd: "0.080000000000", avg_cost_usd: "0.001000000000" }
        : {}),
      duration_p95_us: 3100000,
      errors: 0,
    },
  ],
  parent: { id: "tp_billing", name: "Billing" },
  children: [{ id: "tp_cards", name: "Card declined", member_count: 120 }],
});

const facets = [
  {
    key: "intent",
    name: "Intent",
    version: 1,
    prompt: "State what the user is trying to get done.",
    builtin: true,
    always: true,
  },
  {
    key: "sentiment",
    name: "Sentiment",
    version: 1,
    prompt: "State how the user feels.",
    labels: ["Positive", "Neutral", "Negative"],
    builtin: true,
  },
  {
    key: "signals",
    name: "Signals",
    version: 1,
    model_free: true,
    builtin: true,
  },
  {
    key: "product_area",
    name: "Product area",
    version: 2,
    prompt: "Name the product area the request is about.",
    labels: ["Billing", "Shipping"],
    builtin: false,
    id: "facet-1",
    team_id: team,
    updated_at: at(-86400000),
  },
];

const findings = (enabled) => ({
  enabled,
  kinds: [
    {
      kind: "new_topic",
      source: "topics",
      impact: "units",
      summary: "A topic first seen in the window already holds many units.",
    },
    {
      kind: "uncached_prompts",
      source: "insights",
      impact: "recoverable spend",
      summary:
        "Large prompts of a model were sent repeatedly and none was read from the provider's prompt cache.",
    },
  ],
  thresholds: {
    interval: "15m0s",
    window: "24h0m0s",
    min_units: 20,
    spike_ratio: 2,
    severity: "warning",
    channels: [],
  },
  alerts: "Findings are alerts with source topics or insights",
});

const block = {
  summary_model: "chat-default",
  embedding_model: "embed-default",
  embedding_dimensions: 1536,
  naming_model: "chat-default",
  readiness_idle: "5m0s",
  refit: { schedule: "0 4 * * *", window_days: 30, min_summaries: 100 },
  budget_usd_per_day: 1,
  max_input_chars: 200000,
  max_maps_per_team: 5,
  max_topics_per_facet: 50,
  min_topic_members: 15,
  retention_days: 30,
  fit_max_summaries: 20000,
  setup_backfill: 500,
  snapshot_max_new_summaries: 1000,
  refresh_cooldown: "15m0s",
  label_split_min: 200,
  metric_topic_labels: 0,
  worker: { interval: "15s", batch_size: 20, concurrency: 4 },
  findings: {
    interval: "15m0s",
    window: "24h0m0s",
    min_units: 20,
    spike_ratio: 2,
    negative_share: 0.3,
    pass_rate_drop: 0.2,
    cache_prefix_tokens: 1024,
    large_tool_result_tokens: 4000,
    verbose_ratio: 4,
    tool_error_min: 5,
    retry_loop_min: 3,
    min_impact_usd: 0.01,
    severity: "warning",
    channels: [],
  },
};
const settingNames = [
  "summary_model",
  "embedding_model",
  "embedding_dimensions",
  "naming_model",
  "readiness_idle",
  "refit.schedule",
  "refit.window_days",
  "refit.min_summaries",
  "refresh_cooldown",
  "budget_usd_per_day",
  "max_input_chars",
  "max_maps_per_team",
  "max_topics_per_facet",
  "min_topic_members",
  "retention_days",
  "fit_max_summaries",
  "setup_backfill",
  "snapshot_max_new_summaries",
  "label_split_min",
  "metric_topic_labels",
  "worker.interval",
  "worker.batch_size",
  "worker.concurrency",
  "findings.interval",
  "findings.window",
  "findings.min_units",
  "findings.spike_ratio",
  "findings.negative_share",
  "findings.pass_rate_drop",
  "findings.cache_prefix_tokens",
  "findings.large_tool_result_tokens",
  "findings.verbose_ratio",
  "findings.tool_error_min",
  "findings.retry_loop_min",
  "findings.min_impact_usd",
  "findings.severity",
  "findings.channels",
];

const runs = [
  {
    id: "run-2",
    map_id: "map-live",
    kind: "refit",
    status: "succeeded",
    started_at: at(-3600000),
    finished_at: at(-3588000),
    detail: {
      facets: {
        intent: {
          cohort: 20000,
          topics: 14,
          new_topics: 2,
          retired: 1,
          outliers: 300,
          truncated: true,
          fit_ms: 900,
        },
        sentiment: {
          cohort: 12,
          topics: 3,
          new_topics: 0,
          retired: 0,
          outliers: 0,
          small_sample: true,
          fit_ms: 4,
        },
        signals: {
          cohort: 4,
          topics: 0,
          new_topics: 0,
          retired: 0,
          outliers: 0,
          skipped: "too_few_summaries",
          fit_ms: 0,
        },
      },
    },
  },
  {
    id: "run-1",
    map_id: "map-live",
    kind: "setup",
    status: "failed",
    error: "provider_refused: the naming model call was refused (401)",
    started_at: at(-90000000),
    finished_at: at(-89990000),
    detail: { facets: {} },
  },
];

const trace = {
  trace_id: TRACE,
  team_id: team,
  summary: {
    trace_id: TRACE,
    first_at: at(0),
    last_at: at(1200),
    root_span_id: "a000000000000001",
    root_request_id: "req-topic-1",
    root_name: "POST /v1/chat/completions",
    spans: 1,
    requests: 1,
    llm_calls: 1,
    tool_calls: 0,
    errors: 0,
    fell_back: false,
    cache_hits: 0,
    guardrail_flags: 0,
    dropped_spans: 0,
    cost_state: "none",
    models: ["chat-default"],
    origin: "app",
    updated_at: at(5000),
  },
  spans: [
    {
      trace_id: TRACE,
      span_id: "a000000000000001",
      trace_source: "gateway",
      request_id: "req-topic-1",
      kind: "request",
      name: "POST /v1/chat/completions",
      origin: "app",
      started_at: at(0),
      duration_us: 1200000,
      status: "ok",
      cost_state: "none",
      written_at: at(5000),
    },
  ],
  truncated: false,
  retained: false,
  valuation_shown: true,
  links: {},
  source: "database",
  evaluations: [],
};

async function setup(
  page,
  {
    width,
    flag = true,
    read = true,
    manage = true,
    configure = true,
    content = true,
    costShown = true,
    mapList = maps,
    modelsConfigured = true,
    locked = false,
    source = "yaml",
    findingsOn = true,
    customFacets = true,
    refreshStatus = 202,
    evaluators = false,
  } = {},
) {
  await page.setViewportSize({ width, height: 900 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    topics: flag,
    topics_findings: findingsOn,
    topics_custom_facets: customFacets,
    evals: true,
    span_store: true,
    trace_explorer: true,
    request_logs: true,
    usage_analytics: true,
    alert_rules: true,
    session_tracking: true,
    agent_recognition: false,
    organizations: false,
    // Evaluators: the draft opens the v2 editor.
    ...(evaluators
      ? {
          evaluators: true,
          evaluation_results: true,
          evaluation_tracing: true,
          eval_capture: true,
          trace_query: true,
        }
      : {}),
  });
  config.permissions = [
    ...new Set([
      ...config.permissions.filter(
        (p) => !p.startsWith("topics:") && !p.startsWith("content_"),
      ),
      "logs:read",
      "evals:read",
      "evals:manage",
      ...(evaluators ? ["evaluators:publish", "evaluators:test"] : []),
      "alert_rules:read",
      ...(read ? ["topics:read"] : []),
      ...(manage ? ["topics:manage"] : []),
      ...(configure ? ["topics:configure"] : []),
      ...(content ? ["content_sent:read"] : []),
    ]),
  ];
  const calls = {
    topics: [],
    writes: [],
    summaries: [],
    units: [],
    settings: 0,
  };
  let version = 7;
  let currentSource = source;
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    const method = route.request().method();
    const body = () => {
      try {
        return JSON.parse(route.request().postData() ?? "null");
      } catch {
        return null;
      }
    };
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/teams")
      return route.fulfill({ json: { data: fixtures.teams } });
    if (path.startsWith("/topics")) calls.topics.push(`${method} ${path}`);
    if (method !== "GET" && path.startsWith("/topics"))
      calls.writes.push({ method, path, body: body(), query: url.search });

    if (path === "/topics/maps" && method === "GET")
      return route.fulfill({
        json: {
          maps: mapList,
          max_maps_per_team: 5,
          models_configured: modelsConfigured,
          units: ["trace", "session", "run"],
        },
      });
    if (path === "/topics/maps/estimate") {
      const b = body();
      if ((b.filter ?? "").includes("nope:"))
        return route.fulfill({
          status: 400,
          json: {
            error: {
              code: "invalid_query",
              message: "filter: unknown field nope",
            },
          },
        });
      return route.fulfill({
        json: {
          window_from: at(-604800000),
          window_to: at(0),
          matching_units: 12000,
          sampled_units: 6000,
          sample_size: 50,
          per_unit: {
            transcript_tokens: 1800,
            instruction_tokens: 420,
            output_tokens: 120,
            embedding_tokens: 120,
          },
          model_free: false,
          cost: costShown
            ? {
                per_unit_usd: 0.000402,
                per_unit_with_cache_reads_usd: 0.00034,
                total_usd: 2.412,
                total_with_cache_reads_usd: 2.04,
                budget_usd_per_day: 1,
                basis: "the manual price of the summary model",
              }
            : null,
          note: "Token counts are the gateway's own figures of a sample of matching traces; no content is read and no model is called.",
        },
      });
    }
    if (path === "/topics/maps" && method === "POST")
      return route.fulfill({
        status: 201,
        json: map("map-new", { ...body(), status: "active" }),
      });
    const refresh = /^\/topics\/maps\/([^/]+)\/refresh$/.exec(path);
    if (refresh) {
      if (refreshStatus === 429)
        return route.fulfill({
          status: 429,
          json: {
            error: {
              code: "refresh_cooldown",
              message: "This map was refreshed recently; wait for the cooldown",
            },
          },
        });
      return route.fulfill({ status: 202, json: mapList[0] });
    }
    const mapRuns = /^\/topics\/maps\/([^/]+)\/runs$/.exec(path);
    if (mapRuns) return route.fulfill({ json: { runs } });
    const mapTopics = /^\/topics\/maps\/([^/]+)\/topics$/.exec(path);
    if (mapTopics) {
      const facet = url.searchParams.get("facet");
      const list = topicList(costShown);
      return route.fulfill({
        json:
          facet === "intent"
            ? list
            : { ...list, facet, topics: [], unassigned: null, counts: null },
      });
    }
    const mapPoints = /^\/topics\/maps\/([^/]+)\/points$/.exec(path);
    if (mapPoints) return route.fulfill({ json: points });
    const oneMap = /^\/topics\/maps\/([^/]+)$/.exec(path);
    if (oneMap) {
      if (method === "DELETE") return route.fulfill({ status: 204, body: "" });
      const m = mapList.find((x) => x.id === oneMap[1]) ?? mapList[0];
      if (method === "PATCH")
        return route.fulfill({ json: { ...m, ...body() } });
      return route.fulfill({ json: mapDetail(m) });
    }
    if (path === "/topics/facets")
      return route.fulfill({
        json: {
          facets: customFacets ? facets : facets.filter((f) => f.builtin),
          custom_facets: customFacets,
          max_per_team: 8,
        },
      });
    if (/^\/topics\/facets\/[^/]+$/.test(path)) {
      if (method === "DELETE") return route.fulfill({ status: 204, body: "" });
      return route.fulfill({ json: { ...facets[3], ...body() } });
    }
    if (path === "/topics/findings")
      return route.fulfill({ json: findings(findingsOn) });
    if (path === "/topics/settings") {
      if (method === "GET") {
        calls.settings++;
        return route.fulfill({
          json: {
            version,
            source: currentSource,
            topics: block,
            yaml: {},
            restart_required: false,
            applies_to: "next_worker_tick",
            embedding_lock: locked
              ? {
                  locked: true,
                  model: "embed-default",
                  dimensions: 1536,
                  summaries: 4200,
                }
              : { locked: false, model: "", dimensions: 0, summaries: 0 },
            flags: { topics: true },
          },
        });
      }
      if (body()?.version !== version)
        return route.fulfill({
          status: 409,
          json: {
            error: {
              code: "version_conflict",
              message: "The settings changed; reload before saving",
            },
          },
        });
      version++;
      currentSource = method === "PUT" ? "api" : "yaml";
      return route.fulfill({ json: { version } });
    }
    if (path === "/topics/reset")
      return route.fulfill({ json: { deleted_summaries: 4200 } });
    if (path === "/topics/summaries") {
      calls.summaries.push(Object.fromEntries(url.searchParams));
      const cursor = url.searchParams.get("cursor");
      return route.fulfill({
        json: {
          summaries: summaries(content, cursor ? 2 : 3, cursor ? "more" : "m"),
          next_cursor: cursor ? "" : "cursor-2",
        },
      });
    }
    if (path === "/topics/units") {
      calls.units.push(Object.fromEntries(url.searchParams));
      return route.fulfill({
        json: {
          topics: [
            {
              map_id: "map-live",
              map_name: "Support traffic",
              facet: "intent",
              topic_id: "tp_refunds",
              topic_name: "Refund requests",
            },
            {
              map_id: "map-live",
              map_name: "Support traffic",
              facet: "sentiment",
              outlier: true,
            },
          ],
        },
      });
    }
    const topicDataset = /^\/topics\/([^/]+)\/dataset$/.exec(path);
    if (topicDataset)
      return route.fulfill({
        headers: {
          "X-Topic-Units-Skipped": "2",
          "content-type": "application/json",
        },
        body: JSON.stringify({ added: 3, items: [] }),
      });
    const topicEvaluator = /^\/topics\/([^/]+)\/evaluator$/.exec(path);
    if (topicEvaluator)
      return route.fulfill({
        json: {
          evaluator: {
            team_id: team,
            name: "topic refund requests",
            prompt:
              'The request below belongs to the topic "Refund requests". Decide whether the answer handles it well.\n\nRequest:\n{{input}}\n\nAnswer:\n{{output}}\n',
            output: { data_type: "boolean" },
          },
          rule_filter: { query: 'topic.intent:"Refund requests"' },
          note: "A rule with this filter judges a request when its unit is assigned to the topic, not when the request is captured.",
        },
      });
    const topicMerge = /^\/topics\/([^/]+)\/merge$/.exec(path);
    if (topicMerge) return route.fulfill({ json: topics[2] });
    const oneTopic = /^\/topics\/([^/]+)$/.exec(path);
    if (oneTopic) {
      if (method === "PATCH")
        return route.fulfill({ json: { ...topics[0], ...body() } });
      if (oneTopic[1] === "tp_gone")
        return route.fulfill({
          status: 404,
          json: { error: { code: "not_found", message: "Not found" } },
        });
      return route.fulfill({ json: detail(content, costShown) });
    }
    if (path === "/evals/datasets")
      return route.fulfill({
        json: {
          data: [
            { id: "ds-1", team_id: team, name: "Refund cases", item_count: 4 },
            { id: "ds-2", team_id: "team-other", name: "Other team's set" },
          ],
        },
      });
    if (path === `/traces/${TRACE}`) return route.fulfill({ json: trace });
    if (path === `/traces/${TRACE}/records`)
      return route.fulfill({
        json: {
          trace_id: TRACE,
          scope: url.searchParams.get("scope") ?? "span",
          records: [],
          counts: { trace: 0, span: 0 },
          truncated: false,
        },
      });
    if (path === "/traces/fields" || path === "/query/fields")
      return route.fulfill({
        json: {
          fields: [],
          evaluation_fields: [],
          syntax: [],
          examples: [],
        },
      });
    if (evaluators && path === "/evals/evaluators/preview")
      return route.fulfill({
        json: {
          scope: "span",
          filter: body()?.evaluator?.filter ?? "",
          unit: "spans",
          matches: { "24h": 3, "7d": 12 },
          targets: [],
          query_scope: "spans",
          matching_query: body()?.evaluator?.filter ?? "",
          sampled_weekly: 12,
          captured_7d: 12,
          cost: { basis: "none" },
          warnings: [],
        },
      });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  return calls;
}

// overflow probes the page and each named container for horizontal
// overflow: scrollWidth alone on the document misses a clipped child.
async function overflow(page, selectors) {
  return page.evaluate((list) => {
    const out = {
      page: document.documentElement.scrollWidth - window.innerWidth,
    };
    for (const sel of list) {
      const el = document.querySelector(sel);
      if (!el) {
        out[sel] = "missing";
        continue;
      }
      const r = el.getBoundingClientRect();
      out[sel] = Math.max(
        0,
        Math.round(r.right - window.innerWidth),
        Math.round(-r.left),
      );
    }
    return out;
  }, selectors);
}
function expectNoOverflow(o) {
  for (const [name, value] of Object.entries(o))
    expect(value, `overflow of ${name}`).toBeLessThanOrEqual(1);
}

const evalsEntry = (page) =>
  page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Evals", exact: true });
const topicsTab = (page) =>
  page
    .getByRole("tablist", { name: "Evals views" })
    .getByRole("tab", { name: "Topics", exact: true });
const writesOf = (calls, method, path) =>
  calls.writes.filter((w) => w.method === method && w.path === path);

test.describe("topics: menu and gating", () => {
  test("the flag off hides the tab and names the flag", async ({ page }) => {
    const calls = await setup(page, { width: 1440, flag: false });
    await page.goto("/ui/#/evals");
    await expect(evalsEntry(page)).toBeVisible();
    await expect(
      page.getByRole("tablist", { name: "Evals views" }),
    ).toHaveCount(0);
    await page.goto("/ui/#/topics");
    // A flag-gated screen names its flag, never a blank page.
    await expect(
      page.getByText(/Topics are turned off.*topics feature/),
    ).toBeVisible();
    await expect(page.getByRole("list", { name: "Topic maps" })).toHaveCount(0);
    expect(calls.topics).toHaveLength(0);
  });

  test("the flag on puts Topics under the Evals menu", async ({ page }) => {
    const calls = await setup(page, { width: 1440 });
    await page.goto("/ui/#/evals");
    await expect(topicsTab(page)).toBeVisible();
    // No entry of its own in the menu: it is a view of Evals.
    await expect(
      page
        .locator(".sidebar nav")
        .getByRole("button", { name: "Topics", exact: true }),
    ).toHaveCount(0);
    await topicsTab(page).click();
    await expect(page).toHaveURL(/#\/topics$/);
    await expect(topicsTab(page)).toHaveAttribute("aria-selected", "true");
    await expect(evalsEntry(page)).toHaveClass(/active/);
    await expect(page.getByRole("list", { name: "Topic maps" })).toBeVisible();
    expect(calls.topics).toContain("GET /topics/maps");
  });

  test("a session without topics:read does not get the screen", async ({
    page,
  }) => {
    const calls = await setup(page, {
      width: 1440,
      read: false,
      manage: false,
      configure: false,
    });
    await page.goto("/ui/#/evals");
    await expect(evalsEntry(page)).toBeVisible();
    await expect(
      page.getByRole("tablist", { name: "Evals views" }),
    ).toHaveCount(0);
    await page.goto("/ui/#/topics");
    await expect(
      page.getByText("This page is outside your console permissions"),
    ).toBeVisible();
    expect(calls.topics).toHaveLength(0);
  });
});

test.describe("topics: maps", () => {
  for (const width of [1440, 390]) {
    test(`empty state at ${width}px`, async ({ page }) => {
      await setup(page, { width, mapList: [], modelsConfigured: false });
      await page.goto("/ui/#/topics");
      await expect(page.getByText("No topic map yet")).toBeVisible();
      await expect(
        page.getByText(/estimates what it would read and cost/),
      ).toBeVisible();
      // What to configure first is said, by the names of the settings.
      const warning = page.locator(".topics-callout.is-warning");
      await expect(warning).toContainText("summary_model");
      await expect(warning).toContainText("embedding_model");
      await expect(
        page.getByRole("button", { name: "New live map" }),
      ).toBeVisible();
      await expect(
        page.getByRole("button", { name: "New snapshot" }),
      ).toBeVisible();
      await expect(page.getByRole("region", { name: "Topics" })).toHaveCount(0);
      expectNoOverflow(
        await overflow(page, [".topics-page", ".topics-empty", ".topics-head"]),
      );
    });

    test(`map list, statuses and actions at ${width}px`, async ({ page }) => {
      const calls = await setup(page, { width });
      await page.goto("/ui/#/topics");
      const list = page.getByRole("list", { name: "Topic maps" });
      const cards = list.locator(".topics-map");
      await expect(cards).toHaveCount(4);
      await expect(cards.nth(0)).toHaveAttribute("aria-pressed", "true");
      await expect(cards.nth(0)).toContainText("LIVE");
      await expect(cards.nth(0)).toContainText("Active");
      await expect(cards.nth(0)).toContainText(`Team ${team}`);
      await expect(cards.nth(0)).toContainText("unit: trace");
      await expect(cards.nth(0)).toContainText("sample 25%");
      await expect(cards.nth(0)).toContainText("tag.env:");
      await expect(cards.nth(1)).toContainText("SNAPSHOT");
      await expect(cards.nth(1)).toContainText("Complete");
      await expect(cards.nth(1)).toContainText("No filter");
      await expect(cards.nth(2)).toContainText("Paused: provider");
      // The reason the server kept is shown, not only the state.
      await expect(cards.nth(2)).toContainText(
        "the naming model call was refused (401)",
      );
      await expect(cards.nth(3)).toContainText("Paused: budget");
      await expect(cards.nth(3)).toContainText("daily budget of US$1");

      // The selected map: counts and spend from its own read.
      const panel = page.getByRole("region", { name: "Selected map" });
      const facts = panel.getByLabel("Map facts");
      await expect(facts).toContainText(
        "4,200 summarised · 14 pending · 31 skipped · 2 failed",
      );
      await expect(facts).toContainText("US$0.4123 (partial)");
      await expect(facts).toContainText("Last fit");
      await expect(facts).toContainText("Next refit");
      await expect(panel.getByRole("button", { name: "Resume" })).toHaveCount(
        0,
      );

      await panel.getByRole("button", { name: "Refresh" }).click();
      await expect(page.getByRole("status")).toContainText(
        "A fit was requested",
      );
      expect(
        writesOf(calls, "POST", "/topics/maps/map-live/refresh"),
      ).toHaveLength(1);

      await panel.getByRole("button", { name: "Pause" }).click();
      await expect(page.getByRole("status")).toContainText("paused");
      expect(writesOf(calls, "PATCH", "/topics/maps/map-live")[0].body).toEqual(
        { status: "paused" },
      );

      // Run history, with what each fit did per facet.
      const history = panel.locator(".topics-runs");
      await history.locator("summary").click();
      const fits = history.getByRole("list", { name: "Fits of this map" });
      await expect(fits.locator(":scope > li")).toHaveCount(2);
      const facetsTable = history.getByRole("table", {
        name: "Facets of run run-2",
      });
      const intent = facetsTable.getByRole("row").filter({ hasText: "intent" });
      await expect(intent).toContainText("20,000");
      await expect(intent).toContainText("300");
      await expect(intent).toContainText("truncated to the newest summaries");
      await expect(
        facetsTable.getByRole("row").filter({ hasText: "sentiment" }),
      ).toContainText("small sample");
      await expect(
        facetsTable.getByRole("row").filter({ hasText: "signals" }),
      ).toContainText("skipped: too few summaries");
      await expect(fits.locator(":scope > li").nth(1)).toContainText(
        "the naming model call was refused (401)",
      );
      expectNoOverflow(
        await overflow(page, [
          ".topics-page",
          ".topics-maps",
          ".topics-selected",
          ".topics-runs",
          ".topics-selected-actions",
        ]),
      );

      // A paused map is resumed; a snapshot has neither action.
      await cards.nth(2).click();
      await expect(page).toHaveURL(/map=map-provider/);
      await expect(panel.locator(".topics-callout")).toContainText(
        "Paused: provider: provider_refused",
      );
      await expect(panel.getByRole("button", { name: "Resume" })).toBeVisible();
      await expect(panel.getByRole("button", { name: "Refresh" })).toHaveCount(
        0,
      );
      await cards.nth(1).click();
      await expect(panel.getByRole("button", { name: "Pause" })).toHaveCount(0);
      await expect(panel.getByRole("button", { name: "Resume" })).toHaveCount(
        0,
      );
      await expect(panel.getByLabel("Map facts")).toContainText("Window");
      // A map the session does not manage has no action at all.
      await cards.nth(3).click();
      await expect(panel.getByRole("button")).toHaveCount(0);

      // Delete asks first.
      await cards.nth(1).click();
      await panel.getByRole("button", { name: "Delete" }).click();
      const confirm = page.getByRole("alertdialog", { name: "Delete map" });
      await expect(confirm).toContainText("October snapshot");
      await expect(confirm).toContainText("cannot be undone");
      expect(writesOf(calls, "DELETE", "/topics/maps/map-snap")).toHaveLength(
        0,
      );
      expectNoOverflow(await overflow(page, [".topics-dialog"]));
      await confirm.getByRole("button", { name: "Delete map" }).click();
      await expect(confirm).toHaveCount(0);
      expect(writesOf(calls, "DELETE", "/topics/maps/map-snap")).toHaveLength(
        1,
      );
    });
  }

  test("a refresh inside the cooldown says so", async ({ page }) => {
    await setup(page, { width: 1440, refreshStatus: 429 });
    await page.goto("/ui/#/topics");
    await page
      .getByRole("region", { name: "Selected map" })
      .getByRole("button", { name: "Refresh" })
      .click();
    await expect(page.getByRole("alert")).toContainText(
      "Wait for the cooldown (refresh_cooldown in the settings)",
    );
  });

  test("a reader without topics:manage has no map action", async ({ page }) => {
    await setup(page, { width: 1440, manage: false, configure: false });
    await page.goto("/ui/#/topics");
    await expect(page.locator(".topics-map")).toHaveCount(4);
    await expect(
      page.getByRole("button", { name: "New live map" }),
    ).toHaveCount(0);
    await expect(
      page
        .getByRole("region", { name: "Selected map" })
        .getByRole("button", { name: /Refresh|Pause|Delete/ }),
    ).toHaveCount(0);
  });
});

test.describe("topics: table, treemap and scatter", () => {
  for (const width of [1440, 390]) {
    test(`the three views at ${width}px`, async ({ page }) => {
      await setup(page, { width });
      await page.goto("/ui/#/topics");
      const explorer = page.getByRole("region", { name: "Topics" });
      const facetTabs = explorer.getByRole("tablist", { name: "Facets" });
      await expect(facetTabs.getByRole("tab")).toHaveText([
        "Intent",
        "Sentiment",
        "Signals",
      ]);
      const table = explorer.getByRole("table", { name: "Topics of intent" });
      const rows = table.locator(".topics-row");
      await expect(rows).toHaveCount(9);
      // The default order is by units; children sit under their parent.
      await expect(rows.locator(".topics-open")).toHaveText([
        xssName,
        "Billing",
        "Invoice copies",
        "Card declined",
        "Login trouble",
        "Data export",
        "API limits",
        "Shipping status with an unusually long topic name",
        "Quiet topic",
      ]);
      expect(await page.evaluate(() => window.__xss)).toBeUndefined();
      await expect(rows.nth(2)).toHaveAttribute("data-depth", "1");
      await expect(rows.nth(1)).toHaveAttribute("data-depth", "0");
      const indent = async (i) =>
        (await rows.nth(i).locator(".topics-open").boundingBox()).x;
      expect(await indent(2)).toBeGreaterThan((await indent(1)) + 10);
      await expect(rows.nth(0)).toContainText("pinned");
      await expect(rows.nth(1)).toContainText("group");
      await expect(rows.nth(4)).toContainText("NEW");
      await expect(rows.nth(4)).toContainText("new");
      // Units, share, spend, average cost, durations, rates, tokens, change.
      await expect(rows.nth(0)).toContainText("400");
      await expect(rows.nth(0)).toContainText("40.0%");
      await expect(rows.nth(0)).toContainText("US$0.48");
      await expect(rows.nth(0)).toContainText("US$0.0012");
      await expect(rows.nth(0)).toContainText("800.0 ms");
      await expect(rows.nth(0)).toContainText("2.80 s");
      await expect(rows.nth(0)).toContainText("5.0%");
      await expect(rows.nth(0)).toContainText("90.0%");
      await expect(rows.nth(0)).toContainText("444,000");
      await expect(rows.nth(0)).toContainText("+100%");
      // An unknown cost is said, never drawn as zero.
      await expect(rows.nth(6)).toContainText("Unknown");
      await expect(rows.nth(8).locator(".topics-td-units")).toHaveText("—");
      await expect(explorer.locator(".topics-window")).toContainText(
        "9 topics",
      );

      // Sorting by a column, both ways.
      const header = (name) =>
        table.getByRole("columnheader").filter({ hasText: name }).first();
      await header("Topic").getByRole("button").click();
      await expect(header("Topic")).toHaveAttribute("aria-sort", "ascending");
      await expect(rows.locator(".topics-open").first()).toHaveText(
        "API limits",
      );
      await header("Topic").getByRole("button").click();
      await expect(header("Topic")).toHaveAttribute("aria-sort", "descending");
      await expect(rows.locator(".topics-open").first()).toHaveText(
        "Shipping status with an unusually long topic name",
      );
      await header("p95").getByRole("button").click();
      await expect(rows.locator(".topics-open").first()).toHaveText(xssName);

      // The units outside every topic.
      await expect(table.locator(".is-unassigned")).toHaveCount(0);
      await explorer.getByRole("checkbox", { name: "Unassigned" }).check();
      const outside = table.locator(".is-unassigned");
      await expect(outside).toContainText("Outside every topic");
      await expect(outside).toContainText("75");
      await expect(outside).toContainText(
        "300 outliers of 4,200 units read since the map began",
      );
      await expect(explorer.locator(".topics-unassigned-line")).toContainText(
        "3,600 placed by the last fit, 600 assigned live since",
      );
      expectNoOverflow(
        await overflow(page, [
          ".topics-page",
          ".topics-explorer",
          ".topics-controls",
          ...(width === 390 ? [".topics-table", ".topics-row"] : []),
        ]),
      );
      if (width === 390) {
        // A card per topic: every figure is labelled and none is cut.
        const card = rows.first();
        const box = await card.boundingBox();
        expect(box.x).toBeGreaterThanOrEqual(0);
        expect(box.x + box.width).toBeLessThanOrEqual(391);
        for (const cell of await card.locator("[data-label]").all()) {
          const b = await cell.boundingBox();
          expect(b.x + b.width).toBeLessThanOrEqual(391);
        }
      }

      // Treemap: a tile per topic with units, sized by units or by spend.
      await explorer
        .getByRole("tablist", { name: "View" })
        .getByRole("tab", { name: "Treemap" })
        .click();
      await expect(page).toHaveURL(/view=treemap/);
      const tiles = explorer.locator(".topics-tile");
      // Leaves with units: the group and the quiet topic are not tiles.
      await expect(tiles).toHaveCount(7);
      await expect(
        explorer.getByRole("list", { name: "Topics by units" }),
      ).toBeVisible();
      const boxes = async () =>
        Promise.all((await tiles.all()).map((t) => t.boundingBox()));
      const map = await explorer.locator(".topics-treemap").boundingBox();
      const before = await boxes();
      let area = 0;
      for (const b of before) {
        expect(b.x).toBeGreaterThanOrEqual(map.x - 1);
        expect(b.x + b.width).toBeLessThanOrEqual(map.x + map.width + 1);
        expect(b.y + b.height).toBeLessThanOrEqual(map.y + map.height + 1);
        area += b.width * b.height;
      }
      // The tiles fill the map (less the gaps between them).
      expect(area).toBeGreaterThan(map.width * map.height * 0.85);
      // The largest topic has the largest tile.
      expect(before[0].width * before[0].height).toBeGreaterThan(
        before[1].width * before[1].height,
      );
      await explorer
        .getByRole("tablist", { name: "Treemap sized by" })
        .getByRole("tab", { name: "By spend" })
        .click();
      // The topic with an unknown spend has no tile by spend.
      await expect(tiles).toHaveCount(6);
      await expect(
        explorer.getByRole("button", { name: /^Billing/ }),
      ).toHaveCount(0);
      const legend = explorer.getByRole("list", { name: "Legend" });
      await expect(legend.locator("li")).toHaveCount(6);
      await expect(legend).toContainText("3 other topics");
      // Five colors in the palette's order, then the neutral one.
      const swatches = await legend
        .locator(".topics-swatch")
        .evaluateAll((els) => els.map((e) => e.className));
      expect(swatches).toEqual(
        [0, 1, 2, 3, 4, 5].map((i) => `topics-swatch topics-series-${i}`),
      );
      const colors = await legend
        .locator(".topics-swatch")
        .evaluateAll((els) =>
          els.map((e) => getComputedStyle(e).backgroundColor),
        );
      expect(new Set(colors).size).toBe(6);
      expectNoOverflow(
        await overflow(page, [".topics-treemap", ".topics-legend"]),
      );

      // Scatter: the units the last fit placed.
      await explorer
        .getByRole("tablist", { name: "View" })
        .getByRole("tab", { name: "Scatter" })
        .click();
      await expect(explorer.locator(".topics-scatter-count")).toContainText(
        "46 mapped units",
      );
      await expect(explorer.locator(".topics-scatter-count")).toContainText(
        "units assigned live since that fit have no point",
      );
      const plot = explorer.getByRole("img", { name: /Scatter of 46 mapped/ });
      await expect(plot.locator("circle")).toHaveCount(46);
      await expect(plot.locator("circle.is-outlier")).toHaveCount(6);
      await expect(
        explorer.getByRole("list", { name: "Legend" }),
      ).toContainText("Outside every topic (6)");
      const frame = await plot.boundingBox();
      for (const c of await plot.locator("circle").all()) {
        const b = await c.boundingBox();
        expect(b.x).toBeGreaterThanOrEqual(frame.x - 1);
        expect(b.x + b.width).toBeLessThanOrEqual(frame.x + frame.width + 1);
        expect(b.y).toBeGreaterThanOrEqual(frame.y - 1);
        expect(b.y + b.height).toBeLessThanOrEqual(frame.y + frame.height + 1);
      }
      // An outlier is neutral, never a topic's color.
      const outlierFill = await plot
        .locator("circle.is-outlier")
        .first()
        .evaluate((e) => getComputedStyle(e).fill);
      expect(outlierFill).toBe("none");
      expectNoOverflow(
        await overflow(page, [
          ".topics-page",
          ".topics-scatter",
          ".topics-legend",
        ]),
      );

      // A facet with nothing fitted yet says why.
      await facetTabs.getByRole("tab", { name: "Sentiment" }).click();
      await explorer
        .getByRole("tablist", { name: "View" })
        .getByRole("tab", { name: "Table" })
        .click();
      await explorer.getByRole("checkbox", { name: "Unassigned" }).uncheck();
      await expect(
        explorer.getByText("No topic in this facet yet"),
      ).toBeVisible();
      await expect(explorer.locator(".topics-empty")).toContainText(
        "at least 15 units",
      );
    });
  }

  test("a tile and a dot open their topic", async ({ page }) => {
    await setup(page, { width: 1440 });
    await page.goto("/ui/#/topics?map=map-live&facet=intent&view=treemap");
    await page.locator(".topics-tile").first().click();
    await expect(page).toHaveURL(/#\/topics\/tp_refunds\?/);
    await expect(page.getByRole("heading", { level: 2 })).toHaveText(xssName);
    await page.goBack();
    await expect(page.locator(".topics-tile")).toHaveCount(7);
    await page.goto("/ui/#/topics?map=map-live&facet=intent&view=scatter");
    await page
      .getByRole("list", { name: "Legend" })
      .getByRole("link")
      .first()
      .click();
    await expect(page).toHaveURL(/#\/topics\/tp_refunds\?/);
  });

  test("cost columns are left out when the server shows no cost", async ({
    page,
  }) => {
    await setup(page, { width: 1440, costShown: false });
    await page.goto("/ui/#/topics");
    const table = page.getByRole("table", { name: "Topics of intent" });
    await expect(table.locator(".topics-row")).toHaveCount(9);
    await expect(table.getByRole("columnheader")).toHaveText([
      "Topic",
      "Units",
      "Share",
      "p50",
      "p95",
      "Error rate",
      "Pass rate",
      "Tokens",
      "Change",
    ]);
    await expect(table).not.toContainText("US$");
    await expect(page.locator(".topics-window")).toContainText(
      "costs are not shown to your role",
    );
    await page
      .getByRole("tablist", { name: "View" })
      .getByRole("tab", { name: "Treemap" })
      .click();
    await expect(
      page.getByRole("tablist", { name: "Treemap sized by" }),
    ).toHaveCount(0);
  });
});

test.describe("topics: one topic", () => {
  for (const width of [1440, 390]) {
    test(`detail and actions at ${width}px`, async ({ page }) => {
      const calls = await setup(page, { width });
      await page.goto("/ui/#/topics/tp_refunds?map=map-live&facet=intent");
      await expect(page.getByRole("heading", { level: 2 })).toHaveText(xssName);
      const head = page.locator(".topic-head");
      await expect(head).toContainText("TOPIC · intent");
      await expect(head).toContainText("name pinned");
      await expect(head).toContainText("Customers asking for their money back");
      const facts = page.locator(".topic-facts");
      await expect(facts).toContainText("40.0%");
      await expect(facts).toContainText("US$0.48");
      await expect(facts).toContainText("800.0 ms / 2.80 s");
      await expect(facts).toContainText("+100%");

      const related = page.getByRole("region", { name: "Related topics" });
      await expect(
        related.getByRole("link", { name: "Billing" }),
      ).toHaveAttribute("href", /#\/topics\/tp_billing/);
      await expect(
        related.getByRole("list", { name: "Child topics" }),
      ).toContainText("Card declined120 units");

      const trend = page.getByRole("list", { name: "Units per day" });
      await expect(trend.locator("li")).toHaveCount(7);
      await expect(trend.locator("li").last()).toContainText("102");

      // The summaries: text for a reader with the content permission, as
      // text (markup in it is not markup).
      const reps = page.getByRole("region", {
        name: "Representative summaries",
      });
      await expect(reps.locator("li")).toHaveCount(3);
      await expect(reps.locator("li").first()).toContainText(
        "Asks to refund order <b>4411</b>",
      );
      await expect(reps.locator("li").nth(2)).toContainText(
        "Content was not captured for this unit",
      );
      expect(await page.evaluate(() => window.__xss)).toBeUndefined();
      await expect(reps.locator("img")).toHaveCount(0);

      const deployments = page.getByRole("table", {
        name: "Topic by deployment",
      });
      await expect(deployments.locator(".topics-row")).toHaveCount(2);
      const first = deployments.locator(".topics-row").first();
      await expect(first).toContainText("openai");
      await expect(first).toContainText("320");
      await expect(first).toContainText("US$0.00125");
      await expect(first).toContainText("2.40 s");
      await expect(first).toContainText("8 (2.5%)");

      // Members, by cursor pages.
      const members = page.getByRole("region", { name: "Units in this topic" });
      await expect(members.locator("li")).toHaveCount(3);
      expect(calls.summaries[0]).toMatchObject({
        map: "map-live",
        facet: "intent",
        topic: "tp_refunds",
      });
      await members.getByRole("button", { name: "Load more" }).click();
      await expect(members.locator("li")).toHaveCount(5);
      expect(calls.summaries[1].cursor).toBe("cursor-2");
      await expect(
        members.getByRole("button", { name: "Load more" }),
      ).toHaveCount(0);
      await expect(members).toContainText("assigned live");
      expectNoOverflow(
        await overflow(page, [
          ".topic-detail",
          ".topic-head",
          ".topic-actions",
          ".topic-facts",
          ".topic-trend",
          ".topic-summaries",
          ...(width === 390 ? [".topic-deployments .topics-row"] : []),
        ]),
      );

      // Add to dataset: only the map's team's datasets, the added and the
      // skipped counts.
      const actions = page.getByRole("group", { name: "Topic actions" });
      await actions.getByRole("button", { name: "Add to dataset" }).click();
      const dataset = page.getByRole("dialog", {
        name: "Add topic to dataset",
      });
      await expect(dataset.getByRole("combobox").locator("option")).toHaveText([
        "Refund cases",
      ]);
      expectNoOverflow(await overflow(page, [".topics-dialog"]));
      await dataset.getByRole("button", { name: "Add", exact: true }).click();
      await expect(dataset).toHaveCount(0);
      await expect(page.locator(".topics-notice")).toHaveText(
        "3 items added to the dataset; 2 units were skipped (no captured content you can import).",
      );
      expect(
        writesOf(calls, "POST", "/topics/tp_refunds/dataset")[0].body,
      ).toEqual({ dataset_id: "ds-1", limit: 25, include_output: true });

      // Create evaluator: the draft and the rule filter, each with a copy.
      await actions.getByRole("button", { name: "Create evaluator" }).click();
      const draft = page.getByRole("dialog", { name: "Evaluator draft" });
      await expect(draft.getByLabel("Judge prompt")).toContainText(
        'belongs to the topic "Refund requests"',
      );
      await expect(draft.getByLabel("Rule filter")).toHaveText(
        'topic.intent:"Refund requests"',
      );
      await expect(
        draft.getByRole("button", { name: "Copy prompt" }),
      ).toBeVisible();
      await expect(
        draft.getByRole("button", { name: "Copy filter" }),
      ).toBeVisible();
      await expect(draft).toContainText("Nothing is saved yet");
      expectNoOverflow(await overflow(page, [".topics-dialog"]));
      await draft.getByRole("button", { name: "Close" }).click();

      // Rename or pin.
      await actions.getByRole("button", { name: "Rename or pin" }).click();
      const rename = page.getByRole("dialog", { name: "Rename or pin topic" });
      await rename.locator('input[name="name"]').fill("Refund requests");
      await rename.locator('input[name="name_pinned"]').uncheck();
      await rename.getByRole("button", { name: "Save" }).click();
      await expect(rename).toHaveCount(0);
      expect(writesOf(calls, "PATCH", "/topics/tp_refunds")[0].body).toEqual({
        name: "Refund requests",
        description:
          "Customers asking for their money back after a late or wrong delivery.",
        name_pinned: false,
      });

      // Mute findings.
      await actions.getByRole("button", { name: "Mute findings" }).click();
      await expect(page.locator(".topics-notice")).toContainText("muted");
      expect(writesOf(calls, "PATCH", "/topics/tp_refunds")[1].body).toEqual({
        findings_muted: true,
      });

      // Merge: into another topic of the facet, never a group or itself.
      await actions.getByRole("button", { name: "Merge into…" }).click();
      const merge = page.getByRole("dialog", { name: "Merge topic" });
      const options = merge.getByRole("combobox").locator("option");
      await expect(options).toHaveCount(7);
      await expect(options.filter({ hasText: /^Billing$/ })).toHaveCount(0);
      await merge.getByRole("combobox").selectOption("tp_invoices");
      await merge.getByRole("button", { name: "Merge" }).click();
      await expect
        .poll(() => writesOf(calls, "POST", "/topics/tp_refunds/merge").length)
        .toBe(1);
      expect(
        writesOf(calls, "POST", "/topics/tp_refunds/merge")[0].body,
      ).toEqual({ into: "tp_invoices" });
      // The merged topic is gone: back on the list.
      await expect(page).toHaveURL(/#\/topics\?map=map-live&facet=intent$/);
      await expect(
        page.getByRole("list", { name: "Topic maps" }),
      ).toBeVisible();
    });

    test(`summary text is hidden without the content permission at ${width}px`, async ({
      page,
    }) => {
      await setup(page, {
        width,
        content: false,
        costShown: false,
        manage: false,
        configure: false,
      });
      await page.goto("/ui/#/topics/tp_refunds?map=map-live&facet=intent");
      await expect(page.getByRole("heading", { level: 2 })).toHaveText(xssName);
      const reps = page.getByRole("region", {
        name: "Representative summaries",
      });
      const hidden = reps.locator(".topics-summary.is-hidden");
      await expect(hidden).toHaveCount(2);
      await expect(hidden.first()).toHaveText(
        "Content hidden: reading it needs content_sent:read of this team",
      );
      // Never an empty cell, and never the text.
      for (const s of await page.locator(".topics-summary").all())
        expect((await s.innerText()).trim()).not.toBe("");
      await expect(page.locator(".topic-detail")).not.toContainText(
        "Asks to refund",
      );
      const members = page.getByRole("region", { name: "Units in this topic" });
      await expect(members.locator(".topics-summary.is-hidden")).toHaveCount(3);
      // No cost for a reader the server shows none to.
      await expect(page.locator(".topic-facts")).not.toContainText("Spend");
      await expect(
        page.getByRole("table", { name: "Topic by deployment" }),
      ).not.toContainText("Avg cost");
      // And no management action.
      const actions = page.getByRole("group", { name: "Topic actions" });
      await expect(
        actions.getByRole("button", { name: /Rename|Merge|Mute/ }),
      ).toHaveCount(0);
      await expect(
        actions.getByRole("button", { name: "Open in Traces" }),
      ).toBeVisible();
      expectNoOverflow(
        await overflow(page, [".topic-detail", ".topic-summaries"]),
      );
    });
  }

  test("Open in Traces carries the topic's query", async ({ page }) => {
    await setup(page, { width: 1440 });
    await page.goto("/ui/#/topics/tp_refunds?map=map-live&facet=intent");
    await page.getByRole("button", { name: "Open in Traces" }).click();
    await expect(page).toHaveURL(
      /#\/traces\?(.*&)?q=topic\.id(%3A|:)tp_refunds/,
    );
    await expect(
      page
        .locator(".sidebar nav")
        .getByRole("button", { name: "Traces", exact: true }),
    ).toHaveClass(/active/);
  });

  test("with evaluators the draft opens the editor with the topic in its filter", async ({
    page,
  }) => {
    await setup(page, { width: 1440, evaluators: true });
    await page.goto("/ui/#/topics/tp_refunds?map=map-live&facet=intent");
    await page.getByRole("button", { name: "Create evaluator" }).click();
    await page
      .getByRole("dialog", { name: "Evaluator draft" })
      .getByRole("button", { name: "Open in evaluator form" })
      .click();
    // A new evaluator in the v2 editor, not saved: its own address.
    await expect(page).toHaveURL(/#\/evals\/evaluators\/new$/);
    const values = () =>
      page
        .locator("textarea, input")
        .evaluateAll((els) => els.map((e) => e.value));
    await expect
      .poll(async () =>
        (await values()).some((v) => v.includes("belongs to the topic")),
      )
      .toBe(true);
    expect(await values()).toContain("topic refund requests");
    // The topic term joins the span evaluator's default filter.
    await expect
      .poll(async () =>
        (await values()).some(
          (v) =>
            v.startsWith("span.kind:request") &&
            v.includes('topic.intent:"Refund requests"'),
        ),
      )
      .toBe(true);
  });

  test("a topic that is gone says so", async ({ page }) => {
    await setup(page, { width: 1440 });
    await page.goto("/ui/#/topics/tp_gone");
    await expect(
      page.getByText("No topic with this ID is visible to you"),
    ).toBeVisible();
    await page.getByRole("link", { name: "All topics" }).click();
    await expect(page.getByRole("list", { name: "Topic maps" })).toBeVisible();
  });
});

test.describe("topics: new map", () => {
  for (const width of [1440, 390]) {
    test(`a live map is estimated before it is created at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, { width });
      await page.goto("/ui/#/topics");
      await page.getByRole("button", { name: "New live map" }).click();
      const dialog = page.getByRole("dialog", { name: "New live map" });
      const estimate = dialog.getByRole("button", { name: "Estimate" });
      const create = dialog.getByRole("button", { name: "Create" });
      // Nothing can be asked before the map has a name.
      await expect(estimate).toBeDisabled();
      await expect(create).toBeDisabled();
      await dialog.locator('input[name="name"]').fill("Checkout support");
      await expect(estimate).toBeEnabled();
      await expect(create).toBeDisabled();
      // Facets come from the server; a unit whose feature is off says so.
      await expect(dialog.locator('input[name="facets"]')).toHaveCount(4);
      await expect(
        dialog.locator('select[name="unit"] option[value="run"]'),
      ).toHaveAttribute("disabled", "");
      await expect(dialog.locator('select[name="unit"]')).toContainText(
        "needs agent_recognition",
      );
      await dialog.getByRole("checkbox", { name: /Sentiment/ }).check();
      await dialog.locator('input[name="sample_rate"]').fill("0.5");
      await dialog.locator('input[name="budget_usd_per_day"]').fill("2");
      await dialog.locator('input[name="small_sample"]').check();
      // A window belongs to a snapshot.
      await expect(dialog.locator('input[name="window_from"]')).toHaveCount(0);

      // A filter the server cannot read is its error, and no estimate.
      await dialog.locator('input[name="filter"]').fill("nope:1");
      await estimate.click();
      await expect(dialog.getByRole("alert")).toContainText(
        "unknown field nope",
      );
      await expect(create).toBeDisabled();
      await dialog.locator('input[name="filter"]').fill("model:chat*");
      await estimate.click();
      const result = dialog.getByRole("region", { name: "Estimate" });
      await expect(result).toContainText("Matching units12,000");
      await expect(result).toContainText("Units to summarise6,000");
      await expect(result).toContainText(
        "1,800 transcript + 420 instructions in, 120 out, 120 embedded",
      );
      await expect(result).toContainText("Cost per unit~US$0.000402");
      await expect(result).toContainText(
        "~US$2.412 (~US$2.04 with prompt-cache reads)",
      );
      await expect(result).toContainText("no model is called");
      await expect(create).toBeEnabled();
      expectNoOverflow(
        await overflow(page, [".topics-dialog", ".topics-estimate"]),
      );

      // A changed form makes the estimate stale.
      await dialog.locator('input[name="sample_rate"]').fill("0.25");
      await expect(result).toHaveCount(0);
      await expect(create).toBeDisabled();
      await estimate.click();
      await expect(create).toBeEnabled();
      expect(writesOf(calls, "POST", "/topics/maps")).toHaveLength(0);
      await create.click();
      await expect(dialog).toHaveCount(0);
      const sent = writesOf(calls, "POST", "/topics/maps")[0].body;
      expect(sent).toEqual({
        kind: "live",
        scope: "team",
        team_id: team,
        name: "Checkout support",
        unit: "trace",
        filter: "model:chat*",
        sample_rate: 0.25,
        facets: ["intent", "sentiment"],
        small_sample: true,
        budget_usd_per_day: 2,
      });
      // The estimate asked about the same map.
      expect(
        writesOf(calls, "POST", "/topics/maps/estimate").at(-1).body,
      ).toEqual(sent);
      await expect(page.getByRole("status")).toContainText(
        "Map Checkout support was created",
      );
    });
  }

  test("a snapshot takes a window", async ({ page }) => {
    const calls = await setup(page, { width: 1440, costShown: false });
    await page.goto("/ui/#/topics");
    await page.getByRole("button", { name: "New snapshot" }).click();
    const dialog = page.getByRole("dialog", { name: "New snapshot" });
    await dialog.locator('input[name="name"]').fill("Last week");
    await dialog.locator('input[name="window_from"]').fill("2026-11-10T00:00");
    await dialog.locator('input[name="window_to"]').fill("2026-11-17T00:00");
    await dialog.locator('input[name="summarise_new"]').fill("200");
    await dialog.getByRole("button", { name: "Estimate" }).click();
    // No cost for this reader: said, not left blank.
    await expect(
      dialog.getByRole("region", { name: "Estimate" }),
    ).toContainText("Not shown");
    await dialog.getByRole("button", { name: "Create" }).click();
    await expect
      .poll(() => writesOf(calls, "POST", "/topics/maps").length)
      .toBe(1);
    const sent = writesOf(calls, "POST", "/topics/maps")[0].body;
    expect(sent.kind).toBe("snapshot");
    expect(sent.summarise_new).toBe(200);
    expect(Date.parse(sent.window_to) - Date.parse(sent.window_from)).toBe(
      7 * 86400000,
    );
    expect(sent.budget_usd_per_day).toBeUndefined();
  });
});

test.describe("topics: facets and findings", () => {
  for (const width of [1440, 390]) {
    test(`facets and the custom facet editor at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, { width });
      await page.goto("/ui/#/topics?tab=facets");
      const list = page.getByRole("list", { name: "Facets" });
      await expect(list.locator(":scope > li")).toHaveCount(4);
      await expect(list.locator(":scope > li").nth(1)).toContainText(
        "Labels: Positive, Neutral, Negative",
      );
      await expect(list.locator(":scope > li").nth(2)).toContainText(
        "no model call",
      );
      const custom = list.locator(":scope > li").nth(3);
      await expect(custom).toContainText(`team ${team}`);
      await expect(custom).toContainText("version 2");
      await custom.getByRole("button", { name: "Edit" }).click();
      const form = formDialog(page, "Custom facet");
      await expect(form.locator('input[name="key"]')).toHaveValue(
        "product_area",
      );
      await form
        .locator('input[name="labels"]')
        .fill("Billing, Shipping, Login");
      expectNoOverflow(
        await overflow(page, [
          ".topics-page",
          ".topics-facet-list",
          ".topics-facet-form",
        ]),
      );
      await form.getByRole("button", { name: "Save facet" }).click();
      await expect
        .poll(
          () => writesOf(calls, "PUT", "/topics/facets/product_area").length,
        )
        .toBe(1);
      expect(
        writesOf(calls, "PUT", "/topics/facets/product_area")[0].body,
      ).toEqual({
        team_id: team,
        name: "Product area",
        prompt: "Name the product area the request is about.",
        labels: ["Billing", "Shipping", "Login"],
      });
      await expect(page.getByRole("status")).toContainText(
        "Facet product_area was saved",
      );
      // A new facet: the key is checked before the server is asked.
      await page.getByRole("button", { name: "New facet" }).click();
      const save = form.getByRole("button", { name: "Save facet" });
      await form.locator('input[name="key"]').fill("Bad Key");
      await form.locator('input[name="name"]').fill("Urgency");
      await form.locator('textarea[name="prompt"]').fill("Say how urgent.");
      await expect(save).toBeDisabled();
      await form.locator('input[name="key"]').fill("urgency");
      await expect(save).toBeEnabled();
      await form.getByRole("button", { name: "Cancel" }).click();
      await custom.getByRole("button", { name: "Delete" }).click();
      await expect
        .poll(
          () => writesOf(calls, "DELETE", "/topics/facets/product_area").length,
        )
        .toBe(1);
      const removed = writesOf(calls, "DELETE", "/topics/facets/product_area");
      expect(removed).toHaveLength(1);
      expect(removed[0].query).toBe(`?team=${team}`);
    });

    test(`finding kinds and thresholds at ${width}px`, async ({ page }) => {
      await setup(page, { width });
      await page.goto("/ui/#/topics?tab=findings");
      const kinds = page.getByRole("table", { name: "Finding kinds" });
      await expect(kinds.locator(".topics-row")).toHaveCount(2);
      await expect(kinds).toContainText("uncached_prompts");
      await expect(kinds).toContainText("recoverable spend");
      const thresholds = page.getByLabel("Finding thresholds");
      await expect(thresholds).toContainText("findings.spike_ratio");
      await expect(thresholds).toContainText("24h0m0s");
      await expect(thresholds).toContainText("none");
      expectNoOverflow(
        await overflow(page, [
          ".topics-page",
          ".topics-callout",
          ...(width === 390 ? [".topics-findings .topics-row"] : []),
        ]),
      );
      await page.getByRole("button", { name: "Open Alerts" }).click();
      await expect(page).toHaveURL(/#\/alert_inbox$/);
    });
  }

  test("without the custom facets flag there is no editor", async ({
    page,
  }) => {
    await setup(page, { width: 1440, customFacets: false, findingsOn: false });
    await page.goto("/ui/#/topics?tab=facets");
    await expect(
      page.getByRole("list", { name: "Facets" }).locator(":scope > li"),
    ).toHaveCount(3);
    const about = await openFold(page, "About facets");
    await expect(
      about.getByText(/need the topics_custom_facets/),
    ).toBeVisible();
    await expect(page.getByRole("button", { name: "New facet" })).toHaveCount(
      0,
    );
    // And findings that are off say which flag turns them on.
    await page
      .getByRole("tablist", { name: "Topics sections" })
      .getByRole("tab", { name: "Findings" })
      .click();
    await expect(page.locator(".topics-callout")).toContainText(
      "Findings are off",
    );
    await expect(page.locator(".topics-callout")).toContainText(
      "topics_findings",
    );
    await expect(page.getByRole("button", { name: "Open Alerts" })).toHaveCount(
      0,
    );
  });
});

test.describe("topics: settings", () => {
  for (const width of [1440, 390]) {
    test(`save, revert and the embedding lock at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, { width, locked: true });
      await page.goto("/ui/#/topics?tab=settings");
      const form = page.getByRole("form", { name: "Topics settings" });
      // Every key of the block has a control named as the key.
      for (const name of settingNames)
        await expect(form.locator(`[name="${name}"]`), name).toHaveCount(1);
      await expect(form.locator("input[name], select[name]")).toHaveCount(
        settingNames.length,
      );
      await expect(form.locator('[name="summary_model"]')).toHaveValue(
        "chat-default",
      );
      // naming_model follows summary_model: shown as unset.
      await expect(form.locator('[name="naming_model"]')).toHaveValue("");
      await expect(form.locator('[name="refit.schedule"]')).toHaveValue(
        "0 4 * * *",
      );
      await expect(form.locator('[name="findings.severity"]')).toHaveValue(
        "warning",
      );
      // The default and the bounds are next to each control.
      const row = (name) =>
        form.locator(".topics-setting").filter({
          has: page.locator(`[name="${name}"]`),
        });
      await expect(row("refit.window_days")).toContainText(
        "Default: 30. Allowed: 1 to 30.",
      );
      await expect(row("worker.concurrency")).toContainText(
        "Default: 4. Allowed: 1 to 32.",
      );
      const state = page.locator(".topics-settings-state");
      await expect(state).toContainText("Source: YAML");
      await expect(state).toContainText("Version 7");
      await expect(state).toContainText("Applies at the next worker tick");

      // The embedding lock is said before anything is sent.
      await expect(page.locator(".topics-callout.is-warning")).toContainText(
        "4,200 summaries are embedded with embed-default at 1,536 dimensions",
      );
      await expect(row("embedding_model")).toContainText(
        "Locked while summaries are embedded.",
      );
      const save = form.getByRole("button", { name: "Save settings" });
      const revert = form.getByRole("button", { name: "Revert to YAML" });
      await expect(save).toBeDisabled();
      await expect(revert).toBeDisabled();
      await form.locator('[name="embedding_model"]').fill("embed-other");
      await expect(row("embedding_model")).toContainText(
        "Locked: reset Topics before changing it.",
      );
      await expect(save).toBeDisabled();
      await form.locator('[name="embedding_model"]').fill("embed-default");

      // A value out of bounds names its field and cannot be saved.
      await form.locator('[name="refit.window_days"]').fill("31");
      await expect(row("refit.window_days")).toContainText("Allowed: 1 to 30");
      await expect(save).toBeDisabled();
      await form.locator('[name="refit.window_days"]').fill("14");
      await form.locator('[name="findings.severity"]').selectOption("critical");
      await form.locator('[name="findings.channels"]').fill("ops, oncall");
      expectNoOverflow(
        await overflow(page, [
          ".topics-page",
          ".topics-settings",
          ".topics-settings-group",
          ".topics-setting",
          ".topics-settings-actions",
        ]),
      );
      await expect(save).toBeEnabled();
      await save.click();
      await expect(page.getByRole("status")).toContainText(
        "Settings saved. They apply at the next worker tick, with no restart.",
      );
      const put = writesOf(calls, "PUT", "/topics/settings")[0].body;
      expect(put.version).toBe(7);
      // The block is sent whole.
      expect(put.topics).toEqual({
        ...block,
        naming_model: "",
        refit: { ...block.refit, window_days: 14 },
        findings: {
          ...block.findings,
          severity: "critical",
          channels: ["ops", "oncall"],
        },
      });
      await expect(state).toContainText("Source: console or API");
      await expect(state).toContainText("Version 8");

      // Revert to the YAML block, at the version just read.
      await expect(revert).toBeEnabled();
      await revert.click();
      await expect(page.getByRole("status")).toContainText(
        "Settings reverted to the YAML block.",
      );
      expect(writesOf(calls, "DELETE", "/topics/settings")[0].body).toEqual({
        version: 8,
      });
      await expect(state).toContainText("Source: YAML");

      // Reset is guarded by the phrase.
      const reset = page.getByRole("button", { name: "Reset Topics" });
      await expect(reset).toBeDisabled();
      await page.locator('input[name="confirm"]').fill("delete");
      await expect(reset).toBeDisabled();
      await page.locator('input[name="confirm"]').fill("delete summaries");
      await reset.click();
      await expect(page.getByRole("status")).toContainText(
        "4,200 summaries deleted",
      );
      expect(writesOf(calls, "POST", "/topics/reset")[0].body).toEqual({
        confirm: "delete summaries",
      });
      expectNoOverflow(await overflow(page, [".topics-reset"]));
    });
  }

  test("a reader sees the settings and cannot change them", async ({
    page,
  }) => {
    const calls = await setup(page, {
      width: 1440,
      manage: false,
      configure: false,
    });
    await page.goto("/ui/#/topics?tab=settings");
    const form = page.getByRole("form", { name: "Topics settings" });
    await expect(form.locator('[name="summary_model"]')).toHaveValue(
      "chat-default",
    );
    for (const name of settingNames)
      await expect(form.locator(`[name="${name}"]`), name).toBeDisabled();
    await expect(
      page.getByText(/changing them takes topics:configure/),
    ).toBeVisible();
    await expect(
      page.getByRole("button", {
        name: /Save settings|Revert to YAML|Reset Topics/,
      }),
    ).toHaveCount(0);
    expect(calls.writes).toHaveLength(0);
  });
});

test.describe("topics: trace chips", () => {
  for (const width of [1440, 390]) {
    test(`a trace shows its topic per facet at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, { width });
      await page.goto(`/ui/#/traces/${TRACE}`);
      const chips = page.getByRole("list", { name: "Topics of this trace" });
      await expect(chips.locator("li")).toHaveCount(2);
      expect(calls.units[0]).toEqual({ team, unit: TRACE });
      const first = chips.getByRole("link").first();
      await expect(first).toHaveText("intentRefund requests");
      await expect(first).toHaveAttribute(
        "href",
        "#/topics/tp_refunds?map=map-live&facet=intent",
      );
      await expect(chips.getByRole("link").nth(1)).toHaveText(
        "sentimentoutside every topic",
      );
      expectNoOverflow(
        await overflow(page, [".trace-detail-head", ".topic-chips"]),
      );
      // The trace is still drawn after its deferred reads settled.
      await page.waitForTimeout(600);
      await expect(page.getByRole("tree", { name: "Spans" })).toBeVisible();
      await first.click();
      await expect(page).toHaveURL(/#\/topics\/tp_refunds\?/);
      await expect(page.getByRole("heading", { level: 2 })).toHaveText(xssName);
    });
  }

  test("no chip without the flag or the permission", async ({ page }) => {
    const calls = await setup(page, {
      width: 1440,
      read: false,
      manage: false,
    });
    await page.goto(`/ui/#/traces/${TRACE}`);
    await expect(page.locator(".trace-detail-head")).toBeVisible();
    await expect(page.locator(".trace-id-line")).toBeVisible();
    await expect(page.locator(".topic-chips")).toHaveCount(0);
    expect(calls.units).toHaveLength(0);
  });
});
