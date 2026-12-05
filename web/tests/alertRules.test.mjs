import assert from "node:assert/strict";
import test from "node:test";
import { endpoints } from "../src/endpointCatalog.ts";
import { alertChannelPayload } from "../src/alertChannels.ts";
import {
  alertChannelsFor,
  alertFilterText,
  alertLogFilters,
  alertRuleDraftOf,
  alertRulePayload,
  alertRuleProblem,
  alertRuleSummary,
  alertRuleTiming,
  alertValueText,
  newAlertRuleDraft,
} from "../src/alertRules.ts";

const base = () => ({
  ...newAlertRuleDraft("team", "payments", ""),
  name: " 5xx burst ",
});

test("a scheduled rule sends its condition and only the timing it chose", () => {
  const d = { ...base(), window: "10m", every: "2m", severity: "critical" };
  assert.deepEqual(alertRulePayload(d), {
    name: "5xx burst",
    scope: "team",
    team_id: "payments",
    disabled: false,
    filters: [{ field: "status", op: "gte", values: ["500"] }],
    severity: "critical",
    mode: "scheduled",
    signal: "requests",
    metric: "count",
    operator: "gte",
    threshold: 10,
    window: "10m",
    every: "2m",
  });
  const cron = alertRulePayload({
    ...d,
    timing: "schedule",
    schedule: "*/15 * * * *",
  });
  assert.equal(cron.schedule, "*/15 * * * *");
  assert.equal(cron.every, undefined);
});

test("a realtime rule never carries scheduled fields", () => {
  const rule = alertRulePayload({
    ...base(),
    mode: "realtime",
    window: "10m",
    every: "2m",
    threshold: "5",
    filters: [
      { field: "model", op: "eq", values: "gpt-a, gpt-b" },
      { field: "provider", op: "neq", values: "  " },
    ],
    group_by: "model",
    channels: ["oncall"],
  });
  assert.deepEqual(rule, {
    name: "5xx burst",
    scope: "team",
    team_id: "payments",
    disabled: false,
    filters: [{ field: "model", op: "eq", values: ["gpt-a", "gpt-b"] }],
    channels: ["oncall"],
    mode: "realtime",
    signal: "requests",
    group_by: "model",
  });
});

test("a built-in rule sends its tuning, and the deprecation list as models", () => {
  const spike = alertRulePayload({
    ...newAlertRuleDraft("global", "", "", {
      id: "spend_spike",
      name: "Daily spend spike",
    }),
    multiplier: "2.5",
    baseline_days: "14",
    group_by: "team",
    metric: "count",
    threshold: "10",
  });
  assert.deepEqual(spike, {
    name: "Daily spend spike",
    scope: "global",
    disabled: false,
    builtin: "spend_spike",
    group_by: "team",
    multiplier: 2.5,
    baseline_days: 14,
  });
  const deprecated = alertRulePayload({
    ...newAlertRuleDraft("organization", "", "acme", {
      id: "deprecated_model_traffic",
      name: "Deprecated",
    }),
    deprecated_models: "gpt-4-0613, 2026-12-01\n\n vendor/old \n",
    timing: "schedule",
    schedule: "0 7 * * *",
  });
  assert.deepEqual(deprecated, {
    name: "Deprecated",
    scope: "organization",
    organization_id: "acme",
    disabled: false,
    builtin: "deprecated_model_traffic",
    schedule: "0 7 * * *",
    deprecated_models: [
      { model: "gpt-4-0613", date: "2026-12-01" },
      { model: "vendor/old" },
    ],
  });
});

test("the form names the first problem and accepts a complete rule", () => {
  assert.equal(alertRuleProblem(base()), "");
  assert.match(alertRuleProblem({ ...base(), name: " " }), /name/);
  assert.match(alertRuleProblem({ ...base(), team_id: "" }), /team/);
  assert.match(alertRuleProblem({ ...base(), window: "five" }), /Window/);
  assert.match(alertRuleProblem({ ...base(), cooldown: "1 hour" }), /Cooldown/);
  assert.match(
    alertRuleProblem({ ...base(), timing: "schedule", schedule: "daily" }),
    /five fields/,
  );
  assert.match(alertRuleProblem({ ...base(), threshold: "" }), /threshold/);
  assert.match(
    alertRuleProblem({ ...base(), metric: "error_rate", threshold: "5" }),
    /ratio/,
  );
  assert.match(
    alertRuleProblem({ ...base(), mode: "realtime", filters: [] }),
    /at least one filter/,
  );
  assert.match(
    alertRuleProblem({
      ...base(),
      filters: [{ field: "model", op: "eq", values: "" }],
    }),
    /needs a value/,
  );
  const builtin = newAlertRuleDraft("global", "", "", {
    id: "latency_spike",
    name: "Latency",
  });
  assert.equal(alertRuleProblem(builtin), "");
  assert.match(
    alertRuleProblem({ ...builtin, multiplier: "lots" }),
    /Multiplier/,
  );
});

const view = {
  id: "ar_1",
  version: 4,
  name: "Slow tools",
  scope: "organization",
  organization_id: "acme",
  disabled: false,
  mode: "scheduled",
  signal: "spans",
  filters: [{ field: "kind", values: ["tool"] }],
  metric: "p95_latency_ms",
  operator: "gt",
  threshold: 2000,
  window: "15m",
  schedule: "*/5 * * * *",
  group_by: "name",
  channels: ["acme"],
  source: "console",
  applied: {
    mode: "scheduled",
    signal: "spans",
    metric: "p95_latency_ms",
    operator: "gt",
    threshold: 2000,
    window: "15m0s",
    schedule: "*/5 * * * *",
    severity: "warning",
    cooldown: "15m0s",
  },
  state: { scanning: false },
  can_manage: true,
  can_mute: true,
};

test("an edited rule round-trips through the form", () => {
  const draft = alertRuleDraftOf(view);
  assert.equal(draft.timing, "schedule");
  assert.equal(draft.version, 4);
  assert.deepEqual(alertRulePayload(draft), {
    name: "Slow tools",
    scope: "organization",
    organization_id: "acme",
    disabled: false,
    filters: [{ field: "kind", op: "eq", values: ["tool"] }],
    channels: ["acme"],
    mode: "scheduled",
    signal: "spans",
    group_by: "name",
    metric: "p95_latency_ms",
    operator: "gt",
    threshold: 2000,
    window: "15m",
    schedule: "*/5 * * * *",
  });
});

test("summaries say what a rule watches and when", () => {
  assert.equal(
    alertRuleSummary(view),
    "p95_latency_ms > 2000 over 15m0s of spans where kind is tool, per name",
  );
  assert.equal(alertRuleTiming(view), "Cron */5 * * * * (UTC)");
  assert.equal(
    alertRuleTiming({
      ...view,
      applied: { ...view.applied, mode: "realtime" },
    }),
    "As traffic arrives",
  );
  assert.equal(alertFilterText([]), "every row");
  assert.equal(
    alertFilterText([
      { field: "status", op: "gte", values: ["500"] },
      { field: "model", op: "neq", values: ["a", "b"] },
    ]),
    "status ≥ 500 and model is not a or b",
  );
  assert.equal(alertValueText("error_rate", 0.125), "12.5%");
  assert.equal(alertValueText("spend_usd", 12.3456), "$12.35");
  assert.equal(alertValueText("p95_latency_ms", 812.4), "812 ms");
  assert.equal(alertValueText("count", 6), "6");
});

test("channels are offered only to the scopes they are open to", () => {
  const scoped = [
    {
      id: "org",
      name: "Org",
      kind: "slack",
      global: false,
      organization: true,
      teams: [],
    },
    {
      id: "pay",
      name: "Pay",
      kind: "slack",
      global: false,
      organization: false,
      teams: ["payments"],
    },
  ];
  const ids = (channels, scope, team, organization) =>
    alertChannelsFor(channels, scope, team, organization).map((c) => c.id);
  assert.deepEqual(ids(scoped, "global", ""), []);
  assert.deepEqual(ids(scoped, "organization", ""), ["org"]);
  assert.deepEqual(ids(scoped, "team", "payments"), ["pay"]);
  assert.deepEqual(ids(scoped, "team", "search"), []);
  // An administrator sees every channel, and offers one to a tenant's rule
  // only when the channel lists that tenant.
  const all = [
    {
      id: "ops",
      name: "Ops",
      kind: "slack",
      global: true,
      organization: false,
      teams: [],
    },
    {
      id: "acme",
      name: "Acme",
      kind: "slack",
      global: true,
      organization: false,
      teams: [],
      rule_organizations: ["acme"],
    },
    {
      id: "pay",
      name: "Pay",
      kind: "slack",
      global: true,
      organization: false,
      teams: [],
      rule_teams: ["payments"],
    },
  ];
  assert.deepEqual(ids(all, "global", ""), ["ops", "acme", "pay"]);
  assert.deepEqual(ids(all, "organization", "", "acme"), ["acme"]);
  assert.deepEqual(ids(all, "organization", "", "globex"), []);
  assert.deepEqual(ids(all, "team", "payments"), ["acme", "pay"]);
  assert.deepEqual(ids(all, "team", "search"), ["acme"]);
});

test("an alert links to the request log rows it matched", () => {
  const alert = {
    id: "alrt_1",
    team_id: "payments",
    scope: "team",
    detail: {
      filters: [
        { field: "status", op: "eq", values: ["502"] },
        { field: "provider", op: "neq", values: ["a"] },
        { field: "model", values: ["gpt-a", "gpt-b"] },
      ],
      group_by: "model",
      group: "gpt-a",
      window_from: "2026-11-24T10:00:00Z",
      window_to: "2026-11-24T10:05:00Z",
    },
  };
  assert.deepEqual(alertLogFilters(alert), {
    team: "payments",
    status_code: "502",
    model: "gpt-a",
    range: "custom",
    from: "2026-11-24T10:00:00Z",
    to: "2026-11-24T10:05:01.000Z",
  });
});

test("a channel sends its rule owners only with the alert_rule event", () => {
  const draft = {
    id: "oncall",
    name: "On-call",
    kind: "slack",
    events: ["alert_rule"],
    disabled: false,
    url: "",
    signing_secret: "",
    clear_signing_secret: false,
    rule_organizations: " acme , ",
    rule_teams: "payments, search",
  };
  assert.deepEqual(alertChannelPayload(draft, 2).channel, {
    id: "oncall",
    name: "On-call",
    kind: "slack",
    events: ["alert_rule"],
    disabled: false,
    rule_organizations: ["acme"],
    rule_teams: ["payments", "search"],
  });
  const other = alertChannelPayload(
    { ...draft, events: ["quota_budget_threshold"] },
    2,
  ).channel;
  assert.equal(other.rule_teams, undefined);
  assert.equal(other.rule_organizations, undefined);
});

test("the endpoint catalog lists the alert rule routes behind their flag", () => {
  const routes = endpoints.filter((e) => e.feature === "alert_rules");
  assert.deepEqual(routes.map((e) => `${e.method} ${e.path}`).sort(), [
    "DELETE /api/v1/admin/alert-rules/{id}",
    "GET /api/v1/admin/alert-rules",
    "GET /api/v1/admin/alerts",
    "GET /api/v1/admin/alerts/{id}",
    "POST /api/v1/admin/alert-rules",
    "POST /api/v1/admin/alert-rules/preview",
    "POST /api/v1/admin/alert-rules/{id}/mute",
    "POST /api/v1/admin/alerts/{id}/{action}",
    "PUT /api/v1/admin/alert-rules/{id}",
  ]);
});
