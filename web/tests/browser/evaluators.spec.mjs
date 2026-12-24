import { revealHelp, openFold } from "./fixtures.mjs";
import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import fs from "node:fs";
import path from "node:path";
import { fixtures } from "./fixtures.mjs";

// The evaluator list with its chips and 7-day
// figures, the evaluator page (results, configuration, versions with their
// comparison and restore, health with events and pending runs), the editor
// with its live preview, publish confirmation and test pane, the read-only
// editor on a phone, the pending runs in the trace drawer, and the earlier
// Evaluators tab with the flag off. At 1440 and 390 px, with no page or container
// overflow. The administrative API is intercepted; nothing is written.

// Screenshots for the visual review, written only when asked for.
const SHOTS = process.env.CONSOLE_SHOTS || "";
async function shot(page, name) {
  if (!SHOTS) return;
  fs.mkdirSync(SHOTS, { recursive: true });
  await page.screenshot({
    path: path.join(SHOTS, `${name}.png`),
    fullPage: true,
  });
}

const team = fixtures.teams[0];
const traceID = fixtures.event.trace_id;
const requestID = fixtures.event.request_id;
const spanID = "bbbbbbbbbbbbbbb1";
const judgeTrace = "7d3c1a9e5b2f48c6a1d07e3b9c5f2a14";
const ago = (minutes) => new Date(Date.now() - minutes * 60_000).toISOString();
const longFilter =
  "span.kind:request origin:app capture:evaluation tag.env:production model:chat-default* -cache:hit duration>2s";

const evaluator = (id, name, extra = {}) => ({
  id,
  team_id: team.id,
  name,
  judge_model: "chat-default",
  prompt: "Question: {{input}}\nAnswer: {{output}}\nTone: {{tone}}",
  output: { data_type: "boolean", pass: { op: "eq", value: 1 } },
  version: 4,
  created_at: ago(60 * 24 * 9),
  type: "llm_judge",
  scope: "span",
  filter: longFilter,
  sample_rate: 0.25,
  runs_on: "live",
  tracing: true,
  status: "active",
  published_version: 3,
  updated_at: ago(90),
  updated_by: "user_synthetic_admin",
  ...extra,
});
const helpful = evaluator("ev_helpful", "helpfulness", {
  description: "Is the answer helpful to the person who asked?",
  variables: { tone: { from: "metadata", path: "$.tone" } },
  max_daily_cost_usd: "5",
  draft_ahead: true,
});
const evaluators = [
  helpful,
  evaluator("ev_grounded", "groundedness-with-a-long-evaluator-name-0123", {
    scope: "trace",
    filter: "origin:app tag.env:production",
    sample_rate: 1,
    status: "paused",
    paused_reason: "daily cost ceiling reached",
    trace_idle_seconds: 45,
  }),
  evaluator("ev_safe", "conversation-safety", {
    type: "decision",
    scope: "session",
    filter: "origin:app",
    status: "draft",
    published_version: undefined,
    version: 1,
  }),
  evaluator("ev_json", "valid-json", {
    type: "rule",
    judge_model: "",
    prompt: "",
    rule: { type: "json_valid" },
    filter: "span.kind:request origin:app",
    managed_by: "yaml",
  }),
];
const figures = {
  ev_helpful: {
    results_7d: 1840,
    pass_rate: 0.9125,
    daily: [210, 240, 260, 250, 300, 280, 300],
  },
  ev_grounded: {
    results_7d: 96,
    pass_rate: 0.5,
    daily: [0, 0, 20, 30, 46, 0, 0],
  },
  ev_safe: { results_7d: 0, daily: [0, 0, 0, 0, 0, 0, 0] },
  ev_json: { results_7d: 12000, pass_rate: 1, daily: [1, 2, 3, 4, 5, 6, 7] },
};
const healthBase = {
  window_hours: 24,
  cost_window_days: 7,
  skipped: 0,
  skipped_7d: 3,
  errors_7d: 4,
};
const health = {
  ev_helpful: {
    ...healthBase,
    state: "ok",
    results: 300,
    errors: 0,
    error_rate: 0,
    results_7d: 1840,
    cost_7d: {
      state: "known",
      known_usd: "0.2024",
      requests: 1840,
      unvalued_requests: 0,
    },
    cost_per_result_usd: "0.00011",
  },
  ev_grounded: {
    ...healthBase,
    state: "degraded",
    reason: "judge_errors",
    results: 28,
    errors: 2,
    error_rate: 2 / 30,
    results_7d: 96,
    cost_7d: {
      state: "partial",
      known_usd: "0.0031",
      requests: 98,
      unvalued_requests: 2,
    },
  },
};
const result = (i, extra = {}) => ({
  id: `res_${i}`,
  team_id: team.id,
  name: "helpfulness",
  data_type: "boolean",
  metric_type: "boolean",
  value: 1,
  source: "llm",
  scope: "span",
  target_type: "span",
  target_id: spanID,
  trace_id: traceID,
  span_id: spanID,
  request_id: requestID,
  assessment: "pass",
  status: "ok",
  evaluator_id: "ev_helpful",
  evaluator_version: 3,
  judge_trace_id: judgeTrace,
  judge_cost_usd: "0.00011",
  judge_cost_state: "known",
  valid: true,
  revision: 0,
  edited: false,
  created_by: "evaluator:ev_helpful",
  created_at: ago(10 + i),
  ...extra,
});
const results = {
  from: ago(60 * 24 * 7),
  to: ago(-1),
  step: "day",
  summary: {
    results: 1840,
    pass: 1679,
    fail: 161,
    errors: 4,
    skipped: 3,
    pass_rate: 0.9125,
  },
  series: [6, 5, 4, 3, 2, 1, 0].map((d) => ({
    bucket: new Date(
      Math.floor(Date.now() / 86_400_000) * 86_400_000 - d * 86_400_000,
    ).toISOString(),
    pass: 220 + d,
    fail: 20 + d,
    none: 0,
    errors: d === 2 ? 4 : 0,
    skipped: d === 3 ? 3 : 0,
  })),
  categories: [
    { label: "helpful", count: 1679, share: 0.9125 },
    {
      label: "unhelpful-because-the-answer-ignores-the-question",
      count: 161,
      share: 0.0875,
    },
  ],
  version_markers: [
    { version: 2, at: ago(60 * 24 * 6) },
    { version: 3, at: ago(60 * 24 * 2) },
  ],
  category_series: [3, 2, 1, 0].flatMap((d) => {
    const bucket = new Date(
      Math.floor(Date.now() / 86_400_000) * 86_400_000 - d * 86_400_000,
    ).toISOString();
    return [
      { bucket, label: "helpful", count: 220 + d },
      {
        bucket,
        label: "unhelpful-because-the-answer-ignores-the-question",
        count: 20 + d,
      },
    ];
  }),
  traces_query: "evaluation.helpfulness:*",
  data: [
    result(1),
    result(2, {
      value: 0,
      assessment: "fail",
      comment: "Ignores the question.",
    }),
    result(3, {
      value: undefined,
      assessment: "none",
      status: "error",
      status_reason: "output_unparseable",
      error: { message: "the judge's answer was cut before the score" },
    }),
  ],
};
const specOf = (version, sampling, prompt) =>
  `Name: helpfulness\nType: llm_judge\nJudge route: chat-default (gateway alias)\nTemperature: 0\nMax tokens: 1024\nScope: span\nRuns on: live\nSampling: ${sampling}\nFilter: ${longFilter}\nTracing: enabled\nOutput: boolean\nPass criteria: true passes\n## User prompt\n${prompt}\n`;
const specs = {
  2: specOf(2, "100%", "Question: {{input}}\nAnswer: {{output}}"),
  3: specOf(3, "25%", "Question: {{input}}\nAnswer: {{output}}"),
  4: specOf(
    4,
    "25%",
    "Question: {{input}}\nAnswer: {{output}}\nTone: {{tone}}",
  ),
};
const version = (n, extra = {}) => ({
  version: n,
  source: "save",
  created_by: "user_synthetic_admin",
  created_at: ago(60 * 24 * (6 - n)),
  published: n === 3,
  ...extra,
});
const versions = {
  data: [
    version(4, { note: "adds the tone variable" }),
    version(3, { published_at: ago(60 * 24 * 2), published_by: "user_a" }),
    version(2, { source: "rule_fold", note: "folded from rule prod-sample" }),
    version(1, { source: "migration" }),
  ],
  version: 4,
  published_version: 3,
};
const stats = (n, pass) => ({
  results: n,
  pass,
  fail: n - pass,
  errors: n ? 2 : 0,
  skipped: n ? 1 : 0,
  ...(n ? { pass_rate: pass / n } : {}),
  cost: {
    state: "known",
    known_usd: (n * 0.00011).toFixed(6),
    requests: n,
    unvalued_requests: 0,
  },
  cost_per_result_usd: "0.00011",
  input_tokens: n * 310,
  output_tokens: n * 24,
  avg_tokens: n ? 334 : 0,
});
const compare = {
  a: { ...version(2), spec_text: specs[2], stats: stats(900, 780) },
  b: { ...version(3), spec_text: specs[3], stats: stats(940, 899) },
  diff: [
    { op: "equal", text: "Name: helpfulness" },
    { op: "equal", text: "Scope: span" },
    { op: "delete", text: "Sampling: 100%" },
    { op: "insert", text: "Sampling: 25%" },
    { op: "equal", text: `Filter: ${longFilter}` },
    { op: "insert", text: "Tracing: enabled" },
  ],
  from: ago(60 * 24 * 6),
  to: ago(0),
};
const healthDetail = {
  health: health.ev_helpful,
  by_reason: [
    { status: "error", reason: "output_unparseable", count: 4 },
    { status: "skipped", reason: "content_not_captured", count: 3 },
  ],
  jobs: { "done:ok": 1840, "done:skipped": 3, "failed:error": 4, pending: 2 },
  events: [
    {
      id: 3,
      at: ago(60 * 24 * 2),
      action: "publish",
      actor: "user_a",
      from_status: "paused",
      to_status: "active",
      from_version: 2,
      to_version: 3,
    },
    {
      id: 2,
      at: ago(60 * 24 * 3),
      action: "auto_pause",
      actor: "gateway",
      from_status: "active",
      to_status: "paused",
      reason: "the judge route refused 5 runs in a row (model_not_found)",
    },
  ],
  window_days: 7,
  status: "active",
  judge_latency_ms: 812.4,
  judge_requests: 1840,
  spent_today_usd: "0.031",
  max_daily_cost_usd: "5",
};
const job = (id, extra = {}) => ({
  id,
  evaluator_id: "ev_helpful",
  evaluator_version: 3,
  team_id: team.id,
  scope: "span",
  target: spanID,
  trace_id: traceID,
  span_id: spanID,
  kind: "live",
  status: "done",
  outcome: "ok",
  attempts: 1,
  due_at: ago(30),
  created_at: ago(31),
  finished_at: ago(29),
  ...extra,
});
const jobs = {
  data: [
    job(9, {
      status: "pending",
      outcome: undefined,
      finished_at: undefined,
      due_at: ago(-4.5),
    }),
    job(8),
    job(7, {
      status: "failed",
      outcome: "error",
      error: "the judge's answer was cut before the score",
      attempts: 3,
    }),
  ],
  status: "active",
};
const preview = {
  scope: "span",
  filter: longFilter,
  unit: "spans",
  matches: { "24h": 1210, "7d": 7360 },
  targets: [
    {
      scope: "span",
      trace_id: traceID,
      span_id: spanID,
      request_id: requestID,
      name: "POST /v1/chat/completions",
      model: "chat-default",
      status: "ok",
      started_at: ago(12),
      capture: "evaluation",
    },
  ],
  query_scope: "spans",
  matching_query: longFilter,
  sampled_weekly: 1840,
  captured_7d: 7300,
  cost: {
    basis: "measured",
    per_run_usd: "0.000110",
    weekly_usd: "0.202400",
    measured_runs: 1840,
  },
  warnings: [
    "60 of the 7360 matching spans of the last 7 days have no content captured for evaluation: they produce skipped results (content_not_captured). Add capture:evaluation to the filter to leave them out.",
  ],
};
const testRow = (i, extra = {}) => ({
  target: { ...preview.targets[0], span_id: `bbbbbbbbbbbbbbb${i}` },
  status: "ok",
  value: 1,
  assessment: "pass",
  explanation: "The answer addresses the question directly.",
  raw: '{"explanation":"The answer addresses the question directly.","score":true}',
  input_preview: "How do I rotate a key without downtime?",
  output_preview:
    "Create the next key, confirm possession, then retire the old one.",
  variables: {
    input: "How do I rotate a key?",
    output: "Create the next key.",
    tone: "neutral",
  },
  content_shown: true,
  cost_usd: "0.00011",
  cost_state: "known",
  latency_ms: 640,
  judge_trace_id: judgeTrace,
  ...extra,
});
const autoAnswer = {
  mode: "auto",
  dry_run: false,
  rows: [
    testRow(1),
    testRow(2, { value: 0, assessment: "fail", explanation: "Off topic." }),
    testRow(3, {
      status: "skipped",
      status_reason: "content_not_captured",
      message: "no content was captured for evaluation",
      value: undefined,
      assessment: undefined,
      explanation: undefined,
      cost_usd: undefined,
      cost_state: undefined,
    }),
  ],
  counts: { pass: 1, fail: 1, none: 0, error: 0, skipped: 1 },
  categories: {},
  origin: "playground",
  content_shown: true,
  pass_rate: 0.5,
  cost: { state: "known", known_usd: "0.00022000", requests: 2 },
};
const settings = {
  evaluation: {
    trace_idle: "30s",
    session_idle: "15m0s",
    span_delay: "5s",
    worker_concurrency: 4,
    test_max_targets: 10,
    max_variable_bytes: 32768,
    job_retention_days: 14,
    // The same block holds the metrics and monitors: one endpoint
    // answers it whole, and the evaluator screen shows its own part only.
    metrics: {
      max_evaluations: 200,
      max_value_labels: 32,
      team_label: false,
      max_teams: 50,
    },
    monitors: {
      tick: "30s",
      max_per_team: 50,
      backtest_days: 7,
      console_url: "",
      items: [],
    },
  },
  seconds: { trace_idle: 30, session_idle: 900, span_delay: 5 },
  sources: {
    trace_idle: "default",
    session_idle: "configuration",
    span_delay: "default",
    worker_concurrency: "default",
    test_max_targets: "default",
    max_variable_bytes: "default",
    job_retention_days: "configuration",
  },
  features: {
    evaluators: true,
    evaluation_metrics: false,
    evaluation_monitors: false,
  },
  applies: "restart",
};
// An evaluation monitor that watches helpfulness, in alert.
const watching = {
  id: "mon_help",
  name: "Pass rate of helpfulness with a long monitor name to wrap",
  team_id: team.id,
  type: "evaluation_pass_rate",
  evaluation: "helpfulness",
  evaluator_id: "ev_helpful",
  threshold: 0.8,
  source: "console",
  version: 1,
  applied: {
    comparison: "lt",
    threshold: 0.8,
    window: "1h",
    window_seconds: 3600,
    every: "5m",
    every_seconds: 300,
    min_count: 20,
    no_data: "ok",
    severity: "warning",
    channels: [],
  },
  state: {
    state: "alert",
    no_data: false,
    value: 0.61,
    count: 40,
    notifications: 1,
    evaluated_at: ago(1),
  },
  can_manage: true,
  can_mute: true,
};
// Review automations: one acts on helpfulness's results, the
// other on another evaluation.
const automation = {
  id: "aut_help",
  team_id: team.id,
  name: "Failed helpfulness to the support queue",
  scope: "traces",
  query: "evaluation.helpfulness.assessment:fail origin:app",
  destination: "queue",
  destination_id: "queue_1",
  status: "active",
  added: 12,
};
const otherAutomation = {
  ...automation,
  id: "aut_other",
  name: "Failed grounding",
  query: "evaluation.helpfulness_v2.assessment:fail",
};
const traceView = {
  trace_id: traceID,
  spans: [
    {
      trace_source: "gateway",
      origin: "app",
      written_at: fixtures.event.at,
      status: "ok",
      trace_id: traceID,
      span_id: spanID,
      request_id: requestID,
      kind: "request",
      name: "POST /v1/chat/completions",
      started_at: fixtures.event.at,
      duration_us: 412000,
      http_status: 200,
      cost_state: "known",
      cost_usd: "0.000011",
    },
  ],
  truncated: false,
  retained: false,
  valuation_shown: true,
  links: {},
  evaluations: [],
  pending_evaluations: [
    {
      evaluator_id: "ev_grounded",
      evaluator_version: 3,
      name: "groundedness-with-a-long-evaluator-name-0123",
      scope: "trace",
      status: "pending",
      due_at: ago(-2.5),
    },
    {
      evaluator_id: "ev_helpful",
      evaluator_version: 3,
      name: "helpfulness",
      scope: "span",
      span_id: spanID,
      status: "pending",
      due_at: ago(1),
    },
  ],
};
const fieldCatalogue = {
  fields: [
    {
      name: "origin",
      type: "text",
      scopes: ["traces", "spans"],
      help: "How the request entered",
    },
    {
      name: "span.kind",
      type: "enum",
      scopes: ["spans"],
      help: "The span's kind",
      values: ["request", "tool"],
    },
  ],
  evaluation_fields: [],
  syntax: ["field:value", "-field:value (not)"],
  examples: ["origin:app"],
};

async function setup(page, width, options = {}) {
  const {
    v2 = true,
    permissions,
    list = evaluators,
    without = [],
    monitors = false,
    monitorsFail = false,
    automations = false,
    explorer = true,
    // Code evaluators, the library and runs on chosen traffic.
    code = false,
    // A System One alias the decision model judges with.
    decider = false,
  } = options;
  await page.setViewportSize({ width, height: 900 });
  const config = structuredClone(fixtures.config);
  if (decider) {
    config.models = [
      ...config.models,
      { id: "decider", capabilities: ["systemone"] },
    ];
    config.features.systemone_decisions = true;
  }
  Object.assign(config.features, {
    span_store: true,
    request_logs: true,
    // A result's trace opens in the trace explorer's drawer (the gate of
    // the Evals screen's trace links).
    trace_explorer: explorer,
    usage_analytics: true,
    usage_valuation: true,
    evals: true,
    eval_capture: true,
    evaluation_results: true,
    evaluation_tracing: true,
    evaluators: v2,
    code_evaluators: code,
    trace_query: true,
    evaluation_monitors: monitors,
    review_automations: automations,
  });
  config.permissions = [
    ...config.permissions.filter((p) => !without.includes(p)),
    "evals:read",
    ...(monitors ? ["monitors:read", "monitors:manage"] : []),
    ...(automations ? ["review_queues:manage"] : []),
    ...(permissions ?? [
      "evals:manage",
      "evaluators:publish",
      "evaluators:test",
    ]),
  ];
  const asked = [];
  let current = structuredClone(helpful);
  let createdEvaluator;
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    const method = request.method();
    let body;
    try {
      body = request.postDataJSON();
    } catch {
      body = undefined;
    }
    asked.push({
      method,
      path,
      query: Object.fromEntries(url.searchParams),
      body,
    });
    const json = (data, status = 200) => route.fulfill({ status, json: data });
    if (path === "/session") return json({ csrf_token: "synthetic-csrf" });
    if (path === "/config") return json(config);
    if (path === "/teams") return json({ data: fixtures.teams });
    if (path === "/traces/fields") return json(fieldCatalogue);
    if (path === "/evaluation/settings") return json(settings);
    if (monitors && monitorsFail && path === "/monitors")
      return json({ error: { code: "storage_unavailable" } }, 503);
    if (automations && path === "/automations" && method === "GET")
      return json({ data: [automation, otherAutomation] });
    if (monitors && path === "/monitors" && method === "GET")
      return json({
        monitors: [watching],
        summary: { ok: 0, warn: 0, alert: 1, paused: 0 },
        types: [
          "evaluation_pass_rate",
          "evaluation_count",
          "evaluation_judge_cost",
          "span_query",
          "evaluator_health",
        ],
        can_manage: true,
        manage_all: false,
        manage_teams: [team.id],
        limits: {
          max_per_team: 50,
          backtest_days: 7,
          window_min: "5m",
          window_max: "24h",
          every_min: "1m",
          every_max: "1h",
          max_channels: 8,
          query_bytes: 1024,
        },
        features: { span_query: true, alert_channels: true, alert_rules: true },
      });
    if (monitors && path === "/monitors/channels")
      return json({ channels: [], delivery: true });
    if (path === "/logs")
      return json({ items: [fixtures.event], has_more: false, next_offset: 0 });
    if (path === `/traces/${traceID}`) return json(traceView);
    if (code && path === "/evals/evaluator-templates")
      return json({ data: library, categories: libraryCategories });
    if (code && path === "/evals/code-builtins") return json(builtins);
    if (code && path === "/evals/evaluators/ev_helpful/runs")
      return json({ data: runs });
    if (code && path === "/evals/evaluators/ev_helpful/run")
      return json(
        body.dry_run
          ? {
              matched: 12,
              queued: 0,
              dry_run: true,
              cost: { per_run_usd: "0.00011" },
            }
          : {
              matched: 12,
              queued: 12,
              source: "query",
              run: {
                ...runs[0],
                id: "odr_new",
                source: "query",
                query: body.query?.q,
              },
            },
        body.dry_run ? 200 : 202,
      );
    if (
      code &&
      /\/evals\/evaluators\/ev_helpful\/runs\/[^/]+\/cancel$/.test(path)
    )
      return json({
        ...runs[0],
        status: "cancelled",
        progress: {
          ...runs[0].progress,
          pending: 0,
          cancelled: 3,
          finished: true,
        },
      });
    if (path === "/evals/evaluator-templates")
      return json({
        data: [
          {
            id: "helpfulness",
            name: "Helpfulness",
            description: "Does the answer help the person who asked?",
            prompt: "Question: {{input}}\nAnswer: {{output}}\n\nIs it helpful?",
            output: { data_type: "boolean" },
            variables: ["input", "output"],
          },
        ],
      });
    if (path === "/evals/evaluators" && method === "GET")
      return json(
        v2
          ? {
              data: createdEvaluator ? [...list, createdEvaluator] : list,
              figures,
              health,
              external: [],
            }
          : {
              data: list.map(
                ({
                  id,
                  team_id,
                  name,
                  judge_model,
                  prompt,
                  output,
                  version,
                  rule,
                }) => ({
                  id,
                  team_id,
                  name,
                  judge_model,
                  prompt,
                  output,
                  version,
                  ...(rule ? { rule } : {}),
                }),
              ),
              health,
            },
      );
    if (path === "/evals/evaluators" && method === "POST") {
      createdEvaluator = {
        ...helpful,
        ...body,
        id: "ev_new",
        version: 1,
        status: "draft",
        published_version: undefined,
      };
      return json(createdEvaluator, 201);
    }
    if (path === "/evals/evaluators/preview")
      return json({
        ...preview,
        scope: body.evaluator.scope,
        filter: body.evaluator.filter,
        matching_query: body.evaluator.filter,
        sampled_weekly: Math.round(7360 * body.evaluator.sample_rate),
      });
    const m = /^\/evals\/evaluators\/([^/]+)(\/.*)?$/.exec(path);
    if (m) {
      const [, id, rest = ""] = m;
      if (rest === "/test") {
        if (body.mode === "auto") return json(autoAnswer);
        return json({
          mode: "manual",
          dry_run: !!body.dry_run,
          rows: [
            body.dry_run
              ? {
                  ...testRow(1),
                  value: undefined,
                  assessment: undefined,
                  explanation: undefined,
                  raw: undefined,
                }
              : testRow(1),
          ],
          counts: {
            pass: body.dry_run ? 0 : 1,
            fail: 0,
            none: 0,
            error: 0,
            skipped: 0,
          },
          categories: {},
          origin: "playground",
          content_shown: true,
          ...(body.dry_run
            ? {}
            : {
                pass_rate: 1,
                cost: { state: "known", known_usd: "0.00011000", requests: 1 },
              }),
        });
      }
      if (id === createdEvaluator?.id && rest === "" && method === "GET")
        return json(createdEvaluator);
      if (id !== "ev_helpful")
        return json({ error: { message: "not found" } }, 404);
      if (rest === "" && method === "GET") return json(current);
      if (rest === "" && method === "PUT") {
        current = {
          ...current,
          ...body,
          version: current.version + 1,
          draft_ahead: true,
        };
        return json(current);
      }
      if (rest === "/results") return json(results);
      if (rest === "/versions") return json(versions);
      if (/^\/versions\/\d+$/.test(rest)) {
        const n = Number(rest.split("/")[2]);
        return json({ ...version(n), spec_text: specs[n] ?? specs[4] });
      }
      if (rest === "/compare") return json(compare);
      if (rest === "/health") return json(healthDetail);
      if (rest === "/jobs") return json(jobs);
      if (rest === "/status") {
        current = { ...current, status: body.status };
        return json(current);
      }
      if (rest === "/publish") {
        current = {
          ...current,
          status: "active",
          published_version: current.version,
          draft_ahead: false,
        };
        return json(current);
      }
      if (/^\/restore\/\d+$/.test(rest)) {
        current = { ...current, version: current.version + 1 };
        return json(current, 201);
      }
      if (rest === "/backfill")
        return json(
          {
            matched: 37,
            limit: body.limit,
            version: 3,
            dry_run: !!body.dry_run,
            queued: body.dry_run ? 0 : 37,
            cost: {
              basis: "measured",
              weekly_usd: "0.004070",
              measured_runs: 1840,
            },
          },
          body.dry_run ? 200 : 202,
        );
    }
    return json({ data: [], items: [] });
  });
  return asked;
}

// Fixtures: the library, the code runtime and the runs.
const libraryCategories = [
  { id: "quality", label: "Quality" },
  { id: "gateway", label: "Gateway signals" },
  { id: "rules", label: "Rules and checks" },
];
const library = [
  {
    id: "failure_to_answer",
    name: "failure_to_answer",
    description: "Flags empty answers and refusals.",
    category: "quality",
    kind: "llm_judge",
    scope: "span",
    example_output: "answered",
    prompt: "Request:\n{{input}}\n\nAnswer:\n{{output}}\n\nDid it answer?",
    output: {
      data_type: "categorical",
      categories: ["answered", "refusal_response"],
      pass: { labels: ["answered"] },
    },
    variables: ["input", "output"],
    recommended: true,
    fixtures: [
      { name: "refuses", label: "refusal_response", assessment: "fail" },
    ],
  },
  {
    id: "code_trace_error_spans",
    name: "trace_error_spans",
    description:
      "Counts the spans of the trace that ended in error; zero passes.",
    category: "gateway",
    kind: "code",
    scope: "trace",
    example_output: "0",
    code: 'function evaluate(data) {\nconst errors = data.spans.filter((s) => s.status === "error").length;\nreturn { value: errors };\n}\n',
    output: {
      data_type: "numeric",
      min: 0,
      max: 10000,
      pass: { op: "eq", value: 0 },
    },
    variables: [],
    recommended: true,
    fixtures: [{ name: "clean", value: 0, assessment: "pass" }],
  },
  {
    id: "code_user_input_contains",
    name: "user_input_contains",
    description: "Flags user messages that contain a text you choose.",
    category: "rules",
    kind: "code",
    scope: "span",
    example_output: "false",
    code: 'const TEXT = "<<FILL: the text to look for>>";\nfunction evaluate(d) { return String(d.input_text).includes(TEXT) }\n',
    output: { data_type: "boolean" },
    variables: [],
    placeholders: ["the text"],
    fixtures: [{ name: "absent", value: 0, assessment: "pass" }],
  },
];
const builtins = {
  signature:
    "function evaluate(data) { return {value, assessment, reasoning, metadata} }",
  returns: [{ type: "boolean", meaning: "a boolean evaluator's value" }],
  builtins: [
    {
      name: "similarity(a, b)",
      returns: "number 0..1",
      description: "token similarity",
    },
    {
      name: "jsonPath(value, path)",
      returns: "any",
      description: "reads a.b[0].c",
    },
  ],
  data: {
    span: ["scope", "span", "input", "output"],
    trace: ["scope", "spans", "root"],
    session: ["traces"],
    span_fields: ["name", "kind", "status"],
  },
  limits: { timeout_ms: 500, heap_bytes: 8388608, max_program_bytes: 16384 },
  sandbox:
    "QuickJS-ng in WebAssembly, a fresh instance per run, no host operation",
};
const runs = [
  {
    id: "odr_1",
    evaluator_id: "ev_helpful",
    evaluator_version: 3,
    team_id: team.id,
    source: "selection",
    targets: 5,
    queued: 5,
    status: "running",
    created_by: "ana@example.com",
    created_at: ago(5),
    progress: {
      pending: 3,
      running: 0,
      done: 2,
      failed: 0,
      cancelled: 0,
      outcomes: { ok: 1, code_no_result: 1 },
      finished: false,
    },
  },
];

async function open(page, hash = "#/evals/evaluators") {
  await page.goto(`/ui/${hash}`);
  await page.locator(".app-shell").waitFor();
  await expect(page.locator(".content h1")).toHaveAccessibleName("Evals");
}

// overflow measures the page and every matching element against its box.
async function overflow(page, selector) {
  return page.evaluate((sel) => {
    const out = {
      page: document.documentElement.scrollWidth - window.innerWidth,
      items: [],
    };
    for (const el of document.querySelectorAll(sel)) {
      const parent = el.parentElement.getBoundingClientRect();
      const r = el.getBoundingClientRect();
      out.items.push({
        right: r.right - parent.right,
        inner: el.scrollWidth - el.clientWidth,
      });
    }
    return out;
  }, selector);
}

async function expectFits(page, selector, what) {
  const g = await overflow(page, selector);
  expect(g.page, "page scrolls sideways").toBeLessThanOrEqual(0);
  expect(
    g.items.length,
    `${what}: nothing matched ${selector}`,
  ).toBeGreaterThan(0);
  for (const item of g.items) {
    expect(item.right, `${what} leaves its box`).toBeLessThanOrEqual(0.5);
    expect(item.inner, `${what} overflows`).toBeLessThanOrEqual(1);
  }
}

const sent = (asked, method, path) =>
  asked.filter((a) => a.method === method && a.path === path);

for (const width of [1440, 390]) {
  test(`evaluator list with chips, figures and filters at ${width}px`, async ({
    page,
  }) => {
    await setup(page, width);
    await open(page);
    const list = page.getByLabel("Evaluator results");
    const row = list
      .locator(".identity-row", { hasText: "helpfulness" })
      .first();
    await expect(row.getByText("LLM judge", { exact: true })).toBeVisible();
    await expect(row.getByText("Span", { exact: true })).toBeVisible();
    await expect(row.getByText("Active", { exact: true })).toBeVisible();
    await expect(row.getByText("sampling 25%")).toBeVisible();
    await expect(row.getByText("1,840")).toBeVisible();
    await expect(row.getByText("91.3%")).toBeVisible();
    await expect(
      row.getByRole("img", { name: /Results per day, last 7 days/ }),
    ).toBeVisible();
    await expect(row.getByText("Healthy")).toBeVisible();
    await expect(row.getByText("cost US$0.2024")).toBeVisible();
    // The filter is monospace and cut, never wider than its column.
    const filter = row.locator(".evaluator-filter");
    await expect(filter).toHaveAttribute("title", longFilter);
    expect(
      await filter.evaluate((el) => getComputedStyle(el).fontFamily),
    ).toMatch(/mono/i);
    const others = list.locator(".identity-row");
    await expect(
      others
        .filter({ hasText: "conversation-safety" })
        .getByText("Decision model"),
    ).toBeVisible();
    await expect(
      others
        .filter({ hasText: "conversation-safety" })
        .getByText("Session", { exact: true }),
    ).toBeVisible();
    await expect(
      others
        .filter({ hasText: "conversation-safety" })
        .getByText("Draft", { exact: true }),
    ).toBeVisible();
    await expect(
      others
        .filter({ hasText: "groundedness" })
        .getByText("Paused", { exact: true }),
    ).toBeVisible();
    await expect(
      others
        .filter({ hasText: "valid-json" })
        .getByText("Managed by configuration"),
    ).toBeVisible();
    await expect(
      others
        .filter({ hasText: "valid-json" })
        .getByText("Rule", { exact: true }),
    ).toBeVisible();
    await expectFits(page, ".evaluators-list .identity-row > *", "a list cell");
    await expectFits(page, ".evaluators > *", "a list block");
    await shot(page, `list-${width}`);
    // Rules are folded into evaluators: the tab keeps the captures only.
    await expect(
      page.getByRole("tab", { name: "Live", exact: true }),
    ).toHaveCount(0);
    // Filters by type and status.
    await page.getByLabel("Type", { exact: true }).selectOption("rule");
    await expect(list.locator(".identity-row")).toHaveCount(1);
    await page.getByLabel("Type", { exact: true }).selectOption("");
    await page.getByLabel("Status", { exact: true }).selectOption("paused");
    await expect(list.locator(".identity-row")).toHaveCount(1);
    await expect(list.getByText("groundedness-with-a-long")).toBeVisible();
    await page.getByLabel("Status", { exact: true }).selectOption("");
    // The evaluation block of the configuration file, with its sources.
    const block = page.locator(".evaluation-settings");
    await block.locator("summary").click();
    await expect(
      block.getByText("read at startup", { exact: false }),
    ).toBeVisible();
    for (const key of [
      "trace_idle",
      "session_idle",
      "span_delay",
      "worker_concurrency",
      "test_max_targets",
      "max_variable_bytes",
      "job_retention_days",
    ])
      await expect(
        block.getByText(`evaluation.${key}`, { exact: true }),
      ).toBeVisible();
    await expect(block.getByText("15m0s")).toBeVisible();
    await expect(block.getByText("(configured)", { exact: true })).toHaveCount(
      2,
    );
    // Only the evaluator part: the metrics and monitors bounds are shown
    // where those features are.
    await expect(block).not.toContainText("evaluation.metrics");
    await expectFits(page, ".evaluation-settings dl > div", "a setting");
    // A row opens the evaluator page, which a reload keeps.
    await list
      .getByRole("button", { name: "Open evaluator helpfulness" })
      .click();
    await expect(
      page.getByRole("heading", { name: "helpfulness", level: 2 }),
    ).toBeVisible();
    expect(new URL(page.url()).hash).toBe("#/evals/evaluators/ev_helpful");
    await page.reload();
    await expect(
      page.getByRole("heading", { name: "helpfulness", level: 2 }),
    ).toBeVisible();
  });

  test(`evaluator page: results and configuration at ${width}px`, async ({
    page,
  }) => {
    await setup(page, width);
    await open(page, "#/evals/evaluators/ev_helpful");
    const panel = page.getByRole("tabpanel", { name: "Results" });
    const summary = panel.getByLabel("Result summary");
    await expect(summary.getByText("91.3%")).toBeVisible();
    await expect(summary.getByText("1,679 / 161")).toBeVisible();
    await expect(
      panel.getByRole("img", { name: "Results over time" }),
    ).toBeVisible();
    await expect(panel.getByLabel("Version markers")).toContainText("v3");
    await expect(
      panel
        .getByLabel("Top categories")
        .getByText("unhelpful-because-the-answer"),
    ).toBeVisible();
    // Each category's trend sits beside the distribution.
    const trend = panel.getByLabel("Categories over time").first();
    await expect(
      trend.getByRole("img", { name: "Categories over time" }),
    ).toBeVisible();
    await expect(trend.locator(".evaluator-legend > span")).toHaveText([
      "helpful",
      "unhelpful-because-the-answer-ignores-the-question",
    ]);
    const [dist, over] = await Promise.all([
      panel.getByLabel("Top categories").boundingBox(),
      trend.boundingBox(),
    ]);
    if (width === 1440) expect(over.x).toBeGreaterThan(dist.x + dist.width - 2);
    else expect(over.y).toBeGreaterThan(dist.y + dist.height - 2);
    await expectFits(page, ".evaluator-columns > *", "a categories panel");
    await expectFits(page, ".evaluator-legend", "a legend");
    await expect(
      panel.getByRole("link", { name: "View in Traces" }),
    ).toHaveAttribute("href", "#/traces?q=evaluation.helpfulness%3A*&range=7d");
    const rows = panel.getByLabel("Evaluator results").locator("li");
    await expect(rows).toHaveCount(3);
    await expect(rows.nth(2).getByText("output unparseable")).toBeVisible();
    await expectFits(page, ".evaluator-results li", "a result row");
    await expectFits(page, ".evaluator-tab > *", "a results block");
    await expectFits(page, ".evaluator-stats > div", "a figure");
    await shot(page, `results-${width}`);
    // The filters go to the server.
    const asked = [];
    page.on("request", (r) => asked.push(r.url()));
    await panel.getByRole("button", { name: "Fail", exact: true }).click();
    await expect
      .poll(() => asked.some((u) => u.includes("/results?assessment=fail")))
      .toBe(true);
    await panel.getByLabel("Version filter").selectOption("3");
    await expect
      .poll(() => asked.some((u) => u.includes("assessment=fail&version=3")))
      .toBe(true);
    // Skipped and Errors filter by status.
    await panel.getByRole("button", { name: "Skipped", exact: true }).click();
    await expect
      .poll(() => asked.some((u) => u.includes("status=skipped&version=3")))
      .toBe(true);
    await panel.getByRole("button", { name: "Errors", exact: true }).click();
    await expect
      .poll(() => asked.some((u) => u.includes("status=error&version=3")))
      .toBe(true);
    // The Fail list was asked for before, so wait for this answer itself:
    // rows that re-render under an open trace detach its close button.
    const failAnswered = page.waitForResponse((r) =>
      r.url().includes("assessment=fail&version=3"),
    );
    await panel.getByRole("button", { name: "Fail", exact: true }).click();
    await failAnswered;
    // A result opens its trace over the page.
    await rows
      .first()
      .getByRole("button", { name: `View trace ${traceID}` })
      .click();
    const drawer = page.getByRole("dialog", { name: "Trace" });
    await expect(drawer).toBeVisible();
    await drawer.getByRole("button", { name: /close/i }).first().click();
    await expect(drawer).toHaveCount(0);

    await page.getByRole("tab", { name: "Configuration" }).click();
    expect(new URL(page.url()).hash).toBe(
      "#/evals/evaluators/ev_helpful?tab=configuration",
    );
    const config = page.getByRole("tabpanel", { name: "Configuration" });
    const live = config.getByLabel("Specification of version 3");
    await expect(live).toContainText("Sampling: 25%");
    await expect(
      config.getByText("Draft ahead of the published version"),
    ).toBeVisible();
    const latest = config.getByLabel("Specification of version 4");
    await expect(latest).toContainText("Tone: {{tone}}");
    expect(
      await latest.evaluate((el) => {
        const s = getComputedStyle(el);
        return [s.whiteSpace, /mono/i.test(s.fontFamily)];
      }),
    ).toEqual(["pre-wrap", true]);
    await expectFits(page, ".evaluator-spec", "the specification");
    await shot(page, `configuration-${width}`);
    if (width === 390)
      await expect(
        config.getByText("Edit on a wider screen (≥ 768 px)"),
      ).toBeVisible();
  });

  test(`evaluator page: versions, comparison and restore at ${width}px`, async ({
    page,
  }) => {
    const asked = await setup(page, width);
    await open(page, "#/evals/evaluators/ev_helpful?tab=versions");
    const panel = page.getByRole("tabpanel", { name: "Versions" });
    const list = panel.getByLabel("Evaluator versions").locator("li");
    await expect(list).toHaveCount(4);
    await expect(
      list.nth(1).getByText("Published", { exact: true }),
    ).toBeVisible();
    await expect(list.nth(2).getByText("Folded from a rule")).toBeVisible();
    await expect(list.nth(0).getByText("adds the tone variable")).toBeVisible();
    const compareButton = panel.getByRole("button", {
      name: "Compare",
      exact: true,
    });
    await expect(compareButton).toBeDisabled();
    await panel.getByLabel("Compare version 2").check();
    await panel.getByLabel("Compare version 3").check();
    await compareButton.click();
    const cmp = page.getByLabel("Version 2 compared with version 3");
    await expect(cmp.getByText("2 lines added, 1 removed.")).toBeVisible();
    expect(
      sent(asked, "GET", "/evals/evaluators/ev_helpful/compare")[0].query,
    ).toEqual({
      a: "2",
      b: "3",
    });
    const removed = cmp.locator(".evaluator-diff-cell.is-delete");
    const added = cmp.locator(".evaluator-diff-cell.is-insert");
    await expect(removed).toHaveText(/Sampling: 100%/);
    await expect(added.first()).toHaveText(/Sampling: 25%/);
    // Coloured by tokens: the two sides differ from each other and from an
    // unchanged line.
    const colours = await cmp.evaluate((el) =>
      [".is-delete", ".is-insert", ".is-equal"].map(
        (c) =>
          getComputedStyle(el.querySelector(`.evaluator-diff-cell${c}`))
            .backgroundColor,
      ),
    );
    expect(new Set(colours).size).toBe(3);
    // Side by side when wide, stacked on a phone.
    const [a, b] = await Promise.all([
      removed.boundingBox(),
      added.first().boundingBox(),
    ]);
    if (width === 1440) {
      expect(Math.abs(a.y - b.y)).toBeLessThan(2);
      expect(b.x).toBeGreaterThan(a.x + a.width - 2);
    } else {
      expect(b.y).toBeGreaterThanOrEqual(a.y + a.height - 1);
      expect(Math.abs(a.x - b.x)).toBeLessThan(2);
    }
    const table = cmp.getByRole("table", { name: "Results by version" });
    for (const figure of [
      "Results",
      "Pass rate",
      "Errors",
      "Skipped",
      "Total cost",
      "Cost per result",
      "Tokens (average)",
      "Tokens (total)",
    ])
      await expect(
        table.getByRole("rowheader", { name: figure, exact: true }),
      ).toBeVisible();
    await expect(table.getByText("86.7%")).toBeVisible();
    await expect(table.getByText("95.6%")).toBeVisible();
    await expectFits(page, ".evaluator-diff-row", "a diff row");
    await expectFits(page, ".evaluator-versions li", "a version");
    await expectFits(
      page,
      ".evaluator-compare-stats table",
      "the version figures",
    );
    await shot(page, `versions-${width}`);
    // Restore an older version, after a confirmation.
    await panel.getByRole("button", { name: "Restore version 2" }).click();
    const dialog = page.getByRole("dialog", { name: "Restore version 2" });
    await expect(
      dialog.getByText("Nothing changes for live traffic"),
    ).toBeVisible();
    await dialog.getByRole("button", { name: "Restore", exact: true }).click();
    await expect(
      page.getByText("Version 2 restored as version 5"),
    ).toBeVisible();
    expect(
      sent(asked, "POST", "/evals/evaluators/ev_helpful/restore/2"),
    ).toHaveLength(1);
    // Any version can be published.
    await panel.getByRole("button", { name: "Publish version 4" }).click();
    await page
      .getByRole("dialog", { name: "Publish version 4" })
      .getByRole("button", { name: "Publish", exact: true })
      .click();
    await expect
      .poll(() =>
        sent(asked, "POST", "/evals/evaluators/ev_helpful/publish").map(
          (a) => a.body,
        ),
      )
      .toEqual([{ version: 4 }]);
  });

  test(`evaluator page: health, events and pending runs at ${width}px`, async ({
    page,
  }) => {
    await setup(page, width);
    await open(page, "#/evals/evaluators/ev_helpful?tab=health");
    const panel = page.getByRole("tabpanel", { name: "Health" });
    await expect(
      panel.getByLabel("Health state").getByText("Healthy"),
    ).toBeVisible();
    await expect(panel.getByText("812 ms")).toBeVisible();
    await expect(panel.getByText("of the daily ceiling US$5.00")).toBeVisible();
    const reasons = panel.getByLabel("Errors and skips by reason");
    await expect(reasons.getByText("output unparseable")).toBeVisible();
    await expect(reasons.getByText("content not captured")).toBeVisible();
    await expect(panel.getByLabel("Runs").getByText("pending")).toBeVisible();
    const events = panel.getByLabel("Events").locator("li");
    await expect(events).toHaveCount(2);
    await expect(events.nth(0)).toContainText("publish");
    await expect(events.nth(0)).toContainText("paused → active");
    await expect(events.nth(0)).toContainText("version 2 → 3");
    await expect(events.nth(1)).toContainText("model_not_found");
    const log = panel.getByLabel("Execution log").locator("li");
    await expect(log).toHaveCount(3);
    await expect(log.nth(0)).toContainText(/Pending · up to [45] min/);
    await expect(log.nth(2)).toContainText("attempt 3");
    await expect(
      log.nth(1).getByRole("button", { name: `View trace ${traceID}` }),
    ).toBeVisible();
    await expectFits(page, ".evaluator-jobs li", "a run");
    await expectFits(page, ".evaluator-events li", "an event");
    await expectFits(page, ".evaluator-facts li", "a reason");
    await expectFits(page, ".evaluator-tab > *", "a health block");
    await shot(page, `health-${width}`);
  });

  test(`automations and monitors on the list and the page at ${width}px`, async ({
    page,
  }) => {
    await setup(page, width, { monitors: true, automations: true });
    await open(page);
    const count = page.getByTestId("evaluator-monitors-ev_helpful");
    await expect(count).toContainText("1 monitor");
    await expect(count).toContainText("Alert");
    await open(page, "#/evals/evaluators/ev_helpful?tab=automations");
    const panel = page.getByRole("tabpanel", {
      name: "Automations & monitors",
    });
    const monitorsPart = panel.getByRole("region", { name: "Monitors" });
    await expect(monitorsPart.getByText(watching.name)).toBeVisible();
    for (const name of [
      "Pass-rate monitor",
      "Failure count monitor",
      "Judge spend monitor",
    ])
      await expect(monitorsPart.getByRole("button", { name })).toBeVisible();
    // The automations that read this evaluator's results, and not one that
    // names another evaluation starting with the same letters.
    const automationsPart = panel.getByRole("region", { name: "Automations" });
    await expect(automationsPart.getByText(automation.name)).toBeVisible();
    await expect(automationsPart.getByText(otherAutomation.name)).toHaveCount(
      0,
    );
    await expectFits(page, ".evaluator-monitor-list li", "a row");
    await expectFits(
      page,
      ".evaluator-monitor-templates .identity-link",
      "a template",
    );
    await shot(page, `automations-${width}`);
    // An automation starts in Review with the failing results' query.
    await automationsPart
      .getByRole("button", { name: /Review failing results/ })
      .click();
    await expect(page).toHaveURL(
      /#\/evals\/review\?automate=evaluation\.helpfulness\.assessment%3Afail&scope=traces/,
    );
    // A monitor starts in the Monitors tab of Evals.
    await open(page, "#/evals/evaluators/ev_helpful?tab=automations");
    await page
      .getByRole("region", { name: "Monitors" })
      .getByRole("button", { name: /Failure count monitor/ })
      .click();
    await expect(page).toHaveURL(/#\/evals\?tab=monitors/);
    await expect(
      page.getByRole("tab", { name: /Monitors/, selected: true }),
    ).toBeVisible();
  });

  test(`automations alone at ${width}px`, async ({ page }) => {
    await setup(page, width, { automations: true });
    await open(page, "#/evals/evaluators/ev_helpful?tab=automations");
    const panel = page.getByRole("tabpanel", {
      name: "Automations & monitors",
    });
    await expect(panel.getByRole("region", { name: "Monitors" })).toHaveCount(
      0,
    );
    await expect(panel.getByText(automation.name)).toBeVisible();
    await expect(page.getByTestId("evaluator-monitors-ev_helpful")).toHaveCount(
      0,
    );
  });

  test(`neither automations nor monitors at ${width}px`, async ({ page }) => {
    await setup(page, width);
    await open(page, "#/evals/evaluators/ev_helpful?tab=automations");
    await expect(
      page.getByRole("tab", { name: "Automations & monitors" }),
    ).toHaveCount(0);
    // The address says the tab it shows.
    await expect(page).toHaveURL(/#\/evals\/evaluators\/ev_helpful$/);
  });

  test(`monitors that could not be read are said, not counted, at ${width}px`, async ({
    page,
  }) => {
    await setup(page, width, { monitors: true, monitorsFail: true });
    await open(page);
    await expect(
      page.locator(".identity-row", { hasText: "helpfulness" }).first(),
    ).toContainText("Unavailable");
    await open(page, "#/evals/evaluators/ev_helpful?tab=automations");
    await expect(
      page.getByRole("region", { name: "Monitors" }).getByRole("alert"),
    ).toContainText("could not be read");
  });

  test(`trace drawer shows pending evaluations at ${width}px`, async ({
    page,
  }) => {
    // The request log's own drawer, without the trace explorer.
    await setup(page, width, { explorer: false });
    await page.goto("/ui/#/logs");
    await page.locator(".app-shell").waitFor();
    await page
      .getByRole("button", {
        name: `Open trace of request ${requestID}`,
        exact: true,
      })
      .click();
    const drawer = page.getByRole("dialog", { name: "Trace" });
    await drawer.getByRole("treeitem").first().click();
    const pending = drawer.getByRole("region", { name: "Pending evaluations" });
    const items = pending.locator("li");
    await expect(items).toHaveCount(2);
    await expect(items.nth(0)).toContainText(
      "groundedness-with-a-long-evaluator-name-0123",
    );
    await expect(items.nth(0)).toContainText(/Pending · up to [23] min/);
    await expect(items.nth(0)).toContainText("on the trace");
    await expect(items.nth(1)).toContainText("helpfulness");
    await expect(items.nth(1)).toContainText("Pending · due now");
    await expect(items.nth(1)).toContainText("on the span");
    await expectFits(page, ".evaluation-pending li", "a pending run");
    await shot(page, `trace-pending-${width}`);
  });
}

test("backfill starts with a dry run", async ({ page }) => {
  const asked = await setup(page, 1440);
  await open(page, "#/evals/evaluators/ev_helpful");
  await page.getByRole("button", { name: "Backfill", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Backfill helpfulness" });
  await dialog.getByLabel("Backfill window").selectOption("168");
  await dialog.getByLabel("Backfill limit").fill("200");
  await expect(dialog.getByRole("button", { name: /^Queue/ })).toHaveCount(0);
  await dialog.getByRole("button", { name: "Dry run" }).click();
  const dry = dialog.getByLabel("Dry run");
  await expect(dry).toContainText("37 spans match");
  await expect(dry).toContainText("US$0.00407");
  await shot(page, "backfill-1440");
  await dialog.getByRole("button", { name: "Queue 37 runs" }).click();
  await expect(page.getByText("37 runs queued for version 3")).toBeVisible();
  const calls = sent(asked, "POST", "/evals/evaluators/ev_helpful/backfill");
  expect(calls.map((c) => [c.body.dry_run, c.body.limit])).toEqual([
    [true, 200],
    [false, 200],
  ]);
  const span =
    Date.parse(calls[0].body.until) - Date.parse(calls[0].body.since);
  expect(span).toBe(7 * 24 * 3_600_000);
});

test("editor: preview, save draft and publish at 1440px", async ({ page }) => {
  const asked = await setup(page, 1440);
  await open(page, "#/evals/evaluators/ev_helpful/edit");
  const form = formDialog(page, /^(New evaluator|Edit .+)$/);
  await expect(form.getByLabel("Name", { exact: true })).toHaveValue(
    "helpfulness",
  );
  // Two columns: the test pane sits beside the form.
  const [formBox, paneBox] = await Promise.all([
    form
      .locator(".evaluator-editor-columns")
      .locator(":scope > :first-child")
      .boundingBox(),
    form.getByLabel("Test pane").boundingBox(),
  ]);
  expect(paneBox.x).toBeGreaterThan(formBox.x + formBox.width - 2);
  // The live preview of the filter.
  const live = form.getByLabel("Filter preview");
  await expect(live.getByText("1,210 spans", { exact: true })).toBeVisible();
  await expect(live.getByText("7,360 spans", { exact: true })).toBeVisible();
  await expect(live.getByText("1,840 runs")).toBeVisible();
  await expect(live.getByText("US$0.202 per week")).toBeVisible();
  await expect(live.getByText("measured over 1840 judge calls")).toBeVisible();
  await expect(live.getByText("7,300 of 7,360 spans")).toBeVisible();
  await expect(live.getByText(/60 of the 7360 matching spans/)).toBeVisible();
  const link = live.getByRole("link", { name: "View matching traffic" });
  expect(await link.getAttribute("href")).toContain(
    "#/traces?scope=spans&q=span.kind",
  );
  // The filter is the query bar; a new sampling asks the preview again.
  const query = form.getByRole("combobox", { name: "Query" });
  await expect(query).toHaveValue(longFilter);
  await query.fill("span.kind:request origin:app capture:evaluation");
  await form.getByLabel("Sampling percent").fill("50");
  await expect(live.getByText("3,680 runs")).toBeVisible();
  // A path variable goes in at the prompt's cursor.
  await form.locator(".evaluator-paths summary").click();
  await form.getByLabel("Prompt", { exact: true }).evaluate((el) => {
    el.focus();
    el.setSelectionRange(el.value.length, el.value.length);
  });
  await form.getByRole("button", { name: "Insert span.model" }).click();
  await expect(form.getByLabel("Prompt", { exact: true })).toHaveValue(
    /\{\{span\.model\}\}$/,
  );
  await expectFits(page, ".evaluator-editor-columns > *", "an editor column");
  await expectFits(page, ".evaluator-preview > *", "the preview");
  await expectFits(page, ".evaluator-paths li", "a path variable");
  await shot(page, "editor-1440");

  await page.getByRole("button", { name: "Save draft" }).click();
  await expect(page.getByText("helpfulness saved as version 5")).toBeVisible();
  const saved = sent(asked, "PUT", "/evals/evaluators/ev_helpful");
  expect(saved).toHaveLength(1);
  expect(saved[0].body).toMatchObject({
    team_id: team.id,
    name: "helpfulness",
    scope: "span",
    filter: "span.kind:request origin:app capture:evaluation",
    sample_rate: 0.5,
    runs_on: "live",
    tracing: true,
    judge_model: "chat-default",
    max_daily_cost_usd: "5",
    output: { data_type: "boolean", pass: { op: "eq", value: 1 } },
    variables: { tone: { from: "metadata", path: "$.tone" } },
  });
  expect(saved[0].body.prompt).toMatch(/\{\{span\.model\}\}$/);

  await page.getByRole("button", { name: "Edit", exact: true }).click();

  // Publish says what a week is expected to judge and cost, then saves
  // and publishes.
  await page.getByRole("button", { name: "Publish", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Publish helpfulness" });
  await expect(
    dialog.getByText(/3,680 runs \(7,360 matching spans × 50% sampling\)/),
  ).toBeVisible();
  await expect(dialog.getByText("US$0.202 per week")).toBeVisible();
  expect(
    sent(asked, "POST", "/evals/evaluators/ev_helpful/publish"),
  ).toHaveLength(0);
  await dialog.getByRole("button", { name: "Save and publish" }).click();
  await expect(page.getByRole("tabpanel", { name: "Results" })).toBeVisible();
  expect(sent(asked, "PUT", "/evals/evaluators/ev_helpful")).toHaveLength(2);
  expect(
    sent(asked, "POST", "/evals/evaluators/ev_helpful/publish"),
  ).toHaveLength(1);
  expect(new URL(page.url()).hash).toBe("#/evals/evaluators/ev_helpful");
});

test("editor: a new evaluator starts with a filter and follows its scope", async ({
  page,
}) => {
  const asked = await setup(page, 1440);
  await open(page);
  await page.getByRole("button", { name: "New evaluator" }).click();
  expect(new URL(page.url()).hash).toBe("#/evals/evaluators/new");
  const form = formDialog(page, /^(New evaluator|Edit .+)$/);
  const query = form.getByRole("combobox", { name: "Query" });
  await expect(query).toHaveValue(
    "span.kind:request origin:app capture:evaluation",
  );
  await expect(
    form.getByLabel("Evaluator type").getByText("LLM judge", { exact: true }),
  ).toBeVisible();
  await expect(
    form
      .getByLabel("Evaluator type")
      .getByText("Decision model", { exact: true }),
  ).toBeVisible();
  await expect(form.getByLabel("Idle window", { exact: true })).toHaveCount(0);
  await form.getByLabel("Scope").getByRole("radio", { name: /Trace/ }).check();
  await expect(query).toHaveValue("origin:app");
  await expect(form.getByLabel("Idle window", { exact: true })).toHaveAttribute(
    "placeholder",
    "30 (default)",
  );
  await openFold(form, "Path variables of a trace evaluator");
  await expect(
    form.getByRole("button", { name: "Insert trace.spans", exact: true }),
  ).toBeVisible();
  await form
    .getByLabel("Scope")
    .getByRole("radio", { name: /Session/ })
    .check();
  await expect(form.getByLabel("Idle window", { exact: true })).toHaveAttribute(
    "placeholder",
    "900 (default)",
  );
  await openFold(form, "Path variables of a session evaluator");
  await expect(
    form.getByRole("button", {
      name: "Insert session.transcript",
      exact: true,
    }),
  ).toBeVisible();
  // Nothing is saved without a team and a name.
  await expect(
    form.getByRole("button", { name: "Save draft", exact: true }),
  ).toBeDisabled();
  await form.getByLabel("Team").selectOption(team.id);
  await form.getByLabel("Name", { exact: true }).fill("session-tone");
  await form.getByLabel("Idle window", { exact: true }).fill("120");
  await form.getByRole("button", { name: "Save draft", exact: true }).click();
  await expect(page.getByText("saved as version 1")).toBeVisible();
  const created = sent(asked, "POST", "/evals/evaluators");
  expect(created).toHaveLength(1);
  expect(created[0].body).toMatchObject({
    name: "session-tone",
    scope: "session",
    filter: "origin:app",
    sample_rate: 1,
    session_idle_seconds: 120,
  });
  expect(created[0].body.trace_idle_seconds).toBeUndefined();
  await expect(form).toHaveCount(0);
  await page
    .getByLabel("Evaluator actions", { exact: true })
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  await expect(form.getByLabel("Name", { exact: true })).toHaveValue(
    "session-tone",
  );
});

test("editor: auto test and manual test at 1440px", async ({ page }) => {
  const asked = await setup(page, 1440);
  await open(page, "#/evals/evaluators/ev_helpful/edit");
  const pane = page.getByLabel("Test pane");
  await expect(
    page.getByLabel("Filter preview").getByText("1,840 runs"),
  ).toBeVisible();
  await pane.getByLabel("Number of targets").fill("3");
  await pane.getByRole("button", { name: "Run auto test" }).click();
  const auto = pane.getByLabel("Auto test result");
  await expect(auto.getByText("50%")).toBeVisible();
  const rows = auto.getByLabel("Auto test rows").locator("li");
  await expect(rows).toHaveCount(3);
  await expect(rows.nth(0)).toContainText("Pass");
  await expect(rows.nth(0)).toContainText(
    "How do I rotate a key without downtime?",
  );
  await expect(rows.nth(0)).toContainText(
    "The answer addresses the question directly.",
  );
  await expect(rows.nth(0)).toContainText("US$0.00011");
  await expect(
    rows.nth(0).getByRole("button", { name: /^View trace / }),
  ).toBeVisible();
  await expect(rows.nth(1)).toContainText("Fail");
  await expect(rows.nth(2)).toContainText("content not captured");
  await expect(auto.getByLabel("Test cost")).toContainText(
    "US$0.00022 over 2 judge requests",
  );
  await expect(auto.getByLabel("Test cost")).toContainText(
    "origin: playground",
  );
  const autoCall = sent(asked, "POST", "/evals/evaluators/ev_helpful/test")[0]
    .body;
  expect(autoCall).toMatchObject({ mode: "auto", n: 3 });
  expect(autoCall.evaluator).toMatchObject({
    name: "helpfulness",
    scope: "span",
  });
  await expectFits(page, ".evaluator-test-rows li", "a test row");
  await expectFits(page, ".evaluator-test-content > *", "a test block");
  await shot(page, "editor-auto-test-1440");

  await pane.getByRole("button", { name: "Test manually" }).click();
  const run = pane.getByRole("button", { name: "Run", exact: true });
  await expect(run).toBeDisabled();
  await pane.getByLabel("Test target").selectOption({ index: 1 });
  await pane.getByRole("button", { name: "Resolve" }).click();
  const variables = pane.getByLabel("Resolved variables");
  await expect(variables.getByLabel("Value of input")).toHaveValue(
    "How do I rotate a key?",
  );
  await expect(variables.getByLabel("Value of tone")).toHaveValue("neutral");
  const calls = () => sent(asked, "POST", "/evals/evaluators/ev_helpful/test");
  expect(calls()[1].body).toMatchObject({
    mode: "manual",
    dry_run: true,
    target: { trace_id: traceID, span_id: spanID },
  });
  // An edited variable is what the run sends; Ctrl+Enter runs it.
  await variables.getByLabel("Value of tone").fill("sarcastic");
  await page.keyboard.press("Control+Enter");
  const verdict = pane.getByLabel("Manual test result");
  await expect(verdict.getByText("Pass", { exact: true })).toBeVisible();
  await expect(
    verdict.getByText("The answer addresses the question directly.", {
      exact: true,
    }),
  ).toBeVisible();
  await verdict.locator("summary").click();
  await expect(verdict.getByLabel("Raw judge answer")).toContainText(
    '"score":true',
  );
  await expect(verdict.getByText("Cost US$0.00011")).toBeVisible();
  expect(calls()).toHaveLength(3);
  expect(calls()[2].body.variables).toEqual({ tone: "sarcastic" });
  expect(calls()[2].body.dry_run).toBeUndefined();
  expect(calls()[2].body.target).toEqual({
    trace_id: traceID,
    span_id: spanID,
  });
  await expectFits(page, ".evaluator-manual > *", "a manual test block");
  await shot(page, "editor-manual-test-1440");
});

test("an unsaved evaluator is tested as a draft", async ({ page }) => {
  const asked = await setup(page, 1440);
  await open(page, "#/evals/evaluators/new");
  const form = formDialog(page, /^(New evaluator|Edit .+)$/);
  const pane = page.getByLabel("Test pane");
  await expect(
    pane.getByRole("button", { name: "Run auto test" }),
  ).toBeDisabled();
  await form.getByLabel("Team").selectOption(team.id);
  await form.getByLabel("Name", { exact: true }).fill("unsaved");
  await pane.getByRole("button", { name: "Run auto test" }).click();
  await expect(pane.getByLabel("Auto test rows").locator("li")).toHaveCount(3);
  const call = sent(asked, "POST", "/evals/evaluators/draft/test");
  expect(call).toHaveLength(1);
  expect(call[0].body.evaluator).toMatchObject({
    team_id: team.id,
    name: "unsaved",
  });
});

test("content the session may not read is said, not shown", async ({
  page,
}) => {
  await setup(page, 1440);
  await page.route(
    "**/api/v1/admin/evals/evaluators/ev_helpful/test",
    (route) =>
      route.fulfill({
        json: {
          mode: "manual",
          dry_run: true,
          rows: [
            { target: preview.targets[0], status: "ok", content_shown: false },
          ],
          counts: { pass: 0, fail: 0, none: 0, error: 0, skipped: 0 },
          categories: {},
          origin: "playground",
          content_shown: false,
        },
      }),
  );
  await open(page, "#/evals/evaluators/ev_helpful/edit");
  const pane = page.getByLabel("Test pane");
  await pane.getByRole("button", { name: "Test manually" }).click();
  await pane.getByLabel("Test target").selectOption({ index: 1 });
  await pane.getByRole("button", { name: "Resolve" }).click();
  await expect(
    pane
      .getByLabel("Resolved variables")
      .getByText(/needs the content permission/),
  ).toBeVisible();
  await expect(pane.locator("textarea")).toHaveCount(0);
});

test("at 390px the editor is read-only and Pause works", async ({ page }) => {
  const asked = await setup(page, 390);
  await open(page, "#/evals/evaluators/ev_helpful/edit");
  await expect(
    page.getByText("Edit on a wider screen (≥ 768 px)"),
  ).toBeVisible();
  await expect(formDialog(page, /^(New evaluator|Edit .+)$/)).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Save draft" })).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Edit", exact: true }),
  ).toHaveCount(0);
  await expect(page.getByLabel("Specification of version 4")).toContainText(
    "Tone: {{tone}}",
  );
  await expectFits(page, ".evaluator-page > *", "a page block");
  await expectFits(page, ".evaluator-head .identity-actions > *", "an action");
  await shot(page, "editor-readonly-390");
  await page.getByRole("button", { name: "Pause", exact: true }).click();
  await expect(page.getByText("helpfulness is paused")).toBeVisible();
  expect(
    sent(asked, "POST", "/evals/evaluators/ev_helpful/status")[0].body,
  ).toEqual({
    status: "paused",
  });
  await expect(
    page.locator(".evaluator-head").getByText("Paused", { exact: true }),
  ).toBeVisible();
  await page.getByRole("button", { name: "Resume", exact: true }).click();
  await expect(page.getByText("helpfulness is active")).toBeVisible();
  // The list says where evaluators are edited, and offers no New.
  await page.getByRole("button", { name: "Evaluators", exact: true }).click();
  await expect(page.getByRole("button", { name: "New evaluator" })).toHaveCount(
    0,
  );
  await expect(page.getByText(/Edit on a wider screen/)).toBeVisible();
});

test("a session without evaluators:publish sees no Publish or Pause", async ({
  page,
}) => {
  await setup(page, 1440, { permissions: ["evals:manage", "evaluators:test"] });
  await open(page, "#/evals/evaluators/ev_helpful?tab=versions");
  const actions = page.getByLabel("Evaluator actions");
  await expect(
    actions.getByRole("button", { name: "Edit", exact: true }),
  ).toBeVisible();
  for (const name of ["Pause", "Resume", "Disable", "Backfill"])
    await expect(
      actions.getByRole("button", { name, exact: true }),
    ).toHaveCount(0);
  await expect(page.getByText("evaluators:publish").first()).toBeVisible();
  await expect(page.getByRole("button", { name: /^Publish/ })).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Restore version 2" }),
  ).toBeVisible();
  await actions.getByRole("button", { name: "Edit", exact: true }).click();
  await expect(page.getByRole("button", { name: "Save draft" })).toBeEnabled();
  await expect(
    page.getByRole("button", { name: "Publish", exact: true }),
  ).toHaveCount(0);
});

test("a session without evals:manage or evaluators:test only reads", async ({
  page,
}) => {
  await setup(page, 1440, { permissions: [] });
  await open(page);
  await expect(page.getByRole("button", { name: "New evaluator" })).toHaveCount(
    0,
  );
  await page
    .getByRole("button", { name: "Open evaluator helpfulness" })
    .click();
  await expect(
    page.getByLabel("Evaluator actions").getByRole("button"),
  ).toHaveCount(0);
  await page.getByRole("tab", { name: "Versions" }).click();
  await expect(page.getByLabel("Evaluator versions").locator("li")).toHaveCount(
    4,
  );
  await expect(page.getByRole("button", { name: /^Restore/ })).toHaveCount(0);
});

test("an evaluator managed by configuration is read-only", async ({ page }) => {
  await setup(page, 1440);
  await page.route("**/api/v1/admin/evals/evaluators/ev_json", (route) =>
    route.fulfill({ json: evaluators[3] }),
  );
  await open(page, "#/evals/evaluators/ev_json?tab=configuration");
  await expect(
    page.getByText(/declared in the configuration file and is read-only/),
  ).toBeVisible();
  await expect(page.getByLabel("Evaluator actions")).toHaveCount(0);
  await expect(
    page.locator(".evaluator-head").getByText("Managed by configuration"),
  ).toBeVisible();
});

test("no evaluators: what they are, and templates to start from", async ({
  page,
}) => {
  await setup(page, 1440, { list: [] });
  await open(page);
  const empty = page.getByRole("note", { name: "No evaluators yet" });
  await expect(empty).toContainText("judges your traffic");
  const templates = page.getByLabel("Evaluator templates");
  await templates.getByRole("button", { name: "Helpfulness" }).click();
  const form = formDialog(page, /^(New evaluator|Edit .+)$/);
  await expect(form.getByLabel("Name", { exact: true })).toHaveValue(
    "Helpfulness",
  );
  await expect(form.getByLabel("Prompt", { exact: true })).toHaveValue(
    /Is it helpful\?$/,
  );
});

for (const width of [1440, 390]) {
  test(`with the flag off the Evaluators tab says so at ${width}px`, async ({
    page,
  }) => {
    const asked = await setup(page, width, { v2: false });
    await open(page, "#/evals");
    // One model: no rules tab, no earlier evaluator list.
    await expect(
      page.getByRole("tab", { name: "Captures", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("tab", { name: "Live", exact: true }),
    ).toHaveCount(0);
    await page.getByRole("tab", { name: /Evaluators/ }).click();
    await expect(
      page.getByRole("note", { name: "Evaluators are off" }),
    ).toBeVisible();
    await expect(formDialog(page, /^(New evaluator|Edit .+)$/)).toHaveCount(0);
    expect(asked.some((a) => a.path === "/evaluation/settings")).toBe(false);
    await page.getByRole("tab", { name: "Captures", exact: true }).click();
    await expect(page.getByLabel("Rule form")).toHaveCount(0);
  });
}

test("with the flag on the captures stay, without the rules", async ({
  page,
}) => {
  await setup(page, 1440);
  await open(page);
  await page.getByRole("tab", { name: "Captures", exact: true }).click();
  await expect(
    page.getByRole("heading", { name: "Recent captures" }),
  ).toBeVisible();
  await expect(page.getByLabel("Rule form")).toHaveCount(0);
  await expect(
    page.getByRole("note", { name: "No evaluation rules" }),
  ).toHaveCount(0);
  expect(new URL(page.url()).hash).toBe("#/evals");
});

// The follow-ups of the backend review: the route's price, the warnings of
// a manual test, and the server's own words on a refusal.

const refuse = (page, method, suffix, status, code, message) =>
  page.route(`**/api/v1/admin/evals/evaluators${suffix}`, (route) =>
    route.request().method() === method
      ? route.fulfill({ status, json: { error: { code, message } } })
      : route.fallback(),
  );
const previewWith = (page, extra) =>
  page.route("**/api/v1/admin/evals/evaluators/preview", (route) =>
    route.fulfill({ json: { ...preview, ...extra } }),
  );

test("the judge route shows its price, or that it has none", async ({
  page,
}) => {
  await setup(page, 1440);
  await previewWith(page, {
    cost: {
      basis: "estimated",
      per_run_usd: "0.000061",
      weekly_usd: "0.112240",
      input_per_million_usd: 0.15,
      output_per_million_usd: 0.6,
    },
  });
  await open(page, "#/evals/evaluators/ev_helpful/edit");
  const form = formDialog(page, /^(New evaluator|Edit .+)$/);
  await expect(form.getByLabel("Judge route price")).toHaveText(
    "US$0.15 in · US$0.60 out per million tokens",
  );
  // A span evaluator's filter reads the span itself.
  await expect(form.getByLabel("Filter scope")).toContainText(
    "child. and parent. terms are for trace and session evaluators",
  );
  await expectFits(page, ".evaluator-editor .identity-grid > *", "a field");
  await form.getByLabel("Scope").getByRole("radio", { name: /Trace/ }).check();
  await expect(form.getByLabel("Filter scope")).toHaveCount(0);
  // A route without a price says what that means for the ceiling.
  await previewWith(page, { cost: { basis: "unknown" } });
  await form.getByLabel("Sampling percent").fill("10");
  await expect(form.getByLabel("Judge route price")).toContainText(
    "no price: its cost is unknown and a daily cost ceiling cannot be enforced",
  );
  await expectFits(page, ".evaluator-editor .identity-grid > *", "a field");
  await shot(page, "editor-route-price-1440");
});

test("a manual test marks empty and coinciding variables", async ({ page }) => {
  await setup(page, 1440);
  await page.route(
    "**/api/v1/admin/evals/evaluators/ev_helpful/test",
    (route) =>
      route.fulfill({
        json: {
          mode: "manual",
          dry_run: true,
          rows: [
            {
              target: preview.targets[0],
              status: "ok",
              content_shown: true,
              variables: {
                input: "Create the next key.",
                output: "Create the next key.",
                tone: "",
              },
            },
          ],
          counts: { pass: 0, fail: 0, none: 0, error: 0, skipped: 0 },
          categories: {},
          origin: "playground",
          content_shown: true,
        },
      }),
  );
  await open(page, "#/evals/evaluators/ev_helpful/edit");
  const pane = page.getByLabel("Test pane");
  await pane.getByRole("button", { name: "Test manually" }).click();
  await pane.getByLabel("Test target").selectOption({ index: 1 });
  await pane.getByRole("button", { name: "Resolve" }).click();
  const variables = pane.getByLabel("Resolved variables");
  await expect(
    variables.getByText("{{tone}} resolved to nothing on this target."),
  ).toBeVisible();
  await expect(variables.getByText(/resolved to nothing/)).toHaveCount(1);
  await expect(
    variables.getByText(
      /\{\{input\}\} and \{\{output\}\} resolved to the same value/,
    ),
  ).toBeVisible();
  await expectFits(page, ".evaluator-manual section > *", "a variable");
  await shot(page, "editor-manual-warnings-1440");
});

test("a refusal shows the server's own message", async ({ page }) => {
  await setup(page, 1440);
  await open(page, "#/evals/evaluators/ev_helpful/edit");
  const publish = async () => {
    await page.getByRole("button", { name: "Publish", exact: true }).click();
    await page.getByRole("button", { name: "Save and publish" }).click();
  };
  // 422 on publish: the route has no price for the ceiling.
  const ceiling =
    "The judge route chat-default has no price: a daily cost ceiling cannot be enforced on it. Price the route or remove the ceiling";
  await refuse(
    page,
    "POST",
    "/ev_helpful/publish",
    422,
    "ceiling_needs_price",
    ceiling,
  );
  await publish();
  await expect(page.getByRole("status").getByText(ceiling)).toBeVisible();
  // The editor stays open on the saved draft.
  await expect(formDialog(page, /^(New evaluator|Edit .+)$/)).toBeVisible();
  const filter =
    "Give the evaluator a filter before publishing it: a judge that calls a model does not run on every span, trace or session";
  await refuse(
    page,
    "POST",
    "/ev_helpful/publish",
    422,
    "filter_required",
    filter,
  );
  await publish();
  await expect(page.getByRole("status").getByText(filter)).toBeVisible();
  // 409 on save: the name is taken.
  const duplicate =
    "Another evaluator of this team has this name; results and metrics are named after the evaluator";
  await refuse(page, "PUT", "/ev_helpful", 409, "duplicate_name", duplicate);
  await page.getByRole("button", { name: "Save draft" }).click();
  await expect(page.getByRole("status").getByText(duplicate)).toBeVisible();
  // 403 on a test: the session may not read the team's content.
  const forbidden =
    "Reading this team's captured content requires content_sent:read";
  await refuse(
    page,
    "POST",
    "/ev_helpful/test",
    403,
    "content_read_forbidden",
    forbidden,
  );
  const pane = page.getByLabel("Test pane");
  await pane.getByRole("button", { name: "Run auto test" }).click();
  await expect(pane.getByRole("alert")).toHaveText(forbidden);
  await expectFits(page, ".evaluator-test-content > *", "a test block");
  await expectFits(page, ".evaluator-editor > *", "an editor block");
});

test("without logs:read no target is listed, and IDs can be pasted", async ({
  page,
}) => {
  const asked = await setup(page, 1440, { without: ["logs:read"] });
  await previewWith(page, { targets: [] });
  await open(page, "#/evals/evaluators/ev_helpful/edit");
  const pane = page.getByLabel("Test pane");
  await pane.getByRole("button", { name: "Test manually" }).click();
  await expect(pane.getByLabel("No targets")).toContainText(
    "Listing the matching targets needs the logs:read permission",
  );
  await expect(pane.getByLabel("Test target").locator("option")).toHaveCount(1);
  await pane.getByLabel("Trace ID").fill(traceID);
  await pane.getByLabel("Span ID").fill(spanID);
  await pane.getByRole("button", { name: "Resolve" }).click();
  await expect(
    pane.getByLabel("Resolved variables").getByLabel("Value of tone"),
  ).toHaveValue("neutral");
  expect(
    sent(asked, "POST", "/evals/evaluators/ev_helpful/test")[0].body,
  ).toMatchObject({
    mode: "manual",
    dry_run: true,
    target: { trace_id: traceID, span_id: spanID },
  });
  await expectFits(page, ".evaluator-manual > *", "a manual test block");
});

// The library, a code evaluator, a decision model's question and
// the runs on chosen traffic.
test("the library opens from New evaluator and a code template fills the editor at 1440px", async ({
  page,
}) => {
  const asked = await setup(page, 1440, { code: true });
  await open(page);
  await page.getByRole("button", { name: "New evaluator" }).click();
  const gallery = page.getByRole("dialog", { name: "Add an evaluator" });
  await expect(
    gallery
      .getByLabel("Start from scratch")
      .getByRole("button", { name: "Code" }),
  ).toBeVisible();
  const rail = gallery.getByLabel("Template categories");
  await expect(rail.getByRole("button", { name: /^All/ })).toContainText("7"); // three templates and the team's four evaluators
  await expect(
    rail.getByRole("button", { name: /Your evaluators/ }),
  ).toBeVisible();
  await rail.getByRole("button", { name: /Gateway signals/ }).click();
  await expect(gallery.getByLabel("Templates").locator("li")).toHaveCount(1);
  await gallery.getByLabel("Search templates").fill("refus");
  await rail.getByRole("button", { name: /^All/ }).click();
  await expect(gallery.getByLabel("Templates").locator("li")).toHaveCount(1);
  await expectFits(page, ".evaluator-gallery-card", "a template card");
  await shot(page, "library-1440");
  await gallery.getByLabel("Search templates").fill("");
  await gallery
    .getByRole("button", { name: "Use template trace_error_spans" })
    .click();
  const form = formDialog(page, /^(New evaluator|Edit .+)$/);
  await expect(form.getByLabel("Name", { exact: true })).toHaveValue(
    "trace_error_spans",
  );
  const editor = form.getByLabel("Code", { exact: true }).last();
  await expect(editor).toHaveValue(/function evaluate\(data\)/);
  // Format re-indents by braces.
  await form.getByRole("button", { name: "Format", exact: true }).click();
  await expect(editor).toHaveValue(/\n  const errors/);
  await form.locator(".evaluator-code summary").click();
  await expect(form.getByLabel("Built-ins")).toContainText("similarity(a, b)");
  await expect(form.getByLabel("Judge route")).toHaveCount(0);
  await expect(form.getByLabel("Prompt", { exact: true })).toHaveCount(0);
  await form.getByLabel("Team").selectOption(team.id);
  await expectFits(page, ".evaluator-code", "the code editor");
  await shot(page, "code-editor-1440");
  await page.getByRole("button", { name: "Save draft" }).click();
  await expect
    .poll(() => sent(asked, "POST", "/evals/evaluators").length)
    .toBe(1);
  const created = sent(asked, "POST", "/evals/evaluators");
  expect(created).toHaveLength(1);
  expect(created[0].body).toMatchObject({
    name: "trace_error_spans",
    scope: "trace",
    output: {
      data_type: "numeric",
      min: 0,
      max: 10000,
      pass: { op: "eq", value: 0 },
    },
  });
  expect(created[0].body.code).toMatch(/function evaluate\(data\)/);
  expect(created[0].body.judge_model).toBeUndefined();
  expect(created[0].body.prompt).toBeUndefined();
});

test("a placeholder is named in the code editor", async ({ page }) => {
  await setup(page, 1440, { code: true });
  await open(page);
  await page.getByRole("button", { name: "New evaluator" }).click();
  await page
    .getByRole("button", { name: "Use template user_input_contains" })
    .click();
  await expect(
    formDialog(page, /^(New evaluator|Edit .+)$/).getByText(
      /Replace before publishing/,
    ),
  ).toContainText("Replace before publishing: the text to look for");
});

test("a decision model takes a question and what each option covers", async ({
  page,
}) => {
  const asked = await setup(page, 1440, { code: true, decider: true });
  await open(page);
  await page.getByRole("button", { name: "New evaluator" }).click();
  await page
    .getByLabel("Start from scratch")
    .getByRole("button", { name: "Decision model" })
    .click();
  const form = formDialog(page, /^(New evaluator|Edit .+)$/);
  await form.getByLabel("Team").selectOption(team.id);
  await form.getByLabel("Name", { exact: true }).fill("topic");
  await form.getByLabel("Output", { exact: true }).selectOption("categorical");
  await form.getByLabel("Categories", { exact: true }).fill("billing, other");
  const builder = form.getByLabel("Decision model question");
  await builder
    .getByLabel("State fields")
    .getByLabel("The model alias")
    .check();
  await expect(form.getByLabel("Prompt", { exact: true })).toHaveValue(
    /"model": \{\{span\.model\}\}/,
  );
  await expect(builder.getByLabel("State preview")).toContainText("3 fields");
  await builder
    .getByLabel("Question")
    .fill("Which topic is the request in `input` about?");
  await builder.getByLabel("What billing covers").fill("payments and refunds");
  await page.getByRole("button", { name: "Save draft" }).click();
  await expect
    .poll(() => sent(asked, "POST", "/evals/evaluators").length)
    .toBe(1);
  const created = sent(asked, "POST", "/evals/evaluators");
  expect(created[0].body.judge_model).toBe("decider");
  expect(created[0].body.output).toMatchObject({
    data_type: "categorical",
    categories: ["billing", "other"],
    question: "Which topic is the request in `input` about?",
    options: { billing: "payments and refunds" },
  });
});

for (const width of [1440, 390]) {
  test(`the Runs tab: progress, a run over a query and cancel at ${width}px`, async ({
    page,
  }) => {
    const asked = await setup(page, width, { code: true });
    await open(page, "#/evals/evaluators/ev_helpful?tab=runs");
    const panel = page.getByLabel("On-demand runs");
    await expect(
      panel.getByRole("progressbar", { name: "Progress of run odr_1" }),
    ).toHaveAttribute("aria-valuenow", "40");
    await expect(panel.getByText("2 of 5 judged · 3 waiting")).toBeVisible();
    await expect(panel.getByLabel("Outcomes")).toContainText("code no result");
    await expectFits(page, ".evaluator-runs > li", "a run");
    await shot(page, `runs-${width}`);
    if (width === 390) {
      // On a phone the runs read; starting one is on a wider screen.
      await expect(panel.getByLabel("Run over a query")).toHaveCount(0);
      return;
    }
    await panel.getByLabel("Run query").fill("tag.env:prod");
    await panel.getByRole("button", { name: "Count and cost" }).click();
    await expect(
      panel.getByRole("status", { name: "Run estimate" }),
    ).toContainText("12 targets");
    await panel.getByRole("button", { name: "Run", exact: true }).click();
    await expect(panel.getByText("Queued 12 of 12 targets.")).toBeVisible();
    const run = sent(asked, "POST", "/evals/evaluators/ev_helpful/run");
    expect(run[1].body.query).toMatchObject({
      scope: "traces",
      q: "tag.env:prod",
      limit: 100,
    });
    await panel
      .getByRole("button", { name: "Cancel the targets not started" })
      .click();
    await expect
      .poll(
        () =>
          sent(asked, "POST", "/evals/evaluators/ev_helpful/runs/odr_1/cancel")
            .length,
      )
      .toBe(1);
  });
}

test("a code run in the test pane shows its console output and the data it read", async ({
  page,
}) => {
  await setup(page, 1440, { code: true });
  await page.route(
    "**/api/v1/admin/evals/evaluators/ev_helpful/test",
    (route) =>
      route.fulfill({
        json: {
          mode: "manual",
          dry_run: false,
          rows: [
            {
              ...testRow(1),
              logs: ["answer 9 chars"],
              data: { scope: "span", output: "Paris." },
              raw: "true",
              explanation: "answered 9 characters",
            },
          ],
          counts: { pass: 1, fail: 0, none: 0, error: 0, skipped: 0 },
          categories: {},
          origin: "playground",
          content_shown: true,
          pass_rate: 1,
        },
      }),
  );
  await open(page, "#/evals/evaluators/ev_helpful/edit");
  const pane = page.getByLabel("Test pane");
  await pane.getByRole("button", { name: "Test manually" }).click();
  await pane.getByLabel("Test target").selectOption({ index: 1 });
  await pane.getByRole("button", { name: "Resolve" }).click();
  await pane.getByRole("button", { name: "Run", exact: true }).click();
  await expect(pane.getByLabel("Console output")).toHaveText("answer 9 chars");
  await pane.getByText("Data the code read").click();
  await expect(pane.getByLabel("Code data")).toContainText(
    '"output": "Paris."',
  );
});

for (const width of [1440, 390]) {
  test(`Create evaluator from this span opens the editor on that span at ${width}px`, async ({
    page,
  }) => {
    await setup(page, width, { code: true });
    await open(
      page,
      `#/evals/evaluators/new?trace=${traceID}&span=${spanID}&team=${encodeURIComponent(team.id)}`,
    );
    if (width === 390) {
      // A phone reads evaluators; it does not write one.
      await expect(
        page.getByRole("button", { name: "Save draft" }),
      ).toHaveCount(0);
      return;
    }
    const form = formDialog(page, /^(New evaluator|Edit .+)$/);
    await expect(form.getByLabel("Team")).toHaveValue(team.id);
    const pane = page.getByLabel("Test pane");
    await expect(
      pane.getByRole("button", { name: "Test manually" }),
    ).toHaveAttribute("aria-pressed", "true");
    await expect(pane.getByLabel("Trace ID")).toHaveValue(traceID);
    await expect(pane.getByLabel("Span ID")).toHaveValue(spanID);
  });
}

test("an empty Evaluators page recommends starting points and opens the library", async ({
  page,
}) => {
  await setup(page, 1440, { code: true, list: [] });
  await open(page);
  await expect(page.getByText("No evaluators yet")).toBeVisible();
  await expect(
    await revealHelp(
      page.getByRole("note", { name: "No evaluators yet" }),
      /or your own JavaScript/,
    ),
  ).toBeVisible();
  const rec = page.getByLabel("Recommended starting points");
  await expect(
    rec.getByRole("button", { name: "failure_to_answer" }),
  ).toBeVisible();
  await expect(
    rec.getByRole("button", { name: "trace_error_spans" }),
  ).toBeVisible();
  await rec.getByRole("button", { name: /Browse all templates/ }).click();
  await expect(
    page.getByRole("dialog", { name: "Add an evaluator" }),
  ).toBeVisible();
  await page.keyboard.press("Escape");
  await rec.getByRole("button", { name: "trace_error_spans" }).click();
  await expect(
    formDialog(page, /^(New evaluator|Edit .+)$/).getByLabel("Name", {
      exact: true,
    }),
  ).toHaveValue("trace_error_spans");
});

test("Your evaluators: starting from one of the team's makes a copy", async ({
  page,
}) => {
  const asked = await setup(page, 1440, { code: true });
  await open(page);
  await page.getByRole("button", { name: "New evaluator" }).click();
  const gallery = page.getByRole("dialog", { name: "Add an evaluator" });
  await gallery
    .getByLabel("Template categories")
    .getByRole("button", { name: /Your evaluators/ })
    .click();
  await gallery
    .getByRole("button", { name: "Use template helpfulness_copy" })
    .click();
  const form = formDialog(page, /^(New evaluator|Edit .+)$/);
  await expect(form.getByLabel("Name", { exact: true })).toHaveValue(
    "helpfulness_copy",
  );
  await form.getByLabel("Team").selectOption(team.id);
  await page.getByRole("button", { name: "Save draft" }).click();
  await expect
    .poll(() => sent(asked, "POST", "/evals/evaluators").length)
    .toBe(1);
  const created = sent(asked, "POST", "/evals/evaluators");
  expect(created).toHaveLength(1);
  expect(created[0].body.name).toBe("helpfulness_copy");
  expect(created[0].body.prompt).toContain("{{");
});

test("a code evaluator's auto test shows a value histogram, Not evaluated rows and console output", async ({
  page,
}) => {
  await setup(page, 1440, { code: true });
  await page.route(
    "**/api/v1/admin/evals/evaluators/ev_helpful/test",
    (route) =>
      route.request().postDataJSON()?.mode !== "auto"
        ? route.fallback()
        : route.fulfill({
            json: {
              mode: "auto",
              dry_run: false,
              rows: [
                {
                  ...testRow(1),
                  value: 0,
                  assessment: "pass",
                  logs: ["0 errors"],
                },
                { ...testRow(2), value: 0, assessment: "pass" },
                { ...testRow(3), value: 2, assessment: "fail" },
                {
                  ...testRow(4),
                  status: "skipped",
                  status_reason: "code_no_result",
                  value: undefined,
                  assessment: undefined,
                },
              ],
              counts: { pass: 2, fail: 1, none: 0, error: 0, skipped: 1 },
              categories: {},
              origin: "playground",
              content_shown: true,
              pass_rate: 0.6667,
            },
          }),
  );
  await open(page, "#/evals/evaluators/ev_helpful/edit");
  const pane = page.getByLabel("Test pane");
  await pane.getByRole("button", { name: "Run auto test" }).click();
  const bars = pane.getByLabel("Values");
  await expect(bars.locator("li.is-pass")).toHaveCount(1);
  await expect(bars.locator("li.is-fail")).toHaveCount(1);
  await expect(bars.getByText("Not evaluated")).toBeVisible();
  const rows = pane.getByLabel("Auto test rows");
  await expect(rows.getByLabel("Console output").first()).toHaveText(
    "0 errors",
  );
  await expect(rows).toContainText("code no result");
});
