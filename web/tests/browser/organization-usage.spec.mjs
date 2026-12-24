import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// An organization administrator's Usage opens on all the teams of its
// organization: the total, then each team's part. The console asks the usage
// routes for ?organization=<its own organization>; the server answers only
// for the session's organization (TestOrganizationUsageTotalPostgres). All
// data is synthetic and every write is refused.

const organization = "org_acme";
const [platform, research] = fixtures.teams;
// A team the organization's ranking can still name although the session no
// longer lists it (deleted since).
const retired = "team_retired";
const viewports = [
  { width: 1440, height: 900 },
  { width: 390, height: 844 },
];
const row = (name, requests, errors) => ({
  name,
  requests,
  errors,
  input_tokens: requests * 100,
  output_tokens: requests * 40,
  token_reports: requests,
  average_latency_ms: 150,
  p95_latency_ms: 300,
});
// The organization's report: 30 requests of one team and 10 of the other.
function reportFor(query, withRetired = false) {
  const teams = [
    row(research.id, 10, 0),
    row(platform.id, 30, 3),
    ...(withRetired ? [row(retired, 4, 0)] : []),
  ].filter((t) => !query.team || t.name === query.team);
  const requests = teams.reduce((n, t) => n + t.requests, 0);
  const errors = teams.reduce((n, t) => n + t.errors, 0);
  return {
    ...structuredClone(fixtures.report),
    from: query.from,
    to: query.to,
    summary: {
      ...fixtures.report.summary,
      requests,
      success: requests - errors,
      errors,
      input_tokens: requests * 100,
      output_tokens: requests * 40,
      token_reports: requests,
    },
    timeline: [],
    by_model: [row("alpha-chat", requests, errors)],
    by_provider: [row("provider-synthetic", requests, errors)],
    by_operation: [row("chat", requests, errors)],
    by_team: teams,
    by_principal: [row("workload-synthetic", requests, errors)],
    by_key: [row(fixtures.keys[0].id, requests, errors)],
  };
}
const coverage = { events: 0, known: 0, partial: 0, unknown: 0, unvalued: 0 };

// organizationAdmin: the session of an organization's administrator (a team
// administrator over its teams, with admin_organization_id); false is a team
// administrator of the same two teams. refuse: the server refuses the read
// of the whole organization, as feature plans can.
async function mock(
  page,
  {
    organizationAdmin = true,
    refuse = false,
    withRetired = false,
    // Teams whose feature plan leaves usage analytics out: the server
    // refuses a read that names one.
    dropped = [],
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.admin_role = "team_admin";
  config.viewer_team_ids = [platform.id, research.id];
  if (organizationAdmin) config.admin_organization_id = organization;
  Object.assign(config.features, {
    usage_valuation: true,
    cost_optimization: true,
    analytics_rollups: true,
    request_logs: true,
  });
  config.permissions = [
    "session:read",
    "config:read",
    "analytics:read",
    "logs:read",
    "teams:read",
  ];
  config.models = [];
  config.providers = [];
  config.keys = [];
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      url = new URL(request.url());
    const path = url.pathname.replace("/api/v1/admin", ""),
      query = Object.fromEntries(url.searchParams);
    requests.push({ path, query, method: request.method() });
    if (request.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Read-only synthetic fixture" } },
      });
    if (refuse && query.organization)
      return route.fulfill({
        status: 403,
        json: {
          error: {
            code: "entitlement_forbidden",
            message:
              "The organization's plan, or the plan of one of its teams, does not include this operation",
          },
        },
      });
    if (dropped.includes(query.team) && path.startsWith("/analytics"))
      return route.fulfill({
        status: 403,
        json: {
          error: {
            code: "team_forbidden",
            message: "This team is outside the session membership",
          },
        },
      });
    let json = { items: [], data: [] };
    if (path === "/session") json = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") json = config;
    else if (path === "/analytics") json = reportFor(query, withRetired);
    else if (path === "/analytics/rollups")
      json = { days: [], missing_days: [] };
    else if (path === "/valuation")
      json = {
        currency: "USD",
        unit: "estimated_text_token_cost",
        coverage,
        known_amount_usd: "0.000000000000000000",
        has_more: false,
        next_offset: 0,
        items: [],
        timeline: [],
        by_model: [],
      };
    else if (path === "/logs")
      json = { items: [], has_more: false, next_offset: 0 };
    else if (path === "/teams") json = { data: fixtures.teams };
    return route.fulfill({ json });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  const mobile = await toggle.isVisible();
  if (mobile) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Usage", exact: true })
    .click();
  if (mobile)
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(1);
  await expect(
    page.getByRole("heading", { name: "Usage", exact: true }),
  ).toBeVisible();
  return requests;
}
const calls = (requests, path) => requests.filter((r) => r.path === path);
const last = (requests, path) => calls(requests, path).at(-1)?.query;
const noPageScroll = (page) =>
  page.evaluate(
    () =>
      document.documentElement.scrollWidth <=
      document.documentElement.clientWidth,
  );

for (const viewport of viewports)
  test(`an organization administrator's Usage opens on the organization total with each team's part at ${viewport.width}px`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize(viewport);
    const requests = await mock(page);
    const byTeam = page.getByRole("region", {
      name: "Organization usage by team",
      exact: true,
    });
    await expect(byTeam).toBeVisible();
    // The selector opens on all teams, above the session's own teams.
    const team = page.getByLabel("Team", { exact: true });
    await expect(team).toHaveValue("");
    await expect(team.locator("option")).toHaveText([
      "All teams",
      platform.name,
      research.name,
    ]);
    // Every read of the selection names the organization and no team.
    for (const path of ["/analytics", "/analytics/rollups"]) {
      await expect
        .poll(() => last(requests, path)?.organization)
        .toBe(organization);
      expect(calls(requests, path).every((r) => !("team" in r.query))).toBe(
        true,
      );
    }
    // The total, then the two teams with their share of it.
    await expect(
      byTeam.getByRole("heading", { name: "All teams: 40 requests" }),
    ).toBeVisible();
    const rows = byTeam.locator("tbody tr");
    await expect(rows).toHaveCount(2);
    await expect(rows.nth(0)).toContainText(platform.id);
    await expect(rows.nth(0)).toContainText("75.0% of the organization");
    await expect(rows.nth(1)).toContainText(research.id);
    await expect(rows.nth(1)).toContainText("25.0% of the organization");
    await expect(page.locator(".analysis-window")).toContainText(
      "all teams of your organization",
    );
    expect(await noPageScroll(page)).toBe(true);
    await page.screenshot({
      path: testInfo.outputPath(`organization-usage-${viewport.width}.png`),
      fullPage: true,
    });
    // The request log reads one team: no drill-down of the whole selection.
    await expect(
      page.getByRole("button", { name: "Inspect this selection in logs" }),
    ).toHaveCount(0);
    // The cost estimates of the same selection.
    await page
      .getByRole("tab", { name: "Cost estimates", exact: true })
      .click();
    await expect
      .poll(() => last(requests, "/valuation")?.organization)
      .toBe(organization);
    expect(last(requests, "/valuation").team).toBeUndefined();
    // Savings are per team: the tab says so and asks the server nothing.
    await page.getByRole("tab", { name: "Savings", exact: true }).click();
    await expect(
      page.getByText("Savings are shown one team at a time."),
    ).toBeVisible();
    expect(calls(requests, "/savings")).toHaveLength(0);
    expect(await noPageScroll(page)).toBe(true);
    // One team: the read names the team and no organization.
    await page.getByRole("tab", { name: "Usage", exact: true }).click();
    await byTeam
      .getByRole("button", { name: "Show only team " + research.id })
      .click();
    await expect
      .poll(() => last(requests, "/analytics")?.team)
      .toBe(research.id);
    expect(last(requests, "/analytics").organization).toBeUndefined();
    await expect(team).toHaveValue(research.id);
    await expect(byTeam).toHaveCount(0);
    await expect(page.locator(".analysis-window")).not.toContainText(
      "all teams",
    );
    // Reset goes back to the organization.
    await page
      .getByRole("button", { name: "Reset analytics filters", exact: true })
      .click();
    await expect
      .poll(() => last(requests, "/analytics")?.organization)
      .toBe(organization);
    await expect(byTeam).toBeVisible();
    expect(await noPageScroll(page)).toBe(true);
  });

test("a team's row opens that team's requests in the request log", async ({
  page,
}) => {
  await page.setViewportSize(viewports[0]);
  const requests = await mock(page);
  await page
    .getByRole("button", { name: "Inspect requests of team " + research.id })
    .click();
  await expect(
    page.getByRole("heading", { name: "Matching requests", exact: true }),
  ).toBeVisible();
  // The second team of the session, not the first one.
  await expect(page.getByLabel("Team", { exact: true })).toHaveValue(
    research.id,
  );
  await expect.poll(() => last(requests, "/logs")?.team).toBe(research.id);
  expect(calls(requests, "/logs").every((r) => !r.query.organization)).toBe(
    true,
  );
});

test("a team administrator of the same teams gets no all-teams view and never asks for an organization", async ({
  page,
}) => {
  await page.setViewportSize(viewports[0]);
  const requests = await mock(page, { organizationAdmin: false });
  await expect(
    page.getByRole("region", { name: "Model comparison", exact: true }),
  ).toBeVisible();
  const team = page.getByLabel("Team", { exact: true });
  await expect(team).toHaveValue(platform.id);
  await expect(team.locator("option")).toHaveText([
    platform.name,
    research.name,
  ]);
  await expect(
    page.getByRole("region", { name: "Organization usage by team" }),
  ).toHaveCount(0);
  await page.getByRole("tab", { name: "Cost estimates", exact: true }).click();
  await expect.poll(() => last(requests, "/valuation")?.team).toBe(platform.id);
  await page.getByRole("tab", { name: "Savings", exact: true }).click();
  await expect.poll(() => last(requests, "/savings")?.team).toBe(platform.id);
  expect(requests.some((r) => "organization" in r.query)).toBe(false);
});

test("when the server refuses the whole organization the screen goes back to one team and says why", async ({
  page,
}) => {
  await page.setViewportSize(viewports[0]);
  const requests = await mock(page, { refuse: true });
  await expect(
    page.getByText("The organization total is not available."),
  ).toBeVisible();
  const team = page.getByLabel("Team", { exact: true });
  await expect(team).toHaveValue(platform.id);
  await expect(team.locator("option")).toHaveText([
    platform.name,
    research.name,
  ]);
  await expect.poll(() => last(requests, "/analytics")?.team).toBe(platform.id);
  await expect(
    page.getByRole("region", { name: "Model comparison", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Organization usage by team" }),
  ).toHaveCount(0);
  // The refusal does not outlive the fallback: the rollups of the team are
  // shown, with no alert left on the page.
  await expect
    .poll(() => last(requests, "/analytics/rollups")?.team)
    .toBe(platform.id);
  await page
    .locator("summary")
    .getByText("Analytics storage and coverage", { exact: true })
    .click();
  await expect(
    page.getByRole("region", { name: "Daily rollups", exact: true }),
  ).toBeVisible();
  await expect(page.getByRole("alert")).toHaveCount(0);
  // Reset stays on one team: a new read asks for the team again, and the
  // organization is not asked for a second time.
  const asked = calls(requests, "/analytics").filter(
    (r) => r.query.organization,
  ).length;
  const before = calls(requests, "/analytics").length;
  await page
    .getByRole("button", { name: "Reset analytics filters", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Refresh analytics", exact: true })
    .click();
  await expect
    .poll(() => calls(requests, "/analytics").length)
    .toBeGreaterThan(before);
  await expect(team).toHaveValue(platform.id);
  expect(last(requests, "/analytics").team).toBe(platform.id);
  expect(
    calls(requests, "/analytics").filter((r) => r.query.organization),
  ).toHaveLength(asked);
});

test("the CSV summary of the all-teams view is the organization's", async ({
  page,
}) => {
  await page.setViewportSize(viewports[0]);
  const requests = await mock(page);
  await expect(
    page.getByRole("region", { name: "Organization usage by team" }),
  ).toBeVisible();
  await page.getByRole("button", { name: /Export summary CSV/ }).click();
  await expect
    .poll(() => last(requests, "/analytics/export")?.organization)
    .toBe(organization);
  expect(last(requests, "/analytics/export").team).toBeUndefined();
});

test("a team the session no longer lists is read by its name, in Usage and in the request log", async ({
  page,
}) => {
  await page.setViewportSize(viewports[0]);
  const requests = await mock(page, { withRetired: true });
  const byTeam = page.getByRole("region", {
    name: "Organization usage by team",
  });
  await expect(byTeam.locator("tbody tr")).toHaveCount(3);
  // Its requests open in the request log on that team, not on the
  // session's first one, and the selector names it.
  await byTeam
    .getByRole("button", { name: "Inspect requests of team " + retired })
    .click();
  await expect(
    page.getByRole("heading", { name: "Matching requests", exact: true }),
  ).toBeVisible();
  const logTeam = page.getByLabel("Team", { exact: true });
  await expect(logTeam).toHaveValue(retired);
  await expect(logTeam.locator("option:checked")).toHaveText(retired);
  await expect.poll(() => last(requests, "/logs")?.team).toBe(retired);
  // In Usage the selector shows it as chosen, not as "All teams".
  await page.goto("/ui/#/analytics");
  await byTeam
    .getByRole("button", { name: "Show only team " + retired })
    .click();
  await expect.poll(() => last(requests, "/analytics")?.team).toBe(retired);
  expect(last(requests, "/analytics").organization).toBeUndefined();
  const team = page.getByLabel("Team", { exact: true });
  await expect(team).toHaveValue(retired);
  await expect(team.locator("option:checked")).toHaveText(retired);
});

test("the fallback is the first team whose plan includes usage analytics, not the session's first team", async ({
  page,
}) => {
  await page.setViewportSize(viewports[0]);
  const requests = await mock(page, { refuse: true, dropped: [platform.id] });
  await expect(
    page.getByText("The organization total is not available."),
  ).toBeVisible();
  await expect(
    page.getByText(`Showing team ${research.id}, the first one whose plan`),
  ).toBeVisible();
  const team = page.getByLabel("Team", { exact: true });
  await expect(team).toHaveValue(research.id);
  await expect.poll(() => last(requests, "/analytics")?.team).toBe(research.id);
  await expect(
    page.getByRole("region", { name: "Model comparison", exact: true }),
  ).toBeVisible();
  await expect
    .poll(() => last(requests, "/analytics/rollups")?.team)
    .toBe(research.id);
  await expect(page.getByRole("alert")).toHaveCount(0);
  // Reset goes back to that team, not to the one the plan left out.
  await page
    .getByRole("button", { name: "Reset analytics filters", exact: true })
    .click();
  await expect(team).toHaveValue(research.id);
});

test("when no team's plan includes usage analytics the screen says so and shows no figures", async ({
  page,
}) => {
  await page.setViewportSize(viewports[0]);
  const requests = await mock(page, {
    refuse: true,
    dropped: [platform.id, research.id],
  });
  await expect(
    page.getByText("No team's plan includes usage analytics."),
  ).toBeVisible();
  await expect(
    page.getByText("The organization total is not available."),
  ).toHaveCount(0);
  // Each team was asked once, in order, and none is shown as chosen.
  expect(
    calls(requests, "/analytics")
      .map((r) => r.query.team)
      .filter(Boolean),
  ).toEqual([platform.id, research.id]);
  await expect(page.getByLabel("Team", { exact: true })).toHaveValue("");
  await expect(page.locator(".metric-grid")).toHaveCount(0);
  await expect(
    page.getByRole("region", { name: "Organization usage by team" }),
  ).toHaveCount(0);
});
