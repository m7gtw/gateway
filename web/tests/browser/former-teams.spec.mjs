import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// A team keeps its ID when it moves to another organization, and the
// administrator of the organization it left still reads what it recorded
// there. The screens that read recorded data offer that team, marked with
// the day it left: the request log, the delivery receipts, Evals and the
// trace explorer. Usage is covered in analyticsExperience.spec.mjs.

const current = fixtures.teams[1];
const gone = {
  id: "team_gone",
  name: "Research",
  left_at: "2026-11-20T15:00:00Z",
};
const label = /^Research \(left on .*2026\)$/;
const viewports = [
  { width: 1440, height: 900 },
  { width: 390, height: 844 },
];
const T1 = "1".repeat(32);

// organizationAdmin is true for the administrator of the organization the
// team left; false is a team administrator of an ordinary session.
async function mock(page, { organizationAdmin = true } = {}) {
  const config = structuredClone(fixtures.config);
  config.admin_role = "team_admin";
  config.viewer_team_ids = [current.id];
  if (organizationAdmin) {
    config.admin_organization_id = "org_acme";
    config.former_teams = [gone];
  }
  Object.assign(config.features, {
    evals: true,
    eval_capture: true,
    durable_usage: true,
    request_logs: true,
    span_store: true,
    trace_explorer: true,
  });
  config.permissions = [
    "session:read",
    "config:read",
    "analytics:read",
    "logs:read",
    "evals:read",
  ];
  config.models = [];
  config.providers = [];
  config.keys = [];
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace("/api/v1/admin", "");
    const query = Object.fromEntries(url.searchParams);
    requests.push({ path, query });
    const team = query.team_id || current.id;
    let json = { data: [], items: [] };
    if (path === "/session") json = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") json = config;
    else if (path === "/analytics") json = fixtures.report;
    else if (path === "/teams") json = { data: [current] };
    else if (path === "/logs")
      json = { items: [fixtures.event], has_more: false, next_offset: 0 };
    else if (path === "/durable-usage")
      json = {
        from: query.from,
        to: query.to,
        charge_accounting: {
          recovery_batch: 100,
          recovery_grace_seconds: 300,
          background_poll_seconds: 30,
          background_max_age_seconds: 86400,
        },
        coverage: { events: 1, pending: 0, completed: 1, indeterminate: 0 },
        items: [],
        has_more: false,
        next_offset: 0,
      };
    else if (path === "/evals/runs")
      json = {
        data: [
          {
            id: "run_" + team,
            team_id: team,
            name: "capitals-" + team,
            dataset_id: "ds_1",
            model: "chat-default",
            status: "completed",
            total: 2,
            done: 2,
            failed: 0,
            input_tokens: 100,
            output_tokens: 40,
            created_at: "2026-11-18T03:00:00Z",
          },
        ],
      };
    else if (path === "/evals/scores")
      json = {
        data: [
          {
            id: "sc_" + team,
            team_id: team,
            name: "helpful",
            data_type: "boolean",
            value: 1,
            source: "api",
            target_type: "request",
            target_id: "req-of-" + team,
            created_at: "2026-11-18T04:00:00Z",
          },
        ],
        total: 1,
      };
    else if (path === "/evals/captures")
      json = {
        data: [
          {
            request_id: "req-of-" + team,
            team_id: team,
            model: "chat-default",
            created_at: "2026-11-18T05:00:00Z",
            expires_at: "2026-12-02T05:00:00Z",
          },
        ],
      };
    else if (path === "/traces")
      json = {
        scope: query.scope ?? "traces",
        lens: query.lens ?? "overview",
        engine: "analytics_store",
        data: [
          {
            team_id: (query.q ?? "").includes("team:" + gone.id)
              ? gone.id
              : current.id,
            trace_id: T1,
            first_at: "2026-11-18T12:00:00Z",
            root_span_id: "a000000000000001",
            root_request_id: "req-agent-1",
            root_name: "POST /v1/chat/completions",
            spans: 4,
            requests: 1,
            llm_calls: 1,
            errors: 0,
            models: ["chat-default"],
            duration_us: 1800000,
            cost_state: "none",
          },
        ],
        has_more: false,
        valuation_shown: false,
        evaluations_shown: false,
        evaluation_filter_truncated: false,
        content_shown: false,
      };
    else if (path === "/traces/facets")
      json = { total: 1, facets: {}, max: {}, fields: [] };
    else if (path === "/traces/fields" || path === "/query/fields")
      json = { fields: [] };
    return route.fulfill({ json });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  return requests;
}

async function openFromMenu(page, name) {
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  const mobile = await toggle.isVisible();
  if (mobile) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name, exact: true })
    .click();
  // The drawer of a phone is off the page before anything is measured.
  if (mobile)
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(1);
}

// The selector lists the team that left under its group, and, with the
// longer label chosen, stays inside the page.
async function chooseDeparted(page, select, viewport, options) {
  await expect(select.locator("option")).toHaveCount(options);
  await expect(select.locator("optgroup")).toHaveAttribute(
    "label",
    "Left the organization",
  );
  await expect(select.locator("optgroup option")).toHaveText(label);
  await select.selectOption(gone.id);
  await select.scrollIntoViewIfNeeded();
  const box = await select.boundingBox();
  expect(box.x).toBeGreaterThanOrEqual(0);
  expect(box.x + box.width).toBeLessThanOrEqual(viewport.width);
}

const noPageScroll = (page) =>
  page.evaluate(
    () =>
      document.documentElement.scrollWidth <=
      document.documentElement.clientWidth,
  );

const last = (requests, path) =>
  requests.filter((r) => r.path === path).at(-1)?.query;

for (const viewport of viewports) {
  test(`the request log offers an organization administrator the team that left at ${viewport.width}px`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize(viewport);
    const requests = await mock(page);
    await openFromMenu(page, "Logs");
    await expect(
      page.getByRole("heading", { name: "Matching requests", exact: true }),
    ).toBeVisible();
    const team = page.getByLabel("Team", { exact: true });
    await chooseDeparted(page, team, viewport, 2);
    expect(await noPageScroll(page)).toBe(true);
    await page.screenshot({
      path: testInfo.outputPath(`former-team-logs-${viewport.width}.png`),
    });
    // A phone folds the filters into their summary once they are applied.
    await page
      .getByRole("button", { name: "Apply filters", exact: true })
      .click();
    await expect.poll(() => last(requests, "/logs")?.team).toBe(gone.id);
    expect(await noPageScroll(page)).toBe(true);
  });

  test(`the delivery receipts offer an organization administrator the team that left at ${viewport.width}px`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize(viewport);
    const requests = await mock(page);
    await openFromMenu(page, "Logs");
    await page
      .getByRole("tab", { name: "Delivery receipts", exact: true })
      .click();
    const team = page.getByLabel("Receipt team", { exact: true });
    await chooseDeparted(page, team, viewport, 2);
    expect(await noPageScroll(page)).toBe(true);
    await page.screenshot({
      path: testInfo.outputPath(`former-team-receipts-${viewport.width}.png`),
    });
    await page
      .getByRole("button", { name: "Apply receipt filters", exact: true })
      .click();
    await expect
      .poll(() => last(requests, "/durable-usage")?.team)
      .toBe(gone.id);
    expect(await noPageScroll(page)).toBe(true);
  });

  test(`Evals narrows experiments, scores and captures to the team that left at ${viewport.width}px`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize(viewport);
    const requests = await mock(page);
    await openFromMenu(page, "Evals");
    await expect(page.locator(".content h1")).toHaveAccessibleName("Evals");
    // Every team of the session until one is chosen.
    await expect(page.getByText("capitals-" + current.id)).toBeVisible();
    expect(last(requests, "/evals/runs")).toEqual({});
    expect(last(requests, "/evals/scores").team_id).toBeUndefined();
    const team = page.getByLabel("Recorded by team", { exact: true });
    await expect(team).toHaveValue("");
    await expect(team.locator("option").first()).toHaveText("All teams");
    await chooseDeparted(page, team, viewport, 3);
    await expect
      .poll(() => last(requests, "/evals/runs")?.team_id)
      .toBe(gone.id);
    await expect(page.getByText("capitals-" + gone.id)).toBeVisible();
    expect(await noPageScroll(page)).toBe(true);
    await page.screenshot({
      path: testInfo.outputPath(`former-team-evals-${viewport.width}.png`),
    });
    // The scores list reads its own pages, of the same team; the departed
    // team is named, not shown as a bare ID.
    await page.getByRole("tab", { name: /^Scores/ }).click();
    await expect(page.getByText("req-of-" + gone.id)).toBeVisible();
    const scores = last(requests, "/evals/scores");
    expect(scores.team_id).toBe(gone.id);
    expect(scores.offset).toBe("0");
    await expect(page.getByText(/^Research · /)).toBeVisible();
    expect(await noPageScroll(page)).toBe(true);
    await page.getByRole("tab", { name: /^Captures/ }).click();
    await expect(
      page.locator('[aria-label="Captures"] .capture-row'),
    ).toHaveCount(1);
    expect(last(requests, "/evals/captures").team_id).toBe(gone.id);
    expect(await noPageScroll(page)).toBe(true);
    // Back to every team.
    await team.selectOption("");
    await expect
      .poll(() => last(requests, "/evals/captures")?.team_id)
      .toBeUndefined();
    // The statistics of one team (score analytics and agreement) offer the
    // team that left in their own team selectors, beside the page's.
    await page.getByRole("tab", { name: /^Analytics/ }).click();
    await expect(
      page.locator(".content select option", { hasText: /\(left on / }),
    ).toHaveCount(3);
    expect(await noPageScroll(page)).toBe(true);
  });

  test(`the trace explorer narrows to the team that left through its query at ${viewport.width}px`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize(viewport);
    const requests = await mock(page);
    await page.goto("/ui/#/traces?q=status%3Aok");
    const table = page.getByRole("table", { name: "Traces" });
    await expect(table.locator('[role="row"]')).toHaveCount(2);
    const team = page.getByLabel("Team", { exact: true });
    await expect(team).toHaveValue("");
    await chooseDeparted(page, team, viewport, 3);
    // The choice is a term of the query, beside the terms already there.
    await expect
      .poll(() => last(requests, "/traces")?.q)
      .toBe("status:ok team:" + gone.id);
    expect(last(requests, "/traces").team_id).toBeUndefined();
    await expect
      .poll(() => last(requests, "/traces/facets")?.q)
      .toBe("status:ok team:" + gone.id);
    await expect(page).toHaveURL(/team%3Ateam_gone|team:team_gone/);
    expect(await noPageScroll(page)).toBe(true);
    await page.screenshot({
      path: testInfo.outputPath(`former-team-traces-${viewport.width}.png`),
    });
    // Another team replaces the term; "All teams" removes it.
    await team.selectOption(current.id);
    await expect
      .poll(() => last(requests, "/traces")?.q)
      .toBe("status:ok team:" + current.id);
    await team.selectOption("");
    await expect.poll(() => last(requests, "/traces")?.q).toBe("status:ok");
  });
}

test("a session without departed teams gets no departed group and no new selector", async ({
  page,
}) => {
  await page.setViewportSize(viewports[0]);
  await mock(page, { organizationAdmin: false });
  await openFromMenu(page, "Logs");
  const logTeam = page.getByLabel("Team", { exact: true });
  await expect(logTeam.locator("option")).toHaveCount(1);
  await expect(logTeam.locator("optgroup")).toHaveCount(0);
  await page
    .getByRole("tab", { name: "Delivery receipts", exact: true })
    .click();
  const receiptTeam = page.getByLabel("Receipt team", { exact: true });
  await expect(receiptTeam.locator("option")).toHaveCount(1);
  await expect(receiptTeam.locator("optgroup")).toHaveCount(0);
  await openFromMenu(page, "Evals");
  await expect(page.locator(".content h1")).toHaveAccessibleName("Evals");
  await expect(page.getByText("capitals-" + current.id)).toBeVisible();
  await expect(page.getByLabel("Recorded by team")).toHaveCount(0);
  await page.goto("/ui/#/traces");
  await expect(
    page.getByRole("table", { name: "Traces" }).locator('[role="row"]'),
  ).toHaveCount(2);
  await expect(page.getByLabel("Time range", { exact: true })).toBeVisible();
  await expect(page.getByLabel("Team", { exact: true })).toHaveCount(0);
});
