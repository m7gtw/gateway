import { test, expect } from "./audited.mjs";
import {
  chooseRowAction,
  modelRow,
  fixtures,
  openRequestLogFilters,
} from "./fixtures.mjs";

async function mock(page, inspection) {
  const reads = [];
  const config = structuredClone(fixtures.config);
  config.features.end_user_tracking = true;
  config.features.request_timing = true;
  config.features.request_log_live_tail = true;
  config.features.request_log_columns = true;
  config.features.session_tracking = true;
  config.features.analytics_rollups = true;
  if (inspection) {
    config.features.request_journey = true;
    config.features.span_store = true;
  }
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    reads.push({ path, query: Object.fromEntries(url.searchParams) });
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "c" };
    else if (path === "/config") data = config;
    else if (
      inspection &&
      path === `/requests/${fixtures.event.request_id}/journey`
    )
      data = inspection.journey;
    else if (inspection && path === `/traces/${fixtures.event.trace_id}`)
      data = inspection.trace;
    else if (path === "/logs")
      data = {
        items: [
          {
            ...fixtures.event,
            end_user: "alice",
            ttfb_ms: 87,
            session_id: "run-42",
            attempts: 2,
          },
        ],
        has_more: false,
        next_offset: 0,
      };
    else if (path === "/analytics")
      data = {
        ...fixtures.report,
        by_end_user: [
          { ...fixtures.report.by_model[0], name: "alice", requests: 3 },
        ],
      };
    else if (path === "/sessions/run-42")
      data = {
        session_id: "run-42",
        requests: 3,
        errors: 1,
        first_at: "2026-10-25T10:00:00Z",
        last_at: "2026-10-25T10:00:42Z",
        duration_ms: 900,
        input_tokens: 30,
        output_tokens: 12,
        models: ["chat-default"],
        keys: 1,
        end_users: ["alice"],
      };
    else if (path === "/analytics/rollups")
      data = {
        days: [
          {
            day: "2026-10-25",
            requests: 12,
            errors: 1,
            input_tokens: 30,
            output_tokens: 9,
            duration_ms_sum: 100,
          },
        ],
        by_model: [],
        missing_days: ["2026-10-24"],
        built_at: "2026-10-25T10:00:00Z",
      };
    else if (path === "/price-book")
      data = { version: 1, source: "yaml", prices: config.price_book };
    else if (path === "/pricing") data = { items: [] };
    return route.fulfill({ json: data });
  });
  await page.clock.install();
  await page.goto("/ui/");
  return { reads };
}

async function open(page, label, heading = label) {
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: label, exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName(heading);
}

test("end user filter and columns reach the log query and table", async ({
  page,
}) => {
  const { reads } = await mock(page);
  await open(page, "Logs", "Request logs");
  const form = await openRequestLogFilters(page);
  await form
    .getByRole("textbox", { name: "End user", exact: true })
    .fill("alice");
  await form
    .getByRole("button", { name: "Apply filters", exact: true })
    .click();
  await expect
    .poll(() => reads.filter((r) => r.path === "/logs").at(-1)?.query.end_user)
    .toBe("alice");
  await page.getByText(/^Columns · \d+ selected$/).click();
  await page
    .getByRole("checkbox", { name: "Show End user column", exact: true })
    .check();
  await page
    .getByRole("checkbox", {
      name: "Show Time to first byte column",
      exact: true,
    })
    .check();
  await expect(page.locator("table")).toContainText("alice");
  await expect(page.locator("table")).toContainText("87 ms");
});

test("live tail refreshes the first page only while visible", async ({
  page,
}) => {
  const { reads } = await mock(page);
  await open(page, "Logs", "Request logs");
  const logs = () => reads.filter((r) => r.path === "/logs").length;
  await expect.poll(logs).toBeGreaterThan(0);
  const before = logs();
  await page.clock.runFor(11000);
  expect(logs()).toBe(before);
  await page.getByRole("button", { name: "Live tail" }).click();
  await expect(page.getByRole("button", { name: "Live" })).toHaveAttribute(
    "aria-pressed",
    "true",
  );
  await page.clock.runFor(11000);
  await expect.poll(logs).toBeGreaterThanOrEqual(before + 2);
  await page.getByRole("button", { name: "Live" }).click();
  const stopped = logs();
  await page.clock.runFor(11000);
  expect(logs()).toBe(stopped);
});

test("analytics offers the end user filter and ranking", async ({ page }) => {
  const { reads } = await mock(page);
  await open(page, "Usage");
  await page.getByRole("textbox", { name: "End user" }).fill("alice");
  await page.getByRole("button", { name: /Apply/ }).first().click();
  await expect
    .poll(
      () => reads.filter((r) => r.path === "/analytics").at(-1)?.query.end_user,
    )
    .toBe("alice");
});

test("session filter reaches the query and the column shows it", async ({
  page,
}) => {
  const { reads } = await mock(page);
  await open(page, "Logs", "Request logs");
  const form = await openRequestLogFilters(page);
  await form
    .getByRole("textbox", { name: "Session", exact: true })
    .fill("run-42");
  await form
    .getByRole("button", { name: "Apply filters", exact: true })
    .click();
  await expect
    .poll(
      () => reads.filter((r) => r.path === "/logs").at(-1)?.query.session_id,
    )
    .toBe("run-42");
  await page.getByText(/^Columns · \d+ selected$/).click();
  await page
    .getByRole("checkbox", { name: "Show Session column", exact: true })
    .check();
  await expect(page.locator("table")).toContainText("run-42");
  await page
    .getByRole("checkbox", { name: "Show Attempts column", exact: true })
    .check();
  await expect(page.locator("table td").filter({ hasText: /^2$/ })).toHaveCount(
    1,
  );
});

test("a filtered session shows its summary over the same range", async ({
  page,
}) => {
  const { reads } = await mock(page);
  await open(page, "Logs", "Request logs");
  const form = await openRequestLogFilters(page);
  await form
    .getByRole("textbox", { name: "Session", exact: true })
    .fill("run-42");
  await form
    .getByRole("button", { name: "Apply filters", exact: true })
    .click();
  const card = page.getByRole("region", { name: "Session summary" });
  await expect(card).toContainText("3 · 1 errors");
  await expect(card).toContainText("42 s");
  await expect(card).toContainText("chat-default");
  const call = reads.filter((r) => r.path === "/sessions/run-42").at(-1);
  expect(call.query.from).toBeTruthy();
  expect(call.query.to).toBeTruthy();
});

test("clicking a session value filters the logs to it", async ({ page }) => {
  const { reads } = await mock(page);
  await open(page, "Logs", "Request logs");
  await page.getByText(/^Columns · \d+ selected$/).click();
  await page
    .getByRole("checkbox", { name: "Show Session column", exact: true })
    .check();
  await page.getByRole("button", { name: "Show only run-42" }).click();
  await expect
    .poll(
      () => reads.filter((r) => r.path === "/logs").at(-1)?.query.session_id,
    )
    .toBe("run-42");
  await expect(
    page.getByRole("textbox", { name: "Session", exact: true }),
  ).toHaveValue("run-42");
  await expect(
    page.getByRole("region", { name: "Session summary" }),
  ).toBeVisible();
});

test("analytics shows daily rollups and names days not built", async ({
  page,
}) => {
  const { reads } = await mock(page);
  await open(page, "Usage");
  await page
    .locator("summary")
    .getByText("Analytics storage and coverage", { exact: true })
    .click();
  const panel = page.getByRole("region", { name: "Daily rollups" });
  await expect(panel).toContainText("2026-10-25");
  await expect(panel).toContainText("1 day(s) not built");
  const call = reads.filter((r) => r.path === "/analytics/rollups").at(-1);
  expect(call.query.from).toMatch(/^\d{4}-\d{2}-\d{2}$/);
});

test("the request drawer opens attempts and guardrails from its own trace spans", async ({
  page,
}) => {
  const event = { ...fixtures.event, attempts: 2 };
  const span = {
    request_id: event.request_id,
    duration_us: 8500,
    status: "ok",
  };
  const root = { ...span, span_id: "request", kind: "request" };
  const attempt = {
    ...span,
    parent_span_id: root.span_id,
    kind: "provider_attempt",
    provider: "backup",
    provider_model: "upstream-chat",
  };
  const guardrail = {
    ...span,
    parent_span_id: root.span_id,
    kind: "guardrail",
    attributes: {
      guardrail: "pii-filter",
      stage: "input",
      outcome: "masked",
      mode: "block",
      findings: 2,
    },
  };
  await mock(page, {
    journey: {
      request_id: event.request_id,
      event,
      events: [event],
      stages: [],
      gaps: [],
      trace: { trace_id: event.trace_id, related: [] },
      stored_trace: { trace_id: event.trace_id, span_id: root.span_id },
      upstream_sends: [
        {
          attempt: 1,
          provider: "primary",
          model: "upstream-chat",
          status: 429,
          outcome: "provider_error",
          final: false,
        },
      ],
    },
    trace: {
      spans: [
        root,
        {
          ...attempt,
          span_id: "attempt",
          attempt: 2,
          http_status: 200,
          attributes: { outcome: "answered", wire_api: "chat" },
          events: [{ name: "fallback", attributes: { reason: "http_429" } }],
        },
        { ...guardrail, span_id: "guardrail" },
        {
          ...guardrail,
          parent_span_id: "old-request",
          span_id: "unrelated",
          attributes: { guardrail: "earlier-check" },
        },
      ],
    },
  });
  await open(page, "Logs", "Request logs");
  await page
    .getByRole("button", { name: `Open request ${event.request_id}` })
    .click();
  const drawer = page.getByRole("dialog", { name: "Request details" });
  const attempts = drawer.getByRole("region", { name: "Upstream attempts" });
  const first = attempts.locator("details").filter({ hasText: "Attempt 1" });
  await expect(first).toContainText("HTTP 429");
  await expect(first).toContainText("Latency not recorded");
  const second = attempts.locator("details").filter({ hasText: "Attempt 2" });
  await expect(second).toContainText("backup / upstream-chat");
  await expect(second).toContainText("8.5 ms");
  await expect(second).toContainText("Fallback");
  await second.locator("summary").click();
  await expect(second.getByText("Upstream API")).toBeVisible();
  const guards = drawer.getByRole("region", { name: "Guardrail outcomes" });
  await expect(guards).not.toContainText("earlier-check");
  const outcome = guards.locator("summary");
  await expect(outcome).toContainText("input");
  await expect(outcome).toContainText("masked");
  await expect(outcome).toContainText("2 findings");
  await outcome.click();
  await expect(guards.getByText("Enforcement")).toBeVisible();
});

test("a saved model test marks its returned request ID in Logs", async ({
  page,
}) => {
  await mock(page);
  await page.route("**/api/v1/admin/models/chat-default/test", (route) =>
    route.fulfill({
      json: {
        ok: true,
        status: 200,
        latency_ms: 12,
        provider: "openai",
        request_id: fixtures.event.request_id,
      },
    }),
  );
  await open(page, "Model catalog");
  await chooseRowAction(
    page,
    modelRow(page, "chat-default"),
    "Test chat-default",
  );
  await expect(
    page.getByText("Connected · 12 ms · openai", { exact: true }),
  ).toBeVisible();
  await open(page, "Logs", "Request logs");
  const matching = page.getByRole("row").filter({
    has: page.getByRole("button", {
      name: `Open request ${fixtures.event.request_id}`,
      exact: true,
    }),
  });
  await expect(matching.getByText("Test call", { exact: true })).toBeVisible();
});
