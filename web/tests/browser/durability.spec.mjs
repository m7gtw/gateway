import { test, expect } from "./audited.mjs";
import { scrollPageTop } from "./page-scroll.mjs";
import {
  controlHeight,
  fixtures,
  openFilterPanel,
  openFold,
} from "./fixtures.mjs";
import { expectInsightPresentation } from "./visualChecks.mjs";

const record = {
  internal_event_id: "a".repeat(32),
  accepted_at: "2026-10-23T20:00:00Z",
  lease_until: "2026-10-23T20:05:00Z",
  updated_at: "2026-10-23T20:05:30Z",
  finalized_at: null,
  request_id: "synthetic-request-id",
  trace_id: "b".repeat(32),
  principal: "synthetic-app",
  key_id: "synthetic-key",
  team: "synthetic-team",
  operation: "chat",
  model: "synthetic-public",
  provider: "",
  state: "indeterminate",
  reason: "lease_expired_no_final_observation",
  status: null,
  duration_ms: null,
  input_tokens: null,
  output_tokens: null,
};
async function mockDurability(
  page,
  {
    empty = false,
    unavailable = false,
    disabled = false,
    denied = false,
    singleCharge = false,
    background = false,
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.features.durable_usage = !disabled;
  if (denied)
    config.permissions = config.permissions.filter(
      (p) => p !== "analytics:read",
    );
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      url = new URL(request.url()),
      path = url.pathname.replace("/api/v1/admin", "");
    requests.push({
      path,
      method: request.method(),
      query: Object.fromEntries(url.searchParams),
    });
    if (request.method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Synthetic writes are blocked" } },
      });
    if (path === "/durable-usage")
      return route.fulfill(
        unavailable
          ? {
              status: 503,
              json: { error: { message: "Synthetic database unavailable" } },
            }
          : {
              json: {
                from: url.searchParams.get("from"),
                to: url.searchParams.get("to"),
                charge_accounting: {
                  recovery_batch: 100,
                  recovery_grace_seconds: 300,
                  background_poll_seconds: 30,
                  background_max_age_seconds: 86400,
                },
                coverage: {
                  events: empty ? 0 : 70,
                  pending: empty ? 0 : 5,
                  completed: empty ? 0 : 60,
                  indeterminate: empty ? 0 : 5,
                },
                ...(singleCharge
                  ? {
                      single_charge: {
                        linked: 64,
                        awaiting_recovery: 2,
                        recovered: 1,
                        held: 3,
                      },
                    }
                  : {}),
                ...(background
                  ? {
                      background_responses: {
                        pending: 4,
                        settled: 12,
                        released: 2,
                        unknown: 1,
                        expired: 1,
                      },
                    }
                  : {}),
                items: empty
                  ? []
                  : singleCharge
                    ? [
                        {
                          ...record,
                          quota_reservation_id: "c".repeat(32),
                          charge_resolution: "recovered_held",
                        },
                      ]
                    : [record],
                has_more:
                  !empty && Number(url.searchParams.get("offset")) === 0,
                next_offset: 50,
              },
            },
      );
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/teams"
              ? { data: fixtures.teams }
              : { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return requests;
}
async function navigate(page) {
  const button = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  const mobile = await button.isVisible();
  if (mobile) await button.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Logs", exact: true })
    .click();
  await expect(page.locator(".sidebar")).not.toHaveClass(/open/);
  await page
    .getByRole("tab", { name: "Delivery receipts", exact: true })
    .click();
  if (mobile)
    await expect
      .poll(() =>
        page
          .locator(".sidebar")
          .evaluate((element) => element.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(1);
}
for (const width of [1440, 1024, 390])
  test(`durable receipt metadata is usable at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1100 });
    const requests = await mockDurability(page);
    await navigate(page);
    await openFold(page, "Durable receipt coverage");
    const panel = page.getByRole("region", {
      name: "Durable receipt coverage",
      exact: true,
    });
    const help = panel.getByRole("button", { name: "More information" });
    await help.click();
    await expect(panel.getByRole("tooltip")).toBeVisible();
    await expect(panel.getByRole("tooltip")).toContainText(
      /Recovery never resends/,
    );
    await help.click();
    await expect(panel.getByText("70", { exact: true })).toBeVisible();
    await expectInsightPresentation(panel);
    await expect(
      page.getByText("HTTP unobserved", { exact: false }),
    ).toBeVisible();
    await expect(
      page.getByText(/Reported tokens: \? input \/ \? output/),
    ).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    await openFilterPanel(page, "Receipt filters");
    for (const label of [
      "Receipt time range",
      "Receipt state",
      "Receipt request id",
    ]) {
      const appearance = await page
        .getByLabel(label, { exact: true })
        .evaluate((element) => {
          const style = getComputedStyle(element);
          return {
            background: style.backgroundColor,
            radius: parseFloat(style.borderRadius),
            border: style.borderTopStyle,
            height: element.getBoundingClientRect().height,
          };
        });
      expect(appearance.background).toBe("rgb(12, 24, 35)");
      expect(appearance.radius).toBeGreaterThanOrEqual(8);
      expect(appearance.border).toBe("solid");
      expect(appearance.height).toBeGreaterThanOrEqual(
        await controlHeight(page),
      );
    }
    await scrollPageTop(page);
    await page.screenshot({
      path: `../.playwright-mcp/durability-${width}.png`,
      fullPage: true,
    });
    await page
      .getByLabel("Receipt request id", { exact: true })
      .fill("synthetic-request-id");
    await page
      .getByLabel("Receipt state", { exact: true })
      .selectOption("indeterminate");
    await page
      .getByRole("button", { name: "Apply receipt filters", exact: true })
      .click();
    await expect
      .poll(
        () =>
          requests.filter((r) => r.path === "/durable-usage").at(-1)?.query
            .request_id,
      )
      .toBe("synthetic-request-id");
    expect(
      requests.filter((r) => r.path === "/durable-usage").at(-1).query.state,
    ).toBe("indeterminate");
    await expect(
      page.getByRole("heading", { name: "Delivery receipts", exact: true }),
    ).toBeVisible();
    if (width === 1440) {
      const inverse = await page
        .getByLabel("Receipt request id", { exact: true })
        .evaluate((element) => {
          const sheets = [...document.styleSheets].filter((sheet) =>
            [...sheet.cssRules].some((rule) =>
              rule.selectorText?.includes(".durability-filter-grid"),
            ),
          );
          sheets.forEach((sheet) => (sheet.disabled = true));
          const style = getComputedStyle(element);
          const native = {
            background: style.backgroundColor,
            radius: parseFloat(style.borderRadius),
          };
          sheets.forEach((sheet) => (sheet.disabled = false));
          return native;
        });
      expect(
        inverse.background === "rgb(12, 24, 35)" && inverse.radius >= 8,
      ).toBe(false);
    }
    expect(requests.every((r) => r.method === "GET")).toBe(true);
  });
test("durable unavailable/empty states do not invent receipts or zero metadata", async ({
  page,
}) => {
  await mockDurability(page, { unavailable: true });
  await navigate(page);
  await expect(page.getByRole("alert")).toContainText(
    "Synthetic database unavailable",
  );
  await expect(
    page.getByText("Accepted receipts", { exact: true }),
  ).toHaveCount(0);
  await page.unroute("**/api/v1/admin/**");
  await mockDurability(page, { empty: true });
  await navigate(page);
  await expect(
    page.getByText(/No receipts match this selection/),
  ).toBeVisible();
});
test("durable navigation obeys feature and usage permission without querying metadata", async ({
  page,
}) => {
  for (const settings of [{ disabled: true }, { denied: true }]) {
    await page.unroute("**/api/v1/admin/**");
    const requests = await mockDurability(page, settings);
    const toggle = page.getByRole("button", {
      name: "Open navigation",
      exact: true,
    });
    await page.locator(".app-shell").waitFor();
    if (await toggle.isVisible()) await toggle.click();
    await expect(
      page.getByRole("tab", { name: "Delivery receipts", exact: true }),
    ).toHaveCount(0);
    expect(requests.some((r) => r.path === "/durable-usage")).toBe(false);
  }
});
for (const width of [1440, 390])
  test(`single charge status reads at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1100 });
    await mockDurability(page, { singleCharge: true });
    await navigate(page);
    await openFold(page, "Single charge");
    const panel = page.getByRole("region", {
      name: "Single charge",
      exact: true,
    });
    await expect(
      panel.getByText(/100 receipts per pass, after 300 s/),
    ).toBeVisible();
    for (const [label, value] of [
      ["Linked to a reservation", "64"],
      ["Awaiting recovery", "2"],
      ["Recovered from measurement", "1"],
      ["Held as unknown", "3"],
    ]) {
      const term = panel.getByText(label, { exact: true });
      await expect(term).toBeVisible();
      await expect(term.locator("xpath=following-sibling::dd")).toHaveText(
        value,
      );
    }
    await expect(page.getByText("Budget charge: recovered held")).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `../.playwright-mcp/durability-single-charge-${width}.png`,
      fullPage: true,
    });
  });
test("the single charge panel is absent while the flag is off", async ({
  page,
}) => {
  await mockDurability(page);
  await navigate(page);
  await openFold(page, "Durable receipt coverage");
  await expect(
    page.getByRole("region", { name: "Durable receipt coverage", exact: true }),
  ).toBeVisible();
  await expect(
    page.locator("summary").getByText("Single charge", { exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("region", { name: "Single charge", exact: true }),
  ).toHaveCount(0);
  await expect(page.getByText(/Budget charge:/)).toHaveCount(0);
});
for (const width of [1440, 390])
  test(`background response status reads at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1100 });
    await mockDurability(page, { background: true });
    await navigate(page);
    await openFold(page, "Background responses");
    const panel = page.getByRole("region", {
      name: "Background responses",
      exact: true,
    });
    await expect(
      panel.getByText(/Polled every 30 s, tracked for 86,400 s/),
    ).toBeVisible();
    for (const [label, value] of [
      ["Open", "4"],
      ["Settled", "12"],
      ["Released", "2"],
      ["Held as unknown", "1"],
      ["Expired, held", "1"],
    ]) {
      const term = panel.getByText(label, { exact: true });
      await expect(term).toBeVisible();
      await expect(term.locator("xpath=following-sibling::dd")).toHaveText(
        value,
      );
    }
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `../.playwright-mcp/durability-background-${width}.png`,
      fullPage: true,
    });
  });
test("the background responses panel is absent while the flag is off", async ({
  page,
}) => {
  await mockDurability(page);
  await navigate(page);
  await openFold(page, "Durable receipt coverage");
  await expect(
    page.getByRole("region", { name: "Durable receipt coverage", exact: true }),
  ).toBeVisible();
  await expect(
    page.locator("summary").getByText("Background responses", { exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("region", { name: "Background responses", exact: true }),
  ).toHaveCount(0);
});
