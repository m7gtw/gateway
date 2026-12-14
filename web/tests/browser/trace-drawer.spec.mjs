import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// The span store's trace drawer, reached from the request log
// (row button and request drawer) and from the journey; the span store
// panel on the request log page. Geometry is checked at 1440 and 390 px:
// the drawer and its tree never overflow, the span panel sits beside the
// tree on a wide screen and under it on a phone.

const traceID = fixtures.event.trace_id;
const at = (ms) => new Date(Date.parse(fixtures.event.at) + ms).toISOString();
const base = {
  trace_id: traceID,
  trace_source: "caller",
  request_id: fixtures.event.request_id,
  origin: "app",
  written_at: at(2000),
};
const spans = [
  {
    ...base,
    span_id: "aaaaaaaaaaaaaaa1",
    parent_span_id: "00f067aa0ba902b7",
    kind: "request",
    subkind: "chat",
    name: "POST /v1/chat/completions",
    started_at: at(0),
    duration_us: 912345,
    status: "ok",
    http_status: 200,
    model: "chat-flaky",
    provider: "openai-backup",
    input_tokens: 120,
    output_tokens: 40,
    cost_state: "partial",
    cost_usd: "0.00042",
    attributes: {
      route: "POST /v1/chat/completions",
      attempts: 2,
      fell_back: true,
    },
  },
  {
    ...base,
    span_id: "aaaaaaaaaaaaaaa2",
    parent_span_id: "aaaaaaaaaaaaaaa1",
    kind: "routing",
    name: "route chat-flaky",
    started_at: at(1),
    duration_us: 84,
    status: "ok",
    cost_state: "none",
    attributes: {
      strategy: "ordered",
      candidates: 2,
      chosen_target: "openai-primary",
    },
  },
  {
    ...base,
    span_id: "aaaaaaaaaaaaaaa3",
    parent_span_id: "aaaaaaaaaaaaaaa1",
    kind: "provider_attempt",
    name: "provider.attempt openai-primary gpt-4o-mini-with-a-very-long-provider-model-name",
    attempt: 1,
    started_at: at(2),
    duration_us: 301000,
    status: "error",
    http_status: 500,
    provider: "openai-primary",
    provider_model: "gpt-4o-mini",
    cost_state: "unknown",
    attributes: {
      outcome: "provider_error",
      attempt: 1,
      final: false,
      sent: true,
    },
    events: [
      {
        name: "attempt_failed",
        time: at(303),
        attributes: { outcome: "provider_error", http_status: 500 },
      },
    ],
  },
  {
    ...base,
    span_id: "aaaaaaaaaaaaaaa4",
    parent_span_id: "aaaaaaaaaaaaaaa1",
    kind: "provider_attempt",
    name: "provider.attempt openai-backup gpt-4o-mini",
    attempt: 2,
    started_at: at(305),
    duration_us: 600000,
    status: "ok",
    http_status: 200,
    provider: "openai-backup",
    provider_model: "gpt-4o-mini",
    input_tokens: 120,
    output_tokens: 40,
    cost_state: "known",
    cost_usd: "0.00042",
    attributes: { outcome: "answered", attempt: 2, final: true, sent: true },
  },
];
const trace = {
  trace_id: traceID,
  summary: {
    trace_id: traceID,
    first_at: at(0),
    last_at: at(912),
    root_name: "POST /v1/chat/completions",
    spans: 4,
    requests: 1,
    llm_calls: 2,
    tool_calls: 0,
    errors: 1,
    fell_back: true,
    cache_hits: 0,
    guardrail_flags: 0,
    dropped_spans: 0,
    cost_state: "partial",
    cost_usd: "0.00042",
    input_tokens: 120,
    output_tokens: 40,
    models: ["chat-flaky"],
    origin: "app",
    updated_at: at(2000),
  },
  spans,
  truncated: false,
  retained: false,
  valuation_shown: true,
  links: { logs: "https://logs.example.com/search?q=trace_id:" + traceID },
};
const policy = {
  sample_rate: 1,
  keep_always: ["error", "fallback", "guardrail_flagged", "evaluated"],
  retention_days: 14,
  max_spans_per_request: 64,
  max_spans_per_trace: 2000,
  max_attribute_bytes: 2048,
  caller_trace: "join",
  log_link_template: "",
  apm_link_template: "",
  retained_max_traces: 10000,
};

async function setup(
  page,
  {
    width,
    traces = { [traceID]: trace },
    engine = undefined,
    event = fixtures.event,
    journey = true,
  },
) {
  const options = { engine };
  await page.setViewportSize({ width, height: 900 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    span_store: true,
    request_journey: journey,
    request_logs: true,
    usage_analytics: true,
  });
  const writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/logs")
      return route.fulfill({
        json: { items: [event], has_more: false, next_offset: 0 },
      });
    const traceMatch = /^\/traces\/([0-9a-f]{32})$/.exec(path);
    if (traceMatch) {
      const t = traces[traceMatch[1]];
      return t
        ? route.fulfill({ json: t })
        : route.fulfill({
            status: 404,
            json: {
              error: { code: "trace_not_found", message: "Trace not found" },
            },
          });
    }
    // The request details ask whether the request's spans can be read:
    // Open trace only then, otherwise the reason.
    if (path === `/requests/${fixtures.event.request_id}/trace`)
      return traces[traceID]
        ? route.fulfill({
            json: {
              request_id: fixtures.event.request_id,
              trace_id: traceID,
              span_id: "aaaaaaaaaaaaaaa1",
              source: "database",
            },
          })
        : route.fulfill({
            status: 404,
            json: {
              error: {
                code: "spans_sampled_out",
                message:
                  "The span store sampled this trace out (spans.sample_rate); its request log row and ledger remain",
              },
            },
          });
    if (path === `/requests/${fixtures.event.request_id}/journey`)
      return route.fulfill({
        json: {
          request_id: fixtures.event.request_id,
          permalink: `/#/logs/request/${fixtures.event.request_id}`,
          event,
          events: [event],
          events_truncated: false,
          stages: [{ id: "received", state: "recorded", facts: [] }],
          trace: { trace_id: traceID, related: [], truncated: false },
          gaps: [],
          valuation_shown: true,
          stored_trace: { trace_id: traceID, span_id: "aaaaaaaaaaaaaaa1" },
        },
      });
    if (path === "/span-store/settings") {
      if (route.request().method() !== "GET") {
        writes.push({
          method: route.request().method(),
          body: route.request().postDataJSON(),
        });
        return route.fulfill({ status: 204, body: "" });
      }
      return route.fulfill({
        json: {
          version: 7,
          spans: policy,
          override: null,
          yaml: policy,
          sources: Object.fromEntries(
            Object.keys(policy).map((k) => [k, "default"]),
          ),
          writer: {
            engine: options.engine ?? "database",
            queue_size: 8192,
            batch_size: options.engine === "analytics_store" ? 5000 : 500,
            flush_interval: "1s",
            max_connections: 2,
          },
          writer_sources: {
            engine: options.engine ? "yaml" : "default",
            queue_size: "default",
            batch_size: "default",
            flush_interval: "default",
            max_connections: "default",
          },
          retention_days_applied: 14,
          restart_required: false,
          writer_restart_required: true,
          applies_to: "next_request",
        },
      });
    }
    if (path === "/span-store")
      return route.fulfill({
        json: {
          writer: {
            spans: {
              request: {
                written: 40,
                sampled_out: 0,
                dropped_queue_full: 0,
                dropped_write_failed: 0,
                dropped_trace_limit: 0,
              },
              provider_attempt: {
                written: 52,
                sampled_out: 0,
                dropped_queue_full: 0,
                dropped_write_failed: 0,
                dropped_trace_limit: 0,
              },
            },
            queue_depth: 0,
            queue_size: 8192,
            queued_requests: 40,
            batches: { ok: 12, failed: 0 },
            running: true,
          },
          storage: {
            partitions: [
              {
                name: "gateway_spans_p20261122",
                day: "2026-11-22T00:00:00Z",
                estimated_rows: 120,
              },
            ],
            estimated_spans: 120,
            estimated_traces: 40,
            retained_traces: 0,
          },
          retention_days: 14,
          policy,
          writer_settings: {
            queue_size: 8192,
            batch_size: 500,
            flush_interval: "1s",
            max_connections: 2,
          },
        },
      });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  return writes;
}

async function select(page, name) {
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name, exact: true })
    .click();
}

// geometry measures the drawer: no horizontal overflow of the page, the
// drawer, the tree or a row; every bar inside its track.
async function geometry(page) {
  return page.evaluate(() => {
    const drawer = document.querySelector(".trace-drawer");
    const tree = document.querySelector(".trace-tree");
    const panel = document.querySelector(".trace-panel");
    const rect = (el) => el.getBoundingClientRect().toJSON();
    const overflow = (el) => el.scrollWidth - el.clientWidth;
    const rows = [...document.querySelectorAll(".trace-row")];
    const bars = [...document.querySelectorAll(".trace-bar")].map((track) => {
      const fill = track
        .querySelector(".trace-bar-fill")
        .getBoundingClientRect();
      const t = track.getBoundingClientRect();
      return (
        fill.left >= t.left - 0.5 &&
        fill.right <= t.right + 0.5 &&
        fill.width > 0
      );
    });
    return {
      viewport: window.innerWidth,
      page: document.documentElement.scrollWidth - window.innerWidth,
      drawer: rect(drawer),
      drawerOverflow: overflow(drawer),
      tree: rect(tree),
      treeOverflow: overflow(tree),
      panel: rect(panel),
      rowOverflow: Math.max(...rows.map(overflow)),
      bars,
      names: [...document.querySelectorAll(".trace-name")].map((n) => ({
        clipped: n.scrollWidth > n.clientWidth,
        right: n.getBoundingClientRect().right,
      })),
    };
  });
}

for (const width of [1440, 390])
  test(`trace drawer from the request log at ${width}px`, async ({ page }) => {
    await setup(page, { width });
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Logs");
    await page
      .getByRole("button", {
        name: `Open trace of request ${fixtures.event.request_id}`,
      })
      .click();
    const drawer = page.getByRole("dialog", { name: "Trace" });
    await expect(drawer).toBeVisible();
    const tree = drawer.getByRole("tree", { name: "Spans" });
    await expect(tree.getByRole("treeitem")).toHaveCount(4);
    // Depth: the request is the root, its steps one level in.
    await expect(tree.getByRole("treeitem").first()).toHaveAttribute(
      "aria-level",
      "1",
    );
    await expect(tree.getByRole("treeitem").nth(2)).toHaveAttribute(
      "aria-level",
      "2",
    );
    await expect(drawer.getByText("Fell back", { exact: true })).toBeVisible();
    await expect(drawer.getByText("partial").first()).toBeVisible();
    await expect(
      drawer.getByRole("link", { name: "Open in logs" }),
    ).toHaveAttribute("href", /trace_id:0123456789abcdef/);
    // The failed attempt is marked; choosing it shows its facts.
    const failed = tree
      .getByRole("treeitem")
      .filter({ hasText: "openai-primary" });
    await expect(failed.getByText("Error")).toBeVisible();
    await failed.click();
    const panel = drawer.getByRole("region", { name: "Span details" });
    await expect(panel.getByText("HTTP 500")).toBeVisible();
    await expect(panel.getByText("provider_error").first()).toBeVisible();
    await expect(panel.getByText("Unknown").first()).toBeVisible();
    // Keyboard: down moves to the next span.
    await failed.focus();
    await page.keyboard.press("ArrowDown");
    await expect(tree.getByRole("treeitem").nth(3)).toHaveAttribute(
      "aria-selected",
      "true",
    );
    await expect(panel.getByText("Known")).toBeVisible();
    const g = await geometry(page);
    expect(g.page, "page scrolls sideways").toBeLessThanOrEqual(0);
    expect(g.drawerOverflow, "drawer overflows").toBeLessThanOrEqual(0);
    expect(g.treeOverflow, "tree overflows").toBeLessThanOrEqual(0);
    expect(g.rowOverflow, "a row overflows").toBeLessThanOrEqual(0);
    expect(g.drawer.right).toBeLessThanOrEqual(g.viewport + 0.5);
    expect(g.bars.every(Boolean), "a duration bar leaves its track").toBe(true);
    for (const n of g.names)
      expect(n.right).toBeLessThanOrEqual(g.tree.right + 0.5);
    if (width >= 1440) {
      // Side by side: the panel starts right of the tree, tops aligned.
      expect(g.panel.left).toBeGreaterThanOrEqual(g.tree.right);
      expect(Math.abs(g.panel.top - g.tree.top)).toBeLessThan(2);
      expect(g.drawer.width).toBeGreaterThan(900);
    } else {
      // Stacked: the panel under the tree, both the drawer's width.
      expect(g.panel.top).toBeGreaterThanOrEqual(g.tree.bottom);
      expect(g.drawer.width).toBeLessThanOrEqual(g.viewport + 0.5);
      expect(Math.abs(g.panel.width - g.tree.width)).toBeLessThan(2);
    }
    await page.screenshot({
      path: `test-results/trace-drawer-${width}.png`,
      fullPage: false,
    });
    await drawer.getByRole("button", { name: "Close trace" }).click();
    await expect(drawer).toHaveCount(0);
  });

// An MCP Apps document read (mcp_apps) is a request log row of operation
// mcp_resources_read, and its trace holds the read as a tool span of the
// server with its outcome and size; nothing of the document.
const mcpRead = {
  ...fixtures.event,
  operation: "mcp_resources_read",
  model: "",
  provider: "",
  input_tokens: 0,
  output_tokens: 0,
};
const mcpReadTrace = {
  ...trace,
  summary: {
    ...trace.summary,
    root_name: "POST /v1/mcp/servers/{id}/mcp",
    spans: 2,
    llm_calls: 0,
    tool_calls: 1,
    errors: 0,
    fell_back: false,
    cost_state: "none",
    cost_usd: undefined,
    input_tokens: 0,
    output_tokens: 0,
    models: [],
  },
  spans: [
    {
      ...base,
      span_id: "aaaaaaaaaaaaaaa1",
      parent_span_id: "00f067aa0ba902b7",
      kind: "request",
      subkind: "mcp_resources_read",
      name: "POST /v1/mcp/servers/{id}/mcp",
      started_at: at(0),
      duration_us: 41000,
      status: "ok",
      http_status: 200,
      cost_state: "none",
      attributes: {
        route: "POST /v1/mcp/servers/{id}/mcp",
        operation: "mcp_resources_read",
      },
    },
    {
      ...base,
      span_id: "aaaaaaaaaaaaaaa2",
      parent_span_id: "aaaaaaaaaaaaaaa1",
      kind: "tool",
      name: "resources/read",
      started_at: at(2),
      duration_us: 35000,
      status: "ok",
      http_status: 200,
      cost_state: "none",
      attributes: {
        server: "weather",
        status: 200,
        method: "resources/read",
        outcome: "served",
        bytes: 4096,
      },
    },
  ],
};

for (const width of [1440, 390])
  test(`an MCP Apps document read in the request log and its trace at ${width}px`, async ({
    page,
  }) => {
    await setup(page, {
      width,
      event: mcpRead,
      traces: { [traceID]: mcpReadTrace },
      journey: false,
    });
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Logs");
    const row = page.getByRole("row").filter({ hasText: "checkout-service" });
    await expect(row).toContainText("mcp_resources_read");
    // The request details name the operation.
    await row.click();
    const details = page
      .locator(".drawer")
      .filter({ hasText: "Request details" });
    await expect(details).toContainText("mcp_resources_read");
    await details.getByRole("button", { name: "Close" }).click();
    await page
      .getByRole("button", {
        name: `Open trace of request ${fixtures.event.request_id}`,
      })
      .click();
    const drawer = page.getByRole("dialog", { name: "Trace" });
    const tree = drawer.getByRole("tree", { name: "Spans" });
    await expect(tree.getByRole("treeitem")).toHaveCount(2);
    const read = tree
      .getByRole("treeitem")
      .filter({ hasText: "resources/read" });
    await expect(read).toHaveAttribute("aria-level", "2");
    await read.click();
    const panel = drawer.getByRole("region", { name: "Span details" });
    await expect(panel.getByText("served").first()).toBeVisible();
    await expect(panel.getByText("4096").first()).toBeVisible();
    await expect(panel.getByText("weather").first()).toBeVisible();
    const g = await geometry(page);
    expect(g.page, "page scrolls sideways").toBeLessThanOrEqual(0);
    expect(g.treeOverflow, "tree overflows").toBeLessThanOrEqual(0);
  });

for (const width of [1440, 390])
  test(`trace drawer from the journey at ${width}px`, async ({ page }) => {
    await setup(page, { width });
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Logs");
    await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
    const journey = page.getByRole("region", { name: "Request journey" });
    await expect(journey).toBeVisible();
    await journey.getByRole("button", { name: "Open trace" }).click();
    const drawer = page.getByRole("dialog", { name: "Trace" });
    await expect(drawer).toBeVisible();
    // Opened on the request's own span.
    await expect(drawer.getByRole("treeitem").first()).toHaveAttribute(
      "aria-selected",
      "true",
    );
    await expect(
      drawer
        .getByRole("region", { name: "Span details" })
        .getByText("POST /v1/chat/completions")
        .first(),
    ).toBeVisible();
    const g = await geometry(page);
    expect(g.page).toBeLessThanOrEqual(0);
    expect(g.drawerOverflow).toBeLessThanOrEqual(0);
    // The request drawer's own button opens the same trace.
    await drawer.getByRole("button", { name: "Close trace" }).click();
    await page
      .getByRole("button", { name: "Open trace", exact: true })
      .last()
      .click();
    await expect(page.getByRole("dialog", { name: "Trace" })).toBeVisible();
  });

test("a trace with no stored spans says why, without detail", async ({
  page,
}) => {
  await setup(page, { width: 390, traces: {} });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  await select(page, "Logs");
  await page
    .getByRole("button", {
      name: `Open trace of request ${fixtures.event.request_id}`,
    })
    .click();
  await expect(
    page.getByRole("dialog", { name: "Trace" }).getByRole("alert"),
  ).toContainText("stored no spans of this trace");
});

// The drawer names the trace type with a legend of the kinds
// present and shows a span's events; request details offer a trace only
// when its spans can be read, otherwise the reason; the span store panel
// names each setting's source.
for (const width of [1440, 390])
  test(`trace type, legend, events and setting sources at ${width}px`, async ({
    page,
  }) => {
    await setup(page, { width });
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Logs");
    await page
      .getByRole("button", {
        name: `Open trace of request ${fixtures.event.request_id}`,
      })
      .click();
    const drawer = page.getByRole("dialog", { name: "Trace" });
    await expect(drawer.locator(".trace-type")).toHaveText("Single request");
    await expect(
      drawer.getByRole("list", { name: "Span kinds" }).getByRole("listitem"),
    ).toHaveText(["Request", "Routing", "Provider attempt"]);
    await drawer.getByText(/provider\.attempt openai-primary/).click();
    const events = drawer.getByRole("region", { name: "Span events" });
    await expect(events).toContainText("Attempt failed");
    await expect(events).toContainText("http status: 500");
    const g = await geometry(page);
    expect(g.page).toBeLessThanOrEqual(0);
    expect(g.drawerOverflow).toBeLessThanOrEqual(0);
    await drawer.getByRole("button", { name: "Close trace" }).click();
    const panel = page.locator(".span-store-panel");
    await panel.locator("summary").click();
    await expect(panel.locator(".span-setting-source").first()).toHaveText(
      "default",
    );
    await expect(panel.locator("summary")).toContainText("kept 14 days");
  });

test("request details without readable spans give the reason, not a trace", async ({
  page,
}) => {
  await setup(page, { width: 390, traces: {} });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  await select(page, "Logs");
  await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
  await expect(page.locator(".trace-absent")).toContainText(
    "Spans sampled out",
  );
  // The request details' own trace button (the journey mock here still
  // names a stored trace, so its button stays).
  await expect(page.locator("button.trace-open")).toHaveCount(0);
});

for (const width of [1440, 390])
  test(`span store panel saves the whole policy at ${width}px`, async ({
    page,
  }) => {
    const writes = await setup(page, { width });
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Logs");
    const panel = page.locator(".span-store-panel");
    await panel.locator("summary").click();
    await expect(panel.locator(".span-store-writer")).toContainText(
      "queue 8,192 requests",
    );
    await expect(panel.locator(".span-store-writer")).toContainText(
      "spans stored in the database",
    );
    await expect(panel.locator(".span-store-writer")).toContainText(
      "2 connections",
    );
    await panel.getByLabel("Sample rate (0–1)").fill("0.25");
    await panel.getByLabel("Caller trace ids").selectOption("link");
    await panel.getByLabel("Captured for live evaluation").uncheck();
    await panel.getByRole("button", { name: "Save policy" }).click();
    await expect(panel.getByRole("status")).toContainText(
      "applies from the next request",
    );
    expect(writes).toHaveLength(1);
    expect(writes[0].method).toBe("PUT");
    expect(writes[0].body.version).toBe(7);
    expect(writes[0].body.spans).toEqual({
      ...policy,
      sample_rate: 0.25,
      caller_trace: "link",
      keep_always: ["error", "fallback", "guardrail_flagged"],
    });
    const overflow = await page.evaluate(() => {
      const p = document.querySelector(".span-store-panel");
      return {
        page: document.documentElement.scrollWidth - window.innerWidth,
        panel: p.scrollWidth - p.clientWidth,
      };
    });
    expect(overflow.page).toBeLessThanOrEqual(0);
    expect(overflow.panel).toBeLessThanOrEqual(0);
  });

for (const width of [1440, 390])
  test(`span store panel names the analytics store engine at ${width}px`, async ({
    page,
  }) => {
    await setup(page, { width, engine: "analytics_store" });
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Logs");
    const panel = page.locator(".span-store-panel");
    await expect(panel.locator("summary")).toContainText(
      "daily partitions of the analytics store",
    );
    await panel.locator("summary").click();
    const writer = panel.locator(".span-store-writer");
    await expect(writer).toContainText("spans stored in the analytics store");
    await expect(writer).toContainText("batches of 5,000 spans");
    await expect(writer).not.toContainText("connections");
    await expect(writer.locator('[data-source="yaml"]')).toHaveCount(1);
    const overflow = await page.evaluate(() => {
      const p = document.querySelector(".span-store-panel");
      return {
        page: document.documentElement.scrollWidth - window.innerWidth,
        panel: p.scrollWidth - p.clientWidth,
      };
    });
    expect(overflow.page).toBeLessThanOrEqual(0);
    expect(overflow.panel).toBeLessThanOrEqual(0);
  });

// The request span says whether its
// content was kept and for what, in words; the span never holds content.
for (const width of [1440, 390])
  test(`the request span shows its capture state at ${width}px`, async ({
    page,
  }) => {
    const captured = structuredClone(trace);
    Object.assign(captured.spans[0].attributes, {
      capture_state: "evaluation",
      capture_id: "cc_0123456789abcdef0123456789abcdef",
    });
    await setup(page, { width, traces: { [traceID]: captured } });
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Logs");
    await page
      .getByRole("button", {
        name: `Open trace of request ${fixtures.event.request_id}`,
      })
      .click();
    const drawer = page.getByRole("dialog", { name: "Trace" });
    await drawer.getByRole("treeitem").first().click();
    await expect(drawer.getByText("Captured for evaluation")).toBeVisible();
    await expect(
      drawer.getByText("cc_0123456789abcdef0123456789abcdef"),
    ).toBeVisible();
    await expect(drawer.getByText("capture state")).toHaveCount(0);
    const g = await geometry(page);
    expect(g.page).toBeLessThanOrEqual(0);
    expect(g.drawerOverflow).toBeLessThanOrEqual(0);
  });

// The request span shows the shape of
// the conversation in words, never as a raw object and never any text.
for (const width of [1440, 390])
  test(`the request span shows its structural items at ${width}px`, async ({
    page,
  }) => {
    const shaped = structuredClone(trace);
    Object.assign(shaped.spans[0].attributes, {
      structure: {
        messages: 40,
        roles: "suatuatuatuatuatuatuatuatuatuatuat+",
        role_counts: { system: 1, user: 13, assistant: 13, tool: 13 },
        tools_declared: 3,
        tool_names: [
          "lookup_customer_with_a_long_name_0123456789",
          "search",
          "zoom_in",
        ],
        tool_calls: 13,
        tool_call_names: ["search"],
        attachments: { image: 2, audio: 1 },
        tokens: { input: 1200, output: 300, cached_input: 800, reasoning: 64 },
      },
    });
    await setup(page, { width, traces: { [traceID]: shaped } });
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Logs");
    await page
      .getByRole("button", {
        name: `Open trace of request ${fixtures.event.request_id}`,
      })
      .click();
    const drawer = page.getByRole("dialog", { name: "Trace" });
    await drawer.getByRole("treeitem").first().click();
    await expect(drawer).toContainText("40 messages: system → user");
    await expect(drawer).toContainText(
      "3 (lookup_customer_with_a_long_name_0123456789, search, zoom_in)",
    );
    await expect(drawer).toContainText("13 (search)");
    await expect(drawer).toContainText("2 image, 1 audio");
    await expect(drawer).toContainText("cached input 800");
    // The object itself is not dumped beside its rows.
    await expect(drawer.getByText("role_counts")).toHaveCount(0);
    await expect(drawer.getByText('"messages"')).toHaveCount(0);
    const g = await geometry(page);
    expect(g.page).toBeLessThanOrEqual(0);
    expect(g.drawerOverflow).toBeLessThanOrEqual(0);
  });
