import { dialogOverflow, formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold, selectStripTab } from "./fixtures.mjs";

// Judge guardrails in the guardrail editor, the guardrails of
// an alias in its Used by, route experiments in Evals, and Usage → Insights
// (wasted spend and failures). Each screen is checked at 1440 and 390 px
// with an overflow probe per container.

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
// S12_SHOTS names a folder for the evidence screenshots (kept out of Git).
async function shot(page, name, width) {
  if (!process.env.S12_SHOTS) return;
  await page.screenshot({
    path: `${process.env.S12_SHOTS}/${name}-${width}.png`,
    fullPage: true,
  });
}

const now = Date.parse("2026-11-25T12:00:00Z");
const at = (h) => new Date(now - h * 3600000).toISOString();
const team = fixtures.teams[0].id;
const trace = (c) => c.repeat(32);

const side = (s, pass, fail, cost) => ({
  side: s,
  traces: pass + fail + 3,
  errors: 1,
  pass,
  fail,
  judged: pass + fail,
  pass_rate: Math.round((pass / (pass + fail)) * 10000) / 100,
  cost_usd: cost,
  cost_per_trace_usd: "0.00042",
  input_tokens: 12000,
  output_tokens: 3000,
  tokens_per_trace: 312.4,
  p95_ms: 1834.2,
});
const experiment = {
  id: "rx_0123456789abcdef01234567",
  team_id: team,
  name: "Cheaper model on the support alias, a rather long experiment name",
  alias: "chat-default",
  evaluator_id: "ev_help",
  evaluator_name: "helpfulness",
  min_samples: 50,
  max_drop: 10,
  window_minutes: 1440,
  guarded_rollback: true,
  status: "running",
  started_at: at(20),
  version: 1,
  created_by: "admin",
  updated_by: "admin",
  created_at: at(20),
  updated_at: at(20),
};
const readout = {
  stable: side("stable", 90, 10, "0.042"),
  canary: side("canary", 60, 40, "0.021"),
  pass_rate_lift: -30,
  cost_per_trace_lift: -50,
  decision: "regressed",
  reason: "canary pass rate is more than max_drop below stable",
  window: [at(20), at(0)],
  canary_policy: { percent: 10, auto_rollback: true },
  truncated: false,
  read_store: "database",
};
const wasted = {
  from: at(24),
  to: at(0),
  total_known_usd: "0.0019",
  state: "partial",
  items: 7,
  unknown: 1,
  kinds: [
    { kind: "retried_sends", items: 3, known_usd: "0.0012", unknown: 1 },
    { kind: "failed_requests", items: 2, known_usd: "0.0007", unknown: 0 },
    { kind: "failed_evaluations", items: 2, known_usd: "0", unknown: 0 },
  ],
  groups: [
    {
      kind: "retried_sends",
      provider: "openai-with-a-long-connection-name",
      model: "gpt-model-with-a-very-long-versioned-upstream-identifier",
      outcome: "provider_error",
      reason: "provider_error_unproven",
      status: 502,
      items: 3,
      known_usd: "0.0012",
      unknown: 1,
      evidence_traces: [trace("a"), trace("b")],
    },
    {
      kind: "failed_requests",
      provider: "openai",
      model: "chat-default",
      reason: "guardrail_blocked:no-cards",
      status: 400,
      items: 2,
      known_usd: "0.0007",
      unknown: 0,
      evidence_traces: [trace("c")],
    },
  ],
  truncated: false,
  read_store: "database",
};
const failures = {
  from: at(24),
  to: at(0),
  query: "",
  groups: [
    {
      kind: "provider_send",
      team_id: team,
      provider: "openai",
      model: "chat-default",
      provider_model: "gpt-model-missing-in-the-provider-catalog",
      outcome: "provider_error",
      status: "open",
      count: 18,
      traces: 18,
      first_seen: at(18),
      last_seen: at(1),
      evidence_traces: [trace("d"), trace("e"), trace("f")],
      fingerprint: "1".repeat(32),
      status_version: 0,
    },
    {
      kind: "tool_call",
      team_id: team,
      server: "orders",
      tool: "execute_tool get_order_status",
      status: "acknowledged",
      count: 2,
      traces: 2,
      first_seen: at(5),
      last_seen: at(2),
      evidence_traces: [trace("9")],
      fingerprint: "2".repeat(32),
      status_version: 3,
    },
  ],
  status_counts: { open: 1, acknowledged: 1, resolved: 0, ignored: 0 },
  gateway_version: "0.0.1",
  truncated: false,
  read_store: "database",
};

async function setup(page, width, features = {}) {
  await page.setViewportSize({ width, height: 1000 });
  await page.clock.setFixedTime(new Date(now));
  const config = structuredClone(fixtures.config);
  config.models[0].canary = { target: 0, percent: 10 };
  Object.assign(config.features, {
    span_store: true,
    trace_explorer: true,
    usage_valuation: true,
    evals: true,
    evaluators: true,
    canary_routing: true,
    admin_model_editor: true,
    alias_evaluator_usage: true,
    guardrails: true,
    guardrail_management: true,
    ...features,
  });
  config.permissions = [
    ...new Set([
      ...config.permissions,
      "logs:read",
      "evals:read",
      "evals:manage",
      "guardrails:read",
      "guardrails:manage",
      "route_experiments:read",
      "route_experiments:manage",
      "insights:manage",
    ]),
  ];
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    const q = Object.fromEntries(url.searchParams);
    calls.push({
      path,
      q,
      method: req.method(),
      body: req.method() === "GET" ? null : req.postDataJSON(),
    });
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/teams")
      return route.fulfill({ json: { data: fixtures.teams } });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/catalog/models")
      return route.fulfill({ json: fixtures.catalog });
    if (path === "/insights/wasted-spend")
      return route.fulfill({ json: wasted });
    if (path === "/insights/failures") return route.fulfill({ json: failures });
    if (path.startsWith("/insights/failures/"))
      return route.fulfill({ json: { status: "acknowledged", version: 1 } });
    if (path === "/evals/evaluators")
      return route.fulfill({
        json: {
          data: [
            { id: "ev_help", team_id: team, name: "helpfulness", version: 1 },
          ],
        },
      });
    if (path === "/route-experiments" && req.method() === "GET")
      return route.fulfill({
        json: {
          data: [experiment],
          defaults: {
            min_samples: 50,
            max_drop: 10,
            window_minutes: 1440,
            guarded_rollback: false,
          },
        },
      });
    if (path === "/route-experiments")
      return route.fulfill({ status: 201, json: experiment });
    if (path === `/route-experiments/${experiment.id}`)
      return route.fulfill({ json: { ...experiment, readout } });
    if (path.endsWith("/evaluators") && path.startsWith("/models/"))
      return route.fulfill({
        json: {
          model: "chat-default",
          evaluators: [
            {
              id: "ev_help",
              name: "helpfulness",
              team_id: team,
              type: "llm_judge",
              status: "active",
              scope: "span",
            },
          ],
          count: 1,
          truncated: false,
          judge_guardrails: [
            {
              id: "no-cards",
              name: "No payment card numbers in a request, judged",
              type: "judge",
              mode: "block",
              stages: ["input"],
              order: 2,
              evaluator_id: "ev_help",
              evaluator_name: "helpfulness",
              on_error: "block",
            },
          ],
          guardrails: [
            {
              id: "secrets",
              name: "Secrets",
              type: "local",
              mode: "block",
              stages: ["input", "output"],
              order: 1,
            },
          ],
        },
      });
    if (path === "/traces")
      return route.fulfill({
        json: {
          scope: q.scope ?? "traces",
          lens: "overview",
          data: [],
          has_more: false,
          valuation_shown: true,
          evaluations_shown: true,
          content_shown: false,
        },
      });
    if (path === "/traces/facets")
      return route.fulfill({
        json: {
          scope: q.scope ?? "traces",
          total: 0,
          fields: [],
          facets: {},
          max: {},
          evaluators: [],
          histogram: [],
          histogram_step_seconds: 3600,
        },
      });
    if (path === "/guardrails")
      return route.fulfill({
        json: { version: 7, detectors: ["email"], data: [] },
      });
    if (req.method() !== "GET") return route.fulfill({ json: { version: 8 } });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  return { calls, config };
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

for (const width of [1440, 390]) {
  test(`Usage → Insights shows wasted spend and failure groups at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await setup(page, width, { failure_insights: true });
    await page.goto("/ui/#/analytics?tab=Insights&range=24h");
    const panel = page.getByTestId("insights-panel");
    await expect(panel).toBeVisible();
    await expect(panel).toContainText("At least US$0.0019");
    await expect(panel).toContainText("Retried and fallen-back sends");
    const wastedTable = panel.getByRole("region", {
      name: "Wasted spend",
      exact: true,
    });
    await expect(wastedTable).toContainText("guardrail_blocked:no-cards");
    await expect(
      wastedTable.getByRole("link", { name: "cccccccc" }),
    ).toHaveAttribute("href", `#/traces/${trace("c")}`);
    const failed = panel.getByRole("region", { name: "Failures", exact: true });
    // The open filter shows the open group only.
    await expect(failed).toContainText(
      "gpt-model-missing-in-the-provider-catalog",
    );
    await expect(failed).not.toContainText("get_order_status");
    await failed.getByRole("button", { name: "Acknowledged (1)" }).click();
    await expect(failed).toContainText("get_order_status");
    await failed.getByRole("button", { name: "Open (1)" }).click();
    await page.context().grantPermissions(["clipboard-write"]);
    await failed.getByRole("button", { name: "Copy fix prompt" }).click();
    await expect(panel).toContainText(/Fix prompt copied|clipboard/);
    await failed
      .getByRole("combobox", { name: /^Status of/ })
      .first()
      .selectOption("acknowledged");
    await expect.poll(() => calls.find((c) => c.method === "PUT")).toBeTruthy();
    const put = calls.find((c) => c.method === "PUT");
    expect(put.path).toBe(`/insights/failures/${"1".repeat(32)}`);
    expect(put.body).toEqual({
      team_id: team,
      status: "acknowledged",
      note: "",
      expected_version: 0,
    });
    expectNoOverflow(
      await overflow(page, [
        "[data-testid='insights-panel']",
        "[aria-label='Wasted spend']",
        "[aria-label='Failures']",
      ]),
    );
    await shot(page, "insights", width);
  });

  test(`Evals → Route experiments shows the side-by-side readout at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await setup(page, width, { route_experiments: true });
    await page.goto("/ui/");
    await navigate(page, "Evals");
    await selectStripTab(
      page.getByRole("tablist", { name: "Evals sections", exact: true }),
      "route_experiments",
    );
    const panel = page.getByTestId("route-experiments-panel");
    await expect(panel).toContainText("Cheaper model on the support alias");
    await panel
      .getByRole("button", {
        name: experiment.name,
        exact: true,
      })
      .click();
    const detail = panel.getByRole("region", { name: /^Experiment / });
    await expect(detail).toContainText("Canary regressed");
    await expect(detail).toContainText("−30.0 pts");
    await expect(
      detail.getByRole("region", { name: "stable side" }),
    ).toContainText("90.0%");
    await expect(
      detail.getByRole("region", { name: "canary side" }),
    ).toContainText("60.0%");
    await expect(detail).toContainText("US$0.00042");
    expectNoOverflow(
      await overflow(page, [
        "[data-testid='route-experiments-panel']",
        "[aria-label^='Experiment ']",
      ]),
    );
    await shot(page, "route-experiment", width);
    await page
      .getByRole("button", { name: "New experiment", exact: true })
      .click();
    const form = formDialog(page, "New route experiment");
    await form.getByLabel("Name").fill("Second try");
    await form
      .getByRole("combobox", { name: "Team", exact: true })
      .selectOption(team);
    await form.getByLabel("Evaluator").selectOption("ev_help");
    expectNoOverflow({
      dialog: await dialogOverflow(formDialog(page, "New route experiment")),
    });
    await form.getByRole("button", { name: "Start experiment" }).click();
    await expect
      .poll(() =>
        calls.find(
          (c) => c.method === "POST" && c.path === "/route-experiments",
        ),
      )
      .toBeTruthy();
    const post = calls.find(
      (c) => c.method === "POST" && c.path === "/route-experiments",
    );
    expect(post.body).toMatchObject({
      team_id: team,
      name: "Second try",
      alias: "chat-default",
      evaluator_id: "ev_help",
      min_samples: 50,
      max_drop: 10,
      window_minutes: 1440,
      guarded_rollback: false,
    });
  });

  test(`the model editor lists the guardrails of the alias at ${width}px`, async ({
    page,
  }) => {
    await setup(page, width, { judge_guardrails: true });
    await page.goto("/ui/");
    await navigate(page, "Model catalog");
    await editModel(page);
    await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Advanced");
    const panel = page.getByRole("region", {
      name: "Evaluators using this alias",
    });
    await expect(panel).toContainText("Judge guardrails on this alias");
    await expect(
      panel.getByRole("list", { name: "Judge guardrails" }),
    ).toContainText("evaluator helpfulness");
    await expect(
      panel.getByRole("list", { name: "Guardrails on this alias" }),
    ).toContainText("1. Secrets");
    expectNoOverflow(
      await overflow(page, ["[aria-label='Evaluators using this alias']"]),
    );
    await shot(page, "alias-guardrails", width);
  });

  test(`the guardrail editor offers an evaluator judge at ${width}px`, async ({
    page,
  }) => {
    const { calls } = await setup(page, width, { judge_guardrails: true });
    await page.goto("/ui/");
    await navigate(page, "Guardrails");
    await page.getByRole("button", { name: "Create guardrail" }).click();
    const form = formDialog(page, /^(New guardrail|Edit .+)$/);
    await form.getByLabel("ID", { exact: true }).fill("no-cards");
    await form.getByLabel("Name", { exact: true }).fill("No cards");
    await form.getByLabel("Check with an external service (blocks)").check();
    const service = form.getByRole("group", { name: "External service" });
    await service.getByLabel("Guardrail service").selectOption("judge");
    await expect(service.getByLabel("Judge evaluator")).toHaveValue("ev_help");
    await expect(service.getByLabel("Endpoint")).toHaveCount(0);
    await service.getByLabel("Judge output tokens").fill("15");
    await expect(service).toContainText("16-600");
    await service.getByLabel("Judge output tokens").fill("60");
    expect(
      await dialogOverflow(formDialog(page, /^(New guardrail|Edit .+)$/)),
    ).toBeLessThanOrEqual(1);
    await shot(page, "guardrail-judge", width);
    await form.getByRole("button", { name: "Save guardrail" }).click();
    await expect.poll(() => calls.find((c) => c.method === "PUT")).toBeTruthy();
    const put = calls.find((c) => c.method === "PUT");
    expect(put.body.guardrail.provider).toMatchObject({
      type: "judge",
      evaluator: "ev_help",
      max_tokens: 60,
      on_error: "block",
    });
    expect(put.body.guardrail.mode).toBe("block");
  });

  test(`the trace explorer links to the failure insights at ${width}px`, async ({
    page,
  }) => {
    await setup(page, width, { failure_insights: true });
    await page.goto("/ui/#/traces?range=24h");
    const link = page.getByRole("link", { name: "Failure insights" });
    await expect(link).toBeVisible();
    await expect(link).toHaveAttribute(
      "href",
      /^#\/analytics\?tab=Insights&from=.*&to=/,
    );
    expectNoOverflow(await overflow(page, [".traces-head"]));
  });
}

test("with the flags off there is no Insights tab, no route experiments and no judge type", async ({
  page,
}) => {
  await setup(page, 1440);
  await page.goto("/ui/#/analytics?tab=Insights");
  await expect(page.getByRole("tab", { name: "Usage" })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  await expect(page.getByRole("tab", { name: "Insights" })).toHaveCount(0);
  await navigate(page, "Evals");
  await expect(
    page.getByRole("tab", { name: /Route experiments/ }),
  ).toHaveCount(0);
  await navigate(page, "Guardrails");
  await page.getByRole("button", { name: "Create guardrail" }).click();
  const form = formDialog(page, /^(New guardrail|Edit .+)$/);
  await form.getByLabel("Check with an external service (blocks)").check();
  await expect(
    form.getByLabel("Guardrail service").locator("option[value='judge']"),
  ).toHaveCount(0);
});
