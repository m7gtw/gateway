import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
const tags = { env: "retired-enum", app: "web", stage: "stable", region: "br" };
const snapshot = {
  version: 7,
  source: "console",
  base_fingerprint: "a".repeat(64),
  effective: { allowed_values: { env: ["prod", "dev"] } },
};
async function fixture(page, { scoped = false, malformed = false } = {}) {
  const config = structuredClone(fixtures.config);
  config.features.usage_tags = true;
  config.features.usage_tag_management = true;
  config.features.durable_usage = true;
  config.features.usage_valuation = true;
  if (scoped) {
    config.admin_role = "team_viewer";
    config.viewer_team_ids = [fixtures.teams[0].id];
    config.can_manage = false;
    config.can_manage_keys = false;
    config.permissions = [
      "session:read",
      "config:read",
      "analytics:read",
      "logs:read",
      "teams:read",
      "endpoints:read",
    ];
  } else config.permissions.push("usage_tags:manage");
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const r = route.request(),
      url = new URL(r.url()),
      path = url.pathname.replace("/api/v1/admin", "");
    const request = {
      path,
      query: Object.fromEntries(url.searchParams),
      method: r.method(),
      raw: r.postData(),
      csrf: r.headers()["x-csrf-token"],
    };
    requests.push(request);
    if (r.method() !== "GET")
      return route.fulfill({
        status: (request.raw.match(/"env"\s*:/g) || []).length > 1 ? 400 : 409,
        json: {
          error: {
            message:
              (request.raw.match(/"env"\s*:/g) || []).length > 1
                ? "Duplicate tag policy names"
                : "Synthetic conflict",
          },
        },
      });
    if (path.endsWith("/export"))
      return route.fulfill({
        contentType: "text/csv",
        body: "synthetic,metadata\n",
      });
    let data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/usage-tags"
            ? malformed
              ? {}
              : snapshot
            : path === "/teams"
              ? { data: scoped ? [fixtures.teams[0]] : fixtures.teams }
              : { items: [] };
    if (path === "/analytics")
      data = {
        ...fixtures.report,
        from: url.searchParams.get("from") || fixtures.report.from,
        to: url.searchParams.get("to") || fixtures.report.to,
        tag_dimension: url.searchParams.get("tag_dimension") || undefined,
        by_tag: url.searchParams.has("tag_dimension")
          ? [
              {
                name: "retired-enum",
                requests: 1,
                errors: 0,
                input_tokens: 0,
                output_tokens: 0,
                token_reports: 0,
              },
            ]
          : undefined,
      };
    if (path === "/logs") data = { items: [], has_more: false, next_offset: 0 };
    if (path === "/valuation")
      data = {
        coverage: { events: 0, known: 0, partial: 0, unknown: 0, unvalued: 0 },
        known_amount_usd: null,
        items: [],
        timeline: [],
        by_model: [],
        by_team: [],
        by_provider: [],
        by_tag: [],
        has_more: false,
        next_offset: 0,
      };
    if (path === "/durable-usage")
      data = {
        from: url.searchParams.get("from"),
        to: url.searchParams.get("to"),
        coverage: { events: 0, pending: 0, completed: 0, indeterminate: 0 },
        items: [],
        has_more: false,
        next_offset: 0,
      };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await expect(page.locator(".content h1")).toBeVisible();
  return requests;
}
async function navigate(page, label) {
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page.getByRole("button", { name: label, exact: true }).click();
  if ((page.viewportSize()?.width || 1440) < 768)
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((e) => e.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(1);
}
for (const width of [1440, 390])
  test(`scoped four-tag filters preserve query parity without taxonomy at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const requests = await fixture(page, { scoped: true });
    await expect(
      page.getByRole("button", { name: "Usage tags", exact: true }),
    ).toHaveCount(0);
    await navigate(page, "Usage");
    const input = page.getByLabel("Exact tag filters JSON", { exact: true });
    await input.fill(JSON.stringify(tags));
    await page
      .getByLabel("Tag breakdown dimension", { exact: true })
      .fill("env");
    await page
      .getByRole("button", { name: "Apply analytics filters", exact: true })
      .click();
    await expect
      .poll(
        () =>
          requests.filter((r) => r.path === "/analytics" && r.query.tags)
            .length,
      )
      .toBeGreaterThan(0);
    let query = requests
      .filter((r) => r.path === "/analytics" && r.query.tags)
      .at(-1).query;
    expect(JSON.parse(query.tags)).toEqual(tags);
    expect(query.team).toBe(fixtures.teams[0].id);
    expect(query.tag_dimension).toBe("env");
    const breakdown = page.getByRole("region", {
      name: "Usage by tag",
      exact: true,
    });
    await expect(breakdown).toContainText("Not reported");
    await expect(breakdown).toContainText("Unavailable");
    const download = page.waitForEvent("download");
    await page
      .getByRole("button", { name: "Export summary CSV", exact: true })
      .click();
    await download;
    const exported = requests.findLast(
      (r) => r.path === "/analytics/export",
    ).query;
    expect(JSON.parse(exported.tags)).toEqual(tags);
    expect(exported.team).toBe(query.team);
    expect(exported.tag_dimension).toBe("env");
    expect(exported.from).toBe(query.from);
    expect(exported.to).toBe(query.to);
    await page
      .getByRole("tab", { name: "Cost estimates", exact: true })
      .click();
    await expect
      .poll(
        () =>
          requests.filter((r) => r.path === "/valuation" && r.query.tags)
            .length,
      )
      .toBeGreaterThan(0);
    const cost = requests
      .filter((r) => r.path === "/valuation" && r.query.tags)
      .at(-1).query;
    expect(JSON.parse(cost.tags)).toEqual(tags);
    expect(cost.team).toBe(query.team);
    await page.getByRole("tab", { name: "Usage", exact: true }).click();
    await page
      .getByRole("button", { name: "Manage chat-default", exact: true })
      .click();
    await page
      .getByRole("button", {
        name: "Inspect requests for chat-default",
        exact: true,
      })
      .click();
    await expect(
      page.getByRole("heading", { name: "Request logs", exact: true }),
    ).toBeVisible();
    await expect
      .poll(
        () => requests.filter((r) => r.path === "/logs" && r.query.tags).length,
      )
      .toBeGreaterThan(0);
    const logs = requests
      .filter((r) => r.path === "/logs" && r.query.tags)
      .at(-1).query;
    expect(JSON.parse(logs.tags)).toEqual(tags);
    expect(logs.team).toBe(query.team);
    expect(logs.tag_dimension).toBeUndefined();
    await navigate(page, "Logs");
    await page
      .getByRole("tab", { name: "Delivery receipts", exact: true })
      .click();
    await page
      .getByLabel("Exact tag filters JSON", { exact: true })
      .fill(JSON.stringify(tags));
    await page
      .getByRole("button", { name: "Apply receipt filters", exact: true })
      .click();
    await expect
      .poll(
        () =>
          requests.filter((r) => r.path === "/durable-usage" && r.query.tags)
            .length,
      )
      .toBeGreaterThan(0);
    const durable = requests
      .filter((r) => r.path === "/durable-usage" && r.query.tags)
      .at(-1).query;
    expect(JSON.parse(durable.tags)).toEqual(tags);
    expect(durable.team).toBe(query.team);
    expect(requests.some((r) => r.path === "/usage-tags")).toBe(false);
    expect(requests.some((r) => r.method !== "GET")).toBe(false);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
  });
test("malformed taxonomy DTO fails inside panel without an editable or fabricated snapshot", async ({
  page,
}) => {
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await fixture(page, { malformed: true });
  await navigate(page, "Usage tags");
  await expect(page.getByRole("alert")).toContainText(/invalid|unavailable/i);
  await expect(page.getByLabel("Allowed values policy JSON")).toHaveCount(0);
  expect(errors).toEqual([]);
});
test("ambiguous taxonomy draft is never silently normalized and conflict keeps reviewed guard", async ({
  page,
}) => {
  const requests = await fixture(page);
  await navigate(page, "Usage tags");
  await page.getByRole("button", { name: "Edit tag policy" }).click();
  const input = page.getByLabel("Allowed values policy JSON", { exact: true });
  await input.fill('{"allowed_values":{"env":["prod"],"env":["dev"]}}');
  await page
    .getByRole("button", { name: "Save tag policy", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText(/duplicate/i);
  const reviewed = '{"allowed_values":{"env":["reviewed"]}}';
  await input.fill(reviewed);
  await page
    .getByRole("button", { name: "Save tag policy", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText("Synthetic conflict");
  await expect(input).toHaveValue(reviewed);
  const last = requests.filter((r) => r.method === "PUT").at(-1);
  const body = JSON.parse(last.raw);
  expect(body.version).toBe(7);
  expect(body.expected_base_fingerprint).toBe(snapshot.base_fingerprint);
  expect(last.csrf).toBe("synthetic-csrf");
});
