import { openFold } from "./fixtures.mjs";
import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { chooseRowAction, fixtures } from "./fixtures.mjs";
import { trustedParameterCatalog } from "../../src/parameterCatalog.ts";

// The follow-up: the Cost view's cost per request, most expensive
// requests and spend by customer; a webhook channel's own headers; an
// observe-only rate policy; a monitor that counts traces. Each screen is
// checked at 1440 and 390 px with an overflow probe per container.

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
// S7_SHOTS names a folder for the evidence screenshots (kept out of Git).
async function shot(page, name, width, locator) {
  if (!process.env.S7_SHOTS) return;
  const options = { path: `${process.env.S7_SHOTS}/${name}-${width}.png` };
  if (locator) await locator.screenshot(options);
  else await page.screenshot({ ...options, fullPage: true });
}
function expectNoOverflow(o) {
  for (const [name, value] of Object.entries(o))
    expect(value, `overflow of ${name}`).toBeLessThanOrEqual(1);
}

async function navigate(page, label) {
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: label, exact: true })
    .click();
  if (await nav.isVisible())
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
}

const trace = "0af7651916cd43dd8448eb211c80319c";
const valuation = {
  currency: "USD",
  unit: "estimated_text_token_cost",
  coverage: { events: 12, known: 11, partial: 0, unknown: 1, unvalued: 0 },
  known_amount_usd: "0.0215",
  items: [],
  has_more: false,
  next_offset: 0,
  per_request: {
    priced: 11,
    unpriced: 1,
    p50_usd: "0.00101",
    p95_usd: "0.00201",
    p99_usd: "0.00201",
    max_usd: "0.01001",
    avg_usd: "0.001955",
  },
  most_expensive: [
    {
      request_id: "req-globex-with-a-very-long-identifier-0001",
      trace_id: trace,
      at: "2026-11-25T11:00:00Z",
      team: "team-globex",
      key_id: "globex-key",
      model: "chat-default",
      provider: "openai-primary",
      operation: "chat",
      origin: "app",
      amount_usd: "0.010010000000",
      input_tokens: 10,
      output_tokens: 5000,
    },
    {
      request_id: "req-acme-10",
      trace_id: "",
      at: "2026-11-25T10:00:00Z",
      team: "team-acme",
      key_id: "acme-key",
      model: "chat-default",
      provider: "openai-primary",
      operation: "chat",
      origin: "evaluation",
      amount_usd: "0.00201",
      input_tokens: 10,
      output_tokens: 1000,
    },
  ],
};

for (const width of [1440, 390])
  test(`the Cost view shows the cost of one request, the costliest requests and the spend by customer at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const config = structuredClone(fixtures.config);
    Object.assign(config.features, {
      usage_valuation: true,
      cost_request_insights: true,
      trace_explorer: true,
      customer_portal: true,
    });
    const queries = [];
    await page.route("**/api/v1/admin/**", async (route) => {
      const url = new URL(route.request().url());
      const path = url.pathname.replace("/api/v1/admin", "");
      if (path === "/valuation") return route.fulfill({ json: valuation });
      if (path === "/analytics/query") {
        queries.push(Object.fromEntries(url.searchParams));
        return route.fulfill({
          json: {
            columns: [
              "customer_org",
              "cost_usd",
              "requests",
              "p95_cost_usd",
              "priced_requests",
              "unpriced_requests",
            ],
            rows: [
              ["northwind-traders-international", "0.0120", 6, "0.0100", 6, 0],
              ["contoso", "0.0040", 2, "0.0020", 2, 0],
              ["", "0.0055", 4, "0.0020", 4, 0],
            ],
          },
        });
      }
      return route.fulfill({
        json:
          path === "/session"
            ? { csrf_token: "synthetic-csrf" }
            : path === "/config"
              ? config
              : path === "/analytics"
                ? fixtures.report
                : { data: [], items: [] },
      });
    });
    await page.goto("/ui/");
    await navigate(page, "Usage");
    await page
      .getByRole("tab", { name: "Cost estimates", exact: true })
      .click();
    const cost = page.getByRole("region", { name: "Cost per request" });
    await expect(cost).toContainText("11 requests with a known cost");
    await expect(cost).toContainText("1 without one, left out");
    await expect(cost).toContainText("US$0.00201");
    await expect(cost).toContainText("US$0.01001");
    const link = cost.getByRole("link", {
      name: "Open the trace of req-globex-with-a-very-long-identifier-0001",
    });
    await expect(link).toHaveAttribute("href", `#/traces/${trace}`);
    // A request without a trace opens its request log entry.
    await expect(
      cost.getByRole("link", { name: "Open the trace of req-acme-10" }),
    ).toHaveAttribute("href", "#/logs/request/req-acme-10");
    await expect(cost).toContainText("evaluation");
    const customers = page.getByRole("region", { name: "Spend by customer" });
    await expect(customers).toContainText("northwind-traders-international");
    await expect(customers).toContainText("p95 US$0.01");
    await expect(customers).not.toContainText("4 requests");
    expect(queries.at(-1)).toMatchObject({
      group_by: "customer_org",
      non_empty: "customer_org",
      metrics: "cost_usd,requests,p95_cost_usd",
    });
    expectNoOverflow(
      await overflow(page, [
        ".cost-per-request",
        ".cost-per-request .analysis-status-grid",
        ".cost-customers",
      ]),
    );
    await shot(page, "cost-per-request", width, cost);
  });

const channelList = (headersFlag) => ({
  version: 9,
  data: [
    {
      id: "receiver",
      name: "Receiver",
      kind: "webhook",
      events: ["key_created"],
      disabled: false,
      source: "console",
      declared: false,
      url_configured: true,
      url_origin: "https://hooks.example.com",
      signing_secret_configured: true,
      headers: [
        { name: "X-Tenant", value: "acme" },
        { name: "Authorization", value_env: "RECEIVER_TOKEN" },
      ],
      header_status: [{ name: "Authorization", set: false, allowed: true }],
      stats: { pending: 0, delivered: 2, failed: 0 },
    },
  ],
  events: ["key_created", "quota_budget_threshold"],
  kinds: ["webhook", "slack", "teams"],
  alerting: {
    signing_overlap: "24h0m0s",
    webhook_header_envs: ["RECEIVER_TOKEN"],
    webhook_headers: {
      enabled: headersFlag,
      max: 10,
      gateway_headers: [
        "Content-Type",
        "User-Agent",
        "Idempotency-Key",
        "X-Gateway-Event",
        "X-Gateway-Signature",
        "traceparent",
      ],
    },
  },
});

for (const width of [1440, 390])
  test(`a webhook channel's own headers are edited with secrets by variable name at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1100 });
    const config = structuredClone(fixtures.config);
    Object.assign(config.features, {
      alert_channels: true,
      alert_channel_management: true,
      alert_webhook_headers: true,
    });
    config.permissions = [
      ...config.permissions,
      "alerts:read",
      "alerts:manage",
    ];
    const writes = [];
    await page.route("**/api/v1/admin/**", async (route) => {
      const req = route.request();
      const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
      if (req.method() !== "GET") {
        writes.push({ path, body: req.postDataJSON() });
        return route.fulfill({ json: { version: 10 } });
      }
      if (path === "/alert-channels")
        return route.fulfill({ json: channelList(true) });
      if (path === "/alert-deliveries")
        return route.fulfill({
          json: { items: [], has_more: false, next_offset: 0 },
        });
      return route.fulfill({
        json:
          path === "/session"
            ? { csrf_token: "c" }
            : path === "/config"
              ? config
              : path === "/analytics"
                ? fixtures.report
                : { data: [], items: [] },
      });
    });
    await page.goto("/ui/");
    await navigate(page, "Alert channels");
    const row = page.locator(".identity-row").filter({ hasText: "Receiver" });
    await expect(row.getByTestId("headers-receiver")).toHaveText(
      "Headers: X-Tenant, Authorization (env RECEIVER_TOKEN, unset)",
    );
    await row.getByRole("button", { name: "Manage Receiver" }).click();
    await page.getByRole("button", { name: "Edit", exact: true }).click();
    const form = formDialog(page, /^(New alert channel|Edit .+)$/);
    await openFold(form, "Signing, headers and channel state");
    const headers = form.getByTestId("webhook-headers");
    await headers
      .getByRole("button", { name: "About webhook headers" })
      .click();
    await expect(headers.getByRole("tooltip")).toContainText(
      "Always sent: Content-Type",
    );
    await page.keyboard.press("Escape");
    await expect(form).toBeVisible();
    await expect(headers).toContainText(
      "Variables this console may name: RECEIVER_TOKEN",
    );
    await expect(headers.getByLabel("Header 2 source")).toHaveValue("env");
    await expect(headers.getByLabel("Header 2 variable")).toHaveValue(
      "RECEIVER_TOKEN",
    );
    // A credential as a plain value is refused before it is sent.
    await headers.getByRole("button", { name: "Add header" }).click();
    await headers.getByLabel("Header 3 name").fill("X-Api-Key");
    await headers.getByLabel("Header 3 value").fill("abc");
    await expect(headers.getByRole("alert")).toContainText("credential");
    await expect(
      form.getByRole("button", { name: "Save channel" }),
    ).toBeDisabled();
    await headers.getByLabel("Header 3 source").selectOption("env");
    await headers.getByLabel("Header 3 variable").fill("RECEIVER_TOKEN");
    await expect(headers.getByRole("alert")).toHaveCount(0);
    expectNoOverflow(
      await overflow(page, [
        "[data-testid=webhook-headers]",
        ".alert-header-row",
      ]),
    );
    await shot(page, "webhook-headers", width, headers);
    await form.getByRole("button", { name: "Save channel" }).click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0].body.channel.headers).toEqual([
      { name: "X-Tenant", value: "acme" },
      { name: "Authorization", value_env: "RECEIVER_TOKEN" },
      { name: "X-Api-Key", value_env: "RECEIVER_TOKEN" },
    ]);
  });

for (const width of [1440, 390])
  test(`an observe-only rate policy shows what it would have refused at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1100 });
    const config = structuredClone(fixtures.config);
    config.rate_policy_access = {
      model_write: true,
      keymodel_write: true,
      window_write: true,
    };
    config.infrastructure = { parameter_catalog: trustedParameterCatalog(14) };
    Object.assign(config.features, {
      rate_limits: true,
      rate_policy_management: true,
      model_rate_limits: true,
      long_window_rate_limits: true,
      rate_limit_observe_mode: true,
    });
    const canonical = config.models[0].id;
    config.rate_policies = [
      {
        id: "chat-watch",
        subject: "model",
        subject_id: canonical,
        requests_per_window: 60,
        window: "1h",
        mode: "observe",
        disabled: false,
        source: "console",
        declared: false,
      },
    ];
    const writes = [];
    await page.route("**/api/v1/admin/**", async (route) => {
      const r = route.request(),
        path = new URL(r.url()).pathname.replace("/api/v1/admin", "");
      if (r.method() !== "GET") {
        writes.push({ path, body: r.postDataJSON() });
        return route.fulfill({ json: { version: config.version + 1 } });
      }
      if (path === "/rate-policies/status")
        return route.fulfill({
          json: {
            schema_version: 2,
            configuration_version: config.version,
            observed_at: "2026-11-12T12:00:30Z",
            items: [
              {
                id: "chat-watch",
                subject: "model",
                subject_id: canonical,
                requests_per_window: 60,
                window: "1h",
                window_start: "2026-11-12T12:00:00Z",
                resets_at: "2026-11-12T13:00:00Z",
                used: 75,
                remaining: 0,
                mode: "observe",
                would_limit: 15,
                would_limit_15m: 15,
              },
            ],
          },
        });
      return route.fulfill({
        json:
          path === "/config"
            ? config
            : path === "/session"
              ? { csrf_token: "synthetic-csrf" }
              : path === "/teams"
                ? { data: fixtures.teams }
                : path === "/keys"
                  ? { data: fixtures.keys }
                  : path === "/analytics"
                    ? fixtures.report
                    : { data: [], items: [] },
      });
    });
    await page.goto("/ui/#/rate_policies");
    const card = page
      .locator(".rate-policy-card")
      .filter({ hasText: "chat-watch" });
    await expect(card).toContainText("Observing");
    await expect(card.getByTestId("would-limit-chat-watch")).toHaveText(
      "Observe only: 15 would have been refused in this window, 15 in the last 15 minutes",
    );
    expectNoOverflow(await overflow(page, [".rate-policy-card"]));
    await shot(page, "rate-observe", width, card);
    await chooseRowAction(page, card, "Edit");
    const mode = page.getByLabel("Rate policy mode");
    await expect(mode).toHaveValue("observe");
    await mode.selectOption("enforce");
    await page.getByRole("button", { name: "Save policy" }).click();
    await expect.poll(() => writes.length).toBeGreaterThan(0);
    expect(writes.at(-1).body.policy).not.toHaveProperty("mode");
  });

for (const width of [1440, 390])
  test(`a span query monitor can count traces by their aggregates at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const config = structuredClone(fixtures.config);
    Object.assign(config.features, {
      evals: true,
      evaluation_results: true,
      evaluation_monitors: true,
      alert_channels: true,
    });
    config.permissions = [
      ...new Set([
        ...config.permissions,
        "evals:read",
        "monitors:read",
        "monitors:manage",
      ]),
    ];
    const writes = [];
    await page.route("**/api/v1/admin/**", async (route) => {
      const r = route.request(),
        url = new URL(r.url()),
        path = url.pathname.replace("/api/v1/admin", "");
      if (path === "/monitors" && r.method() === "GET")
        return route.fulfill({
          json: {
            monitors: [],
            summary: { ok: 0, warn: 0, alert: 0, paused: 0 },
            types: [
              "evaluation_pass_rate",
              "evaluation_count",
              "evaluation_judge_cost",
              "span_query",
              "evaluator_health",
            ],
            can_manage: true,
            manage_all: false,
            manage_teams: ["team-a"],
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
              alert_channels: true,
              alert_rules: false,
            },
          },
        });
      if (path === "/monitors/channels")
        return route.fulfill({ json: { channels: [], delivery: true } });
      if (r.method() !== "GET") {
        writes.push({ path, body: r.postDataJSON() });
        return route.fulfill({
          json: { backtest: { steps: [], fired: 0 }, applied: {} },
        });
      }
      return route.fulfill({
        json:
          path === "/config"
            ? config
            : path === "/session"
              ? { csrf_token: "synthetic-csrf" }
              : path === "/teams"
                ? { data: [{ id: "team-a", name: "Team A" }] }
                : { data: [], items: [], total: 0 },
      });
    });
    await page.goto("/ui/#/evals?tab=monitors");
    const panel = page.getByTestId("monitors-panel");
    await expect(panel).toBeVisible();
    await page.getByRole("button", { name: "New monitor" }).click();
    await panel.getByLabel("Monitor type").selectOption("span_query");
    const query = panel.getByLabel("Query", { exact: true });
    await query.fill("trace.tokens>500");
    const counts = panel.getByLabel("Count spans or traces");
    await expect(counts.locator("option").first()).toHaveText(
      "Decided by the query (traces)",
    );
    await query.fill("tokens.total>500");
    await expect(counts.locator("option").first()).toHaveText(
      "Decided by the query (spans)",
    );
    await counts.selectOption("traces");
    await expect(panel.getByTestId("monitor-sentence")).toContainText(
      "the count of traces matching tokens.total>500",
    );
    expectNoOverflow(await overflow(page, ["[data-testid=monitors-panel]"]));
    await shot(page, "monitor-traces", width, panel);
  });
