import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Global roles filter request logs by a stored client address,
// see it in the request journey and may erase it; team roles get no filter.

function journey(withIP) {
  const e = fixtures.event;
  return {
    request_id: e.request_id,
    permalink: `/#/logs/request/${e.request_id}`,
    event: e,
    events: [e],
    events_truncated: false,
    stages: [
      {
        id: "received",
        state: "recorded",
        facts: [
          { name: "principal", value: e.principal },
          ...(withIP ? [{ name: "client_ip", value: "198.51.100.7" }] : []),
        ],
      },
      { id: "response", state: "succeeded", facts: [] },
    ],
    trace: { trace_id: e.trace_id, related: [], truncated: false },
    gaps: [],
    valuation_shown: false,
  };
}

async function setup(page, { role = "admin", width = 1440 } = {}) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    client_source_metadata: true,
    source_ip_controls: true,
    request_journey: true,
  });
  config.admin_role = role;
  if (role !== "admin") config.viewer_team_ids = [fixtures.event.team];
  config.permissions = [...config.permissions, "retention:manage"];
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    calls.push({
      method: req.method(),
      path,
      query: Object.fromEntries(url.searchParams),
      csrf: req.headers()["x-csrf-token"] || "",
      body: req.postData() || "",
    });
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    if (path === "/logs")
      return route.fulfill({
        json: { items: [fixtures.event], has_more: false, next_offset: 0 },
      });
    if (path.endsWith("/journey"))
      return route.fulfill({ json: journey(true) });
    if (path === "/client-sources/erase")
      return route.fulfill({ json: { deleted: 1 } });
    return route.fulfill({ json: { data: [], items: [] } });
  });
  await page.goto("/ui/#/logs");
  await page.locator(".app-shell").waitFor();
  return calls;
}

for (const width of [1440, 390])
  test(`an administrator filters, reads and erases a client address at ${width}px`, async ({
    page,
  }) => {
    const calls = await setup(page, { width });
    const field = page.getByRole("textbox", { name: "Client address" });
    await expect(field).toBeVisible();
    await field.fill("198.51.100.0/24");
    await page.getByRole("button", { name: /Apply/ }).first().click();
    await expect
      .poll(
        () => calls.filter((c) => c.path === "/logs").at(-1)?.query.client_ip,
      )
      .toBe("198.51.100.0/24");
    await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
    const panel = page.getByRole("region", { name: "Request journey" });
    await expect(panel.getByText("Client address (verified)")).toBeVisible();
    await expect(panel.getByText("198.51.100.7")).toBeVisible();
    page.once("dialog", (d) => d.accept());
    await panel.getByRole("button", { name: "Erase client address" }).click();
    await expect(
      panel.getByText("Client address erased. Usage records are unchanged."),
    ).toBeVisible();
    await expect(panel.getByText("198.51.100.7")).toHaveCount(0);
    const erase = calls.find((c) => c.path === "/client-sources/erase");
    expect(erase.method).toBe("POST");
    expect(erase.csrf).toBe("synthetic-csrf");
    expect(JSON.parse(erase.body)).toEqual({
      request_id: fixtures.event.request_id,
    });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true);
  });

test("an invalid address is refused before any query", async ({ page }) => {
  const calls = await setup(page);
  const before = calls.filter((c) => c.path === "/logs").length;
  await page
    .getByRole("textbox", { name: "Client address" })
    .fill("not an address");
  await page.getByRole("button", { name: /Apply/ }).first().click();
  await expect(
    page.getByText("Client address must be one IP address or CIDR"),
  ).toBeVisible();
  expect(
    calls.filter((c) => c.path === "/logs" && c.query.client_ip).length,
  ).toBe(0);
  expect(calls.filter((c) => c.path === "/logs").length).toBeGreaterThanOrEqual(
    before,
  );
});

test("a team role gets no client address filter or erase action", async ({
  page,
}) => {
  await setup(page, { role: "team_viewer" });
  await expect(
    page.getByRole("textbox", { name: "Client address" }),
  ).toHaveCount(0);
  await page.getByRole("row").filter({ hasText: "checkout-service" }).click();
  await expect(
    page.getByRole("region", { name: "Request journey" }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Erase client address" }),
  ).toHaveCount(0);
});
