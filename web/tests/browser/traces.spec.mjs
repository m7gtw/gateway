import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// The trace explorer (traces and spans over one query bar, with
// lenses, facets, a time range and cursor pages) and the trace detail
// (tree, time-ruled waterfall, agent graph; span tabs Span, Evaluations,
// Feedback, Logs, Annotations; captured content by permission with images
// and audio inline). Geometry is checked at 1440 and 390 px with an
// overflow probe per container.

const T1 = "1".repeat(32);
const T2 = "2".repeat(32);
const JUDGE = "9".repeat(32);
const start = Date.parse("2026-11-24T12:00:00Z");
const at = (ms) => new Date(start + ms).toISOString();
const span = (id, parent, kind, name, offset, us, extra = {}) => ({
  trace_id: T1,
  span_id: id,
  ...(parent ? { parent_span_id: parent } : {}),
  trace_source: "gateway",
  request_id: extra.request_id ?? "req-agent-1",
  kind,
  name,
  origin: "app",
  started_at: at(offset),
  duration_us: us,
  status: "ok",
  cost_state: "none",
  written_at: at(5000),
  ...extra,
});
// An agent run: a planner request that calls two tools in parallel and
// hands over to a second agent, whose first provider attempt fails.
const spans = [
  span(
    "a000000000000001",
    "",
    "request",
    "POST /v1/chat/completions",
    0,
    1800000,
    {
      subkind: "chat",
      http_status: 200,
      model: "chat-default",
      input_tokens: 220,
      output_tokens: 90,
      cost_state: "partial",
      cost_usd: "0.0000042",
      session_id: "sess-42",
      end_user: "user-7",
      attributes: {
        route: "POST /v1/chat/completions",
        attempts: 1,
        agent: "planner",
        capture_state: "evaluation",
        capture_id: "cc_1",
        structure: { messages: 2, roles: "su" },
      },
    },
  ),
  span(
    "a000000000000002",
    "a000000000000001",
    "routing",
    "route chat-default",
    1,
    90,
    {
      attributes: {
        strategy: "ordered",
        candidates: 2,
        chosen_target: "primary",
      },
    },
  ),
  span(
    "a000000000000003",
    "a000000000000001",
    "guardrail",
    "guardrail pii-in input",
    2,
    400,
    {
      attributes: {
        guardrail: "pii-in",
        stage: "input",
        outcome: "masked",
        mode: "mask",
        findings: 1,
      },
    },
  ),
  span(
    "a000000000000004",
    "a000000000000001",
    "provider_attempt",
    "provider.attempt primary gpt-4o-mini",
    5,
    600000,
    {
      attempt: 1,
      provider: "primary",
      provider_model: "gpt-4o-mini",
      input_tokens: 220,
      output_tokens: 90,
      cost_state: "known",
      cost_usd: "0.0000042",
      attributes: { outcome: "answered", final: true },
    },
  ),
  span(
    "a000000000000005",
    "a000000000000001",
    "tool",
    "execute_tool search_docs",
    700,
    400000,
    {
      attributes: { server: "docs", tool: "search_docs", status: 200 },
    },
  ),
  span(
    "a000000000000006",
    "a000000000000001",
    "tool",
    "execute_tool lookup_order",
    720,
    380000,
    {
      attributes: { server: "orders", tool: "lookup_order", status: 200 },
    },
  ),
  span(
    "b000000000000001",
    "a000000000000001",
    "request",
    "POST /v1/chat/completions",
    1150,
    640000,
    {
      request_id: "req-agent-2",
      subkind: "chat",
      http_status: 200,
      model: "chat-fallback",
      input_tokens: 80,
      output_tokens: 30,
      cost_state: "unknown",
      session_id: "sess-42",
      attributes: {
        attempts: 2,
        fell_back: true,
        agent: "writer",
        capture_state: "not_captured",
      },
    },
  ),
  span(
    "b000000000000002",
    "b000000000000001",
    "provider_attempt",
    "provider.attempt flaky gpt-4o",
    1152,
    200000,
    {
      request_id: "req-agent-2",
      attempt: 1,
      status: "error",
      http_status: 500,
      error_code: "upstream_http_error",
      provider: "flaky",
      provider_model: "gpt-4o",
      cost_state: "unknown",
      events: [
        {
          name: "attempt_failed",
          time: at(1352),
          attributes: { outcome: "provider_error", http_status: 500 },
        },
      ],
    },
  ),
  span(
    "b000000000000003",
    "b000000000000001",
    "provider_attempt",
    "provider.attempt backup gpt-4o",
    1360,
    420000,
    {
      request_id: "req-agent-2",
      attempt: 2,
      provider: "backup",
      provider_model: "gpt-4o",
      cost_state: "unknown",
    },
  ),
];
const result = (id, name, source, assessment, extra = {}) => ({
  id,
  team_id: "team-a",
  name,
  data_type: "numeric",
  metric_type: "score",
  value: assessment === "pass" ? 1 : 0,
  source,
  scope: "span",
  target_type: "request",
  target_id: "req-agent-1",
  trace_id: T1,
  span_id: "a000000000000001",
  request_id: "req-agent-1",
  assessment,
  status: "ok",
  valid: true,
  revision: 0,
  edited: false,
  created_by: "judge",
  created_at: at(9000),
  ...extra,
});
const evaluations = [
  result("ev1", "helpfulness", "llm", "fail", {
    judge_trace_id: JUDGE,
    judge_request_id: "judge-req-1",
    evaluator_id: "evl_1",
    evaluator_version: 3,
  }),
  result("ev2", "groundedness", "code", "pass"),
  result("ev3", "thumbs", "feedback", "pass", { submitter: "user-7" }),
  result("ev4", "reviewed", "human", "pass", { created_by: "ana" }),
];
const summary = {
  trace_id: T1,
  first_at: at(0),
  last_at: at(1800),
  root_span_id: "a000000000000001",
  root_request_id: "req-agent-1",
  root_name: "POST /v1/chat/completions",
  spans: spans.length,
  requests: 2,
  llm_calls: 3,
  tool_calls: 2,
  errors: 1,
  fell_back: true,
  cache_hits: 0,
  guardrail_flags: 1,
  dropped_spans: 0,
  cost_state: "partial",
  cost_usd: "0.0000042",
  input_tokens: 300,
  output_tokens: 120,
  models: ["chat-default", "chat-fallback"],
  session_id: "sess-42",
  end_user: "user-7",
  origin: "app",
  updated_at: at(5000),
};
const trace = {
  trace_id: T1,
  team_id: "team-a",
  summary,
  spans,
  truncated: false,
  retained: false,
  valuation_shown: true,
  links: { apm: "https://apm.example.com/trace/" + T1 },
  source: "database",
  evaluations,
};
const bigTrace = (() => {
  const list = [
    { ...spans[0], trace_id: T2, span_id: "c000000000000000", attributes: {} },
  ];
  for (let i = 1; i < 2000; i++)
    list.push({
      ...spans[3],
      trace_id: T2,
      span_id: "c" + String(i).padStart(15, "0"),
      parent_span_id:
        i % 10 === 1
          ? "c000000000000000"
          : "c" + String(i - 1).padStart(15, "0"),
      name: "provider.attempt step " + i,
      started_at: at(i),
      duration_us: 900,
      status: i === 777 ? "error" : "ok",
    });
  return {
    ...trace,
    trace_id: T2,
    spans: list,
    evaluations: [],
    summary: { ...summary, trace_id: T2, spans: 2000, errors: 1 },
  };
})();
const judgeTrace = {
  ...trace,
  trace_id: JUDGE,
  evaluations: [],
  spans: [
    span("d000000000000001", "", "judge", "judge helpfulness", 0, 300000, {
      trace_id: JUDGE,
      origin: "evaluation",
      request_id: "judge-req-1",
      links: [
        { trace_id: T1, span_id: "a000000000000001", relation: "evaluates" },
      ],
    }),
  ],
  summary: {
    ...summary,
    trace_id: JUDGE,
    spans: 1,
    errors: 0,
    origin: "evaluation",
  },
  judge_of: {
    evaluation_id: "ev1",
    evaluator_id: "evl_1",
    evaluator_name: "helpfulness",
    evaluator_version: 3,
    scope: "span",
    trace_id: T1,
    span_id: "a000000000000001",
    request_id: "req-agent-1",
    status: "ok",
  },
};
const rowEvaluations = {
  failed: 1,
  passed: 3,
  neutral: 0,
  pending: 0,
  errors: 0,
  results: evaluations.map((e) => ({
    id: e.id,
    name: e.name,
    source: e.source,
    scope: e.scope,
    span_id: e.span_id,
    assessment: e.assessment,
    status: e.status,
    metric_type: e.metric_type,
    value: e.value,
  })),
};
const traceRows = [
  {
    team_id: "team-a",
    ...summary,
    duration_us: 1800000,
    evaluations: rowEvaluations,
  },
  ...Array.from({ length: 49 }, (_, i) => ({
    team_id: "team-a",
    ...summary,
    trace_id: (i + 32).toString(16).padStart(2, "0").repeat(16),
    root_request_id: "req-" + i,
    root_name:
      i % 7 === 0
        ? "POST /v1/responses with a rather long route name to wrap"
        : "POST /v1/chat/completions",
    first_at: at(-60000 * (i + 1)),
    errors: 0,
    fell_back: false,
    cost_state: "known",
    cost_usd: "0.000012",
    session_id: "",
    duration_us: 300000 + i * 1000,
    models: ["chat-default"],
  })),
];
const moreRows = Array.from({ length: 7 }, (_, i) => ({
  ...traceRows[1],
  trace_id: (i + 160).toString(16).repeat(16),
  root_request_id: "req-more-" + i,
}));
const spanRows = spans.map((s) => ({
  ...s,
  team_id: "team-a",
  attributes: undefined,
  events: undefined,
}));
spanRows[0].evaluations = rowEvaluations;
const cards = [
  { name: "helpfulness", source: "llm", pass: 31, fail: 9, none: 2, total: 42 },
  {
    name: "groundedness",
    source: "code",
    pass: 40,
    fail: 1,
    none: 0,
    total: 41,
  },
  {
    name: "thumbs",
    source: "feedback",
    pass: 12,
    fail: 3,
    none: 0,
    total: 15,
    mean: 0.8,
  },
];
const facets = (scope) => ({
  scope,
  total: scope === "spans" ? 9 : 57,
  fields:
    scope === "spans"
      ? [
          "status",
          "origin",
          "model",
          "team",
          "fell_back",
          "cache",
          "guardrail.flagged",
          "span.kind",
          "provider",
        ]
      : [
          "status",
          "origin",
          "model",
          "team",
          "fell_back",
          "cache",
          "guardrail.flagged",
          "trace.errors",
        ],
  facets: {
    status: [
      { value: "ok", count: 50 },
      { value: "error", count: 7 },
    ],
    origin: [
      { value: "app", count: 52 },
      { value: "evaluation", count: 5 },
    ],
    model: Array.from({ length: 9 }, (_, i) => ({
      value: "model-" + i,
      count: 20 - i,
    })),
    team: [{ value: "team-a", count: 57 }],
    fell_back: [
      { value: "false", count: 54 },
      { value: "true", count: 3 },
    ],
    cache: [{ value: "none", count: 57 }],
    "guardrail.flagged": [
      { value: "false", count: 56 },
      { value: "true", count: 1 },
    ],
    ...(scope === "spans"
      ? {
          "span.kind": [
            { value: "request", count: 2 },
            { value: "provider_attempt", count: 3 },
          ],
        }
      : {}),
  },
  max: { "trace.errors": 3, "trace.spans": 9 },
  evaluators: cards,
  histogram: Array.from({ length: 24 }, (_, i) => ({
    at: at(-3600000 * (24 - i)),
    ok: 2 + (i % 5),
    errors: i % 6 === 0 ? 1 : 0,
  })),
  histogram_step_seconds: 3600,
});
const fieldsView = {
  fields: [
    {
      name: "status",
      type: "enum",
      values: ["ok", "error", "unset"],
      scopes: ["traces", "spans"],
      help: "ok or error",
    },
    {
      name: "model",
      type: "text",
      scopes: ["traces", "spans"],
      help: "A model alias",
    },
    {
      name: "duration",
      type: "duration",
      scopes: ["traces", "spans"],
      help: "Duration",
    },
    {
      name: "span.kind",
      type: "enum",
      values: ["request", "tool"],
      scopes: ["spans"],
      help: "Span kind",
    },
  ],
  evaluation_fields: [
    { name: "evaluation.<name>.assessment", help: "pass, fail or none" },
  ],
  syntax: ["field:value", "-field:value (not)"],
  examples: ["status:error", "fell_back:true -cache:hit"],
};
const records = (spanID, scope) => {
  const all = [
    {
      time: at(0),
      kind: "request_log",
      title: "Request log: chat chat-default",
      detail: "HTTP 200, 1800 ms",
      request_id: "req-agent-1",
      status: "ok",
      link: "request",
      link_id: "req-agent-1",
    },
    {
      time: at(0),
      kind: "charge_line",
      title: "Charge line: attempt 1, primary gpt-4o-mini",
      detail: "answered, cost known",
      request_id: "req-agent-1",
      status: "ok",
      amount_usd: "0.0000042",
    },
    {
      time: at(1),
      kind: "delivery_receipt",
      title: "Delivery receipt: completed",
      detail: "accepted",
      request_id: "req-agent-1",
      status: "ok",
      link: "receipts",
    },
    {
      time: at(2),
      kind: "guardrail",
      title: "Guardrail: pii-in (input)",
      detail: "masked, 1 findings",
      request_id: "req-agent-1",
      span_id: "a000000000000003",
      status: "error",
    },
    {
      time: at(3),
      kind: "content_capture",
      title: "Captured content: both",
      detail: "purposes audit, evaluation",
      request_id: "req-agent-1",
      span_id: "a000000000000001",
      status: "ok",
      link: "content",
      link_id: "cc_1",
    },
    {
      time: at(1352),
      kind: "span_event",
      title: "Span event: attempt_failed",
      detail: "http_status: 500",
      request_id: "req-agent-2",
      span_id: "b000000000000002",
      status: "error",
    },
    {
      time: at(9000),
      kind: "evaluation",
      title: "Evaluation: helpfulness",
      detail: "fail (llm)",
      request_id: "req-agent-1",
      span_id: "a000000000000001",
      status: "error",
      link: "evaluations",
    },
  ];
  const mine = all.filter((r) =>
    r.span_id
      ? r.span_id === spanID
      : r.request_id === "req-agent-1" && spanID === "a000000000000001",
  );
  return {
    trace_id: T1,
    scope,
    records: scope === "trace" ? all : mine,
    counts: { trace: all.length, span: mine.length },
    truncated: false,
    log_link: "https://logs.example.com/?q=" + T1,
  };
};
// A 2x2 PNG and a short WAV header: enough for the browser to decode.
const PNG = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAIAAAACCAYAAABytg0kAAAAFElEQVR4nGP8z8Dwn4GBgYGJAQoAHgQCAVwWr8MAAAAASUVORK5CYII=",
  "base64",
);
const WAV = Buffer.from(
  "UklGRiQAAABXQVZFZm10IBAAAAABAAEAQB8AAIA+AAACABAAZGF0YQAAAAA=",
  "base64",
);
const mediaList = [
  {
    id: "cm_" + "a".repeat(32),
    source: "request",
    kind: "image",
    content_type: "image/png",
    bytes: PNG.length,
    stored: true,
  },
  {
    id: "cm_" + "b".repeat(32),
    source: "response",
    kind: "audio",
    content_type: "audio/wav",
    bytes: WAV.length,
    stored: true,
  },
  {
    id: "cm_" + "c".repeat(32),
    source: "request",
    kind: "image",
    content_type: "image/png",
    bytes: 9000000,
    stored: false,
    reason: "item_too_large",
  },
];
const conversation = [
  { role: "system", content: "Describe pictures" },
  {
    role: "user",
    content: [
      { type: "text", text: "What is in this picture, [REDACTED_EMAIL]?" },
      {
        type: "image_url",
        image_url: { url: "gateway-media:" + mediaList[0].id },
      },
    ],
  },
];
const reveals = {
  // content_received:read and the rest: the whole record.
  received: {
    level: "received",
    withheld: [],
    request: {
      format: "body",
      encoding: "utf8",
      body: JSON.stringify({
        model: "chat-default",
        messages: [
          {
            role: "user",
            content: "What is in this picture, ana@example.com?",
          },
        ],
      }),
      truncated: false,
    },
    request_sent: {
      format: "body",
      encoding: "utf8",
      body: JSON.stringify({ model: "chat-default", messages: conversation }),
      truncated: false,
      dialect: "chat",
    },
    response: {
      format: "body",
      encoding: "utf8",
      body: JSON.stringify({
        choices: [
          { message: { role: "assistant", content: "A small red square" } },
        ],
      }),
      truncated: false,
    },
    conversation,
    answer: "A small red square",
    reasoning: {
      format: "text",
      encoding: "utf8",
      body: "PRIVATE-CHAIN-OF-THOUGHT",
      truncated: false,
    },
    media: mediaList,
  },
  // content_sent:read alone: text, with media and reasoning withheld.
  text: {
    level: "text",
    withheld: ["received", "reasoning", "media"],
    input: [
      { role: "system", content: "Describe pictures" },
      {
        role: "user",
        content: [
          { type: "text", text: "What is in this picture, [REDACTED_EMAIL]?" },
          { type: "withheld", kind: "media" },
        ],
      },
    ],
    output: "A small red square",
    output_truncated: false,
  },
};

async function setup(
  page,
  {
    width,
    permissions = "all",
    flag = true,
    level = "received",
    // Evaluate and Create evaluator from this span.
    code = false,
    // The Sessions scope.
    sessions = false,
    // The whole query language (parentheses, OR).
    query = false,
  } = {},
) {
  await page.setViewportSize({ width, height: 900 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    span_store: true,
    trace_explorer: flag,
    request_journey: true,
    request_logs: true,
    usage_analytics: true,
    evals: true,
    evaluation_results: true,
    content_capture: true,
    content_capture_media: true,
    evaluators: code,
    code_evaluators: code,
    session_explorer: sessions,
    session_tracking: sessions,
    trace_query: query,
  });
  const content = {
    all: [
      "content_structure:read",
      "content_sent:read",
      "content_reasoning:read",
      "content_media:read",
      "content_received:read",
    ],
    text: ["content_structure:read", "content_sent:read"],
    structure: ["content_structure:read"],
    none: [],
  }[permissions];
  config.permissions = [
    ...new Set([
      ...config.permissions.filter((p) => !p.startsWith("content_")),
      "logs:read",
      "evals:read",
      "evals:manage",
      ...(code ? ["evaluators:publish"] : []),
      ...content,
    ]),
  ];
  const calls = {
    list: [],
    facets: [],
    media: [],
    reveal: 0,
    writes: [],
    runs: [],
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    const method = route.request().method();
    if (code && path === "/evals/evaluators")
      return route.fulfill({
        json: {
          data: [
            {
              id: "ev_code",
              team_id: "team-a",
              name: "trace_error_spans",
              type: "code",
              scope: "trace",
              status: "active",
              published_version: 1,
            },
          ],
        },
      });
    if (code && path === "/evals/evaluators/ev_code/run") {
      const body = route.request().postDataJSON();
      calls.runs.push(body);
      return route.fulfill({
        status: 202,
        json: { matched: 1, queued: 1, source: "selection" },
      });
    }
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/logs")
      return route.fulfill({
        json: { items: [fixtures.event], has_more: false, next_offset: 0 },
      });
    if (path === "/traces") {
      const q = url.searchParams;
      calls.list.push(Object.fromEntries(q));
      if ((q.get("q") ?? "").includes("nope:"))
        return route.fulfill({
          status: 400,
          json: {
            error: {
              code: "invalid_query",
              message: 'unknown field "nope" for traces; fields: status, model',
            },
          },
        });
      const scope = q.get("scope") ?? "traces";
      const lens = q.get("lens") ?? "overview";
      let data =
        scope === "spans" ? spanRows : q.get("cursor") ? moreRows : traceRows;
      if ((q.get("q") ?? "").includes("status:error")) data = data.slice(0, 1);
      if ((q.get("q") ?? "").includes("model:none")) data = [];
      if (q.get("content") === "true")
        data = data.map((r, i) =>
          i === 0
            ? {
                ...r,
                content:
                  permissions === "structure"
                    ? { state: "withheld" }
                    : {
                        state: "shown",
                        input: "What is in this picture, [REDACTED_EMAIL]?",
                        output: "A small red square",
                      },
              }
            : { ...r, content: { state: "not_captured" } },
        );
      return route.fulfill({
        json: {
          scope,
          lens,
          engine: "analytics_store",
          data,
          // The default list only hides the gateway's own calls.
          has_more:
            scope === "traces" && !q.get("cursor") && !(q.get("q") ?? ""),
          next_cursor: "cursor-2",
          valuation_shown: true,
          evaluations_shown: true,
          evaluation_filter_truncated: false,
          content_shown: q.get("content") === "true",
          ...(lens === "overview"
            ? {}
            : {
                cards: cards.filter(
                  (c) => (lens === "feedback") === (c.source === "feedback"),
                ),
              }),
        },
      });
    }
    if (path === "/traces/facets") {
      calls.facets.push(Object.fromEntries(url.searchParams));
      return route.fulfill({
        json: facets(url.searchParams.get("scope") ?? "traces"),
      });
    }
    if (path === "/traces/fields") return route.fulfill({ json: fieldsView });
    const rec = /^\/traces\/([0-9a-f]{32})\/records$/.exec(path);
    if (rec)
      return route.fulfill({
        json: records(
          url.searchParams.get("span_id"),
          url.searchParams.get("scope") ?? "span",
        ),
      });
    const one = /^\/traces\/([0-9a-f]{32})$/.exec(path);
    if (one) {
      const t = { [T1]: trace, [T2]: bigTrace, [JUDGE]: judgeTrace }[
        one[1]
      ] ?? { ...trace, trace_id: one[1] };
      return route.fulfill({ json: t });
    }
    if (path === "/content-captures")
      return route.fulfill({
        json: {
          data:
            url.searchParams.get("request_id") === "req-agent-1"
              ? [
                  {
                    id: "cc_1",
                    captured: "both",
                    expires_at: at(86400000 * 30),
                    media_count: 3,
                    reasoning_bytes: 24,
                    purposes: ["audit", "evaluation"],
                  },
                ]
              : [],
          levels: {
            cc_1:
              permissions === "all"
                ? level
                : permissions === "text"
                  ? "text"
                  : "structure",
          },
        },
      });
    if (path === "/content-captures/cc_1/reveal") {
      calls.reveal++;
      return route.fulfill({
        json: reveals[permissions === "all" ? "received" : "text"],
      });
    }
    const media = /^\/content-captures\/cc_1\/media\/(cm_[0-9a-f]{32})$/.exec(
      path,
    );
    if (media) {
      calls.media.push(media[1]);
      const item = mediaList.find((m) => m.id === media[1]);
      return route.fulfill({
        status: 200,
        headers: {
          "Content-Type": item.content_type,
          "Content-Disposition": `attachment; filename="${item.id}"`,
          "X-Content-Type-Options": "nosniff",
        },
        body: item.kind === "image" ? PNG : WAV,
      });
    }
    if (path === "/evals/comments") {
      if (method === "POST") {
        calls.writes.push({ path, body: route.request().postDataJSON() });
        return route.fulfill({ status: 201, json: { id: "c2" } });
      }
      return route.fulfill({
        json: {
          data: [
            {
              id: "c1",
              content: "Looks wrong to me @ana",
              author: "dana",
              created_at: at(9500),
            },
          ],
        },
      });
    }
    if (path === "/evaluations" && method === "POST") {
      calls.writes.push({ path, body: route.request().postDataJSON() });
      return route.fulfill({ status: 201, json: { id: "ev9" } });
    }
    if (path === "/evals/queues")
      return route.fulfill({
        json: { data: [{ id: "q1", name: "Triage", team_id: "team-a" }] },
      });
    const queue = /^\/evals\/queues\/q1\/items$/.exec(path);
    if (queue && method === "POST") {
      calls.writes.push({ path, body: route.request().postDataJSON() });
      return route.fulfill({ status: 201, json: { added: 2 } });
    }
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

test.describe("trace explorer", () => {
  for (const width of [1440, 390]) {
    test(`list, facets, lenses and pages at ${width}px`, async ({ page }) => {
      const calls = await setup(page, { width });
      await page.goto("/ui/#/traces");
      const table = page.getByRole("table", { name: "Traces" });
      await expect(table.locator('[role="row"]')).toHaveCount(51);
      await expect(page.getByText("57 traces")).toBeVisible();
      await expect(page.getByText("analytics store")).toBeVisible();
      // The first call asks for the default range, scope and lens.
      expect(calls.list[0].scope).toBe("traces");
      expect(calls.list[0].lens).toBe("overview");
      expect(
        Date.parse(calls.list[0].to) - Date.parse(calls.list[0].from),
      ).toBe(86400000);
      // The failed-evaluations badge with its popover of name: result.
      const badge = table.locator(".traces-evals summary").first();
      await expect(badge).toHaveText("1 failed");
      await badge.click();
      await expect(table.locator(".traces-evals li").first()).toHaveText(
        "helpfulness: fail",
      );
      await badge.click();
      await expect(table.locator(".trace-partial").first()).toHaveText(
        "partial",
      );
      expectNoOverflow(
        await overflow(page, [
          ".traces-page",
          ".traces-head",
          ".traces-query",
          ".traces-toolbar",
          ".traces-table-wrap",
          ".traces-histogram",
        ]),
      );
      if (width === 1440) {
        // The facet rail: counts, one click to filter, one facet per evaluator.
        const rail = page.getByRole("complementary", { name: "Facets" });
        await expect(
          rail
            .getByRole("region", { name: "Status" })
            .getByRole("button", { name: /Error/i }),
        ).toContainText("7");
        await expect(
          rail.getByRole("button", { name: "helpfulness fail: 9" }),
        ).toBeVisible();
        await rail.getByRole("button", { name: "Show 3 more" }).click();
        await expect(
          rail.getByRole("region", { name: "Model" }).getByRole("listitem"),
        ).toHaveCount(9);
        await rail
          .getByRole("region", { name: "Status" })
          .getByRole("button", { name: /error/i })
          .click();
      } else {
        // Facets sit behind Filters (n), a sheet that closes on Apply.
        await expect(
          page.getByRole("complementary", { name: "Facets" }),
        ).toBeHidden();
        await page.getByRole("button", { name: "Filters (0)" }).click();
        const sheet = page.getByRole("dialog", { name: "Filters" });
        await sheet
          .getByRole("region", { name: "Status" })
          .getByRole("button", { name: /error/i })
          .click();
        await sheet.getByRole("button", { name: "Apply" }).click();
        await expect(sheet).toBeHidden();
        await expect(
          page.getByRole("button", { name: "Filters (1)" }),
        ).toBeVisible();
      }
      await expect(page.getByRole("combobox", { name: "Query" })).toHaveValue(
        "status:error",
      );
      await expect(table.locator('[role="row"]')).toHaveCount(2);
      // The gateway's own calls (judges, helpers) stay out of the list
      // unless the reader shows them, by a separate filter: the query is
      // sent as the reader wrote it.
      expect(calls.list.at(-1).q).toBe("status:error");
      expect(calls.list.at(-1).internal).toBe("false");
      expect(calls.facets.at(-1).q).toBe("status:error");
      expect(calls.facets.at(-1).internal).toBe("false");
      await expect(page).toHaveURL(/#\/traces\?q=status%3Aerror/);
      const internal = page.getByRole("checkbox", { name: "Internal calls" });
      await internal.check();
      await expect.poll(() => calls.list.at(-1).internal).toBeUndefined();
      expect(calls.list.at(-1).q).toBe("status:error");
      expect(calls.facets.at(-1).internal).toBeUndefined();
      await expect(page).toHaveURL(/internal=1/);
      await internal.uncheck();
      await expect.poll(() => calls.list.at(-1).internal).toBe("false");
      // A term is a chip; removing it runs the query again.
      await page.getByRole("button", { name: "Remove status:error" }).click();
      await expect(table.locator('[role="row"]')).toHaveCount(51);
      // A refused query shows the server's message, which names the fields.
      await page.getByRole("combobox", { name: "Query" }).fill("nope:1");
      await page.getByRole("button", { name: "Run" }).click();
      await expect(page.getByRole("alert")).toContainText(
        'unknown field "nope"',
      );
      await page.getByRole("combobox", { name: "Query" }).fill("model:none");
      await page.getByRole("button", { name: "Run" }).click();
      await expect(
        page.getByText("No trace matches in this time range."),
      ).toBeVisible();
      await page.getByRole("button", { name: "Clear" }).click();
      // Cursor pages: Load more appends with the cursor of the page before.
      await page.getByRole("button", { name: "Load more" }).click();
      await expect(table.locator('[role="row"]')).toHaveCount(58);
      expect(calls.list.at(-1).cursor).toBe("cursor-2");
      await expect(
        page.getByRole("button", { name: "Load more" }),
      ).toBeHidden();
      // Lenses: cards above the list and one column per evaluator.
      await page.getByRole("tab", { name: "Evaluations" }).click();
      await expect(
        page.locator(".traces-cards").getByRole("button"),
      ).toHaveCount(2);
      await expect(
        page.locator(".traces-cards").getByRole("button").first(),
      ).toContainText("78% pass");
      if (width === 1440)
        await expect(
          table.getByRole("columnheader", { name: "helpfulness" }),
        ).toBeVisible();
      await page.getByRole("tab", { name: "Feedback" }).click();
      await expect(
        page.locator(".traces-cards").getByRole("button"),
      ).toHaveCount(1);
      expect(calls.list.at(-1).lens).toBe("feedback");
      // The time range and the scope are part of the address.
      await page.getByLabel("Time range").selectOption("7d");
      await expect(page).toHaveURL(/range=7d/);
      expect(
        Date.parse(calls.list.at(-1).to) - Date.parse(calls.list.at(-1).from),
      ).toBe(7 * 86400000);
      await page.getByRole("tab", { name: "Spans" }).click();
      const spansTable = page.getByRole("table", { name: "Spans" });
      await expect(spansTable.locator('[role="row"]')).toHaveCount(
        spans.length + 1,
      );
      expect(calls.list.at(-1).scope).toBe("spans");
      await expect(page).toHaveURL(/scope=spans/);
      await expect(page.getByText("9 spans")).toBeVisible();
      expectNoOverflow(
        await overflow(page, [
          ".traces-page",
          ".traces-head",
          ".traces-table-wrap",
          ".traces-cards",
        ]),
      );
      await page.screenshot({
        path: `test-results/traces-list-${width}.png`,
        fullPage: true,
      });
    });
  }

  test("query help, columns, selection, export and bulk add at 1440px", async ({
    page,
  }) => {
    const calls = await setup(page, { width: 1440 });
    await page.goto("/ui/#/traces");
    const table = page.getByRole("table", { name: "Traces" });
    await expect(table.locator('[role="row"]')).toHaveCount(51);
    await page.getByRole("button", { name: "Query help" }).click();
    const help = page.getByRole("region", { name: "Query help" });
    await expect(help).toContainText("evaluation.<name>.assessment");
    await help
      .getByRole("button", { name: "fell_back:true -cache:hit" })
      .click();
    await expect(page.getByRole("combobox", { name: "Query" })).toHaveValue(
      "fell_back:true -cache:hit",
    );
    await page.getByRole("button", { name: "Clear" }).click();
    // Columns are chosen and remembered.
    await page.getByRole("button", { name: /Columns \(8\/13\)/ }).click();
    await page.getByRole("group").getByLabel("Trace ID").check();
    await expect(
      table.getByRole("columnheader", { name: "Trace ID" }),
    ).toBeVisible();
    await page.reload();
    await expect(
      page
        .getByRole("table", { name: "Traces" })
        .getByRole("columnheader", { name: "Trace ID" }),
    ).toBeVisible();
    // The lens strip is a tablist: the arrow keys move and choose.
    await page.getByRole("tab", { name: "Overview" }).focus();
    await page.keyboard.press("ArrowRight");
    await expect(
      page.getByRole("tab", { name: "Evaluations" }),
    ).toHaveAttribute("aria-selected", "true");
    await page.keyboard.press("ArrowLeft");
    await expect(page.getByRole("tab", { name: "Overview" })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    // The content column is opt-in: it asks the server for previews.
    await page.getByLabel("Content").check();
    await expect(page.locator(".traces-content").first()).toContainText(
      "[REDACTED_EMAIL]",
    );
    expect(calls.list.at(-1).content).toBe("true");
    // Previews are audited reads: a timer never asks for them.
    await expect(page.getByLabel("Auto-refresh")).toBeDisabled();
    // The gateway's own facts are a column, grouped in the chooser.
    await page.getByRole("button", { name: /Columns \(/ }).click();
    await expect(page.locator(".traces-columns-group")).toHaveText([
      "Core",
      "Cost and tokens",
      "Gateway facts",
      "Identity",
      "Evaluations",
    ]);
    await page.getByRole("group").getByLabel("Gateway facts").check();
    await expect(
      page
        .getByRole("table", { name: "Traces" })
        .locator('[role="row"]')
        .nth(1)
        .locator(".traces-td-facts"),
    ).toContainText("Fell back");
    await page.getByRole("button", { name: /Columns \(/ }).click();
    // The export is one object per line too.
    const lines = page.waitForEvent("download");
    await page
      .getByRole("button", { name: "Export traces", exact: true })
      .click();
    await page
      .getByRole("group", { name: "Export traces", exact: true })
      .getByRole("button", { name: "JSONL", exact: true })
      .click();
    expect((await lines).suggestedFilename()).toBe("traces.jsonl");
    // Selection, the bulk bar, export and adding to a review queue.
    const rows = page
      .getByRole("table", { name: "Traces" })
      .locator('[role="row"]');
    await rows.nth(1).getByRole("checkbox").check();
    await rows.nth(2).getByRole("checkbox").check();
    const bar = page.getByRole("toolbar", { name: "Selection" });
    await expect(bar).toContainText("2 selected");
    const download = page.waitForEvent("download");
    await bar.getByRole("button", { name: "Export selection" }).click();
    expect((await download).suggestedFilename()).toBe("traces.json");
    await bar.getByRole("button", { name: "Add to review queue" }).click();
    const dialog = page.getByRole("dialog", { name: "Add to review queue" });
    await expect(dialog).toContainText("2 of 2 selected rows");
    await dialog.getByRole("button", { name: "Add", exact: true }).click();
    await expect(page.getByRole("status")).toContainText(
      "2 requests sent to Triage",
    );
    expect(calls.writes.at(-1).body.targets).toEqual([
      { type: "request", id: "req-agent-1" },
      { type: "request", id: "req-0" },
    ]);
    // The last rows stay reachable under the sticky bar.
    const last = rows.last();
    await last.scrollIntoViewIfNeeded();
    await expect(last).toBeInViewport();
  });

  test("the Sessions scope leaves the explorer for the sessions list", async ({
    page,
  }) => {
    await setup(page, { width: 1440, sessions: true });
    await page.route("**/api/v1/admin/sessions?*", (route) =>
      route.fulfill({
        json: {
          scope: "sessions",
          data: [],
          has_more: false,
          valuation_shown: false,
          evaluations_shown: false,
        },
      }),
    );
    await page.goto("/ui/#/traces");
    await expect(page.getByRole("table", { name: "Traces" })).toBeVisible();
    await page
      .getByRole("tablist", { name: "Scope" })
      .getByRole("tab", { name: "Sessions" })
      .click();
    await expect(page).toHaveURL(/scope=sessions/);
    await expect(page.getByRole("table", { name: "Sessions" })).toBeVisible();
    await page
      .getByRole("tablist", { name: "Scope" })
      .getByRole("tab", { name: "Spans" })
      .click();
    await expect(page).toHaveURL(/scope=spans/);
    await expect(page.getByRole("table", { name: "Spans" })).toBeVisible();
  });

  test("the flag off hides the screen and keeps the earlier drawer", async ({
    page,
  }) => {
    await setup(page, { width: 1440, flag: false });
    await page.goto("/ui/#/analytics");
    await expect(
      page
        .locator(".sidebar nav")
        .getByRole("button", { name: "Traces", exact: true }),
    ).toHaveCount(0);
    await page.goto("/ui/#/traces");
    // A flag-gated screen names its flag, never a blank page.
    await expect(
      page.getByText(/The trace explorer is turned off.*trace_explorer/),
    ).toBeVisible();
    await expect(page.getByRole("table", { name: "Traces" })).toHaveCount(0);
    await expect(page.getByRole("combobox", { name: "Query" })).toHaveCount(0);
  });
});

test.describe("trace detail", () => {
  for (const width of [1440, 390]) {
    test(`tree, waterfall, graph and tabs at ${width}px`, async ({ page }) => {
      await setup(page, { width });
      await page.goto("/ui/#/traces");
      const table = page.getByRole("table", { name: "Traces" });
      await table
        .locator('[role="row"]')
        .nth(1)
        .getByRole("button", { name: /POST \/v1\/chat\/completions/ })
        .click();
      const detail = page.getByRole("dialog", { name: "Trace" });
      await expect(detail.getByRole("heading", { level: 2 })).toHaveText(
        "POST /v1/chat/completions",
      );
      // Header: counters, partial cost naming the unpriced attempt, chips.
      const counters = detail.getByLabel("Trace summary");
      await expect(counters).toContainText(
        "1 failed · 3 passed · 0 neutral · 0 pending",
      );
      await expect(counters).toContainText("$0.0000042");
      await expect(counters.locator(".trace-partial")).toHaveText(
        "partial cost",
      );
      await expect(counters.locator(".trace-partial")).toHaveAttribute(
        "title",
        /attempt 1 \(flaky gpt-4o\)/,
      );
      await expect(
        detail.getByRole("button", { name: "Session sess-42" }),
      ).toBeVisible();
      await expect(detail.getByText("Agent run")).toBeVisible();
      // Tree: every span, the error carried to the ancestors, the badge.
      const tree = detail.getByRole("tree", { name: "Spans" });
      await expect(tree.getByRole("treeitem")).toHaveCount(spans.length);
      await expect(
        tree.locator('[data-span-id="b000000000000002"] .trace-error'),
      ).toHaveText("Error");
      await expect(
        tree.locator('[data-span-id="b000000000000001"] .trace-error-below'),
      ).toBeVisible();
      await expect(
        tree.locator('[data-span-id="a000000000000001"] .trace-error-below'),
      ).toBeVisible();
      await expect(
        tree.locator('[data-span-id="a000000000000001"] .trace-evals'),
      ).toHaveText("1 failed");
      // Collapse and expand a branch.
      await tree
        .locator('[data-span-id="b000000000000001"]')
        .getByRole("button", { name: "Collapse" })
        .click();
      await expect(tree.getByRole("treeitem")).toHaveCount(spans.length - 2);
      await detail.getByRole("button", { name: "Expand all" }).click();
      // Find in trace keeps the matches and their ancestors.
      await detail
        .getByRole("searchbox", { name: "Find in trace" })
        .fill("lookup_order");
      await expect(tree.getByRole("treeitem")).toHaveCount(2);
      await detail.getByRole("searchbox", { name: "Find in trace" }).fill("");
      // The error navigator selects the failing span.
      await detail.getByRole("button", { name: "Next error" }).click();
      await expect(detail.getByLabel("Error navigator")).toContainText(
        "Error 1/1",
      );
      const panel = detail.getByRole("region", { name: "Span details" });
      if (width === 390) {
        // The panel is a full-screen sheet opened by choosing a span.
        await expect(panel).toBeHidden();
        await tree.locator('[data-span-id="b000000000000002"]').click();
        await expect(panel).toBeVisible();
        const box = await panel.boundingBox();
        expect(box.width).toBeGreaterThanOrEqual(389);
      }
      await expect(panel.getByRole("alert")).toContainText(
        "upstream_http_error · HTTP 500",
      );
      expectNoOverflow(
        await overflow(page, [
          ".trace-detail",
          ".trace-detail-head",
          ".trace-counters",
          ".trace-toolbar",
          ".span-panel",
          ".span-tabs",
        ]),
      );
      if (width === 390)
        await panel.getByRole("button", { name: "Close span details" }).click();

      // Waterfall: a time ruler, one bar per span by offset and width,
      // parallel tools overlapping in their own rows, zoom and the lane.
      await detail.getByRole("tab", { name: "Waterfall" }).click();
      const waterfall = detail.getByLabel("Waterfall", { exact: true });
      const ticks = waterfall.locator(".waterfall-tick");
      expect(await ticks.count()).toBeGreaterThan(3);
      await expect(ticks.first()).toHaveText("0");
      await expect(ticks.nth(1)).toHaveText(/ms|s/);
      const geometry = await waterfall.evaluate((el) => {
        const track = el
          .querySelector(".waterfall-rows .waterfall-track")
          .getBoundingClientRect();
        const bar = (id) => {
          const b = el
            .querySelector(`[data-span-id="${id}"] .waterfall-bar`)
            .getBoundingClientRect();
          return {
            left: (b.left - track.left) / track.width,
            right: (b.right - track.left) / track.width,
            top: b.top,
          };
        };
        const lastTick = [...el.querySelectorAll(".waterfall-tick")]
          .at(-1)
          .getBoundingClientRect();
        return {
          search: bar("a000000000000005"),
          lookup: bar("a000000000000006"),
          root: bar("a000000000000001"),
          second: bar("b000000000000001"),
          tickPastEnd: lastTick.left > track.right + 1,
        };
      });
      // The two tool calls overlap in time and sit in separate rows.
      expect(geometry.search.left).toBeLessThan(geometry.lookup.right);
      expect(geometry.lookup.left).toBeLessThan(geometry.search.right);
      expect(geometry.search.top).not.toBe(geometry.lookup.top);
      // Offsets follow the times: the root spans the ruler, the second
      // request starts about 64% in.
      expect(geometry.root.left).toBeCloseTo(0, 1);
      expect(geometry.root.right).toBeCloseTo(1, 1);
      expect(geometry.second.left).toBeCloseTo(1150 / 1800, 1);
      expect(geometry.tickPastEnd).toBe(false);
      await expect(
        waterfall.locator('[data-span-id="b000000000000002"] .waterfall-bar'),
      ).toHaveClass(/trace-bar-error/);
      await expect(
        waterfall.getByRole("button", { name: /4 evaluation results/ }),
      ).toBeVisible();
      await waterfall.getByRole("button", { name: "Zoom in" }).click();
      await waterfall.getByRole("button", { name: "Zoom in" }).click();
      await expect(waterfall.locator(".waterfall-zoom")).toHaveText("4×");
      const zoomed = await waterfall.evaluate((el) => {
        const s = el.querySelector(".waterfall-scroll");
        return {
          scrolls: s.scrollWidth > s.clientWidth + 50,
          ruler: getComputedStyle(el.querySelector(".waterfall-ruler"))
            .position,
        };
      });
      expect(zoomed).toEqual({ scrolls: true, ruler: "sticky" });
      await waterfall.getByRole("button", { name: "Fit" }).click();
      await detail.getByLabel("Model calls only").check();
      await expect(
        waterfall.locator(".waterfall-rows .waterfall-row"),
      ).toHaveCount(3);
      await detail.getByLabel("Model calls only").uncheck();
      // Keyboard: arrows move the selection.
      await waterfall.locator('[data-span-id="a000000000000001"]').click();
      if (width === 390)
        await panel.getByRole("button", { name: "Close span details" }).click();
      await waterfall.locator(".waterfall-scroll").focus();
      await page.keyboard.press("ArrowDown");
      await expect(
        waterfall.locator('[data-span-id="a000000000000002"]'),
      ).toHaveClass(/trace-row-selected/);
      expectNoOverflow(
        await overflow(page, [
          ".trace-detail",
          ".waterfall",
          ".waterfall-tools",
          ".waterfall-map",
        ]),
      );
      await page.screenshot({
        path: `test-results/traces-waterfall-${width}.png`,
      });

      if (width === 1440) {
        // Graph: steps as boxes, observed links solid, asserted dashed.
        await detail.getByRole("tab", { name: "Graph" }).click();
        const graph = detail.getByLabel("Agent graph");
        await expect(graph.locator(".trace-graph-node")).toHaveCount(4);
        await expect(
          graph.locator('.trace-graph-edge[data-basis="observed"]'),
        ).toHaveCount(3);
        // Each agent is a box with its steps inside; a box collapses.
        await expect(graph.locator(".trace-graph-lane")).toHaveCount(2);
        await graph
          .getByRole("button", { name: "Collapse agent writer" })
          .click();
        await expect(graph.locator(".trace-graph-node")).toHaveCount(3);
        await graph
          .getByRole("button", { name: "Expand agent writer" })
          .click();
        await expect(graph.locator(".trace-graph-node")).toHaveCount(4);
        await expect(
          graph.locator(".trace-graph-legend").getByText("Agent planner"),
        ).toBeVisible();
        await expect(
          graph.locator(".trace-graph-legend").getByText("Agent writer"),
        ).toBeVisible();
        const dash = await graph
          .locator('.trace-graph-edge[data-basis="observed"]')
          .first()
          .evaluate((el) => getComputedStyle(el).strokeDasharray);
        expect(dash).toBe("none");
        await graph.locator('[data-span-id="a000000000000005"]').click();
        await expect(panel.getByRole("heading", { level: 3 })).toContainText(
          "execute_tool search_docs",
        );
        await page.screenshot({
          path: `test-results/traces-graph-${width}.png`,
        });
      } else {
        // The graph asks for a larger screen; the tree stays complete.
        await expect(detail.getByRole("tab", { name: "Graph" })).toBeHidden();
      }
      await detail.getByRole("tab", { name: "Tree" }).click();

      // Span tabs.
      await tree.locator('[data-span-id="a000000000000001"]').click();
      await expect(panel.getByRole("tab")).toHaveText([
        "Span",
        "Evaluations (2)",
        "Feedback (1)",
        "Logs (5)",
        "Annotations (2)",
      ]);
      await expect(panel.getByLabel("Attributes")).toContainText("planner");
      await expect(panel).toContainText("2 messages: system → user");
      await panel.getByRole("tab", { name: "Evaluations (2)" }).click();
      await expect(
        panel.getByRole("tabpanel", { name: "Evaluations" }),
      ).toContainText("helpfulness");
      await expect(
        panel.getByRole("tabpanel", { name: "Evaluations" }),
      ).toContainText("78% of 40 results passed in the past 7 days");
      await expect(
        panel.getByRole("button", { name: "View judge trace" }),
      ).toBeVisible();
      await panel.getByRole("tab", { name: "Feedback (1)" }).click();
      await expect(
        panel.getByRole("tabpanel", { name: "Feedback" }),
      ).toContainText("thumbs");
      // Logs: the gateway's records, Span | Trace with different counts.
      await panel.getByRole("tab", { name: "Logs (5)" }).click();
      const logs = panel.getByRole("tabpanel", { name: "Logs" });
      await expect(
        logs.getByRole("button", { name: "Span (5)" }),
      ).toHaveAttribute("aria-pressed", "true");
      await expect(
        logs.getByRole("button", { name: "Trace (7)" }),
      ).toBeVisible();
      await expect(
        logs.getByLabel("Gateway records").getByRole("listitem"),
      ).toHaveCount(5);
      await expect(logs.getByLabel("Gateway records")).toContainText(
        "Request log: chat chat-default",
      );
      await expect(
        logs.getByRole("link", { name: "Open in logs" }),
      ).toHaveAttribute("href", /logs\.example\.com/);
      await logs.getByRole("button", { name: "Trace (7)" }).click();
      await expect(
        logs.getByLabel("Gateway records").getByRole("listitem"),
      ).toHaveCount(7);
      await expect(logs.getByLabel("Gateway records")).toContainText(
        "Span event: attempt_failed",
      );
      // Annotations: human results, comments, and the forms.
      await panel.getByRole("tab", { name: "Annotations (2)" }).click();
      const notes = panel.getByRole("tabpanel", { name: "Annotations" });
      await expect(notes).toContainText("reviewed");
      await expect(notes.getByLabel("Comments")).toContainText(
        "Looks wrong to me @ana",
      );
      await expect(
        notes.getByRole("button", { name: "Save result" }),
      ).toBeDisabled();
      expectNoOverflow(
        await overflow(page, [
          ".trace-detail",
          ".span-panel",
          ".span-tabs",
          ".span-annotate",
        ]),
      );
      await page.screenshot({
        path: `test-results/traces-detail-${width}.png`,
      });
    });
  }

  test("links both ways, deep link and the annotate forms at 1440px", async ({
    page,
  }) => {
    const calls = await setup(page, { width: 1440 });
    // One address per selection: trace, span, view and tab.
    await page.goto(
      `/ui/#/traces/${T1}?span=a000000000000005&view=waterfall&tab=logs`,
    );
    const detail = page.getByRole("region", { name: "Trace", exact: true });
    await expect(detail.getByLabel("Waterfall", { exact: true })).toBeVisible();
    const panel = detail.getByRole("region", { name: "Span details" });
    await expect(panel.getByRole("heading", { level: 3 })).toContainText(
      "execute_tool search_docs",
    );
    await expect(panel.getByRole("tab", { name: /Logs/ })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    await detail.getByRole("tab", { name: "Tree" }).click();
    await detail
      .getByRole("tree")
      .locator('[data-span-id="a000000000000001"]')
      .click();
    await panel.getByRole("tab", { name: /Evaluations/ }).click();
    await expect(page).toHaveURL(
      new RegExp(`#/traces/${T1}\\?span=a000000000000001&tab=evaluations`),
    );
    // Evaluation -> judge trace -> evaluated trace, and back.
    await panel.getByRole("button", { name: "View judge trace" }).click();
    await expect(page).toHaveURL(new RegExp(`#/traces/${JUDGE}`));
    await expect(detail.getByLabel("Judge of")).toContainText("helpfulness v3");
    await detail
      .getByLabel("Judge of")
      .getByRole("button", { name: "View evaluated trace" })
      .click();
    await expect(page).toHaveURL(
      new RegExp(`#/traces/${T1}\\?span=a000000000000001`),
    );
    // The agent a step belongs to is the client's claim, and says so.
    await detail
      .getByRole("tree")
      .locator('[data-span-id="a000000000000005"]')
      .click();
    await expect(panel.locator(".trace-facts")).toContainText(
      "planner (asserted)",
    );
    // A child span says where the trace's results are.
    await panel.getByRole("tab", { name: /Evaluations/ }).click();
    await expect(
      panel.getByRole("tabpanel", { name: "Evaluations" }),
    ).toContainText("The trace has 4 results on its root span.");
    await panel.getByRole("button", { name: "Open the root span" }).click();
    await expect(panel.getByRole("heading", { level: 3 })).toContainText(
      "POST /v1/chat/completions",
    );
    // A guardrail's outcome is on its row; the a key opens Annotations.
    await expect(
      detail
        .getByRole("tree")
        .locator('[data-span-id="a000000000000003"] .trace-outcome'),
    ).toHaveText("masked");
    await detail.getByRole("tree").focus();
    await page.keyboard.press("a");
    await expect(
      panel.getByRole("tab", { name: /Annotations/ }),
    ).toHaveAttribute("aria-selected", "true");
    // A request span's own request goes to a dataset or a queue.
    await detail
      .getByRole("tree")
      .locator('[data-span-id="a000000000000001"]')
      .click();
    await expect(
      panel.getByRole("button", { name: "Add to a review queue" }),
    ).toBeVisible();
    // Display options are remembered: models on the rows.
    await detail.getByLabel("Models", { exact: true }).check();
    await expect(
      detail
        .getByRole("tree")
        .locator('[data-span-id="a000000000000001"] .trace-row-model'),
    ).toHaveText("chat-default");
    // Trace -> request log entry.
    await panel.getByRole("tab", { name: "Span", exact: true }).click();
    await expect(
      panel.getByRole("button", { name: "req-agent-1" }),
    ).toBeVisible();
    // Trace -> the session's traces in the explorer.
    await detail.getByRole("button", { name: "Session sess-42" }).click();
    await expect(page.getByRole("combobox", { name: "Query" })).toHaveValue(
      "session:sess-42",
    );
    // A link to a span the trace does not hold opens at the root, and says so.
    await page.goto(`/ui/#/traces/${T1}?span=ffffffffffffffff`);
    await expect(
      page.getByText(
        "The span in this link is not among the spans of this trace",
      ),
    ).toBeVisible();
    await expect(
      page
        .getByRole("region", { name: "Span details" })
        .getByRole("heading", { level: 3 }),
    ).toContainText("POST /v1/chat/completions");
    // Review from the header sends the trace's request to a queue.
    await page
      .getByRole("region", { name: "Trace", exact: true })
      .getByRole("button", { name: "Review", exact: true })
      .click();
    await page
      .getByRole("dialog", { name: "Add to review queue" })
      .getByRole("button", { name: "Add", exact: true })
      .click();
    await expect.poll(() => calls.writes.length).toBe(1);
    expect(calls.writes[0].body.targets).toEqual([
      { type: "request", id: "req-agent-1" },
    ]);
    calls.writes.length = 0;
    // A human result and a comment are written to the Evaluations APIs.
    await page.goto(`/ui/#/traces/${T1}?span=a000000000000001&tab=annotations`);
    const notes = page.getByRole("tabpanel", { name: "Annotations" });
    await notes.getByLabel("Name").fill("correctness");
    await notes.getByLabel("Rationale (optional)").fill("matches the order");
    await notes.getByRole("button", { name: "Save result" }).click();
    await expect.poll(() => calls.writes.length).toBe(1);
    expect(calls.writes[0]).toEqual({
      path: "/evaluations",
      body: {
        team_id: "team-a",
        name: "correctness",
        trace_id: T1,
        span_id: "a000000000000001",
        metric_type: "boolean",
        comment: "matches the order",
        value: 1,
        assessment: "pass",
      },
    });
    await notes
      .getByLabel("Comment", { exact: true })
      .fill("Please check @ana");
    await notes.getByRole("button", { name: "Save comment" }).click();
    await expect.poll(() => calls.writes.length).toBe(2);
    expect(calls.writes[1].body).toEqual({
      team_id: "team-a",
      target_type: "request",
      target_id: "req-agent-1",
      content: "Please check @ana",
    });
  });

  test("a 2,000-span trace renders within a second and stays windowed", async ({
    page,
  }) => {
    await setup(page, { width: 1440 });
    await page.goto("/ui/#/traces");
    await expect(
      page.getByRole("table", { name: "Traces" }).locator('[role="row"]'),
    ).toHaveCount(51);
    const elapsed = await page.evaluate(async (id) => {
      const t0 = performance.now();
      window.location.hash = `#/traces/${id}`;
      await new Promise((resolve) => {
        const tick = () =>
          document.querySelector(".trace-row2")
            ? resolve()
            : requestAnimationFrame(tick);
        tick();
      });
      await new Promise((r) =>
        requestAnimationFrame(() => requestAnimationFrame(r)),
      );
      return performance.now() - t0;
    }, T2);
    expect(elapsed).toBeLessThan(1000);
    const detail = page.getByRole("region", { name: "Trace", exact: true });
    const rendered = await detail.locator(".trace-row2").count();
    expect(rendered).toBeGreaterThan(5);
    expect(rendered).toBeLessThan(120);
    // Every span is still reachable: the error navigator goes to span 777.
    await detail.getByRole("button", { name: "Next error" }).click();
    await expect(
      detail.locator('[data-span-id="c000000000000777"]'),
    ).toBeVisible();
    await detail.getByRole("tab", { name: "Waterfall" }).click();
    expect(
      await detail.locator(".waterfall-rows .waterfall-row").count(),
    ).toBeLessThan(120);
    await expect(detail.locator(".waterfall-hint")).toContainText("2000 spans");
  });
});

test.describe("captured content in the trace detail", () => {
  for (const width of [1440, 390]) {
    test(`a content_media:read reader sees images and audio inline at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, { width, permissions: "all" });
      await page.goto(`/ui/#/traces/${T1}?span=a000000000000001`);
      const detail = page.getByRole("region", { name: "Trace", exact: true });
      const panel = detail.getByRole("region", { name: "Span details" });
      if (width === 390)
        await detail
          .getByRole("tree")
          .locator('[data-span-id="a000000000000001"]')
          .click();
      const content = panel.getByRole("region", { name: "Captured content" });
      // Nothing is read until the reader asks.
      await expect(content).toContainText("3 media attachments");
      expect(calls.reveal).toBe(0);
      expect(calls.media).toEqual([]);
      await content
        .getByRole("button", { name: "Show input and output" })
        .click();
      await expect(content).toContainText(
        "This read was recorded in the audit log",
      );
      const chat = content.getByRole("list", { name: "Conversation" });
      await expect(chat.getByRole("listitem")).toHaveCount(2);
      await expect(chat).toContainText("[REDACTED_EMAIL]");
      // The image is drawn in the message that carried it, from the media
      // read API, and it decoded.
      const image = chat.getByRole("img", { name: /Captured image/ });
      await expect(image).toBeVisible();
      expect(
        await image.evaluate((img) => img.complete && img.naturalWidth),
      ).toBe(2);
      expect(await image.getAttribute("src")).toMatch(
        /^data:image\/png;base64,/,
      );
      // The answer's audio is an attachment with a player.
      const audio = content.getByLabel("Attachments").locator("audio");
      await expect(audio).toHaveCount(1);
      expect(await audio.getAttribute("src")).toMatch(/^blob:/);
      // An attachment over the bound says why it has no bytes.
      await expect(content.getByLabel("Attachments")).toContainText(
        "not stored (item too large)",
      );
      expect(calls.media.sort()).toEqual([mediaList[0].id, mediaList[1].id]);
      await expect(content.getByText("A small red square")).toBeVisible();
      await content.getByText("Model reasoning").click();
      await expect(content).toContainText("PRIVATE-CHAIN-OF-THOUGHT");
      // Raw JSON shows the received view beside the sent one.
      await content.getByRole("button", { name: "Raw JSON" }).click();
      await expect(content).toContainText("Request as received");
      await expect(content).toContainText("ana@example.com");
      expectNoOverflow(
        await overflow(page, [
          ".trace-detail",
          ".span-panel",
          ".span-content",
          ".span-media",
        ]),
      );
      await page.screenshot({
        path: `test-results/traces-content-${width}.png`,
      });
    });
  }

  test("a sent-view reader sees text, with media and reasoning withheld", async ({
    page,
  }) => {
    const calls = await setup(page, { width: 1440, permissions: "text" });
    await page.goto(`/ui/#/traces/${T1}?span=a000000000000001`);
    const content = page.getByRole("region", { name: "Captured content" });
    await content
      .getByRole("button", { name: "Show input and output" })
      .click();
    await expect(
      content.getByRole("list", { name: "Conversation" }),
    ).toContainText("media not shown with your permissions");
    await expect(content).toContainText(
      "Not shown with your permissions: received, reasoning, media.",
    );
    await expect(content.locator("img, audio")).toHaveCount(0);
    await expect(content.getByRole("button", { name: "Raw JSON" })).toHaveCount(
      0,
    );
    await expect(content).not.toContainText("PRIVATE-CHAIN-OF-THOUGHT");
    expect(calls.media).toEqual([]);
  });

  test("a structure-only reader is told the content is not theirs, and nothing is read", async ({
    page,
  }) => {
    const calls = await setup(page, { width: 1440, permissions: "structure" });
    await page.goto(`/ui/#/traces/${T1}?span=a000000000000001`);
    const content = page.getByRole("region", { name: "Captured content" });
    await expect(content).toContainText(
      "Your permissions cover this record's metadata, not its content.",
    );
    await expect(
      content.getByRole("button", { name: "Show input and output" }),
    ).toHaveCount(0);
    expect(calls.reveal).toBe(0);
    // The explorer does not offer the content column either.
    await page.goto("/ui/#/traces");
    await expect(
      page.getByRole("table", { name: "Traces" }).locator('[role="row"]'),
    ).toHaveCount(51);
    await expect(page.getByLabel("Content", { exact: true })).toHaveCount(0);
  });

  test("a reader without a content permission sees no content section", async ({
    page,
  }) => {
    const calls = await setup(page, { width: 1440, permissions: "none" });
    await page.goto(`/ui/#/traces/${T1}?span=a000000000000001`);
    const panel = page.getByRole("region", { name: "Span details" });
    await expect(panel).toContainText(
      "Captured content is shown to readers with a content permission.",
    );
    await expect(
      page.getByRole("region", { name: "Captured content" }),
    ).toHaveCount(0);
    expect(calls.reveal).toBe(0);
  });
});

// The drawer runs the team's published evaluators on this trace
// (or the chosen span) and starts a new evaluator tested on that span.
test("Evaluate and Create evaluator from this span in the drawer", async ({
  page,
}) => {
  const calls = await setup(page, { width: 1440, code: true });
  await page.goto(`/ui/#/traces/${T1}?span=a000000000000005`);
  const detail = page.getByRole("region", { name: "Trace", exact: true });
  const create = detail.getByRole("link", {
    name: "Create evaluator from this span",
  });
  await expect(create).toHaveAttribute(
    "href",
    `#/evals/evaluators/new?trace=${T1}&span=a000000000000005&team=team-a`,
  );
  await detail.getByRole("button", { name: "Evaluate", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Evaluate this trace" });
  // The only runnable evaluator is chosen already.
  await expect(
    dialog.getByLabel("Evaluators to run").getByRole("checkbox"),
  ).toBeChecked();
  await dialog.getByRole("button", { name: /^Evaluate/ }).click();
  await expect(dialog.getByLabel("Evaluation runs")).toContainText("1 queued");
  expect(calls.runs).toEqual([
    { targets: [{ trace_id: T1, span_id: "a000000000000005" }] },
  ]);
});

test("the drawer offers neither without code_evaluators", async ({ page }) => {
  await setup(page, { width: 1440 });
  await page.goto(`/ui/#/traces/${T1}?span=a000000000000005`);
  const detail = page.getByRole("region", { name: "Trace", exact: true });
  await expect(detail.getByRole("heading", { level: 2 })).toBeVisible();
  await expect(
    detail.getByRole("button", { name: "Evaluate", exact: true }),
  ).toHaveCount(0);
  await expect(
    detail.getByRole("link", { name: "Create evaluator from this span" }),
  ).toHaveCount(0);
});

// Final pass: with the whole query language the reader's query is
// grouped before the gateway's own calls are left out, so a top-level OR
// keeps the exclusion on both sides; a query naming origin decides alone.
test("internal calls as a separate filter", async ({ page }) => {
  const calls = await setup(page, { width: 1440, query: true });
  await page.goto("/ui/#/traces");
  await expect.poll(() => calls.list.at(-1)?.internal).toBe("false");
  expect(calls.list.at(-1).q).toBeUndefined();
  const bar = page.getByRole("combobox", { name: "Query" });
  // A long or malformed query is sent exactly as written.
  const written = "status:error OR model:chat-alt";
  await bar.fill(written);
  await page.getByRole("button", { name: "Run" }).click();
  await expect.poll(() => calls.list.at(-1)?.q).toBe(written);
  expect(calls.list.at(-1).internal).toBe("false");
  // A query naming origin decides on its own.
  await bar.fill("origin:evaluation");
  await page.getByRole("button", { name: "Run" }).click();
  await expect.poll(() => calls.list.at(-1)?.q).toBe("origin:evaluation");
  expect(calls.list.at(-1).internal).toBeUndefined();
  await expect(
    page.getByRole("checkbox", { name: "Internal calls" }),
  ).toBeDisabled();
});
