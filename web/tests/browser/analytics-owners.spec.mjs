import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Usage by owner on the Analytics screen. All identities are synthetic.
const person = "usr_" + "a".repeat(32);
function ownerTable(query) {
  const groups = query.group_by.split(",");
  const second =
    groups[1] === "model"
      ? ["alpha-chat"]
      : groups[1]
        ? [fixtures.teams[0].id]
        : [];
  let rows = [
    ["user:" + person, ...second, 12, 1, 400, 90],
    ["workload:batch-synthetic", ...second, 30, 0, 900, 200],
    ["", ...second, 4, 0, 10, 5],
  ];
  if (query.owner_kind === "workload")
    rows = rows.filter((r) => r[0].startsWith("workload:"));
  if (query.owner) rows = rows.filter((r) => r[0] === query.owner);
  return {
    query: {},
    columns: [...groups, "requests", "errors", "input_tokens", "output_tokens"],
    rows,
    total_groups: rows.length,
    truncated: false,
    source: "usage_events",
  };
}
async function mock(page, { features = {}, queryStatus = 200 } = {}) {
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, features);
  const requests = [];
  page.on("pageerror", (e) => requests.push({ error: e.message }));
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      url = new URL(request.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    const query = Object.fromEntries(url.searchParams);
    requests.push({ path, query, raw: url.search });
    if (path === "/analytics/query") {
      if (queryStatus !== 200)
        return route.fulfill({
          status: queryStatus,
          json: {
            error: { code: "entitlement_forbidden", message: "synthetic" },
          },
        });
      return route.fulfill({ json: ownerTable(query) });
    }
    if (path === "/analytics")
      return route.fulfill({
        json: {
          ...structuredClone(fixtures.report),
          from: query.from,
          to: query.to,
        },
      });
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/logs"
              ? { items: [], has_more: false, next_offset: 0 }
              : { items: [], data: [] },
    });
  });
  await page.goto("/ui/#/analytics");
  return requests;
}
async function consumers(page) {
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Usage", exact: true })
    .click();
  if (await toggle.isVisible())
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  await page.getByRole("tab", { name: "Consumers" }).click();
}
const ownerQueries = (requests) =>
  requests.filter((r) => r.path === "/analytics/query");

for (const width of [1440, 390])
  test(`analytics groups and filters usage by owner at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    const requests = await mock(page);
    await consumers(page);
    const panel = page.getByRole("region", { name: "Usage by owner" });
    await expect(panel.locator("tbody tr")).toHaveCount(3);
    await expect(panel).toContainText(person);
    await expect(panel).toContainText("Workload");
    await expect(panel).toContainText("No owner");
    const first = ownerQueries(requests)[0].query;
    expect(first).toMatchObject({
      group_by: "owner",
      metrics: "requests,errors,input_tokens,output_tokens",
      order_by: "requests",
      limit: "50",
    });
    expect(first.owner_kind).toBeUndefined();
    await panel.getByLabel("Owner kind").selectOption("workload");
    await expect(panel.locator("tbody tr")).toHaveCount(1);
    expect(ownerQueries(requests).at(-1).query.owner_kind).toBe("workload");
    await panel.getByLabel("Owner kind").selectOption("");
    await panel
      .getByRole("button", { name: "Filter by owner " + person })
      .click();
    await expect(panel.locator("tbody tr")).toHaveCount(1);
    expect(ownerQueries(requests).at(-1).query.owner).toBe("user:" + person);
    await panel.getByLabel("Owner grouping").selectOption("owner,model");
    await expect(panel.locator("thead")).toContainText("Model");
    await expect(panel.locator("tbody tr").first()).toContainText("alpha-chat");
    expect(ownerQueries(requests).at(-1).query.group_by).toBe("owner,model");
    await panel.getByRole("button", { name: "Clear owner" }).click();
    await expect(panel.locator("tbody tr")).toHaveCount(3);
    // An invalid owner sends nothing.
    const sent = ownerQueries(requests).length;
    await panel.getByLabel("Owner filter").fill("someone else");
    await expect(
      panel.getByRole("button", { name: "Filter owner" }),
    ).toBeDisabled();
    expect(ownerQueries(requests)).toHaveLength(sent);
    expect(
      await page.evaluate(
        () =>
          document.documentElement.scrollWidth >
          document.documentElement.clientWidth,
      ),
    ).toBe(false);
    expect(requests.filter((r) => r.error)).toEqual([]);
  });

test("owner breakdown follows the applied screen filters and drills into logs", async ({
  page,
}) => {
  const requests = await mock(page);
  await consumers(page);
  const panel = page.getByRole("region", { name: "Usage by owner" });
  await expect(panel.locator("tbody tr")).toHaveCount(3);
  const report = requests.filter((r) => r.path === "/analytics").at(-1).query;
  const owner = ownerQueries(requests).at(-1).query;
  expect(owner.from).toBe(report.from);
  expect(owner.to).toBe(report.to);
  await panel
    .getByRole("button", { name: "Inspect logs of owner batch-synthetic" })
    .click();
  await expect
    .poll(() => requests.filter((r) => r.path === "/logs").at(-1)?.query.owner)
    .toBe("workload:batch-synthetic");
});

test("owner breakdown is absent without identity_ownership and explains a refusal", async ({
  page,
}) => {
  const requests = await mock(page, {
    features: { identity_ownership: false },
  });
  await consumers(page);
  await expect(
    page.getByRole("region", { name: "Consumer attribution" }),
  ).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Usage by owner" }),
  ).toHaveCount(0);
  expect(ownerQueries(requests)).toHaveLength(0);
  await page.unrouteAll({ behavior: "ignoreErrors" });
  await page.goto("about:blank");
  const refused = await mock(page, { queryStatus: 403 });
  await consumers(page);
  await expect(
    page.getByRole("region", { name: "Usage by owner" }),
  ).toContainText("Owner analytics is not available for your teams.");
  expect(ownerQueries(refused)).not.toHaveLength(0);
});
