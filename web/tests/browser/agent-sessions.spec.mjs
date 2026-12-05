import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// The agent session graph under the session filter. Every link
// is labelled observed (seen by the gateway) or asserted (declared by the
// client); child sessions open through the same filter, and a session
// outside the viewer's teams answers like a missing one.

const session = "run-checkout-7";
const at = fixtures.event.at;

function step(index, extra = {}) {
  return {
    index,
    kind: "model_call",
    at,
    offset_ms: index * 40,
    request_id: `agent-step-${index}`,
    trace_id: fixtures.event.trace_id,
    span_id: `${index}`.padStart(16, "a"),
    parent_span_id: null,
    key_id: fixtures.event.key_id,
    principal: fixtures.event.principal,
    operation: "chat",
    model: "chat-default",
    provider: "openai",
    status: 200,
    outcome: "success",
    duration_ms: 30,
    input_tokens: 12,
    output_tokens: 4,
    finish_reasons: ["stop"],
    tool_requested: false,
    tool_name: null,
    tool_server: null,
    agent_id: "planner",
    turn_id: "turn-1",
    agent_context_recorded: true,
    ...extra,
  };
}

const graph = {
  session_id: session,
  observed_at: at,
  from: at,
  to: at,
  parent_sessions: [
    { session_id: "run-root", basis: "asserted", visible: false },
  ],
  parent_sessions_truncated: false,
  child_sessions: [
    {
      session_id: "run-research",
      basis: "asserted",
      steps: 3,
      first_at: at,
      last_at: at,
    },
  ],
  child_sessions_truncated: false,
  agents: [
    {
      id: "planner",
      basis: "asserted",
      steps: [0, 1, 2],
      first_at: at,
      last_at: at,
    },
  ],
  turns: [
    {
      id: "turn-1",
      basis: "asserted",
      steps: [0, 1, 2],
      first_at: at,
      last_at: at,
    },
  ],
  traces: [
    {
      id: fixtures.event.trace_id,
      basis: "observed",
      steps: [0, 1, 2, 3],
      first_at: at,
      last_at: at,
    },
  ],
  steps: [
    step(0, { finish_reasons: ["tool_calls"], tool_requested: true }),
    step(1, {
      kind: "tool_call",
      operation: "mcp",
      model: "",
      provider: null,
      tool_name: "lookup",
      tool_server: "kb",
      input_tokens: null,
      output_tokens: null,
      finish_reasons: [],
    }),
    step(2, { parent_span_id: `${0}`.padStart(16, "a") }),
    step(3, {
      turn_id: null,
      agent_id: null,
      status: 502,
      outcome: "server_error",
      agent_context_recorded: false,
    }),
  ],
  steps_truncated: false,
  edges: [
    { from: 0, to: 1, relation: "same_turn_next", basis: "asserted" },
    { from: 0, to: 2, relation: "caused_by_span", basis: "observed" },
    { from: 1, to: 2, relation: "same_turn_next", basis: "asserted" },
  ],
  totals: {
    steps: 4,
    model_calls: 3,
    tool_calls: 1,
    errors: 1,
    duration_ms: 120,
    input_tokens: 36,
    output_tokens: null,
    input_reported_steps: 3,
    output_reported_steps: 0,
    child_sessions: 1,
    truncated: false,
    includes_child_sessions: false,
  },
  gaps: [
    {
      code: "bodies_not_recorded",
      stage: "",
      message:
        "Prompts, answers, tool arguments and tool results are never recorded.",
    },
    {
      code: "agent_context_missing",
      stage: "",
      message: "Some requests have no agent context.",
    },
  ],
  basis: {},
};

async function setup(
  page,
  { width = 1440, enabled = true, answers = {} } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.session_tracking = true;
  config.features.agent_sessions = enabled;
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    calls.push(path + url.search);
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/logs")
      return route.fulfill({
        json: {
          items: [{ ...fixtures.event, session_id: session }],
          has_more: false,
          next_offset: 0,
        },
      });
    const graphMatch = /^\/sessions\/([^/]+)\/graph$/.exec(path);
    if (graphMatch) {
      const answer = answers[decodeURIComponent(graphMatch[1])];
      if (!answer)
        return route.fulfill({
          status: 404,
          json: {
            error: { code: "session_not_found", message: "Session not found" },
          },
        });
      return route.fulfill(answer);
    }
    const summary = /^\/sessions\/([^/]+)$/.exec(path);
    if (summary)
      return route.fulfill({
        json: {
          session_id: decodeURIComponent(summary[1]),
          requests: 4,
          errors: 1,
          duration_ms: 120,
          input_tokens: 36,
          output_tokens: 12,
          models: ["chat-default"],
          keys: 1,
          end_users: [],
        },
      });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  return calls;
}

async function openSession(page, id) {
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Logs", exact: true })
    .click();
  const field = page.getByLabel("Session", { exact: true });
  if (!(await field.isVisible())) {
    const more = page.getByRole("button", { name: /filters/i }).first();
    if (await more.isVisible()) await more.click();
  }
  await field.fill(id);
  await field.press("Enter");
}

for (const width of [1440, 390])
  test(`agent graph separates observed and asserted links at ${width}px`, async ({
    page,
  }) => {
    const calls = await setup(page, {
      width,
      answers: {
        [session]: { json: graph },
        "run-research": {
          json: { ...graph, session_id: "run-research", child_sessions: [] },
        },
      },
    });
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await openSession(page, session);
    const region = page.getByRole("region", { name: "Agent session graph" });
    await region.getByRole("button", { name: "Show agent graph" }).click();
    await expect(region.getByText("Turn turn-1")).toBeVisible();
    await expect(region.getByText("Tool lookup")).toBeVisible();
    await expect(region.getByText(/continues trace of #1/)).toBeVisible();
    await expect(region.locator(".agent-basis-observed").first()).toBeVisible();
    await expect(region.getByText("no agent context recorded")).toBeVisible();
    await expect(region.getByText(/child sessions not included/)).toBeVisible();
    // Unreported output tokens read as unknown, never as zero.
    await expect(region.getByText("36 / unknown")).toBeVisible();
    // A parent this viewer cannot read is shown as text, never as a link.
    await expect(region.getByRole("button", { name: "run-root" })).toHaveCount(
      0,
    );
    await expect(region.getByText("run-root")).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true);
    // A child session opens through the session filter.
    await region.getByRole("button", { name: /run-research/ }).click();
    await expect(page.getByLabel("Session", { exact: true })).toHaveValue(
      "run-research",
    );
    expect(
      calls.some((c) => c.startsWith("/sessions/run-checkout-7/graph")),
    ).toBe(true);
  });

test("a session outside the viewer's teams says so without detail", async ({
  page,
}) => {
  await setup(page, { width: 390 });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  await openSession(page, session);
  const region = page.getByRole("region", { name: "Agent session graph" });
  await region.getByRole("button", { name: "Show agent graph" }).click();
  await expect(region.getByRole("alert")).toHaveText(
    "No step of this session is visible to you in this range.",
  );
  await expect(region.locator(".agent-step")).toHaveCount(0);
});

test("a storage failure is shown, not an empty graph", async ({ page }) => {
  await setup(page, {
    answers: {
      [session]: {
        status: 503,
        json: {
          error: {
            code: "storage_unavailable",
            message: "Agent session graph unavailable",
          },
        },
      },
    },
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  await openSession(page, session);
  const region = page.getByRole("region", { name: "Agent session graph" });
  await region.getByRole("button", { name: "Show agent graph" }).click();
  await expect(region.getByRole("alert")).toHaveText(
    "Agent session graph unavailable",
  );
});

test("with agent_sessions off there is no graph and no request for it", async ({
  page,
}) => {
  const calls = await setup(page, { enabled: false });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  await openSession(page, session);
  await expect(
    page.getByRole("region", { name: "Session summary" }),
  ).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Agent session graph" }),
  ).toHaveCount(0);
  expect(calls.some((c) => c.includes("/graph"))).toBe(false);
});
