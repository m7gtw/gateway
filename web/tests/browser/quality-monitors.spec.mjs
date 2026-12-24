import { dialogOverflow, formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, openFold } from "./fixtures.mjs";
import { openManage } from "./row-menu.mjs";

// The Quality tab of Usage and Evals > Monitors. The monitors
// list with its states, the form started from an evaluator, the backtest
// with its chart, history, YAML and test notification; the Quality tab's
// figures from the analytics query, shared by link; and what a reader
// without monitors:manage, or a gateway with the flags off, sees.
// Geometry is checked at 1440 and 390 px with an overflow probe per
// container.

const now = Date.parse("2026-11-25T12:00:00Z");
const iso = (ms) => new Date(now + ms).toISOString();

const applied = (extra = {}) => ({
  comparison: "lt",
  threshold: 0.8,
  window: "1h",
  window_seconds: 3600,
  every: "5m",
  every_seconds: 300,
  min_count: 20,
  no_data: "keep",
  severity: "warning",
  ...extra,
});

const monitors = () => [
  {
    id: "mon_alert",
    name: "Helpfulness pass rate",
    team_id: "team-a",
    type: "evaluation_pass_rate",
    evaluation: "helpfulness",
    evaluator_id: "ev_help",
    evaluation_name: "helpfulness",
    threshold: 0.8,
    window: "1h",
    every: "5m",
    min_count: 20,
    severity: "critical",
    channels: ["oncall"],
    source: "console",
    version: 2,
    applied: applied({ severity: "critical" }),
    state: {
      state: "alert",
      no_data: false,
      value: 0.615,
      count: 40,
      notifications: 1,
      evaluated_at: iso(-60000),
      step_at: iso(-60000),
    },
    link: "https://gateway.example/ui/#/traces?lens=evaluations&q=evaluation.helpfulness.assessment%3Afail&from=2026-11-25T10%3A59%3A00Z&to=2026-11-25T11%3A59%3A00Z",
    traces_query: "evaluation.helpfulness.assessment:fail",
    can_manage: true,
    can_mute: true,
  },
  {
    id: "errors-yaml",
    name: "Errors on a-model-with-a-rather-long-name-that-has-to-wrap-somewhere",
    team_id: "team-a",
    type: "span_query",
    query:
      "status:error model:a-model-with-a-rather-long-name-that-has-to-wrap-somewhere",
    threshold: 50,
    source: "yaml",
    applied: applied({
      comparison: "gt",
      threshold: 50,
      window: "15m",
      window_seconds: 900,
      min_count: 0,
    }),
    state: {
      state: "ok",
      no_data: false,
      value: 3,
      count: 3,
      notifications: 0,
      evaluated_at: iso(-60000),
    },
    link: "/ui/#/traces?scope=spans&q=status%3Aerror",
    can_manage: false,
    can_mute: true,
  },
  {
    id: "mon_warn",
    name: "Judge spend of helpfulness",
    team_id: "team-a",
    type: "evaluation_judge_cost",
    evaluation: "helpfulness",
    evaluator_id: "ev_help",
    evaluation_name: "helpfulness",
    threshold: 5,
    warning_threshold: 3,
    version: 1,
    source: "console",
    applied: applied({
      comparison: "gt",
      threshold: 5,
      warning_threshold: 3,
      window: "24h",
      window_seconds: 86400,
      every: "1h",
      every_seconds: 3600,
      min_count: 0,
    }),
    state: {
      state: "warn",
      no_data: false,
      value: 3.42,
      count: 900,
      notifications: 1,
      evaluated_at: iso(-60000),
      muted_until: iso(3600000),
      muted_by: "ana",
    },
    can_manage: true,
    can_mute: true,
  },
];

const backtest = () => {
  const points = [];
  for (let i = 0; i < 288; i++) {
    const dip = i % 90 >= 80;
    points.push({
      at: iso(-(288 - i) * 2100000),
      value: i % 50 === 49 ? null : dip ? 0.6 : 0.93,
      count: i % 50 === 49 ? 2 : 40,
      state: i % 50 === 49 ? "ok" : dip ? "alert" : "ok",
      no_data: i % 50 === 49,
    });
  }
  return {
    from: iso(-7 * 86400000),
    to: iso(0),
    every_seconds: 300,
    alerts: 3,
    warnings: 0,
    recoveries: 3,
    no_data_steps: 12,
    steps: 2016,
    read_store: "database",
    transitions: [
      { at: iso(-500000000), from: "ok", to: "alert", value: 0.6, count: 40 },
      { at: iso(-490000000), from: "alert", to: "ok", value: 0.93, count: 40 },
    ],
    points,
    points_seconds: 2100,
  };
};

const example = {
  event: "evaluation_monitor_alert",
  delivery_id: "<channel>:aevt_example",
  sent_at: iso(0),
  monitor: {
    monitor_id: "draft",
    kind: "alert",
    state: "alert",
    value: 0.6,
    threshold: 0.8,
    link: "https://gateway.example/ui/#/traces?q=evaluation.helpfulness.assessment%3Afail",
  },
  message: "m7gtw: monitor is in alert",
};

const quality = (q) => {
  const group = q.get("group_by") ?? "";
  if (q.get("bucket")) {
    const rows = [];
    for (let h = 23; h >= 0; h--)
      rows.push([
        new Date(now - h * 3600000).toISOString().slice(0, 13) + ":00+00:00",
        h % 6 === 0 ? null : 0.9 - (h % 5) * 0.05,
        h % 6 === 0 ? 0 : 20 + h,
      ]);
    if ((q.get("evaluation") ?? "").startsWith("a_rather"))
      return {
        columns: ["bucket", "pass_rate", "mean_score", "evaluations"],
        rows: rows.map(([at, rate, n]) => [
          at,
          null,
          rate === null ? null : 6.5,
          n,
        ]),
      };
    return { columns: ["bucket", "pass_rate", "evaluations"], rows };
  }
  if (group === "evaluator_id,evaluation")
    return {
      columns: [
        "evaluator_id",
        "evaluation",
        "evaluations",
        "evaluation_pass",
        "evaluation_fail",
        "pass_rate",
        "mean_score",
        "feedback_count",
        "judge_cost_usd",
        "evaluation_errors",
      ],
      rows: [
        ["ev_help", "helpfulness", 420, 300, 100, 0.75, null, 0, "1.2345", 4],
        ["ev_help", "helpful-old-name", 80, 60, 20, 0.75, null, 0, "0.2", 0],
        [
          "",
          "a_rather_long_external_evaluation_name_sent_by_the_api",
          64,
          0,
          0,
          null,
          6.5,
          0,
          "0",
          0,
        ],
        ["", "thumbs", 7, 6, 1, 0.857142, null, 7, "0", 0],
      ],
      judge_cost_incomplete: 2,
      read_store: "database",
    };
  if (group === "evaluation_value")
    return {
      columns: ["evaluation_value", "evaluations", "pass_rate", "mean_score"],
      rows: [
        ["true", 360, 1, null],
        ["false", 140, 0, null],
      ],
    };
  return {
    columns: [group, "evaluations", "pass_rate", "mean_score"],
    rows: [
      ["chat-default", 400, 0.8, null],
      ["a-model-with-a-rather-long-name-that-has-to-wrap", 100, 0.55, null],
    ],
  };
};

async function setup(
  page,
  {
    width,
    list = monitors(),
    manage = true,
    metrics = true,
    monitorsFlag = true,
    channels = [
      {
        id: "oncall",
        name: "On-call",
        kind: "webhook",
        alert: true,
        recovered: true,
      },
      {
        id: "chat",
        name: "Team chat",
        kind: "slack",
        alert: true,
        recovered: false,
      },
    ],
  } = {},
) {
  await page.setViewportSize({ width, height: 900 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    usage_analytics: true,
    evals: true,
    evaluation_results: true,
    evaluation_metrics: metrics,
    evaluation_monitors: monitorsFlag,
    usage_valuation: true,
    alert_channels: true,
    // One evaluator model: the Evaluators tab needs evaluators.
    evaluators: true,
    evaluation_tracing: true,
    span_store: true,
    trace_query: true,
    eval_capture: true,
  });
  config.permissions = [
    ...new Set([
      ...config.permissions,
      "evals:read",
      "evals:manage",
      "monitors:read",
      ...(manage ? ["monitors:manage"] : []),
    ]),
  ];
  const state = { list: structuredClone(list) };
  const calls = { writes: [], queries: [], channels: [] };
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    const method = route.request().method();
    const q = url.searchParams;
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/analytics/query") {
      calls.queries.push(Object.fromEntries(q));
      return route.fulfill({
        json: {
          query: {},
          total_groups: 4,
          truncated: false,
          source: "evaluation_results",
          ...quality(q),
        },
      });
    }
    if (path === "/teams")
      return route.fulfill({
        json: {
          data: [
            { id: "team-a", name: "Team A" },
            { id: "team-b", name: "Team B" },
          ],
        },
      });
    if (path === "/evals/evaluators")
      return route.fulfill({
        json: {
          data: [
            {
              id: "ev_help",
              team_id: "team-a",
              name: "helpfulness",
              judge_model: "chat-default",
              prompt: "Is it helpful?",
              output: { data_type: "boolean" },
              version: 3,
              created_at: iso(-86400000),
            },
            {
              id: "ev_tone",
              team_id: "team-a",
              name: "tone",
              judge_model: "chat-default",
              prompt: "Tone?",
              output: { data_type: "categorical", categories: ["good", "bad"] },
              version: 1,
              created_at: iso(-86400000),
            },
          ],
        },
      });
    if (path === "/evals/evaluators/ev_tone")
      return route.fulfill({
        json: {
          id: "ev_tone",
          team_id: "team-a",
          name: "tone",
          judge_model: "chat-default",
          prompt: "Tone?",
          output: { data_type: "categorical", categories: ["good", "bad"] },
          version: 1,
          created_at: iso(-86400000),
          type: "llm_judge",
          scope: "span",
          status: "active",
          published_version: 1,
        },
      });
    if (path === "/evals/mentions")
      return route.fulfill({ json: { data: [], unread: 0 } });
    if (path.startsWith("/evals/"))
      return route.fulfill({ json: { data: [], total: 0 } });
    if (path === "/monitors/channels") {
      calls.channels.push(q.get("team"));
      return route.fulfill({
        json: {
          channels: q.get("team") === "team-a" ? channels : [],
          delivery: true,
        },
      });
    }
    if (path === "/monitors/backtest") {
      calls.writes.push({ method, path, body: route.request().postDataJSON() });
      return route.fulfill({
        json: {
          backtest: backtest(),
          applied: applied(),
          example_payload: example,
        },
      });
    }
    if (path === "/monitors" && method === "GET") {
      const c = { ok: 0, warn: 0, alert: 0, paused: 0 };
      for (const m of state.list) c[m.disabled ? "paused" : m.state.state]++;
      return route.fulfill({
        json: {
          monitors: state.list,
          summary: c,
          types: [
            "evaluation_pass_rate",
            "evaluation_count",
            "evaluation_judge_cost",
            "span_query",
            "trace_latency",
            "evaluator_health",
          ],
          can_manage: manage,
          manage_all: false,
          manage_teams: manage ? ["team-a"] : [],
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
          features: {
            span_query: true,
            trace_latency: true,
            alert_channels: true,
            alert_rules: true,
          },
        },
      });
    }
    if (path === "/monitors" && method === "POST") {
      const body = route.request().postDataJSON();
      calls.writes.push({ method, path, body });
      const created = {
        ...body,
        id: "mon_new",
        version: 1,
        source: "console",
        applied: applied(),
        state: { state: "ok", no_data: false, count: 0, notifications: 0 },
        can_manage: true,
        can_mute: true,
      };
      state.list.push(created);
      return route.fulfill({ status: 201, json: created });
    }
    const one = /^\/monitors\/([^/]+)(\/mute|\/test)?$/.exec(path);
    if (one) {
      const m = state.list.find((x) => x.id === one[1]);
      if (method === "GET")
        return route.fulfill({
          json: {
            monitor: m,
            transitions: [
              {
                id: "mtr_2",
                kind: "alert",
                from: "ok",
                to: "alert",
                at: iso(-600000),
                value: 0.615,
                count: 40,
                window_from: iso(-4200000),
                window_to: iso(-600000),
                channels: ["oncall"],
                deliveries: [
                  { channel_id: "oncall", status: "delivered", attempts: 1 },
                ],
                muted: false,
                link: m.link,
                severity: "critical",
              },
              {
                id: "mtr_1",
                kind: "recovered",
                from: "alert",
                to: "ok",
                at: iso(-86400000),
                value: 0.93,
                count: 51,
                window_from: iso(-90000000),
                window_to: iso(-86400000),
                channels: [],
                muted: true,
              },
            ],
            yaml: `evaluation:\n    monitors:\n        items:\n            - id: ${m.id}\n              name: ${m.name}\n              threshold: 0.8\n`,
            channels,
            example_payload: example,
          },
        });
      calls.writes.push({
        method,
        path: path + url.search,
        body: route.request().postDataJSON?.() ?? null,
      });
      if (one[2] === "/test")
        return route.fulfill({
          status: 202,
          json: { queued: 1, channels: ["oncall"], transition_id: "mtr_t" },
        });
      if (one[2] === "/mute") {
        m.state.muted_until = iso(3600000);
        return route.fulfill({ json: { state: m.state } });
      }
      if (method === "DELETE") {
        state.list = state.list.filter((x) => x.id !== one[1]);
        return route.fulfill({ status: 204, body: "" });
      }
      return route.fulfill({ json: m });
    }
    if (path === "/evaluation/settings")
      return route.fulfill({
        json: {
          evaluation: {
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
              console_url: "https://gateway.example",
              items: state.list.filter((m) => m.source === "yaml"),
            },
          },
          sources: { max_evaluations: "configuration" },
          features: {},
          applies: "reload",
        },
      });
    if (path === "/users") return route.fulfill({ json: { data: [] } });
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

test.describe("evaluation monitors and the Quality tab", () => {
  for (const width of [1440, 390]) {
    test(`the Monitors tab lists monitors by state and opens their history at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, { width });
      await page.goto("/ui/#/evals?tab=monitors");
      const panel = page.getByTestId("monitors-panel");
      await expect(panel).toBeVisible();
      await expect(
        panel.getByRole("group", { name: "Monitors by state" }),
      ).toContainText("1 Alert");
      const card = panel.getByRole("article", {
        name: "Monitor Helpfulness pass rate",
      });
      await expect(card).toContainText("Alert");
      await expect(card).toContainText(
        "Alerts when the pass rate of helpfulness is below 80% over 1h, checked every 5m, with at least 20 results.",
      );
      await expect(card).toContainText("61.5% over the last 1h (40 counted).");
      // The link keeps only this console's address.
      const actions = await openManage(page, "Helpfulness pass rate");
      await expect(
        actions.getByRole("link", { name: "Matching traces" }),
      ).toHaveAttribute(
        "href",
        "#/traces?lens=evaluations&q=evaluation.helpfulness.assessment%3Afail&from=2026-11-25T10%3A59%3A00Z&to=2026-11-25T11%3A59%3A00Z",
      );
      // A YAML monitor is read-only but can be muted.
      const declared = panel.getByRole("article", {
        name: /Monitor Errors on/,
      });
      await expect(declared).toContainText("declared in YAML");
      const declaredActions = await openManage(page, monitors()[1].name);
      await expect(
        declaredActions.getByRole("button", { name: "Edit", exact: true }),
      ).toHaveCount(0);
      await expect(
        declaredActions.getByRole("button", { name: "Mute for 8 hours" }),
      ).toBeVisible();
      await page.keyboard.press("Escape");
      await expect(
        panel.getByRole("article", { name: /Judge spend/ }),
      ).toContainText("muted until");
      expectNoOverflow(
        await overflow(page, [
          "[data-testid=monitors-panel]",
          ".monitors-head",
          ".monitors-row",
        ]),
      );
      // The block in effect, under its YAML names.
      const settings = panel.getByTestId("evaluation-settings");
      await openFold(
        settings,
        "Settings scheduler, limits and monitors declared in YAML",
      );
      await expect(settings).toContainText("evaluation.monitors.max_per_team");
      await expect(settings).toContainText("https://gateway.example");
      await expect(
        settings.getByRole("list", { name: "Monitors declared in YAML" }),
      ).toContainText("type span_query");
      expectNoOverflow(
        await overflow(page, ["[data-testid=evaluation-settings]"]),
      );
      // The state filter.
      const stateFilter = panel
        .getByRole("group", { name: "Monitors by state" })
        .getByRole("button", { name: /^\d+ Warning$/ });
      await stateFilter.click();
      await expect(panel.getByRole("article")).toHaveCount(1);
      await stateFilter.click();
      // History, YAML and the test notification.
      const historyActions = await openManage(page, "Helpfulness pass rate");
      await historyActions
        .getByRole("button", { name: "History", exact: true })
        .click();
      const detail = page.getByTestId("monitor-detail");
      await expect(detail).toContainText("OK → Alert");
      await expect(detail).toContainText("61.5% (40 counted)");
      await expect(detail).toContainText("oncall: delivered");
      await expect(detail).toContainText("muted");
      await openFold(detail, "As YAML");
      await expect(detail.getByTestId("monitor-yaml")).toContainText(
        "- id: mon_alert",
      );
      expectNoOverflow(
        await overflow(page, [
          "[data-testid=monitor-detail]",
          ".monitors-code",
        ]),
      );
      await detail
        .getByRole("button", { name: "Send test notification" })
        .click();
      await expect(
        panel
          .getByRole("status")
          .filter({ hasText: "Test notification queued for 1 channel" }),
      ).toBeVisible();
      expect(calls.writes.at(-1)).toMatchObject({
        method: "POST",
        path: "/monitors/mon_alert/test",
      });
      // Mute from the card.
      const muteActions = await openManage(page, "Helpfulness pass rate");
      await muteActions
        .getByRole("button", { name: "Mute for 8 hours" })
        .click();
      await expect(card).toContainText("muted until");
      expect(calls.writes.at(-1)).toMatchObject({
        path: "/monitors/mon_alert/mute",
        body: { duration: "8h" },
      });
    });

    test(`a monitor is created from an evaluator, backtested and saved at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, { width });
      await page.goto("/ui/#/evals");
      await page.getByRole("tab", { name: /Evaluators/ }).click();
      const cell = page.getByTestId("evaluator-monitors-ev_help");
      await expect(cell).toContainText("2 monitors");
      await expect(cell).toContainText("Alert");
      // A monitor starts from the evaluator's page.
      await page.goto("/ui/#/evals/evaluators/ev_tone?tab=automations");
      await page
        .getByLabel("Monitors", { exact: true })
        .getByRole("button", { name: "Pass-rate monitor" })
        .click();
      const form = formDialog(page, /^(New|Edit) monitor$/);
      await expect(form).toBeVisible();
      // Prefilled with the evaluator and its team.
      await expect(form.getByLabel("Team", { exact: true })).toHaveValue(
        "team-a",
      );
      await expect(form.getByLabel("Evaluation", { exact: true })).toHaveValue(
        "ev_tone",
      );
      await expect(form.getByLabel("Name", { exact: true })).toHaveValue(
        "tone pass rate",
      );
      await expect(page.getByTestId("monitor-sentence")).toHaveText(
        "Alert when the pass rate of tone is below 80% over 1h, checked every 5m, with at least 20 results.",
      );
      expect(calls.channels).toContain("team-a");
      await form.getByLabel("Threshold", { exact: true }).fill("85");
      await form.getByLabel("Warning threshold").fill("70");
      await expect(form.getByRole("status")).toContainText(
        "set it above the alert threshold",
      );
      await expect(
        form.getByRole("button", { name: /Backtest/ }),
      ).toBeDisabled();
      await form.getByLabel("Warning threshold").fill("92");
      await form
        .getByLabel("Channels")
        .getByLabel(/On-call/)
        .check();
      await expect(form.getByLabel("Channels")).toContainText("alerts only");
      expectNoOverflow(
        await overflow(page, [
          ".monitors-editor",
          ".monitors-sentence",
          ".monitors-editor .identity-form-foot",
        ]),
      );
      await form.getByRole("button", { name: /Backtest/ }).click();
      const result = page.getByTestId("monitor-backtest");
      await expect(result).toContainText(
        "In the last 7 days this monitor would have alerted 3 times and recovered 3 times.",
      );
      await expect(result).toContainText("2016 checks");
      await expect(result).toContainText("12 without enough results");
      const chart = page.getByTestId("monitor-backtest-chart");
      await expect(chart).toBeVisible();
      await expect(chart).toHaveAttribute("aria-label", /3 alerts/);
      expect(await chart.locator("rect.is-alert").count()).toBeGreaterThan(0);
      await result.getByText("What a webhook channel receives").click();
      await expect(page.getByTestId("monitor-example")).toContainText(
        "evaluation_monitor_alert",
      );
      expectNoOverflow(
        await overflow(page, [
          "[data-testid=monitor-backtest]",
          "[data-testid=monitor-backtest-chart]",
          "[data-testid=monitor-example]",
        ]),
      );
      expect(calls.writes.at(-1).body).toMatchObject({
        team_id: "team-a",
        type: "evaluation_pass_rate",
        evaluator_id: "ev_tone",
        evaluation: "tone",
        comparison: "lt",
        threshold: 0.85,
        warning_threshold: 0.92,
        min_count: 20,
        channels: ["oncall"],
      });
      await form.getByRole("button", { name: "Create monitor" }).click();
      await expect(page.getByText("Monitor created.")).toBeVisible();
      expect(calls.writes.at(-1)).toMatchObject({
        method: "POST",
        path: "/monitors",
      });
      await expect(
        page.getByRole("article", { name: "Monitor tone pass rate" }),
      ).toBeVisible();
      // A span query monitor: the builder and the query write each other.
      await page.getByRole("button", { name: "New monitor" }).click();
      const next = formDialog(page, /^(New|Edit) monitor$/);
      await next.getByLabel("Monitor type").selectOption("span_query");
      await next.getByLabel("Team", { exact: true }).selectOption("team-a");
      await next.getByLabel("Builder evaluation").selectOption("helpfulness");
      await expect(next.getByLabel("Query", { exact: true })).toHaveValue(
        "evaluation.helpfulness.assessment:fail",
      );
      await next
        .getByLabel("Query", { exact: true })
        .fill("evaluation.tone.assessment:pass");
      await expect(next.getByLabel("Builder evaluation")).toHaveValue("tone");
      await expect(next.getByLabel("Builder assessment")).toHaveValue("pass");
      await next.getByLabel("Query", { exact: true }).fill("fell_back:true");
      await expect(next.getByLabel("Builder evaluation")).toHaveValue("");
      expect(await dialogOverflow(form)).toBeLessThanOrEqual(1);
    });

    test(`the Quality tab shows pass rates from the analytics query at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, { width });
      await page.goto("/ui/#/analytics?tab=Quality&range=7d");
      const panel = page.getByTestId("quality-panel");
      await expect(panel).toBeVisible();
      await expect(page.getByRole("tab", { name: "Quality" })).toHaveAttribute(
        "aria-selected",
        "true",
      );
      // The range of the link is the range of the query.
      const first = calls.queries[0];
      expect(
        Math.round((Date.parse(first.to) - Date.parse(first.from)) / 86400000),
      ).toBe(7);
      // The monitors strip, with the ones that need attention.
      await openFold(page, "Evaluation monitors");
      const strip = page.getByTestId("monitors-strip");
      await expect(strip).toContainText("1 in alert · 1 in warning · 1 OK");
      await expect(strip.getByRole("link")).toHaveAttribute(
        "href",
        "#/evals?tab=monitors&state=alert",
      );
      // Tiles: 366 pass of 487 assessed.
      await expect(panel).toContainText("75.2%");
      await expect(panel).toContainText("366 pass of 487 assessed");
      await expect(panel).toContainText("2 runs have no complete cost");
      const table = panel.getByRole("region", {
        name: "Pass rate per evaluator",
      });
      // The renamed evaluator is one row under its current name.
      await expect(table).toContainText("helpfulness");
      await expect(table).toContainText("(also helpful-old-name)");
      await expect(table).toContainText("n=480");
      // A score evaluation has a mean and no invented rate.
      const scoreRow = table.locator("tr", {
        hasText: "a_rather_long_external",
      });
      await expect(scoreRow).toContainText("6.5");
      await expect(scoreRow).toContainText("—");
      const detail = panel.getByRole("region", {
        name: "Quality of helpfulness",
      });
      await expect(detail).toContainText("Pass rate over time");
      await expect(detail).toContainText("By model");
      await expect(detail).toContainText("chat-default");
      await expect(detail).toContainText("80%");
      await expect(
        detail.getByRole("list", { name: "Label distribution" }),
      ).toContainText("true");
      expect(
        calls.queries.some(
          (q) => q.evaluator_id === "ev_help" && q.bucket === "day",
        ),
      ).toBeTruthy();
      expectNoOverflow(
        await overflow(page, [
          "[data-testid=quality-panel]",
          "[data-testid=monitors-strip]",
          ".quality-detail",
          ".quality-chart",
        ]),
      );
      const bounds = panel.getByTestId("evaluation-settings");
      await bounds.getByText("Settings").click();
      await expect(bounds).toContainText("evaluation.metrics.max_evaluations");
      await expect(bounds).toContainText("200 (configured)");
      // A score evaluation has no rate: its mean over time is drawn.
      await table
        .getByRole("button", { name: /a_rather_long_external/ })
        .click();
      await expect(
        panel.getByRole("region", { name: /Quality of a_rather_long/ }),
      ).toContainText("Mean score over time");
      // Another evaluation: its own queries, by its name.
      await table.getByRole("button", { name: "thumbs" }).click();
      await expect(
        panel.getByRole("region", { name: "Quality of thumbs" }),
      ).toBeVisible();
      expect(calls.queries.at(-1).evaluation).toBe("thumbs");
      // Leaving the tab and the range rewrites the address.
      await page.getByRole("tab", { name: "Usage" }).click();
      await expect(page).toHaveURL(/#\/analytics\?range=7d$/);
    });
  }

  for (const width of [1440, 390])
    test(`a trace latency monitor takes a query, a threshold in ms and a minimum of traces at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, { width });
      await page.goto("/ui/#/evals?tab=monitors");
      await page.getByRole("button", { name: "New monitor" }).click();
      const form = formDialog(page, /^(New|Edit) monitor$/);
      await form.getByLabel("Monitor type").selectOption("trace_latency");
      await expect(form).toContainText(
        "The average duration of the traces that match a query",
      );
      // No evaluation to choose: it reads traces.
      await expect(form.getByLabel("Evaluation", { exact: true })).toHaveCount(
        0,
      );
      await form.getByLabel("Team", { exact: true }).selectOption("team-a");
      await form.getByLabel("Trace query").fill("model:chat-default");
      await expect(form.getByLabel("Threshold", { exact: true })).toHaveValue(
        "2000",
      );
      await expect(form.locator(".monitors-unit")).toHaveText("ms");
      await expect(form.getByLabel("Minimum count")).toHaveValue("5");
      await expect(form).toContainText("With at least (traces)");
      await form.getByLabel("Name", { exact: true }).fill("Slow chat traces");
      await form.getByRole("button", { name: /Backtest/ }).click();
      await expect
        .poll(() => calls.writes.at(-1)?.path)
        .toBe("/monitors/backtest");
      expect(calls.writes.at(-1).body).toMatchObject({
        type: "trace_latency",
        query: "model:chat-default",
        threshold: 2000,
        min_count: 5,
        comparison: "gt",
      });
      expect(calls.writes.at(-1).body.evaluation).toBeUndefined();
      expect(await dialogOverflow(form)).toBeLessThanOrEqual(1);
    });

  test("a reader without monitors:manage sees monitors and no way to change them", async ({
    page,
  }) => {
    const list = monitors().map((m) => ({
      ...m,
      can_manage: false,
      can_mute: false,
    }));
    await setup(page, { width: 1440, manage: false, list });
    await page.goto("/ui/#/evals?tab=monitors&state=alert");
    const panel = page.getByTestId("monitors-panel");
    // The linked state filter shows only the monitor in alert.
    await expect(panel.getByRole("article")).toHaveCount(1);
    await expect(page.getByRole("button", { name: "New monitor" })).toHaveCount(
      0,
    );
    await expect(
      panel.getByRole("button", { name: /Edit|Delete/ }),
    ).toHaveCount(0);
    await expect(panel.getByLabel(/^Mute /)).toHaveCount(0);
    await page.getByRole("tab", { name: /Evaluators/ }).click();
    await expect(
      page.getByRole("button", { name: "Pass-rate monitor" }),
    ).toHaveCount(0);
  });

  test("an empty team is told where alerts go before it creates a monitor", async ({
    page,
  }) => {
    await setup(page, { width: 390, list: [], channels: [] });
    await page.goto("/ui/#/evals?tab=monitors");
    const empty = page.getByRole("note", { name: "No monitors yet" });
    await expect(empty).toContainText("Choose where alerts should go");
    await expect(
      empty.getByRole("link", { name: "Choose where alerts should go" }),
    ).toHaveAttribute("href", "#/alert_channels");
    await page.getByRole("button", { name: "New monitor" }).click();
    const form = formDialog(page, /^(New|Edit) monitor$/);
    await form.getByLabel("Team", { exact: true }).selectOption("team-a");
    await expect(form).toContainText(
      "No alert channel is open to this team for monitor events.",
    );
    await expect(
      form.getByRole("link", { name: "Configure alert channels" }),
    ).toBeVisible();
    expect(await dialogOverflow(form)).toBeLessThanOrEqual(1);
  });

  test("with the flags off there is no Monitors tab and no Quality tab", async ({
    page,
  }) => {
    await setup(page, { width: 1440, metrics: false, monitorsFlag: false });
    await page.goto("/ui/#/evals?tab=monitors");
    await expect(page.getByRole("tab", { name: /Experiments/ })).toBeVisible();
    await expect(page.getByRole("tab", { name: /Monitors/ })).toHaveCount(0);
    await page.goto("/ui/#/analytics?tab=Quality");
    await expect(page.getByRole("tab", { name: "Usage" })).toHaveAttribute(
      "aria-selected",
      "true",
    );
    await expect(page.getByRole("tab", { name: "Quality" })).toHaveCount(0);
  });
});

// Screenshots for a reader of the task record (not assertions): written
// only when QUALITY_SHOTS names a folder.
if (process.env.QUALITY_SHOTS) {
  for (const width of [1440, 390]) {
    test(`screenshots at ${width}px`, async ({ page }) => {
      await setup(page, { width });
      await page.goto("/ui/#/evals?tab=monitors");
      await page.getByTestId("monitors-panel").waitFor();
      await page.screenshot({
        path: `${process.env.QUALITY_SHOTS}/monitors-${width}.png`,
        fullPage: true,
      });
      await page.getByRole("button", { name: "New monitor" }).click();
      const form = formDialog(page, /^(New|Edit) monitor$/);
      await form.getByLabel("Team", { exact: true }).selectOption("team-a");
      await form
        .getByLabel("Evaluation", { exact: true })
        .selectOption("ev_help");
      await form.getByLabel("Name", { exact: true }).fill("Helpfulness");
      await form.getByRole("button", { name: /Backtest/ }).click();
      await page.getByTestId("monitor-backtest-chart").waitFor();
      await page.screenshot({
        path: `${process.env.QUALITY_SHOTS}/monitor-form-${width}.png`,
        fullPage: true,
      });
      await page.goto("/ui/#/analytics?tab=Quality&range=7d");
      await page
        .getByRole("region", { name: "Quality of helpfulness" })
        .waitFor();
      await page.waitForTimeout(300);
      await page.screenshot({
        path: `${process.env.QUALITY_SHOTS}/quality-${width}.png`,
        fullPage: true,
      });
    });
  }
}
