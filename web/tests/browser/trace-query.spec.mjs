import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// The query language in the console. The query bar with its
// completion, validation and chips on the trace explorer and the request
// log; a facet of any field; saved views with what each session may do;
// and the first subset when trace_query is off. Geometry is checked at
// 1440 and 390 px with an overflow probe per container.

const start = Date.parse("2026-11-25T12:00:00Z");
const at = (ms) => new Date(start + ms).toISOString();
const traceRow = (i, extra = {}) => ({
  team_id: "team-a",
  trace_id: (i + 16).toString(16).padStart(2, "0").repeat(16),
  first_at: at(-60000 * (i + 1)),
  last_at: at(-60000 * (i + 1) + 900),
  root_span_id: "a00000000000000" + (i % 10),
  root_request_id: "req-" + i,
  root_name: "POST /v1/chat/completions",
  spans: 4,
  requests: 1,
  llm_calls: 1,
  tool_calls: 0,
  errors: i % 5 === 0 ? 1 : 0,
  fell_back: i % 7 === 0,
  cache_hits: 0,
  guardrail_flags: 0,
  dropped_spans: 0,
  cost_state: "known",
  cost_usd: "0.000012",
  input_tokens: 120,
  output_tokens: 40,
  models: ["chat-default"],
  origin: "app",
  duration_us: 300000 + i * 1000,
  ...extra,
});
const traceRows = Array.from({ length: 12 }, (_, i) => traceRow(i));
const defaultFacets = [
  "status",
  "origin",
  "model",
  "team",
  "fell_back",
  "cache",
  "guardrail.flagged",
  "trace.errors",
];
const field = (name, type, scopes, extra = {}) => ({
  name,
  type,
  scopes,
  help: `Help of ${name}`,
  ...extra,
});
const all = ["traces", "spans", "logs"];
const catalogue = (scope, { text = true } = {}) => ({
  scope,
  language: "full",
  scopes: ["traces", "spans", "logs", "rules"],
  fields: [
    field("status", "enum", all, { values: ["ok", "error", "unset"] }),
    field("model", "text", all),
    field("origin", "text", all),
    field("fell_back", "bool", ["traces", "spans"]),
    field("duration", "duration", all),
    field("valuation", "enum", ["traces", "spans"], {
      values: ["known", "partial", "unknown", "none"],
    }),
    field("http_status", "number", ["spans", "logs"]),
    field("provider", "text", ["spans", "logs"]),
    field("key", "text", ["spans", "logs"]),
    field("tag", "tag", ["spans", "logs"], { pattern: "tag.<name>" }),
  ].filter((f) => f.scopes.includes(scope)),
  span_fields:
    scope === "spans"
      ? []
      : [
          field("canary.side", "text", ["spans"]),
          field("customer.org", "text", ["spans"]),
          field("span.kind", "enum", ["spans"], {
            values: ["request", "tool"],
          }),
        ],
  evaluation_fields: [
    { name: "evaluation.<name>.assessment", help: "pass, fail or none" },
  ],
  syntax: [
    "field:value",
    "a b (AND), a OR b, NOT a, (a OR b) c",
    "field:(a OR b)",
    "field:[low TO high]",
  ],
  examples: [
    "status:error",
    "(status:error OR fell_back:true) -origin:evaluation",
    "canary.side:canary evaluation.any.assessment:fail",
  ],
  text_search: { available: text, max_records: 500, max_record_bytes: 65536 },
  limits: { query_bytes: 4096, terms: 64 },
});
const basicFields = {
  language: "basic",
  fields: catalogue("traces").fields,
  evaluation_fields: [],
  syntax: ["field:value", "-field:value (not)"],
  examples: ["status:error", "fell_back:true -cache:hit"],
};
const view = (id, name, visibility, query, extra = {}) => ({
  id: "sv_" + String(id).padStart(24, "0"),
  surface: "traces",
  name,
  description: "",
  owner: "usr_me",
  own: visibility === "private",
  visibility,
  ...(visibility === "team" ? { team: "team-a" } : {}),
  ...(visibility === "organization" ? { organization: "org_acme" } : {}),
  definition: {
    schema: 1,
    scope: "traces",
    query,
    range: "24h",
    lens: "overview",
  },
  version: 1,
  created_at: at(0),
  updated_at: at(0),
  updated_by: "usr_me",
  default: false,
  can_edit: visibility === "private",
  can_delete: true,
  ...extra,
});

async function setup(
  page,
  {
    width,
    flag = true,
    views = [],
    access = {
      save: true,
      share_all: false,
      share_teams: ["team-a"],
      share_organization: "",
      organizations: true,
    },
    text = true,
    permissions = ["saved_views:read", "saved_views:save"],
    alertRules = false,
    // Evaluate selection (code_evaluators).
    code = false,
  } = {},
) {
  await page.setViewportSize({ width, height: 900 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    span_store: true,
    trace_explorer: true,
    trace_query: flag,
    request_logs: true,
    usage_analytics: true,
    evals: true,
    evaluation_results: true,
    alert_rules: alertRules,
    evaluators: code,
    code_evaluators: code,
  });
  config.permissions = [
    ...new Set([
      ...config.permissions,
      "logs:read",
      "evals:read",
      ...(code ? ["evaluators:publish"] : []),
      ...permissions,
    ]),
  ];
  const state = { views: structuredClone(views), next: 100 };
  const calls = {
    list: [],
    facets: [],
    logs: [],
    logFacets: [],
    validate: [],
    fields: [],
    writes: [],
    runs: [],
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    const method = route.request().method();
    const q = url.searchParams;
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/logs") {
      calls.logs.push(Object.fromEntries(q));
      if ((q.get("q") ?? "").includes("nope:"))
        return route.fulfill({
          status: 400,
          json: {
            error: {
              code: "invalid_query",
              message: 'unknown field "nope" for logs; fields: status, model',
            },
          },
        });
      return route.fulfill({
        json: {
          items: [
            fixtures.event,
            { ...fixtures.event, request_id: "req-log-2", status: 429 },
          ],
          has_more: false,
          next_offset: 0,
        },
      });
    }
    if (path === "/logs/facets") {
      calls.logFacets.push(Object.fromEntries(q));
      return route.fulfill({
        json: {
          field: q.get("field"),
          values: [
            { value: "chat-default", count: 41 },
            { value: "a-model-with-a-rather-long-name-that-wraps", count: 7 },
          ],
          limit: 50,
        },
      });
    }
    if (path === "/query/fields") {
      calls.fields.push(q.get("scope"));
      return route.fulfill({
        json: catalogue(q.get("scope") ?? "traces", { text }),
      });
    }
    if (path === "/query/settings")
      return route.fulfill({
        json: {
          trace_query: {
            text_search_max_records: 500,
            text_search_max_record_bytes: 65536,
            saved_views_per_owner: 50,
            saved_views_total: 10000,
          },
          sources: {
            text_search_max_records: "default",
            text_search_max_record_bytes: "default",
            saved_views_per_owner: "configuration",
            saved_views_total: "default",
          },
          applies: "restart",
        },
      });
    if (path === "/query/validate") {
      const body = route.request().postDataJSON();
      calls.validate.push(body);
      return route.fulfill({
        json: body.q.includes("nope:")
          ? {
              valid: false,
              scope: body.scope,
              error: `unknown field "nope" for ${body.scope}; fields: status, origin, model, team, fell_back, duration`,
            }
          : { valid: true, scope: body.scope, query: body.q },
      });
    }
    if (path === "/traces/fields") return route.fulfill({ json: basicFields });
    if (path === "/traces") {
      calls.list.push(Object.fromEntries(q));
      if ((q.get("q") ?? "").includes(" OR ") && !flag)
        return route.fulfill({
          status: 400,
          json: {
            error: {
              code: "invalid_query",
              message:
                "OR needs the trace_query feature, which is off: terms are joined by AND, and a leading - negates a term",
            },
          },
        });
      return route.fulfill({
        json: {
          scope: q.get("scope") ?? "traces",
          lens: q.get("lens") ?? "overview",
          engine: "database",
          data: (q.get("q") ?? "").includes("status:error")
            ? traceRows.filter((r) => r.errors > 0)
            : traceRows,
          has_more: false,
          valuation_shown: true,
          evaluations_shown: true,
          evaluation_filter_truncated: false,
          content_shown: false,
        },
      });
    }
    if (path === "/traces/facets") {
      calls.facets.push(Object.fromEntries(q));
      const custom = q.get("field");
      if (custom === "tag")
        return route.fulfill({
          json: {
            total: 40,
            fields: [],
            max: {},
            facets: { tag: [{ value: "env", count: 30 }] },
          },
        });
      if (custom === "tag.env")
        return route.fulfill({
          json: {
            total: 40,
            fields: [],
            max: {},
            facets: {
              "tag.env": [
                { value: "prod", count: 22 },
                { value: "dev", count: 8 },
              ],
            },
          },
        });
      return route.fulfill({
        json: {
          scope: q.get("scope") ?? "traces",
          total: 12,
          fields: defaultFacets,
          facets: custom
            ? {
                [custom]: [
                  { value: "known", count: 9 },
                  { value: "unknown", count: 3 },
                ],
              }
            : {
                status: [
                  { value: "ok", count: 9 },
                  { value: "error", count: 3 },
                ],
                origin: [{ value: "app", count: 12 }],
              },
          max: { "trace.errors": 1, "trace.spans": 4 },
          stats: {
            rows: 12,
            duration_p50_us: 380000,
            duration_p95_us: 1420000,
            duration_avg_us: 500000,
            input_tokens: 240,
            output_tokens: 80,
            errors: 3,
          },
          evaluators: [
            {
              name: "helpfulness",
              source: "llm",
              pass: 31,
              fail: 9,
              none: 2,
              total: 42,
            },
          ],
          ...((q.get("q") ?? "").includes("refund")
            ? {
                text_search: {
                  scanned: 500,
                  limit: 500,
                  truncated: true,
                  matched: 2,
                },
              }
            : {}),
        },
      });
    }
    if (path === "/alert-rules" && method === "GET")
      return route.fulfill({
        json: {
          alert_rules: { tick: "30s", items: [] },
          catalog: {
            signals: {
              requests: {
                fields: [{ name: "model", numeric: false, group: true }],
                metrics: ["count", "error_rate"],
              },
              spans: {
                fields: [{ name: "kind", numeric: false, group: true }],
                metrics: ["count", "p95_latency_ms"],
              },
            },
            builtin: [],
            operators: ["gt", "gte", "lt", "lte"],
            filter_ops: ["eq", "neq", "gt", "gte", "lt", "lte"],
            severities: ["info", "warning", "critical"],
            limits: { filters: 10, filter_values: 20, channels: 8, rules: 500 },
          },
          write: {
            scopes: ["global", "team"],
            teams: [],
            organization: "",
            all: true,
          },
          delivery: true,
          span_store: true,
          channels: [],
        },
      });
    if (path === "/alerts" && method === "GET")
      return route.fulfill({
        json: {
          data: [],
          can_manage: [],
          counts: { open: 0, acknowledged: 0, resolved: 0 },
        },
      });
    if (path === "/views" && method === "GET")
      return route.fulfill({
        json: {
          items: state.views.filter(
            (v) => !q.get("surface") || v.surface === q.get("surface"),
          ),
          truncated: false,
          own_count: state.views.filter((v) => v.own).length,
          own_limit: 50,
          total_limit: 10000,
          access,
        },
      });
    if (path === "/views" && method === "POST") {
      const body = route.request().postDataJSON();
      calls.writes.push({ method, path, body });
      const created = view(state.next++, body.name, body.visibility, "", {
        definition: body.definition,
        surface: body.definition.scope === "logs" ? "logs" : "traces",
        team: body.team,
        organization: body.organization,
        own: true,
        can_edit: true,
      });
      state.views.push(created);
      return route.fulfill({ status: 201, json: created });
    }
    if (path === "/views/default" && method === "PUT") {
      const body = route.request().postDataJSON();
      calls.writes.push({ method, path, body });
      for (const v of state.views)
        if (v.surface === body.surface) v.default = v.id === body.id;
      return route.fulfill({ json: body });
    }
    const one = /^\/views\/(sv_[0-9a-f]{24})$/.exec(path);
    if (one && method === "GET") {
      const v = state.views.find((x) => x.id === one[1]);
      return v
        ? route.fulfill({ json: v })
        : route.fulfill({
            status: 404,
            json: {
              error: {
                code: "view_not_found",
                message: "Saved view not found",
              },
            },
          });
    }
    if (one && method === "PUT") {
      const body = route.request().postDataJSON();
      calls.writes.push({ method, path, body });
      const v = state.views.find((x) => x.id === one[1]);
      Object.assign(v, {
        definition: body.definition,
        shared_default: !!body.shared_default,
        version: v.version + 1,
      });
      return route.fulfill({ json: v });
    }
    if (one && method === "DELETE") {
      calls.writes.push({ method, path, version: q.get("version") });
      state.views = state.views.filter((x) => x.id !== one[1]);
      return route.fulfill({ status: 204, body: "" });
    }
    if (code && path === "/evals/evaluators")
      return route.fulfill({
        json: {
          data: [
            {
              id: "ev_a",
              team_id: "team-a",
              name: "helpfulness",
              type: "llm_judge",
              scope: "span",
              status: "active",
              published_version: 2,
            },
            {
              id: "ev_b",
              team_id: "team-a",
              name: "trace_error_spans",
              type: "code",
              scope: "trace",
              status: "paused",
              published_version: 1,
            },
            {
              id: "ev_c",
              team_id: "team-a",
              name: "draft_only",
              type: "code",
              scope: "span",
              status: "draft",
            },
            {
              id: "ev_d",
              team_id: "team-b",
              name: "other_team",
              type: "code",
              scope: "span",
              status: "active",
              published_version: 1,
            },
          ],
        },
      });
    const run = path.match(/^\/evals\/evaluators\/([^/]+)\/run$/);
    if (code && run && method === "POST") {
      const body = route.request().postDataJSON();
      calls.runs.push({ id: run[1], body });
      return route.fulfill({
        status: 202,
        json: {
          matched: body.targets.length,
          queued: body.targets.length,
          source: "selection",
          run: { id: "odr_" + run[1] },
        },
      });
    }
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
const last = (list) => list[list.length - 1];

test.describe("the query language in the console", () => {
  for (const width of [1440, 390]) {
    test(`query bar: completion, validation, groups and chips at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, { width });
      await page.goto("/ui/#/traces");
      await expect(page.getByRole("table", { name: "Traces" })).toBeVisible();
      expect(calls.fields).toContain("traces");
      const bar = page.getByRole("combobox", { name: "Query" });
      // Field names complete from the catalogue, values after the colon.
      await bar.click();
      await bar.pressSequentially("st");
      const options = page.getByRole("listbox");
      await expect(options.getByRole("option")).toHaveText([
        /^status\s*Help of status$/,
      ]);
      // The list stays inside the viewport, under the input.
      const box = await options.boundingBox();
      expect(box.x).toBeGreaterThanOrEqual(0);
      expect(box.x + box.width).toBeLessThanOrEqual(width + 1);
      await bar.press("ArrowDown");
      await bar.press("Enter");
      await expect(bar).toHaveValue("status:");
      await expect(options.getByRole("option")).toHaveCount(3);
      await options.getByRole("option", { name: /status:error/ }).click();
      await expect(bar).toHaveValue("status:error ");
      // A span field is offered for traces, and the joining words.
      await bar.pressSequentially("O");
      await expect(options.getByRole("option", { name: /^OR/ })).toBeVisible();
      await bar.press("ArrowDown");
      await bar.press("Tab");
      await bar.pressSequentially("can");
      await expect(
        options.getByRole("option", { name: /canary\.side/ }),
      ).toBeVisible();
      await bar.press("ArrowDown");
      await bar.press("Enter");
      await bar.pressSequentially("canary");
      await expect(bar).toHaveValue("status:error OR canary.side:canary");
      // The draft is checked before it runs; a refusal names the field.
      await expect
        .poll(() => last(calls.validate)?.q)
        .toBe("status:error OR canary.side:canary");
      await bar.fill("nope:1");
      await expect(page.getByRole("status")).toContainText(
        'unknown field "nope"',
      );
      await expect(bar).toHaveAttribute("aria-invalid", "true");
      expectNoOverflow(
        await overflow(page, [".query-bar", ".query-refusal", ".traces-query"]),
      );
      await bar.fill("(status:error OR fell_back:true) -origin:evaluation");
      await page.getByRole("button", { name: "Run" }).click();
      await expect
        .poll(() => last(calls.list).q)
        .toBe("(status:error OR fell_back:true) -origin:evaluation");
      await expect(page.getByRole("status")).toHaveCount(0);
      // The parts joined by AND are chips: a group and a negated term.
      const chips = page.getByLabel("Active filters");
      await expect(chips.locator(".query-chip")).toHaveCount(2);
      await expect(chips.locator(".query-chip.is-group")).toHaveText(
        "(status:error OR fell_back:true)",
      );
      await expect(chips.locator(".query-chip.is-negated")).toContainText(
        "notorigin:evaluation",
      );
      await page
        .getByRole("button", { name: "Remove -origin:evaluation" })
        .click();
      await expect
        .poll(() => last(calls.list).q)
        .toBe("(status:error OR fell_back:true)");
      // Help: the grammar, text search with its bound, span fields.
      await page.getByRole("button", { name: "Query help" }).click();
      const help = page.getByRole("region", { name: "Query help" });
      await expect(help).toContainText("OR, NOT and parentheses group them");
      await expect(help).toContainText("the newest 500 records");
      await expect(help).toContainText("canary.side");
      await expect(help).toContainText("(through a span)");
      // The effective settings, with where each value comes from.
      await expect(help.getByLabel("Query settings")).toContainText(
        "saved_views_per_owner 50 per person (configuration)",
      );
      expectNoOverflow(
        await overflow(page, [
          ".traces-page",
          ".query-bar",
          ".traces-help",
          ".traces-terms",
        ]),
      );
      await help
        .getByRole("button", {
          name: "canary.side:canary evaluation.any.assessment:fail",
        })
        .click();
      await expect
        .poll(() => last(calls.list).q)
        .toBe("canary.side:canary evaluation.any.assessment:fail");
      // A text search says how much it read.
      await bar.fill('status:error "refund"');
      await bar.press("Enter");
      await expect(
        page.getByText(/Text search read the newest 500/),
      ).toBeVisible();
      await expect(page.getByText(/older ones were not read/)).toBeVisible();
      expectNoOverflow(await overflow(page, [".traces-page", ".query-bar"]));
    });

    test(`a facet of any field at ${width}px`, async ({ page }) => {
      const calls = await setup(page, { width });
      await page.goto("/ui/#/traces");
      await expect(page.getByRole("table", { name: "Traces" })).toBeVisible();
      let rail = page.getByRole("complementary", { name: "Facets" });
      if (width === 390) {
        await page.getByRole("button", { name: "Filters (0)" }).click();
        rail = page.getByRole("dialog", { name: "Filters" });
      }
      const add = rail.getByRole("combobox", { name: "Add a facet" });
      // Fields of the scope that can be counted, beyond the default ones.
      await expect(add.locator("option")).toHaveText([
        "Count by a field…",
        "valuation",
      ]);
      await add.selectOption("valuation");
      await expect
        .poll(() => calls.facets.some((c) => c.field === "valuation"))
        .toBe(true);
      const facet = rail.getByRole("region", {
        name: "valuation",
        exact: true,
      });
      await expect(
        facet.getByRole("button", { name: /known/ }).first(),
      ).toContainText("9");
      expectNoOverflow(
        await overflow(page, [
          width === 390 ? ".traces-sheet" : ".traces-rail",
          ".facets",
        ]),
      );
      await facet.getByRole("button", { name: /unknown/ }).click();
      await expect.poll(() => last(calls.list).q).toBe("valuation:unknown");
      // The added facet follows the question, and can be removed.
      await expect
        .poll(
          () =>
            calls.facets.filter(
              (c) => c.field === "valuation" && c.q === "valuation:unknown",
            ).length,
        )
        .toBeGreaterThan(0);
      if (width === 390 && !(await facet.isVisible()))
        await page.getByRole("button", { name: "Filters (1)" }).click();
      await rail
        .getByRole("button", { name: "Remove the valuation facet" })
        .click();
      await expect(
        rail.getByRole("region", { name: "valuation", exact: true }),
      ).toHaveCount(0);
    });

    test(`saved views: keep, share, default and remove at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, {
        width,
        views: [
          view(
            1,
            "Team slow requests with a rather long name to wrap",
            "team",
            "duration>2s",
            { can_edit: true },
          ),
          view(2, "Acme canary", "organization", "canary.side:canary", {
            can_delete: false,
          }),
        ],
      });
      page.on("dialog", (d) => d.accept());
      await page.goto("/ui/#/traces?q=status%3Aerror");
      await expect(page.getByRole("table", { name: "Traces" })).toBeVisible();
      await page.locator(".views-button").click();
      const panel = page.getByRole("dialog", { name: "Saved views" });
      await expect(
        panel.getByRole("region", { name: "Team views" }),
      ).toContainText("Team slow requests");
      await expect(
        panel.getByRole("region", { name: "Organization views" }),
      ).toContainText("organization org_acme");
      // The panel is inside the viewport.
      const box = await panel.boundingBox();
      expect(box.x).toBeGreaterThanOrEqual(0);
      expect(box.x + box.width).toBeLessThanOrEqual(width + 1);
      expectNoOverflow(await overflow(page, [".views-panel"]));
      // What this session may share with: its team, not an organization.
      await expect(
        panel
          .getByRole("combobox", { name: "Who sees the view" })
          .locator("option"),
      ).toHaveText(["Only me", "A team"]);
      // Keep what the screen shows.
      await panel.getByRole("textbox", { name: "View name" }).fill("My errors");
      await panel.getByRole("button", { name: "Save view" }).click();
      await expect
        .poll(() => calls.writes.find((w) => w.method === "POST")?.body)
        .toMatchObject({
          name: "My errors",
          visibility: "private",
          definition: {
            schema: 1,
            scope: "traces",
            query: "status:error",
            range: "24h",
            lens: "overview",
          },
        });
      await expect(
        panel.getByRole("region", { name: "Mine views" }),
      ).toContainText("My errors");
      await expect(panel).toContainText("1 of 50 views");
      // Share one with the team.
      await panel
        .getByRole("textbox", { name: "View name" })
        .fill("Team errors");
      await panel
        .getByRole("combobox", { name: "Who sees the view" })
        .selectOption("team");
      await panel.getByRole("button", { name: "Save view" }).click();
      await expect
        .poll(() => calls.writes.filter((w) => w.method === "POST").length)
        .toBe(2);
      expect(
        calls.writes.filter((w) => w.method === "POST")[1].body,
      ).toMatchObject({ visibility: "team", team: "team-a" });
      // Whoever manages the team's views sets the team's default.
      await panel
        .getByRole("button", {
          name: /^Make Team slow requests.* the team default$/,
        })
        .click();
      await expect
        .poll(
          () =>
            calls.writes.find(
              (w) => w.method === "PUT" && w.body?.shared_default,
            )?.body,
        )
        .toMatchObject({
          visibility: "team",
          team: "team-a",
          shared_default: true,
          version: 1,
        });
      await expect(panel).toContainText("(team default)");
      // A default is one's own choice.
      await panel
        .getByRole("button", { name: "Make Acme canary your default" })
        .click();
      await expect
        .poll(() => calls.writes.find((w) => w.path === "/views/default")?.body)
        .toEqual({ surface: "traces", id: "sv_" + "2".padStart(24, "0") });
      await expect(panel).toContainText("Acme canary (default)");
      // Only what the server allows is offered: no delete on the
      // organization's view, no update on a view that is not one's own.
      await expect(
        panel.getByRole("button", { name: "Delete Acme canary" }),
      ).toHaveCount(0);
      await expect(
        panel.getByRole("button", { name: /Update Acme canary/ }),
      ).toHaveCount(0);
      await panel
        .getByRole("button", { name: "Update My errors with this screen" })
        .click();
      await expect
        .poll(
          () =>
            calls.writes.find(
              (w) =>
                w.method === "PUT" &&
                w.path !== "/views/default" &&
                w.body?.name === "My errors",
            )?.body.version,
        )
        .toBe(1);
      await panel.getByRole("button", { name: "Delete My errors" }).click();
      await expect
        .poll(() => calls.writes.find((w) => w.method === "DELETE")?.version)
        .toBe("2");
      await expect(
        panel.getByRole("region", { name: "Mine views" }),
      ).toHaveCount(0);
      // Built-in views write their question into the bar.
      await expect(
        panel
          .getByRole("region", { name: "Built-in views" })
          .getByRole("button"),
      ).toHaveText([
        "Errors",
        "Slow",
        "Costly",
        "Fell back",
        "Guardrail flagged",
        "Failed evaluations",
      ]);
      await panel.getByRole("button", { name: "Slow", exact: true }).click();
      // The slow tail is the p95 of the rows on screen.
      await expect.poll(() => last(calls.list).q).toBe("duration>=1420ms");
      await page.locator(".views-button").click();
      // Opening a view asks its question.
      await panel
        .getByRole("button", { name: /Team slow requests/ })
        .first()
        .click();
      await expect(panel).toBeHidden();
      await expect.poll(() => last(calls.list).q).toBe("duration>2s");
      await expect(page.getByRole("combobox", { name: "Query" })).toHaveValue(
        "duration>2s",
      );
      expectNoOverflow(
        await overflow(page, [".traces-page", ".traces-head", ".views-menu"]),
      );
    });

    test(`the request log's query, chips, facet and views at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, {
        width,
        views: [
          view(5, "Rate limited", "team", "http_status:429", {
            surface: "logs",
            definition: {
              schema: 1,
              scope: "logs",
              query: "http_status:429",
              range: "7d",
              filters: { model: "chat-default" },
            },
          }),
        ],
      });
      await page.goto("/ui/#/logs");
      const region = page.getByRole("region", { name: "Request log query" });
      await expect(region).toBeVisible();
      expect(calls.fields).toContain("logs");
      const bar = region.getByRole("combobox", { name: "Query" });
      await bar.fill("status:error OR http_status:429");
      await bar.press("Enter");
      await expect
        .poll(() => last(calls.logs).q)
        .toBe("status:error OR http_status:429");
      await expect(region.locator(".query-chip.is-group")).toHaveText(
        "(status:error OR http_status:429)",
      );
      // A refusal of the server is shown as the page's error.
      await bar.fill("nope:1");
      await expect(region.getByRole("status")).toContainText(
        'unknown field "nope"',
      );
      // Counts by a field of the rows on screen; a value becomes a term.
      await bar.fill("status:error");
      await bar.press("Enter");
      await region
        .getByRole("combobox", { name: "Facet field" })
        .selectOption("model");
      await expect
        .poll(() => last(calls.logFacets))
        .toMatchObject({ field: "model", q: "status:error" });
      expect(last(calls.logFacets).limit).toBeUndefined();
      await expect(
        region.getByRole("button", { name: /a-model-with-a-rather-long-name/ }),
      ).toContainText("7");
      expectNoOverflow(
        await overflow(page, [".logs-query", ".logs-facet", ".query-bar"]),
      );
      await region.getByRole("button", { name: /chat-default · 41/ }).click();
      await expect
        .poll(() => last(calls.logs).q)
        .toBe("status:error model:chat-default");
      // A saved view of the log restores its query, range and filters; the
      // form's filter then reads as the term it is, and moves into the query.
      await region.locator(".views-button").click();
      const panel = page.getByRole("dialog", { name: "Saved views" });
      const box = await panel.boundingBox();
      expect(box.x + box.width).toBeLessThanOrEqual(width + 1);
      await panel.locator(".views-apply", { hasText: "Rate limited" }).click();
      await expect
        .poll(() => last(calls.logs))
        .toMatchObject({ q: "http_status:429", model: "chat-default" });
      expect(
        Date.parse(last(calls.logs).to) - Date.parse(last(calls.logs).from),
      ).toBe(7 * 86400000);
      const terms = region.getByLabel("Form filters as terms");
      await expect(terms).toContainText("model:chat-default");
      await terms.getByRole("button", { name: "Move into the query" }).click();
      await expect
        .poll(() => last(calls.logs).q)
        .toBe("http_status:429 model:chat-default");
      expect(last(calls.logs).model).toBeUndefined();
      await expect(terms).toHaveCount(0);
      expectNoOverflow(
        await overflow(page, [
          ".logs-query",
          ".logs-query-tools",
          ".query-bar",
        ]),
      );
    });
  }

  test("a link opens a view for whoever may see it", async ({ page }) => {
    const calls = await setup(page, {
      width: 1440,
      views: [view(7, "Linked", "team", "customer.org:acme")],
    });
    await page.goto("/ui/#/traces?view=sv_" + "7".padStart(24, "0"));
    await expect.poll(() => last(calls.list)?.q).toBe("customer.org:acme");
    await expect(page.locator(".views-button")).toHaveText("Linked");
    // A link pasted while the console is open changes only the fragment.
    await page.getByRole("combobox", { name: "Query" }).fill("status:error");
    await page.getByRole("button", { name: "Run" }).click();
    await expect.poll(() => last(calls.list)?.q).toBe("status:error");
    await page.evaluate(() => {
      window.location.hash = "#/traces?view=sv_" + "7".padStart(24, "0");
    });
    await expect.poll(() => last(calls.list)?.q).toBe("customer.org:acme");
    await page.goto("/ui/#/logs?view=sv_" + "9".padStart(24, "0"));
    await page.reload();
    await expect(
      page.getByRole("dialog", { name: "Saved views" }),
    ).toContainText(
      "The linked view does not exist or is not shared with you.",
    );
  });

  for (const width of [1440, 390]) {
    test(`suggestions from the rows, a tag facet and an alert rule from a query at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, {
        width,
        permissions: [
          "saved_views:read",
          "saved_views:save",
          "alert_rules:read",
          "alert_rules:manage",
        ],
        alertRules: true,
      });
      await page.goto("/ui/#/traces");
      await expect(page.getByRole("table", { name: "Traces" })).toBeVisible();
      const bar = page.getByRole("combobox", { name: "Query" });
      // An empty bar offers terms taken from the rows on screen.
      await bar.click();
      const list = page.getByRole("listbox", {
        name: "Suggestions from these rows",
      });
      await expect(
        list.getByRole("option", { name: /^status:error/ }),
      ).toBeVisible();
      await expect(
        list.getByRole("option", { name: /^duration>=1420ms/ }),
      ).toBeVisible();
      await expect(
        list.getByRole("option", {
          name: /^evaluation\.helpfulness\.assessment:fail/,
        }),
      ).toBeVisible();
      await expect(
        list.getByRole("option", { name: /^tag\.env:prod/ }),
      ).toBeVisible();
      const box = await list.boundingBox();
      expect(box.x + box.width).toBeLessThanOrEqual(width + 1);
      await list.getByRole("option", { name: /^tag\.env:prod/ }).click();
      await expect(bar).toHaveValue("tag.env:prod ");
      await bar.press("Enter");
      await expect.poll(() => last(calls.list).q).toBe("tag.env:prod");
      // A tag is counted where tags are: on spans.
      await page.getByRole("tab", { name: "Spans" }).click();
      let rail = page.getByRole("complementary", { name: "Facets" });
      if (width === 390) {
        await page.getByRole("button", { name: "Filters (1)" }).click();
        rail = page.getByRole("dialog", { name: "Filters" });
      }
      await rail.getByRole("textbox", { name: "Tag name" }).fill("env");
      await rail.getByRole("button", { name: "Add", exact: true }).click();
      await expect(
        rail
          .getByRole("region", { name: "tag.env" })
          .getByRole("button", { name: /prod/ }),
      ).toContainText("22");
      expectNoOverflow(
        await overflow(page, [
          width === 390 ? ".traces-sheet" : ".traces-rail",
        ]),
      );
      if (width === 390)
        await rail
          .getByRole("button", { name: /Apply|Close/ })
          .first()
          .click();
      // The query of the spans becomes a new alert rule.
      const create = page.getByRole("button", { name: "Create alert rule" });
      await expect(create).toBeVisible();
      expectNoOverflow(await overflow(page, [".traces-query", ".query-bar"]));
      await create.click();
      await expect(page.getByRole("textbox", { name: "Query" })).toHaveValue(
        "tag.env:prod",
      );
      expectNoOverflow(await overflow(page, [".alerts-wide"]));
    });
  }

  test("a default view opens on arrival, and an address with a question keeps it", async ({
    page,
  }) => {
    const calls = await setup(page, {
      width: 1440,
      views: [
        view(3, "My default", "private", "fell_back:true", { default: true }),
      ],
    });
    await page.goto("/ui/#/traces");
    await expect.poll(() => last(calls.list)?.q).toBe("fell_back:true");
    await expect(
      page.getByRole("button", { name: "My default" }),
    ).toBeVisible();
    await page.goto("/ui/#/traces?q=status%3Aerror");
    await page.reload();
    await expect(page.getByRole("combobox", { name: "Query" })).toHaveValue(
      "status:error",
    );
    await expect.poll(() => last(calls.list)?.q).toBe("status:error");
  });

  test("a session that only reads views is offered no write, and one without content no text search", async ({
    page,
  }) => {
    await setup(page, {
      width: 1440,
      text: false,
      permissions: ["saved_views:read"],
      access: {
        save: false,
        share_all: false,
        share_teams: [],
        share_organization: "",
        organizations: true,
      },
      views: [view(4, "Shared", "team", "status:error", { can_delete: false })],
    });
    await page.goto("/ui/#/traces");
    await page.locator(".views-button").click();
    const panel = page.getByRole("dialog", { name: "Saved views" });
    await expect(panel).toContainText("Shared");
    await expect(panel.getByRole("button", { name: "Save view" })).toHaveCount(
      0,
    );
    await expect(panel.getByRole("button", { name: /default/ })).toHaveCount(0);
    await expect(panel).toContainText("keeping its own takes saved_views:save");
    await page.keyboard.press("Escape");
    await page.getByRole("button", { name: "Query help" }).click();
    await expect(
      page.getByRole("region", { name: "Query help" }),
    ).toContainText(
      "Text search reads captured content, which this session cannot read here",
    );
  });

  for (const width of [1440, 390]) {
    test(`with trace_query off the bar reads the first subset at ${width}px`, async ({
      page,
    }) => {
      const calls = await setup(page, { width, flag: false });
      await page.goto("/ui/#/traces");
      await expect(page.getByRole("table", { name: "Traces" })).toBeVisible();
      expect(calls.fields).toEqual([]);
      await expect(page.getByRole("button", { name: "Views" })).toHaveCount(0);
      const bar = page.getByRole("combobox", { name: "Query" });
      await bar.fill("status:error OR fell_back:true");
      await bar.press("Enter");
      // The server's refusal says which feature the language needs.
      await expect(page.getByRole("alert")).toContainText(
        "OR needs the trace_query feature",
      );
      expect(calls.validate).toEqual([]);
      await page.getByRole("button", { name: "Query help" }).click();
      await expect(
        page.getByRole("region", { name: "Query help" }),
      ).toContainText("Terms are joined by AND");
      if (width === 1440)
        await expect(
          page
            .getByRole("complementary", { name: "Facets" })
            .getByRole("combobox", { name: "Add a facet" }),
        ).toHaveCount(0);
      expectNoOverflow(await overflow(page, [".traces-page", ".query-bar"]));
      // The request log has no query bar without the feature.
      await page.goto("/ui/#/logs");
      await expect(
        page.getByRole("heading", { name: "Request logs" }),
      ).toBeVisible();
      await expect(
        page.getByRole("region", { name: "Request log query" }),
      ).toHaveCount(0);
      expect(last(calls.logs).q).toBeUndefined();
    });
  }
});

// Evaluate selection runs the published evaluators of the
// chosen traces' team on them, at both widths.
for (const width of [1440, 390]) {
  test(`Evaluate selection queues a run per chosen evaluator at ${width}px`, async ({
    page,
  }) => {
    const calls = await setup(page, { width, code: true });
    await page.goto("/ui/#/traces");
    const table = page.getByRole("table", { name: "Traces" });
    await expect(table).toBeVisible();
    const boxes = table.getByRole("checkbox", { name: /^Select POST/ });
    await boxes.nth(0).check();
    await boxes.nth(1).check();
    const bar = page.getByRole("toolbar", { name: "Selection" });
    await bar.getByRole("button", { name: "Evaluate" }).click();
    const dialog = page.getByRole("dialog", { name: "Evaluate 2 traces" });
    const choices = dialog.getByLabel("Evaluators to run");
    // Published (active or paused) evaluators of the team only.
    await expect(choices.locator("li")).toHaveCount(2);
    await expect(choices).not.toContainText("draft_only");
    await expect(choices).not.toContainText("other_team");
    await choices.getByRole("checkbox").nth(0).check();
    await choices.getByRole("checkbox").nth(1).check();
    const o = await overflow(page, [".evaluator-choices"]);
    expectNoOverflow(o);
    await dialog.getByRole("button", { name: /^Evaluate/ }).click();
    const runs = dialog.getByLabel("Evaluation runs");
    await expect(runs).toContainText("2 queued");
    expect(calls.runs.map((r) => r.id).sort()).toEqual(["ev_a", "ev_b"]);
    expect(calls.runs[0].body.targets).toEqual([
      { trace_id: traceRows[0].trace_id },
      { trace_id: traceRows[1].trace_id },
    ]);
    await runs.getByRole("button", { name: "View progress" }).first().click();
    await expect(page).toHaveURL(/#\/evals\/evaluators\/ev_[ab]\?tab=runs/);
  });
}

test("Evaluate is not offered without code_evaluators", async ({ page }) => {
  await setup(page, { width: 1440 });
  await page.goto("/ui/#/traces");
  const table = page.getByRole("table", { name: "Traces" });
  await table
    .getByRole("checkbox", { name: /^Select POST/ })
    .first()
    .check();
  await expect(
    page
      .getByRole("toolbar", { name: "Selection" })
      .getByRole("button", { name: "Evaluate" }),
  ).toHaveCount(0);
});

// Closing pass: a view keeps the Internal calls box, and opening one
// restores it.
test("a saved view keeps internal calls", async ({ page }) => {
  const calls = await setup(page, {
    width: 1440,
    views: [
      view(7, "Judges too", "private", "status:ok", {
        can_edit: true,
        definition: {
          schema: 1,
          scope: "traces",
          query: "status:ok",
          range: "24h",
          lens: "overview",
          internal: true,
        },
      }),
    ],
  });
  await page.goto("/ui/#/traces?q=status%3Aerror");
  await expect(page.getByRole("table", { name: "Traces" })).toBeVisible();
  const box = page.getByRole("checkbox", { name: "Internal calls" });
  await expect(box).not.toBeChecked();
  await page.locator(".views-button").click();
  const panel = page.getByRole("dialog", { name: "Saved views" });
  await panel
    .getByRole("button", { name: /Judges too/ })
    .first()
    .click();
  await expect(box).toBeChecked();
  await expect(page).toHaveURL(/internal=1/);
  // Saving keeps it.
  await page.locator(".views-button").click();
  await panel.getByRole("textbox", { name: "View name" }).fill("All calls");
  await panel.getByRole("button", { name: "Save view" }).click();
  await expect
    .poll(() => calls.writes.find((w) => w.method === "POST")?.body?.definition)
    .toMatchObject({ query: "status:ok", internal: true });
});
