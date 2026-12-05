import assert from "node:assert/strict";
import test from "node:test";
import {
  customerSpendRows,
  perRequestTiles,
  traceHref,
} from "../src/costInsights.ts";
import {
  alertChannelPayload,
  alertHeaderDrafts,
  alertHeaderProblem,
  secretHeader,
} from "../src/alertChannels.ts";
import {
  spanMonitorCounts,
  monitorPayload,
  newMonitorDraft,
  monitorSentence,
} from "../src/monitors.ts";

// The follow-up's console helpers: the cost of one request, the
// customer spend, webhook headers and what a span_query monitor counts.

test("cost per request: tiles keep exact decimals and unknown stays unknown; the trace link", () => {
  const tiles = perRequestTiles({
    priced: 2,
    unpriced: 1,
    p50_usd: "0.0001",
    p95_usd: "0.0020",
    p99_usd: "0.0020",
    max_usd: "0.0020",
    avg_usd: null,
  });
  assert.deepEqual(
    tiles.map((t) => t.label),
    ["Median", "p95", "p99", "Largest", "Mean"],
  );
  assert.equal(tiles[1].value, "0.0020");
  assert.equal(tiles[4].value, null);
  const row = {
    request_id: "req 1",
    trace_id: "0af7651916cd43dd8448eb211c80319c",
  };
  assert.equal(
    traceHref(row, true),
    "#/traces/0af7651916cd43dd8448eb211c80319c",
  );
  assert.equal(traceHref(row, false), "#/logs/request/req%201");
  assert.equal(
    traceHref({ ...row, trace_id: "" }, true),
    "#/logs/request/req%201",
  );
});

test("customer spend rows drop requests without a customer", () => {
  const rows = customerSpendRows({
    columns: [
      "customer_org",
      "cost_usd",
      "requests",
      "priced_requests",
      "unpriced_requests",
      "p95_cost_usd",
    ],
    rows: [
      ["northwind", "0.5", 3, 3, 0, "0.2"],
      ["", "1", 9, 9, 0, "0.1"],
      ["contoso", null, 1, 0, 1, null],
    ],
  });
  assert.deepEqual(rows, [
    { customer: "northwind", requests: 3, cost: "0.5", p95: "0.2" },
    { customer: "contoso", requests: 1, cost: null, p95: null },
  ]);
});

test("webhook headers: credentials only by variable, the gateway's own refused, payload and edit", () => {
  assert.equal(
    alertHeaderProblem([{ name: "X-Tenant", source: "value", value: "acme" }]),
    "",
  );
  assert.equal(
    alertHeaderProblem([
      { name: "Authorization", source: "env", value: "HOOK_TOKEN" },
    ]),
    "",
  );
  assert.match(
    alertHeaderProblem([
      { name: "Authorization", source: "value", value: "Bearer x" },
    ]),
    /credential/,
  );
  assert.match(
    alertHeaderProblem([{ name: "User-Agent", source: "value", value: "x" }]),
    /cannot be replaced/,
  );
  assert.match(
    alertHeaderProblem([
      { name: "X-Gateway-Event", source: "value", value: "x" },
    ]),
    /cannot be replaced/,
  );
  assert.match(
    alertHeaderProblem([{ name: "X A", source: "value", value: "x" }]),
    /header name/,
  );
  assert.match(
    alertHeaderProblem([
      { name: "X-A", source: "value", value: "x" },
      { name: "x-a", source: "value", value: "y" },
    ]),
    /repeated/,
  );
  assert.match(
    alertHeaderProblem([{ name: "X-A", source: "value", value: "a\nb" }]),
    /line breaks/,
  );
  assert.match(
    alertHeaderProblem([{ name: "X-A", source: "env", value: "1BAD" }]),
    /variable/,
  );
  assert.match(
    alertHeaderProblem(
      Array.from({ length: 11 }, (_, i) => ({
        name: `X-${i}`,
        source: "value",
        value: "1",
      })),
    ),
    /At most 10/,
  );
  assert.ok(
    secretHeader("X-Api-Key") &&
      secretHeader("proxy-authorization") &&
      !secretHeader("X-Tenant"),
  );
  const draft = {
    id: "hook",
    name: "Hook",
    kind: "webhook",
    events: ["key_created"],
    disabled: false,
    url: "",
    signing_secret: "",
    clear_signing_secret: false,
    headers: alertHeaderDrafts([
      { name: "X-Tenant", value: "acme" },
      { name: "Authorization", value_env: "HOOK_TOKEN" },
    ]),
  };
  assert.deepEqual(alertChannelPayload(draft, 3).channel.headers, [
    { name: "X-Tenant", value: "acme" },
    { name: "Authorization", value_env: "HOOK_TOKEN" },
  ]);
  // Headers belong to webhooks only.
  assert.ok(
    !Object.hasOwn(
      alertChannelPayload({ ...draft, kind: "slack" }, 3).channel,
      "headers",
    ),
  );
  assert.throws(
    () =>
      alertChannelPayload(
        {
          ...draft,
          headers: [{ name: "Authorization", source: "value", value: "x" }],
        },
        3,
      ),
    /credential/,
  );
});

test("a span_query monitor counts traces when its query names a trace aggregate", () => {
  assert.equal(
    spanMonitorCounts({ counts: "", query: "trace.tokens>500" }),
    "traces",
  );
  assert.equal(
    spanMonitorCounts({
      counts: "",
      query: "model:a (trace.errors>=1 OR status:error)",
    }),
    "traces",
  );
  assert.equal(
    spanMonitorCounts({ counts: "", query: "tokens.total>500" }),
    "spans",
  );
  assert.equal(
    spanMonitorCounts({ counts: "spans", query: "trace.tokens>5" }),
    "spans",
  );
  const d = {
    ...newMonitorDraft("span_query"),
    name: "Big",
    team_id: "t1",
    query: "trace.tokens>500",
  };
  assert.ok(!Object.hasOwn(monitorPayload(d), "counts"));
  assert.equal(monitorPayload({ ...d, counts: "traces" }).counts, "traces");
  assert.ok(
    !Object.hasOwn(
      monitorPayload({
        ...newMonitorDraft("evaluation_count", { evaluation: "x" }),
        counts: "traces",
        name: "n",
        team_id: "t",
      }),
      "counts",
    ),
  );
  const m = {
    type: "span_query",
    query: "trace.tokens>500",
    threshold: 3,
    applied: {
      comparison: "gt",
      threshold: 3,
      window: "1h",
      every: "5m",
      min_count: 0,
      no_data: "keep",
      severity: "warning",
      counts: "traces",
      window_seconds: 3600,
      every_seconds: 300,
    },
  };
  assert.match(
    monitorSentence(m),
    /count of traces matching trace\.tokens>500/,
  );
});
