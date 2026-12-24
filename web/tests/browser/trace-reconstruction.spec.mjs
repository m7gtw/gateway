import { test, expect } from "./audited.mjs";
import { openFold, fixtures } from "./fixtures.mjs";

// Second part: the explorer's figures and chart chooser, the
// comment count on rows, the queue and replay chips of a trace, the
// configuration a span ran with, request replay and the way from Usage to
// Traces. Geometry at 1440 and 390 px with an overflow probe per container.

const T1 = "1".repeat(32);
const T2 = "2".repeat(32);
// An MCP tool call (mcp_request_replay).
const T3 = "3".repeat(32);
const start = Date.parse("2026-11-24T12:00:00Z");
const at = (ms) => new Date(start + ms).toISOString();

const requestSpan = (traceID, requestID, extra = {}) => ({
  trace_id: traceID,
  span_id: "a000000000000001",
  trace_source: "gateway",
  request_id: requestID,
  kind: "request",
  name: "POST /v1/chat/completions",
  origin: "app",
  started_at: at(0),
  duration_us: 420000,
  status: "ok",
  cost_state: "known",
  cost_usd: "0.0000042",
  model: "chat-default",
  provider: "primary",
  http_status: 200,
  input_tokens: 120,
  output_tokens: 40,
  written_at: at(900),
  attributes: {
    route: "POST /v1/chat/completions",
    capture_state: "evaluation",
    capture_id: "cc_1",
    config_fingerprint: "0123456789abcdef",
    config_version: 41,
    policy_revisions: { "models[chat-default]": "aaaaaaaaaaaaaaaa" },
    translation_lossy: "cache_control,service_tier",
  },
  ...extra,
});
const summary = (traceID, requestID) => ({
  trace_id: traceID,
  first_at: at(0),
  last_at: at(420),
  root_span_id: "a000000000000001",
  root_request_id: requestID,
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
  cost_state: "known",
  cost_usd: "0.0000042",
  input_tokens: 120,
  output_tokens: 40,
  models: ["chat-default"],
});
const replayLink = {
  replay_request_id: "req-replay-1",
  team_id: "team-a",
  original_request_id: "req-original",
  original_trace_id: T1,
  replay_trace_id: T2,
  actor: "user:ana",
  status: 200,
  created_at: at(60000),
};
const traces = {
  [T1]: {
    trace_id: T1,
    team_id: "team-a",
    summary: summary(T1, "req-original"),
    spans: [requestSpan(T1, "req-original")],
    truncated: false,
    retained: false,
    valuation_shown: true,
    links: {},
    source: "database",
    queues: [
      {
        queue_id: "q1",
        name: "Tone review with a rather long queue name",
        team_id: "team-a",
        request_id: "req-original",
        status: "pending",
      },
    ],
    replays: [replayLink],
  },
  [T2]: {
    trace_id: T2,
    team_id: "team-a",
    summary: summary(T2, "req-replay-1"),
    spans: [
      requestSpan(T2, "req-replay-1", {
        origin: "replay",
        attributes: {
          route: "POST /v1/chat/completions",
          replay_of: "req-original",
          config_fingerprint: "fedcba9876543210",
          config_version: 42,
        },
      }),
    ],
    truncated: false,
    retained: false,
    valuation_shown: true,
    links: {},
    source: "database",
    replays: [replayLink],
  },
};
traces[T3] = {
  trace_id: T3,
  team_id: "team-a",
  summary: {
    ...summary(T3, "req-mcp"),
    root_name: "POST /v1/mcp/servers/weather/tools/call",
  },
  spans: [
    requestSpan(T3, "req-mcp", {
      name: "POST /v1/mcp/servers/weather/tools/call",
      model: undefined,
      provider: undefined,
      attributes: {
        route: "POST /v1/mcp/servers/{id}/tools/call",
        capture_state: "audit_only",
        capture_id: "cc_mcp",
      },
    }),
  ],
  truncated: false,
  retained: false,
  valuation_shown: true,
  links: {},
  source: "database",
};
const rows = [
  {
    team_id: "team-a",
    ...summary(T1, "req-original"),
    duration_us: 420000,
    comments: 3,
  },
  {
    team_id: "team-a",
    ...summary(T2, "req-replay-1"),
    duration_us: 380000,
    origin: "replay",
  },
];
// The points are the twelve whole hours before the end of the asked range.
const chartSeries = (metric, to) =>
  [
    "chat-default",
    "a-model-with-a-rather-long-name-to-ellipsize-in-the-legend",
    "small",
    "vision",
    "embed",
    "rerank",
    "audio",
  ].map((key, i) => ({
    key,
    total: metric === "duration" ? 400000 - i * 30000 : 700 - i * 90,
    points: Array.from({ length: 12 }, (_, b) => ({
      at: new Date(
        Math.floor(Date.parse(to) / 3600000) * 3600000 - 3600000 * (12 - b),
      ).toISOString(),
      value: metric === "duration" ? 400000 - i * 30000 : (700 - i * 90) / 12,
    })),
  }));

async function setup(
  page,
  {
    width,
    replay = true,
    mcpReplay = false,
    permission = true,
    configRead = true,
  } = {},
) {
  await page.setViewportSize({ width, height: 900 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    span_store: true,
    trace_explorer: true,
    request_journey: true,
    request_logs: true,
    usage_analytics: true,
    evals: true,
    evaluation_results: true,
    content_capture: true,
    request_replay: replay,
    mcp_request_replay: mcpReplay,
  });
  config.permissions = [
    ...new Set([
      ...config.permissions.filter(
        (p) => p !== "requests:replay" && (configRead || p !== "config:read"),
      ),
      "logs:read",
      "evals:read",
      "analytics:read",
      "content_structure:read",
      "content_sent:read",
      ...(permission ? ["requests:replay"] : []),
    ]),
  ];
  const calls = { chart: [], facets: [], list: [], replay: [], refuse: false };
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    const method = route.request().method();
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/logs")
      return route.fulfill({
        json: { items: [fixtures.event], has_more: false, next_offset: 0 },
      });
    if (path === "/traces") {
      calls.list.push(Object.fromEntries(url.searchParams));
      return route.fulfill({
        json: {
          scope: url.searchParams.get("scope") ?? "traces",
          lens: "overview",
          engine: "database",
          data: rows,
          has_more: false,
          valuation_shown: true,
          evaluations_shown: true,
          evaluation_filter_truncated: false,
          content_shown: false,
        },
      });
    }
    if (path === "/traces/facets") {
      calls.facets.push(Object.fromEntries(url.searchParams));
      return route.fulfill({
        json: {
          scope: "traces",
          total: 2,
          fields: ["status", "model"],
          facets: {
            status: [{ value: "ok", count: 2 }],
            model: [{ value: "chat-default", count: 2 }],
          },
          max: {},
          histogram: Array.from({ length: 12 }, (_, i) => ({
            at: at(-3600000 * (12 - i)),
            ok: 1 + (i % 3),
            errors: 0,
          })),
          histogram_step_seconds: 3600,
          stats: {
            rows: 2,
            duration_p50_us: 380000,
            duration_p95_us: 1420000,
            duration_avg_us: 400000,
            cost_usd: "0.0000084",
            input_tokens: 240,
            output_tokens: 80,
            errors: 0,
          },
        },
      });
    }
    if (path === "/traces/chart") {
      const p = Object.fromEntries(url.searchParams);
      calls.chart.push(p);
      return route.fulfill({
        json: {
          scope: "traces",
          from: p.from,
          to: p.to,
          metric: p.metric,
          by: p.by,
          unit: p.metric === "tokens" ? "tokens" : "rows",
          step_seconds: 3600,
          series:
            p.by === "none"
              ? [chartSeries(p.metric, p.to)[0]].map((s) => ({ ...s, key: "" }))
              : chartSeries(p.metric, p.to),
          metrics: ["count", "errors", "duration", "tokens", "cost"],
          groups: ["none", "status", "origin", "team", "model"],
        },
      });
    }
    if (path === "/traces/fields")
      return route.fulfill({
        json: {
          fields: [
            {
              name: "model",
              type: "text",
              scopes: ["traces", "spans"],
              help: "",
            },
          ],
          scopes: ["traces", "spans"],
        },
      });
    const conf = /^\/traces\/([0-9a-f]{32})\/configuration$/.exec(path);
    if (conf)
      return route.fulfill({
        json: {
          trace_id: conf[1],
          span_id: url.searchParams.get("span_id"),
          recorded: true,
          fingerprint: "0123456789abcdef",
          version: 41,
          current: { fingerprint: "fedcba9876543210", version: 42 },
          same: false,
          policies: [
            { section: "team_policies[team-a]", state: "added" },
            { section: "models[chat-default]", state: "changed" },
            { section: "providers[primary]", state: "unchanged" },
          ],
          translation_lossy: ["cache_control", "service_tier"],
          ...(configRead
            ? {
                changes_shown: true,
                known: true,
                changed: [
                  "models[chat-default]",
                  "features.usage_valuation",
                  "guardrails[a-guardrail-with-a-rather-long-identifier-that-must-wrap]",
                ],
                added: ["team_policies[team-a]"],
                removed: [],
                first_seen: at(-86400000),
              }
            : { changes_shown: false }),
        },
      });
    const rec = /^\/traces\/([0-9a-f]{32})\/records$/.exec(path);
    if (rec)
      return route.fulfill({
        json: { data: [], counts: { span: 0, trace: 0 }, kinds: [] },
      });
    const one = /^\/traces\/([0-9a-f]{32})$/.exec(path);
    if (one) return route.fulfill({ json: traces[one[1]] ?? traces[T1] });
    const replayPath = /^\/requests\/([^/]+)\/replay$/.exec(path);
    if (replayPath && method === "POST") {
      calls.replay.push({
        id: replayPath[1],
        body: route.request().postDataJSON(),
        csrf: route.request().headers()["x-csrf-token"],
      });
      calls.keys = [
        ...(calls.keys ?? []),
        route.request().headers()["idempotency-key"],
      ];
      // A scripted answer for this attempt: none at all, or one status.
      const next = calls.next?.shift();
      if (next?.abort) return route.abort("connectionreset");
      if (next) return route.fulfill(next);
      if (replayPath[1] === "req-mcp")
        return route.fulfill({
          status: 409,
          json: {
            error: {
              code: "content_not_replayable",
              message:
                "This request cannot be replayed: the tool was not declared read-only (readOnlyHint) when it was called",
            },
          },
        });
      if (calls.refuse)
        return route.fulfill({
          status: 409,
          json: {
            error: {
              code: "content_not_replayable",
              message:
                "This request cannot be replayed: its captured request holds images or audio kept apart from the body",
            },
          },
        });
      return route.fulfill({
        json: {
          replay_of: {
            request_id: replayPath[1],
            trace_id: T1,
            team_id: "team-a",
          },
          request_id: "req-replay-1",
          trace_id: T2,
          status: 200,
          origin: "replay",
          output: "Lisbon is the capital of Portugal.",
        },
      });
    }
    const requestTrace = /^\/requests\/([^/]+)\/trace$/.exec(path);
    if (requestTrace)
      return route.fulfill({
        json: { trace_id: T1, span_id: "a000000000000001" },
      });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  return calls;
}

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

for (const width of [1440, 390]) {
  test(`figures, chart chooser and comment count at ${width}px`, async ({
    page,
  }) => {
    const calls = await setup(page, { width });
    await page.goto("/ui/#/traces");
    const table = page.getByRole("table", { name: "Traces" });
    await expect(table.locator('[role="row"]')).toHaveCount(3);
    // The figures of the query come with the facets read.
    expect(calls.facets[0].stats).toBe("true");
    await openFold(page, "Query figures and chart");
    const stats = page.getByLabel("Figures of this query");
    await expect(stats).toContainText("p50380.0 ms");
    await expect(stats).toContainText("p951.42 s");
    await expect(stats).toContainText("Tokens in / out240 / 80");
    await expect(stats).toContainText("CostUS$0.0000084");
    // The comment count of the first row's request, and none on the second.
    await expect(table.locator(".traces-comments")).toHaveCount(1);
    await expect(table.locator(".traces-comments")).toHaveText("3 comments");
    // The plain count over time is the strip of the facets read: no chart
    // call until a metric or a breakdown is chosen.
    await expect(page.locator(".traces-histogram")).toBeVisible();
    expect(calls.chart).toHaveLength(0);
    await page.getByLabel("Chart metric").selectOption("tokens");
    await page.getByLabel("Chart breakdown").selectOption("model");
    const chart = page.locator('.traces-chart[data-chart="time"]');
    await expect(chart).toBeVisible();
    const last = () => calls.chart[calls.chart.length - 1];
    await expect.poll(() => last()?.by).toBe("model");
    expect(last().metric).toBe("tokens");
    expect(last().scope).toBe("traces");
    expect(last().from).toBe(calls.list[0].from);
    expect(last().to).toBe(calls.list[0].to);
    // Five named series and the rest as one.
    const legend = chart.getByRole("list");
    await expect(legend.getByRole("listitem")).toHaveCount(6);
    await expect(legend.getByRole("listitem").first()).toContainText(
      "chat-default",
    );
    await expect(legend.getByRole("listitem").last()).toContainText(
      "other (2)",
    );
    // One place per interval of the range (24 hours by the hour), the
    // twelve with rows filled.
    const places = await chart.locator(".traces-histogram-bar").count();
    expect(places).toBeGreaterThanOrEqual(24);
    expect(places).toBeLessThanOrEqual(25);
    await expect(chart.locator(".traces-histogram-bar:has(span)")).toHaveCount(
      12,
    );
    // Each bar is as tall as its share of the tallest stack.
    const heights = await chart
      .locator(".traces-histogram-bar:has(span)")
      .first()
      .evaluate((bar) =>
        [...bar.children].map((c) => c.getBoundingClientRect().height),
      );
    expect(heights).toHaveLength(6);
    expect(heights[0]).toBeGreaterThan(heights[1]);
    expect(heights.reduce((a, b) => a + b, 0)).toBeGreaterThan(30);
    expectNoOverflow(
      await overflow(page, [
        ".traces-page",
        ".traces-toolbar",
        ".traces-stats",
        ".traces-chart",
        ".traces-chart-legend",
        ".traces-chart-controls",
      ]),
    );
    // The top list, and one click to filter by a group.
    await page.getByLabel("Chart form").selectOption("top");
    const top = page.locator('.traces-chart[data-chart="top"]');
    await expect(top.getByRole("listitem")).toHaveCount(6);
    await expect(top.getByRole("listitem").first()).toContainText("700");
    const widths = await top
      .locator(".traces-toplist-bar")
      .evaluateAll((bars) => bars.map((b) => b.getBoundingClientRect().width));
    expect(widths[0]).toBeGreaterThan(widths[1]);
    expectNoOverflow(
      await overflow(page, [".traces-chart", ".traces-toplist"]),
    );
    await top.getByRole("button", { name: "chat-default" }).click();
    await expect
      .poll(() => calls.list[calls.list.length - 1].q)
      .toBe("model:chat-default");
    await expect.poll(() => last().q).toBe("model:chat-default");
    // The choice is remembered.
    await page.reload();
    await openFold(page, "Query figures and chart");
    await expect(page.getByLabel("Chart metric")).toHaveValue("tokens");
    await expect(page.getByLabel("Chart breakdown")).toHaveValue("model");
    await expect(page.locator('.traces-chart[data-chart="top"]')).toBeVisible();
  });

  test(`queue and replay chips, configuration and replay at ${width}px`, async ({
    page,
  }) => {
    const calls = await setup(page, { width });
    await page.goto(`/ui/#/traces/${T1}?span=a000000000000001`);
    const detail = page.locator(".trace-detail");
    await expect(detail.getByRole("heading", { level: 2 })).toHaveText(
      "POST /v1/chat/completions",
    );
    const chips = detail.locator(".trace-detail-chips");
    await expect(chips.locator(".trace-chip-queue")).toHaveText(
      "Queue: Tone review with a rather long queue name",
    );
    await expect(chips.locator(".trace-chip-replay")).toHaveText(
      "Replayed: req-replay-1",
    );
    if (width === 390)
      await detail
        .getByRole("tree")
        .locator('[data-span-id="a000000000000001"]')
        .click();
    // The configuration the request span ran with, against now.
    const conf = detail.getByRole("region", {
      name: "Configuration at the time",
    });
    await expect(conf).toContainText("0123456789abcdef · version 41");
    await expect(conf).toContainText("Changed since.");
    await expect(conf).toContainText("fedcba9876543210 · version 42");
    await expect(conf).toContainText("models[chat-default]changed since");
    await expect(conf).toContainText("team_policies[team-a]added since");
    await expect(conf).toContainText("providers[primary]unchanged");
    await expect(conf).toContainText(
      "Translation left outcache_control, service_tier",
    );
    await expect(conf).toContainText("Sections that differ (4)");
    await expect(conf).toContainText("features.usage_valuation");
    // The fingerprint is shown once, in its block.
    await expect(
      detail.getByLabel("Attributes").getByText("config_fingerprint"),
    ).toHaveCount(0);
    expectNoOverflow(
      await overflow(page, [
        ".trace-detail",
        ".trace-detail-chips",
        ".trace-configuration",
      ]),
    );
    if (width === 390)
      await detail.getByRole("button", { name: "Close span details" }).click();
    // Replay: refused with the reason, then sent.
    calls.refuse = true;
    await detail.getByRole("button", { name: "Replay", exact: true }).click();
    const ask = detail.getByRole("group", { name: "Replay request" });
    await expect(ask).toContainText("It runs as you, on your own limits");
    await expect(ask).toContainText("it spends");
    expect(calls.replay).toHaveLength(0);
    await ask.getByRole("button", { name: "Replay now" }).click();
    await expect(ask.getByRole("alert")).toContainText(
      "holds images or audio kept apart from the body",
    );
    calls.refuse = false;
    await ask.getByRole("button", { name: "Replay now" }).click();
    await expect(ask.getByRole("status")).toContainText("Replayed.");
    await expect(ask.getByLabel("Replay answer")).toHaveText(
      "Lisbon is the capital of Portugal.",
    );
    expect(calls.replay).toHaveLength(2);
    expect(calls.replay[1]).toEqual({
      id: "req-original",
      // The record the trace's request span names.
      body: { team_id: "team-a", capture_id: "cc_1" },
      csrf: "synthetic-csrf",
    });
    expectNoOverflow(await overflow(page, [".trace-detail", ".trace-replay"]));
    // The replay's trace says what it replays, and links back.
    await ask.getByRole("button", { name: "Open the replay's trace" }).click();
    await expect(page).toHaveURL(new RegExp(`#/traces/${T2}`));
    const back = page.locator(".trace-detail .trace-chip-replay");
    await expect(back).toHaveText("Replay of req-original");
    await back.click();
    await expect(page).toHaveURL(new RegExp(`#/traces/${T1}`));
  });
}

test("an MCP operation replays only with mcp_request_replay, and a refusal says why", async ({
  page,
}) => {
  await setup(page, { width: 1440 });
  await page.goto(`/ui/#/traces/${T3}`);
  const detail = page.locator(".trace-detail");
  await expect(
    detail.getByText("POST /v1/mcp/servers/weather/tools/call").first(),
  ).toBeVisible();
  // request_replay alone does not offer it on an MCP operation.
  await expect(
    detail.getByRole("button", { name: "Replay", exact: true }),
  ).toHaveCount(0);
  await page.unrouteAll({ behavior: "wait" });
  const calls = await setup(page, { width: 1440, mcpReplay: true });
  await page.goto("/ui/#/traces");
  await page.goto(`/ui/#/traces/${T3}`);
  await page.reload();
  await detail.getByRole("button", { name: "Replay", exact: true }).click();
  const ask = detail.getByRole("group", { name: "Replay request" });
  await expect(ask).toContainText("Replay this MCP operation?");
  await expect(ask).toContainText(
    "a tool call replays only when its server declares the tool read-only",
  );
  await ask.getByRole("button", { name: "Replay now" }).click();
  await expect(ask.getByRole("alert")).toContainText(
    "the tool was not declared read-only (readOnlyHint) when it was called",
  );
  await ask.getByRole("button", { name: "Replay now" }).click();
  await expect.poll(() => calls.replay.length).toBe(2);
  expect(calls.replay[0]).toEqual({
    id: "req-mcp",
    body: { team_id: "team-a", capture_id: "cc_mcp" },
    csrf: "synthetic-csrf",
  });
  // A refusal that sent nothing gets a new Idempotency-Key, so the next
  // click can replay.
  expect(calls.keys[0]).toMatch(/^[0-9a-f-]{36}$/);
  expect(calls.keys[1]).toMatch(/^[0-9a-f-]{36}$/);
  expect(calls.keys[1]).not.toBe(calls.keys[0]);
  // An outcome that may have sent the replay keeps the key, so clicking
  // again never replays twice: no answer at all, a replay already
  // attempted under it, a 5xx the gateway did not answer itself.
  calls.next = [
    { abort: true },
    {
      status: 409,
      json: {
        error: {
          code: "replay_already_attempted",
          message:
            "A replay with this Idempotency-Key was already attempted (of request req-mcp); it was not sent again",
        },
      },
    },
    { status: 502, body: "Bad gateway" },
  ];
  for (const n of [3, 4, 5, 6]) {
    await ask.getByRole("button", { name: "Replay now" }).click();
    await expect.poll(() => calls.replay.length).toBe(n);
    await expect(ask.getByRole("button", { name: "Replay now" })).toBeEnabled();
  }
  await expect(ask.getByRole("alert")).toContainText("read-only");
  expect(calls.keys[3]).toBe(calls.keys[2]);
  expect(calls.keys[4]).toBe(calls.keys[2]);
  expect(calls.keys[5]).toBe(calls.keys[2]);
  expect(calls.keys[2]).not.toBe(calls.keys[1]);
  expectNoOverflow(await overflow(page, [".trace-detail", ".trace-replay"]));
});

test("replay is hidden without the flag or the permission, and the sections without config:read", async ({
  page,
}) => {
  await setup(page, { width: 1440, replay: false });
  await page.goto(`/ui/#/traces/${T1}`);
  const detail = page.locator(".trace-detail");
  await expect(detail.locator(".trace-chip-queue")).toBeVisible();
  await expect(
    detail.getByRole("button", { name: "Replay", exact: true }),
  ).toHaveCount(0);
  await page.unrouteAll({ behavior: "wait" });
  await setup(page, { width: 1440, permission: false, configRead: false });
  await page.goto("/ui/#/traces");
  await page.goto(`/ui/#/traces/${T1}`);
  await page.reload();
  await expect(detail.locator(".trace-chip-queue")).toBeVisible();
  await expect(
    detail.getByRole("button", { name: "Replay", exact: true }),
  ).toHaveCount(0);
  const conf = detail.getByRole("region", {
    name: "Configuration at the time",
  });
  await expect(conf).toContainText("Changed since.");
  await expect(conf).toContainText("models[chat-default]changed since");
  await expect(conf).toContainText(
    "shown to a reader of the gateway's configuration",
  );
  await expect(conf).not.toContainText("features.usage_valuation");
});

for (const width of [1440, 390]) {
  test(`Usage opens Traces on the same slice and window at ${width}px`, async ({
    page,
  }) => {
    const calls = await setup(page, { width });
    await page.goto("/ui/#/analytics");
    await page
      .getByRole("button", { name: "Manage chat-default", exact: true })
      .click();
    await page
      .getByRole("button", { name: "View traces for chat-default" })
      .first()
      .click();
    await expect(page).toHaveURL(/#\/traces\?/);
    await expect(page.getByRole("table", { name: "Traces" })).toBeVisible();
    const asked = calls.list[calls.list.length - 1];
    expect(asked.q).toBe("model:chat-default");
    expect(asked.scope).toBe("traces");
    expect(asked.from).toBe(fixtures.report.from);
    expect(asked.to).toBe(fixtures.report.to);
    // Back in Usage, the failing rows open the traces in error.
    await page.goBack();
    await page
      .getByRole("button", { name: "Manage chat-default", exact: true })
      .click();
    await page
      .getByRole("button", { name: "View traces in error for chat-default" })
      .first()
      .click();
    await expect
      .poll(() => calls.list[calls.list.length - 1].q)
      .toBe("model:chat-default status:error");
    expect(calls.list[calls.list.length - 1].from).toBe(fixtures.report.from);
    expectNoOverflow(await overflow(page, [".traces-page"]));
  });
}
