import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// The Alerts screen (alert_rules): the alert list with its filters,
// actions and links, the rules with their editor, backtest and built-in
// rules, the read-only and denied states, at 1440 and 390 px with no page
// or card overflow.

const team = fixtures.teams[0].id;

const alerts = () => [
  {
    id: "alrt_critical",
    rule_id: "ar_5xx",
    rule_name: "5xx burst on checkout",
    source: "rule",
    scope: "team",
    team_id: team,
    group: "chat-default",
    severity: "critical",
    state: "open",
    title:
      "5xx burst on checkout (model chat-default): count 42 gte 10 over 5m0s",
    detail: {
      kind: "scheduled",
      signal: "requests",
      metric: "count",
      operator: "gte",
      threshold: 10,
      value: 42,
      rows: 42,
      window_from: "2026-11-24T10:00:00Z",
      window_to: "2026-11-24T10:05:00Z",
      filters: [{ field: "status", op: "gte", values: ["500"] }],
      group_by: "model",
      group: "chat-default",
      read_store: "database",
      samples: [
        {
          at: "2026-11-24T10:04:58Z",
          request_id: "req_sample_one",
          trace_id: "0123456789abcdef0123456789abcdef",
          team,
          name: "chat",
          model: "chat-default",
          provider: "provider-with-a-rather-long-identifier",
          status: 502,
          error_code: "upstream_error",
          duration_ms: 1840,
        },
      ],
    },
    occurrences: 7,
    first_seen_at: "2026-11-24T09:40:00Z",
    last_seen_at: "2026-11-24T10:05:00Z",
    notified_at: "2026-11-24T09:40:01Z",
    notifications: 1,
  },
  {
    id: "alrt_spike",
    rule_id: "ar_spend",
    rule_name: "Daily spend spike",
    source: "rule",
    scope: "global",
    severity: "warning",
    state: "acknowledged",
    acknowledged_by: "usr_ops",
    acknowledged_at: "2026-11-24T08:00:00Z",
    muted_until: "2030-01-01T00:00:00Z",
    muted_by: "usr_ops",
    title:
      "Daily spend spike: spend_usd 310.5 in the last 24 hours against a daily baseline of 92.25",
    detail: {
      kind: "spike",
      builtin: "spend_spike",
      signal: "requests",
      metric: "spend_usd",
      value: 310.5,
      baseline: 92.25,
      multiplier: 3,
      minimum_increase: 50,
      baseline_days: 7,
      window_from: "2026-11-23T10:00:00Z",
      window_to: "2026-11-24T10:00:00Z",
      series: [80, 95, 90, 101, 88, 97, 94.75, 310.5].map((value, i) => ({
        from: `2026-11-${16 + i}T10:00:00Z`,
        value,
        rows: 400,
      })),
    },
    occurrences: 3,
    first_seen_at: "2026-11-24T06:05:00Z",
    last_seen_at: "2026-11-24T08:05:00Z",
    notifications: 1,
  },
  {
    id: "alrt_monitor",
    rule_id: "evaluation_monitor:mon_1",
    rule_name: "Helpfulness pass rate",
    source: "evaluation_monitor",
    scope: "team",
    team_id: team,
    severity: "info",
    state: "resolved",
    resolved_by: "system",
    resolved_at: "2026-11-23T12:00:00Z",
    title: "Pass rate 0.62 below 0.80 over 1h",
    detail: { metric: "pass_rate", value: 0.62 },
    occurrences: 1,
    first_seen_at: "2026-11-23T11:00:00Z",
    last_seen_at: "2026-11-23T11:00:00Z",
    notifications: 0,
  },
];

const catalog = {
  signals: {
    requests: {
      fields: [
        { name: "team", numeric: false, group: true },
        { name: "model", numeric: false, group: true },
        { name: "provider", numeric: false, group: true },
        { name: "status", numeric: true, group: true },
        { name: "error_code", numeric: false, group: true },
        { name: "duration_ms", numeric: true, group: false },
      ],
      metrics: ["count", "error_rate", "p95_latency_ms", "spend_usd"],
    },
    spans: {
      fields: [
        { name: "kind", numeric: false, group: true },
        { name: "name", numeric: false, group: true },
        { name: "duration_ms", numeric: true, group: false },
      ],
      metrics: ["count", "p95_latency_ms"],
    },
  },
  builtin: [
    {
      id: "spend_spike",
      name: "Daily spend spike",
      description:
        "Spend of the last 24 hours against the daily average of the baseline days.",
      metric: "spend_usd",
      multiplier: 3,
      minimum_increase: 50,
      baseline_days: 7,
      schedule: "5 * * * *",
      cooldown: "24h",
      severity: "warning",
    },
    {
      id: "deprecated_model_traffic",
      name: "Traffic to deprecated models",
      description:
        "Models declared or published as deprecated that still received requests in the last 30 days, with their daily traffic.",
      schedule: "0 6 * * *",
      cooldown: "24h",
      severity: "warning",
    },
  ],
  operators: ["gt", "gte", "lt", "lte"],
  filter_ops: ["eq", "neq", "gt", "gte", "lt", "lte"],
  severities: ["info", "warning", "critical"],
  limits: { filters: 10, filter_values: 20, channels: 8, rules: 500 },
};

const rules = () => [
  {
    id: "ar_5xx",
    version: 3,
    name: "5xx burst on checkout",
    scope: "team",
    team_id: team,
    disabled: false,
    mode: "scheduled",
    signal: "requests",
    filters: [{ field: "status", op: "gte", values: ["500"] }],
    metric: "count",
    operator: "gte",
    threshold: 10,
    window: "5m",
    every: "1m",
    group_by: "model",
    severity: "critical",
    channels: ["oncall"],
    source: "console",
    applied: {
      mode: "scheduled",
      signal: "requests",
      metric: "count",
      operator: "gte",
      threshold: 10,
      window: "5m0s",
      every: "1m0s",
      severity: "critical",
      cooldown: "15m0s",
    },
    state: {
      scanning: false,
      outcome: "firing",
      evaluated_at: "2026-11-24T10:05:00Z",
      next_due_at: "2026-11-24T10:06:00Z",
      read_store: "database",
      value: 42,
    },
    can_manage: true,
    can_mute: true,
  },
  {
    id: "yaml-guardrail",
    name: "Guardrail blocked a request",
    scope: "global",
    disabled: false,
    mode: "realtime",
    signal: "requests",
    filters: [{ field: "error_code", values: ["guardrail_blocked"] }],
    source: "yaml",
    applied: {
      mode: "realtime",
      signal: "requests",
      threshold: 0,
      severity: "warning",
      cooldown: "15m0s",
    },
    state: { scanning: false },
    can_manage: false,
    can_mute: true,
  },
];

async function mock(
  page,
  { width = 1440, role = "admin", manage = true, denyWrites = false } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const calls = [];
  const config = structuredClone(fixtures.config);
  config.admin_role = role;
  config.features.alert_rules = true;
  config.features.alert_channels = true;
  config.permissions = [...config.permissions, "alert_rules:read"];
  if (manage) config.permissions.push("alert_rules:manage");
  if (role === "admin") config.permissions.push("alert_rules:global");
  const state = { alerts: alerts(), rules: rules() };
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    calls.push({
      method: req.method(),
      path,
      query: url.search,
      csrf: req.headers()["x-csrf-token"],
      body: req.postDataJSON(),
    });
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "c" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/alerts" && req.method() === "GET") {
      const states = (url.searchParams.get("state") || "")
        .split(",")
        .filter(Boolean);
      const severity = url.searchParams.get("severity");
      const q = (url.searchParams.get("q") || "").toLowerCase();
      const data = state.alerts.filter(
        (a) =>
          (!states.length || states.includes(a.state)) &&
          (!severity || a.severity === severity) &&
          (!q || a.title.toLowerCase().includes(q)),
      );
      return route.fulfill({
        json: {
          data,
          can_manage: data.map((a) => manage && a.scope !== "nothing"),
          counts: {
            open: state.alerts.filter((a) => a.state === "open").length,
            acknowledged: state.alerts.filter((a) => a.state === "acknowledged")
              .length,
            resolved: state.alerts.filter((a) => a.state === "resolved").length,
          },
        },
      });
    }
    if (path === "/alert-rules" && req.method() === "GET")
      return route.fulfill({
        json: {
          alert_rules: { tick: "30s", items: state.rules },
          catalog,
          write: manage
            ? {
                scopes:
                  role === "admin"
                    ? ["global", "organization", "team"]
                    : ["team"],
                teams: role === "admin" ? [] : [team],
                organization: "",
                all: role === "admin",
              }
            : { scopes: [], teams: [], organization: "", all: false },
          delivery: true,
          span_store: false,
          channels: [
            {
              id: "oncall",
              name: "On-call",
              kind: "pagerduty",
              global: role === "admin",
              organization: false,
              teams: [team],
              ...(role === "admin" ? { rule_teams: [team] } : {}),
            },
          ],
        },
      });
    if (req.method() !== "GET" && denyWrites)
      return route.fulfill({
        status: 403,
        json: { error: { code: "role_forbidden", message: "Not allowed" } },
      });
    const action = /^\/alerts\/([^/]+)\/(\w+)$/.exec(path);
    if (action && req.method() === "POST") {
      const alert = state.alerts.find((a) => a.id === action[1]);
      if (action[2] === "acknowledge") alert.state = "acknowledged";
      if (action[2] === "resolve") alert.state = "resolved";
      if (action[2] === "mute") alert.muted_until = "2030-01-01T00:00:00Z";
      if (action[2] === "unmute") delete alert.muted_until;
      return route.fulfill({ json: { alert, can_manage: true } });
    }
    if (path === "/alert-rules/preview")
      return route.fulfill({
        json: {
          mode: "scheduled",
          from: "2026-11-23T10:05:00Z",
          to: "2026-11-24T10:05:00Z",
          read_store: "database",
          bucket_seconds: 300,
          matches: 97,
          fired: 2,
          windows: [
            {
              from: "2026-11-24T09:55:00Z",
              value: 42,
              rows: 42,
              fired: true,
            },
            {
              from: "2026-11-24T04:10:00Z",
              value: 31,
              rows: 31,
              fired: true,
            },
            { from: "2026-11-24T03:00:00Z", value: 4, rows: 4, fired: false },
          ],
          samples: state.alerts[0].detail.samples,
          truncated: false,
        },
      });
    if (path === "/alert-rules" && req.method() === "POST") {
      state.rules.push({
        ...req.postDataJSON(),
        id: "ar_new",
        version: 1,
        source: "console",
        applied: {
          mode: "scheduled",
          signal: "requests",
          metric: "count",
          operator: "gte",
          threshold: 25,
          window: "10m0s",
          every: "1m0s",
          severity: "warning",
          cooldown: "15m0s",
        },
        state: { scanning: false },
        can_manage: true,
        can_mute: true,
      });
      return route.fulfill({ status: 201, json: state.rules.at(-1) });
    }
    if (req.method() === "DELETE") {
      state.rules = state.rules.filter((r) => !path.endsWith("/" + r.id));
      return route.fulfill({ status: 204, body: "" });
    }
    if (req.method() !== "GET") return route.fulfill({ json: { state: {} } });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  await page.goto("/ui/");
  await expect(page.locator(".content h1")).toBeVisible();
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Alerts", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName("Alerts");
  if (await toggle.isVisible())
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  return calls;
}

// fits fails when the page scrolls sideways or a matching element leaves
// its parent or overflows its own box.
async function fits(page, selector, what) {
  const g = await page.evaluate((sel) => {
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
  expect(g.page, "page scrolls sideways").toBeLessThanOrEqual(0);
  expect(g.items.length, `${what} present`).toBeGreaterThan(0);
  for (const item of g.items) {
    expect(item.right, `${what} leaves its box`).toBeLessThanOrEqual(0.5);
    expect(item.inner, `${what} overflows`).toBeLessThanOrEqual(1);
  }
}

async function openManage(page, row) {
  const label = `Manage ${await row.getAttribute("aria-label")}`;
  await row.getByRole("button", { name: label, exact: true }).click();
  return page.getByRole("group", { name: label, exact: true });
}

for (const width of [1440, 390]) {
  test(`alerts list, details and actions at ${width}px`, async ({ page }) => {
    const calls = await mock(page, { width });
    const cards = page.getByTestId("alert-card");
    // Active is the default: open and acknowledged, never resolved.
    await expect(cards).toHaveCount(2);
    expect(calls.find((c) => c.path === "/alerts").query).toContain(
      "state=open%2Cacknowledged",
    );
    const critical = cards.filter({ hasText: "5xx burst on checkout" });
    await expect(critical.locator(".alerts-severity")).toHaveText("critical");
    await expect(critical.locator(".alerts-state")).toHaveText("open");
    await expect(critical).toContainText("seen 7 times");
    await expect(critical).toContainText(`Team ${team}`);
    const spike = cards.filter({ hasText: "Daily spend spike" });
    await expect(spike).toContainText("Global");
    await expect(spike).toContainText("muted until");
    await expect(spike).toContainText("acknowledged by usr_ops");
    await fits(page, ".alerts-card", "alert card");
    await fits(page, ".alerts-row", "alert row");

    // Details: the value, the window and the matched sample.
    await (
      await openManage(page, critical)
    )
      .getByRole("button", { name: "Details" })
      .click();
    const detail = critical.getByTestId("alert-detail");
    await expect(detail).toContainText("gte 10");
    await expect(detail).toContainText("requests where status ≥ 500");
    await expect(detail).toContainText("upstream_error");
    await expect(detail.getByText("alrt_critical")).toBeVisible();
    await fits(page, ".alerts-samples > div", "sample row");
    await fits(page, ".alerts-detail", "alert detail");
    // A spike alert shows its daily series.
    await (
      await openManage(page, spike)
    )
      .getByRole("button", { name: "Details" })
      .click();
    await expect(spike.locator(".alerts-series span")).toHaveCount(8);
    await expect(spike.getByTestId("alert-detail")).toContainText(
      "Daily baseline",
    );
    await fits(page, ".alerts-series", "daily series");
    await page.screenshot({
      path: `test-results/alerts/alerts-${width}.png`,
      fullPage: true,
    });

    // Acknowledge, then resolve: exact calls, CSRF, and the list follows.
    await (
      await openManage(page, critical)
    )
      .getByRole("button", { name: "Acknowledge" })
      .click();
    await expect(page.getByRole("status")).toHaveText("Alert acknowledged");
    const ack = calls.find(
      (c) => c.path === "/alerts/alrt_critical/acknowledge",
    );
    expect(ack).toMatchObject({ method: "POST", csrf: "c", body: {} });
    await expect(critical.locator(".alerts-state")).toHaveText("acknowledged");
    const acknowledged = await openManage(page, critical);
    await expect(
      acknowledged.getByRole("button", { name: "Acknowledge" }),
    ).toHaveCount(0);
    // Mute with a chosen duration.
    await acknowledged.getByRole("button", { name: "Mute…" }).click();
    await critical.getByLabel(/Mute duration/).selectOption("8h");
    await critical.getByRole("button", { name: "Mute", exact: true }).click();
    await expect(page.getByRole("status")).toHaveText("Alert muted");
    expect(
      calls.find((c) => c.path === "/alerts/alrt_critical/mute").body,
    ).toEqual({ duration: "8h" });
    const muted = await openManage(page, critical);
    await expect(muted.getByRole("button", { name: "Unmute" })).toBeVisible();
    await muted.getByRole("button", { name: "Resolve" }).click();
    await expect(page.getByRole("status")).toHaveText("Alert resolved");
    await expect(cards).toHaveCount(1);

    // Filters: resolved, a severity, a search.
    await page.getByLabel("State", { exact: true }).selectOption("resolved");
    await expect(cards).toHaveCount(2);
    await expect(
      cards.filter({ hasText: "Pass rate 0.62" }).locator(".alerts-meta"),
    ).toContainText("evaluation monitor");
    await page.getByLabel("Severity").selectOption("info");
    await expect(cards).toHaveCount(1);
    await page
      .getByRole("searchbox", { name: "Search alerts" })
      .fill("nothing like this");
    await page.getByRole("button", { name: "Apply" }).click();
    await expect(page.getByText("No alerts match these filters")).toBeVisible();
    expect(calls.filter((c) => c.path === "/alerts").at(-1).query).toContain(
      "q=nothing+like+this",
    );
    await fits(page, ".alerts-filters", "filters");
  });

  test(`rules, editor, backtest and built-in rules at ${width}px`, async ({
    page,
  }) => {
    const calls = await mock(page, { width });
    await page.getByRole("tab", { name: /Rules/ }).click();
    const rows = page.getByTestId("alert-rule");
    await expect(rows).toHaveCount(2);
    const stored = rows.filter({ hasText: "5xx burst on checkout" });
    await expect(stored).toContainText(
      "count ≥ 10 over 5m0s of requests where status ≥ 500, per model",
    );
    await expect(stored).toContainText("Every 1m0s");
    await expect(stored.locator(".alerts-outcome")).toHaveText("firing");
    // A YAML rule is read-only but can be muted.
    const yaml = rows.filter({ hasText: "Guardrail blocked a request" });
    await expect(yaml).toContainText("YAML");
    await expect(yaml).toContainText("As traffic arrives");
    const yamlActions = await openManage(page, yaml);
    await expect(yamlActions.getByRole("button", { name: "Edit" })).toHaveCount(
      0,
    );
    await expect(
      yamlActions.getByRole("button", { name: "Delete" }),
    ).toHaveCount(0);
    await expect(
      yamlActions.getByRole("button", { name: /Mute/ }),
    ).toBeVisible();
    await yamlActions.getByRole("button", { name: /Mute/ }).press("Escape");
    await fits(page, ".alerts-card", "rule card");
    // Built-in rules: on when a rule names them, off otherwise.
    const builtin = page.getByLabel("Built-in rules");
    await builtin.locator("summary").click();
    await expect(builtin.locator(".alerts-builtin-row")).toHaveCount(2);
    await expect(builtin.locator(".alerts-builtin-state")).toHaveText([
      "off",
      "off",
    ]);
    await fits(page, ".alerts-builtin-row", "built-in row");

    await page.getByRole("button", { name: "New rule" }).click();
    const form = page.getByRole("dialog", {
      name: /^(New alert rule|Edit |Turn on: )/,
    });
    await expect(
      form.getByRole("button", { name: "Create rule" }),
    ).toBeDisabled();
    await expect(form.getByRole("alert")).toHaveText("Give the rule a name.");
    await form.getByLabel("Name", { exact: true }).fill("Checkout errors");
    await form.getByLabel("Scope").selectOption("team");
    await form.getByLabel("Team", { exact: true }).fill(team);
    await form.getByLabel("Threshold").fill("25");
    await form.getByLabel("Window", { exact: true }).fill("ten minutes");
    await expect(form.getByRole("alert")).toContainText("Window is a duration");
    await form.getByLabel("Window", { exact: true }).fill("10m");
    await form.getByLabel("One alert per").selectOption("model");
    await form.getByRole("button", { name: "Add filter" }).click();
    await form.getByLabel("Filter 2 field").selectOption("provider");
    await form.getByLabel("Filter 2 comparison").selectOption("neq");
    await form.getByLabel("Filter 2 values").fill("sandbox, staging");
    await form
      .locator("summary")
      .getByText("Description, severity and notifications")
      .click();
    await form.getByLabel(/On-call/).check();
    await fits(page, ".alerts-filter-row", "filter row");
    await fits(page, ".alerts-editor", "rule editor");

    // The backtest sends the unsaved rule and shows what it would match.
    await form.getByRole("button", { name: "Backtest 24 h" }).click();
    const preview = form.getByTestId("alert-preview");
    await expect(preview).toContainText(
      "Would have fired in 2 of 3 evaluated windows (97 matching rows)",
    );
    await expect(preview.locator("li")).toHaveCount(2);
    await expect(preview).toContainText("upstream_error");
    const expected = {
      name: "Checkout errors",
      scope: "team",
      team_id: team,
      disabled: false,
      filters: [
        { field: "status", op: "gte", values: ["500"] },
        { field: "provider", op: "neq", values: ["sandbox", "staging"] },
      ],
      channels: ["oncall"],
      mode: "scheduled",
      signal: "requests",
      group_by: "model",
      metric: "count",
      operator: "gte",
      threshold: 25,
      window: "10m",
    };
    expect(calls.find((c) => c.path === "/alert-rules/preview")).toMatchObject({
      method: "POST",
      csrf: "c",
      body: expected,
    });
    await fits(page, ".alerts-preview", "backtest");
    await page.screenshot({
      path: `test-results/alerts/alert-rule-editor-${width}.png`,
      fullPage: true,
    });
    expect(calls.filter((c) => c.method === "POST").length).toBe(1);

    await form.getByRole("button", { name: "Create rule" }).click();
    await expect(page.getByRole("status").first()).toHaveText("Rule created");
    expect(
      calls.find((c) => c.path === "/alert-rules" && c.method === "POST").body,
    ).toEqual(expected);
    await expect(
      page.getByRole("dialog", { name: /^(New alert rule|Edit |Turn on: )/ }),
    ).toHaveCount(0);
    await expect(rows).toHaveCount(3);

    // Turning a built-in rule on opens the editor with its defaults.
    await builtin
      .locator(".alerts-builtin-row")
      .filter({ hasText: "Daily spend spike" })
      .getByRole("button", { name: "Turn on" })
      .click();
    await expect(form).toContainText("Turn on: Daily spend spike");
    await expect(form.getByLabel("Multiplier")).toHaveAttribute(
      "placeholder",
      "Default 3",
    );
    await expect(form.getByLabel("Scope")).toHaveValue("global");
    await expect(form.getByLabel("Metric")).toHaveCount(0);
    await form.getByLabel("Multiplier").fill("2.5");
    await form.getByRole("button", { name: "Create rule" }).click();
    await expect(page.getByRole("status").first()).toHaveText("Rule created");
    expect(
      calls
        .filter((c) => c.path === "/alert-rules" && c.method === "POST")
        .at(-1).body,
    ).toEqual({
      name: "Daily spend spike",
      scope: "global",
      disabled: false,
      builtin: "spend_spike",
      multiplier: 2.5,
    });

    // Mute and delete a stored rule.
    await (
      await openManage(page, stored)
    )
      .getByRole("button", { name: "Mute 1 day" })
      .click();
    await expect
      .poll(() => calls.some((c) => c.path === "/alert-rules/ar_5xx/mute"))
      .toBe(true);
    expect(
      calls.find((c) => c.path === "/alert-rules/ar_5xx/mute").body,
    ).toEqual({ duration: "24h" });
    page.once("dialog", (dialog) => dialog.accept());
    await (
      await openManage(page, stored)
    )
      .getByRole("button", { name: "Delete" })
      .click();
    await expect(page.getByRole("status").first()).toContainText(
      "Rule deleted",
    );
    const del = calls.find((c) => c.method === "DELETE");
    expect(del).toMatchObject({
      path: "/alert-rules/ar_5xx",
      query: "?version=3",
    });
  });
}

test("a reader sees alerts and rules without any write control", async ({
  page,
}) => {
  await mock(page, { role: "team_viewer", manage: false });
  const cards = page.getByTestId("alert-card");
  await expect(cards).toHaveCount(2);
  const menu = await openManage(page, cards.first());
  for (const name of ["Acknowledge", "Resolve", "Mute…", "Unmute"])
    await expect(menu.getByRole("button", { name, exact: true })).toHaveCount(
      0,
    );
  await expect(menu.getByRole("button", { name: "Details" })).toBeVisible();
  await page.getByRole("tab", { name: /Rules/ }).click();
  await expect(page.getByTestId("alert-rule")).toHaveCount(2);
  await expect(page.getByRole("button", { name: "New rule" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Turn on" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Edit" })).toHaveCount(0);
  await expect(page.getByRole("button", { name: /Mute/ })).toHaveCount(0);
});

test("a team administrator writes only inside its team and its channels", async ({
  page,
}) => {
  await mock(page, { role: "team_admin" });
  await page.getByRole("tab", { name: /Rules/ }).click();
  await page.getByRole("button", { name: "New rule" }).click();
  const form = page.getByRole("dialog", {
    name: /^(New alert rule|Edit |Turn on: )/,
  });
  // The only scope is the team, chosen from the session's own teams.
  await expect(form.getByLabel("Scope").locator("option")).toHaveText(["Team"]);
  await expect(form.getByLabel("Team", { exact: true })).toHaveValue(team);
  await form
    .locator("summary")
    .getByText("Description, severity and notifications")
    .click();
  await expect(form.getByLabel(/On-call/)).toBeVisible();
});

test("a refused write removes the write controls and keeps the alerts", async ({
  page,
}) => {
  await mock(page, { denyWrites: true });
  const cards = page.getByTestId("alert-card");
  const row = cards.filter({ hasText: "5xx burst on checkout" });
  await (
    await openManage(page, row)
  )
    .getByRole("button", { name: "Acknowledge" })
    .click();
  await expect(page.getByRole("status")).toHaveText("Not allowed");
  await expect(cards).toHaveCount(2);
  await expect(
    page.getByRole("button", { name: "Acknowledge", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Resolve", exact: true }),
  ).toHaveCount(0);
});

test("the Alerts page is absent with the flag off", async ({ page }) => {
  const config = structuredClone(fixtures.config);
  config.permissions = [...config.permissions, "alert_rules:read"];
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "c" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  await page.goto("/ui/");
  await expect(page.locator(".content h1")).toBeVisible();
  await expect(
    page
      .locator(".sidebar nav")
      .getByRole("button", { name: "Alerts", exact: true }),
  ).toHaveCount(0);
});
