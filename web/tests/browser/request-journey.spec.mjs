import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// The request drawer's journey comes from the server — stages,
// recording gaps, related trace requests and a permalink that asks the
// server again with the viewer's session.

const related = {
  at: fixtures.event.at,
  request_id: "request_child_0123456789abcdef",
  operation: "embeddings",
  model: "embed-default",
  status: 502,
  duration_ms: 40,
};

function journeyFor(event, extra = {}) {
  return {
    request_id: event.request_id,
    permalink: `/#/logs/request/${event.request_id}`,
    event,
    events: [event],
    events_truncated: false,
    stages: [
      {
        id: "received",
        state: "recorded",
        facts: [
          { name: "principal", value: event.principal },
          { name: "team", value: event.team },
        ],
      },
      { id: "admission", state: "passed", facts: [] },
      {
        id: "routing",
        state: "recorded",
        facts: [{ name: "model", value: event.model }],
      },
      {
        id: "upstream",
        state: event.status >= 400 ? "failed" : "recorded",
        facts: [{ name: "provider", value: event.provider }],
      },
      {
        id: "response",
        state: event.status >= 400 ? "failed" : "succeeded",
        facts: [{ name: "status", value: String(event.status) }],
      },
    ],
    trace: { trace_id: event.trace_id, related: [], truncated: false },
    gaps: [
      {
        code: "attempt_detail_not_persisted",
        stage: "upstream",
        message: "Only the number of upstream attempts is stored.",
      },
      {
        code: "attempts_not_recorded",
        stage: "upstream",
        message: "The number of upstream attempts was not recorded.",
      },
    ],
    valuation_shown: false,
    ...extra,
  };
}

async function setup(page, { width = 1440, journey = true, answers = {} }) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.features.request_journey = journey;
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    calls.push(path);
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/logs")
      return route.fulfill({
        json: { items: [fixtures.event], has_more: false, next_offset: 0 },
      });
    const match = /^\/requests\/([^/]+)\/journey$/.exec(path);
    if (match) {
      const answer = answers[decodeURIComponent(match[1])];
      if (!answer)
        return route.fulfill({
          status: 404,
          json: {
            error: { code: "request_not_found", message: "Request not found" },
          },
        });
      if (answer.delay) await new Promise((r) => setTimeout(r, answer.delay));
      const { delay, ...response } = answer;
      return route.fulfill(response);
    }
    return route.fulfill({ json: { data: [], items: [] } });
  });
  return calls;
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

const childEvent = {
  ...fixtures.event,
  request_id: related.request_id,
  operation: related.operation,
  model: related.model,
  status: 502,
};

for (const width of [1440, 390])
  test(`journey stages, gaps and related trace at ${width}px`, async ({
    page,
  }) => {
    await setup(page, {
      width,
      answers: {
        [fixtures.event.request_id]: {
          json: journeyFor(fixtures.event, {
            trace: {
              trace_id: fixtures.event.trace_id,
              related: [related],
              truncated: false,
            },
          }),
        },
        [related.request_id]: { json: journeyFor(childEvent) },
      },
    });
    await page.goto("/ui/");
    await page.locator(".app-shell").waitFor();
    await select(page, "Logs");
    await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
    const panel = page.getByRole("region", { name: "Request journey" });
    await expect(panel).toBeVisible();
    await expect(panel.getByText("Upstream provider")).toBeVisible();
    await expect(panel.getByText("Succeeded")).toBeVisible();
    await expect(
      panel.getByText(/Not recorded: The number of upstream attempts/),
    ).toBeVisible();
    await expect(page.getByText("Gateway routing")).toHaveCount(0);
    await expect(
      panel.getByRole("button", { name: "Copy link" }),
    ).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true);
    // A related request opens its own journey through the server.
    await panel.getByRole("button", { name: related.request_id }).click();
    await expect(
      page
        .getByRole("region", { name: "Request journey" })
        .getByText("Failed")
        .first(),
    ).toBeVisible();
    await expect(page.locator(".detail code").first()).toHaveText(
      related.request_id,
    );
  });

test("a permalink opens the journey after sign-in and closes back to logs", async ({
  page,
}) => {
  const calls = await setup(page, {
    answers: {
      [fixtures.event.request_id]: { json: journeyFor(fixtures.event) },
    },
  });
  await page.goto(`/ui/#/logs/request/${fixtures.event.request_id}`);
  await page.locator(".app-shell").waitFor();
  await expect(
    page.getByRole("region", { name: "Request journey" }),
  ).toBeVisible();
  expect(page.url()).toContain(`#/logs/request/${fixtures.event.request_id}`);
  await page.getByRole("button", { name: "Close" }).click();
  await expect(page).toHaveURL(/#\/logs$/);
  expect(
    calls.filter((c) => c === `/requests/${fixtures.event.request_id}/journey`)
      .length,
  ).toBeGreaterThanOrEqual(1);
});

test("a permalink outside the viewer's access says so without detail", async ({
  page,
}) => {
  await setup(page, { width: 390 });
  await page.goto("/ui/#/logs/request/request_foreign_0123456789abcdef");
  await page.locator(".app-shell").waitFor();
  await expect(
    page.getByRole("alert").filter({
      hasText: "No request with this ID is visible to you.",
    }),
  ).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Request journey" }),
  ).toHaveCount(0);
});

test("a storage failure is shown, not an empty journey", async ({ page }) => {
  await setup(page, {
    answers: {
      [fixtures.event.request_id]: {
        status: 503,
        json: {
          error: {
            code: "storage_unavailable",
            message: "Request journey unavailable",
          },
        },
      },
    },
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  await select(page, "Logs");
  await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
  await expect(
    page.getByRole("alert").filter({ hasText: "Request journey unavailable" }),
  ).toBeVisible();
});

test("with request_journey off the drawer keeps the static sketch", async ({
  page,
}) => {
  const calls = await setup(page, { journey: false });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  await select(page, "Logs");
  await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
  await expect(page.getByText("Gateway routing")).toBeVisible();
  expect(calls.some((c) => c.endsWith("/journey"))).toBe(false);
});

test("a late related-request answer never reopens a closed drawer", async ({
  page,
}) => {
  await setup(page, {
    answers: {
      [fixtures.event.request_id]: {
        json: journeyFor(fixtures.event, {
          trace: {
            trace_id: fixtures.event.trace_id,
            related: [related],
            truncated: false,
          },
        }),
      },
      [related.request_id]: { delay: 800, json: journeyFor(childEvent) },
    },
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  await select(page, "Logs");
  await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
  const panel = page.getByRole("region", { name: "Request journey" });
  await panel.getByRole("button", { name: related.request_id }).click();
  await page.getByRole("button", { name: "Close" }).click();
  await page.waitForTimeout(1300);
  await expect(
    page.getByRole("heading", { name: "Request details", exact: true }),
  ).toHaveCount(0);
});

for (const width of [1440, 390])
  test(`journey lists each provider send of a retried request at ${width}px`, async ({
    page,
  }) => {
    const journey = journeyFor(fixtures.event, {
      gaps: [
        {
          code: "attempt_timing_not_persisted",
          stage: "upstream",
          message:
            "Each provider send's target, outcome and status is stored; its timing is not.",
        },
      ],
      upstream_sends: [
        {
          attempt: 1,
          provider: "openai-primary",
          model: "gpt-upstream",
          outcome: "provider_error",
          status: 503,
          final: false,
          valuation_state: "known",
          amount_usd: "0",
        },
        {
          attempt: 2,
          provider: "openai-fallback",
          model: "gpt-upstream",
          outcome: "answered",
          status: 200,
          final: true,
          valuation_state: "known",
          amount_usd: "0.0021",
          input_tokens: 120,
          output_tokens: 40,
        },
      ],
    });
    await setup(page, {
      width,
      answers: { [fixtures.event.request_id]: { json: journey } },
    });
    await page.goto(`/ui/#/logs/request/${fixtures.event.request_id}`);
    await page.locator(".app-shell").waitFor();
    const panel = page.getByRole("region", { name: "Request journey" });
    const attempts = panel.getByRole("region", { name: "Upstream attempts" });
    const sends = attempts.getByRole("listitem");
    await expect(sends).toHaveCount(2);
    const first = sends.nth(0);
    const final = sends.nth(1);
    await expect(first.locator("summary")).toContainText("Attempt 1");
    await expect(first.locator("summary")).toContainText(
      "openai-primary / gpt-upstream",
    );
    await expect(first.locator("summary")).toContainText("HTTP 503");
    await first.locator("summary").click();
    await expect(
      first.getByText("Provider error", { exact: true }),
    ).toBeVisible();
    await expect(final.locator("summary")).toContainText("Attempt 2 (final)");
    await expect(final.locator("summary")).toContainText(
      "openai-fallback / gpt-upstream",
    );
    await final.locator("summary").click();
    await expect(final.getByText(/US\$\s*0\.0021/)).toBeVisible();
    await expect(
      final.getByText("Input tokens", { exact: true }).locator(".."),
    ).toContainText("120");
    await expect(
      final.getByText("Output tokens", { exact: true }).locator(".."),
    ).toContainText("40");
    await expect(
      panel.getByText(/Not recorded: Each provider send's target/),
    ).toBeVisible();
    await expect(
      panel.locator('[data-gap="attempt_detail_not_persisted"]'),
    ).toHaveCount(0);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true);
  });

test("a journey without sends shows no send list", async ({ page }) => {
  await setup(page, {
    answers: {
      [fixtures.event.request_id]: { json: journeyFor(fixtures.event) },
    },
  });
  await page.goto(`/ui/#/logs/request/${fixtures.event.request_id}`);
  await page.locator(".app-shell").waitFor();
  const panel = page.getByRole("region", { name: "Request journey" });
  await expect(panel.getByText("Upstream provider")).toBeVisible();
  await expect(
    panel
      .getByRole("region", { name: "Upstream attempts" })
      .locator(".inspection-facts")
      .getByText("Outcome", { exact: true }),
  ).toHaveCount(0);
});

test("the journey names which layer set each usage tag", async ({ page }) => {
  const journey = journeyFor(fixtures.event);
  journey.stages[0].facts.push({
    name: "tag_sources",
    value: "app=team, env=header",
  });
  await setup(page, {
    answers: { [fixtures.event.request_id]: { json: journey } },
  });
  await page.goto(`/ui/#/logs/request/${fixtures.event.request_id}`);
  await page.locator(".app-shell").waitFor();
  const panel = page.getByRole("region", { name: "Request journey" });
  await expect(panel.getByText("Tag sources")).toBeVisible();
  await expect(panel.getByText("app=team, env=header")).toBeVisible();
});
