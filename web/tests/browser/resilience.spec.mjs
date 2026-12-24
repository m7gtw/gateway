import { test, expect } from "./audited.mjs";
import {
  expectInsightPresentation,
  insightPresentation,
} from "./visualChecks.mjs";
import { fixtures } from "./fixtures.mjs";

async function openResilience(
  page,
  { disabled = false, unavailable = false } = {},
) {
  const config = structuredClone(fixtures.config);
  config.features.circuit_breaker = !disabled;
  let statusCalls = 0;
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      await route.fulfill({
        status: 405,
        json: { error: { message: "Fixtures reject writes" } },
      });
      return;
    }
    if (path === "/resilience") {
      statusCalls++;
      if (unavailable) {
        await route.fulfill({
          status: 503,
          json: { error: { message: "Unavailable" } },
        });
        return;
      }
      await route.fulfill({
        json: {
          scope: "process",
          process_instance_id: "synthetic-process",
          observed_at: "2026-10-23T20:00:00Z",
          failure_threshold: 3,
          open_duration_ms: 30000,
          items: [
            {
              destination_id: "non-secret-hash",
              provider_id: "openai",
              model_id: "gpt-test",
              state: "open",
              failure_count: 3,
              next_probe_at: "2026-10-23T20:00:30Z",
              probe_in_flight: false,
            },
          ],
        },
      });
      return;
    }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/keys"
              ? { data: fixtures.keys }
              : path === "/teams"
                ? { data: fixtures.teams }
                : path === "/users"
                  ? { data: fixtures.users }
                  : { items: [] };
    await route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await nav.isVisible()) await nav.click();
  await page.getByRole("button", { name: "Providers", exact: true }).click();
  // Cache and resilience are tabs of Providers.
  if (await page.getByRole("tab", { name: "Resilience", exact: true }).count())
    await page.getByRole("tab", { name: "Resilience", exact: true }).click();
  if (await nav.isVisible()) {
    await expect(nav).toHaveAttribute("aria-expanded", "false");
    await expect
      .poll(async () =>
        page
          .locator(".sidebar")
          .evaluate((el) => el.getBoundingClientRect().right),
      )
      .toBeLessThanOrEqual(0);
  }
  return {
    panel: page.getByRole("region", { name: "Destination circuit breakers" }),
    getStatusCalls: () => statusCalls,
  };
}

test("circuit breaker status declares process scope and does not represent it as global health", async ({
  page,
}) => {
  const { panel } = await openResilience(page);
  await expect(
    panel.getByText("openai / gpt-test", { exact: true }),
  ).toBeVisible();
  await expect(
    panel.getByText("open · 3 consecutive failures", { exact: true }),
  ).toBeVisible();
  await panel.locator(".help-tip-button").click();
  await expect(
    panel.getByText("Each replica has independent circuit state.", {
      exact: false,
    }),
  ).toBeVisible();
  await expect(
    panel.getByText("Next probe eligible:", { exact: false }),
  ).toBeVisible();
});

test("circuit breaker flag off never requests process observations", async ({
  page,
}) => {
  const { panel, getStatusCalls } = await openResilience(page, {
    disabled: true,
  });
  await expect(panel).toHaveCount(0);
  expect(getStatusCalls()).toBe(0);
});

test("circuit breaker status failure is explicit without stale healthy claim", async ({
  page,
}) => {
  const { panel } = await openResilience(page, { unavailable: true });
  await expect(panel.getByRole("alert")).toContainText(
    "Circuit status unavailable",
  );
  await expect(
    panel.getByText("openai / gpt-test", { exact: true }),
  ).toHaveCount(0);
});

for (const width of [1440, 632, 390]) {
  test(`resilience keeps styled actions, title and section spacing at ${width}px`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const panel = (await openResilience(page)).panel;
    await expect(
      panel.getByRole("heading", {
        name: "Destination circuit breakers",
        exact: true,
      }),
    ).toBeVisible();
    await expectInsightPresentation(panel);
    await panel.screenshot({
      path: testInfo.outputPath("resilience-panel.png"),
    });
    // Inverse: restore the native button and touching sections from the report.
    await panel.evaluate((el) => {
      el.querySelector("header > button").removeAttribute("class");
      el.style.marginTop = "0";
      // The neighbor above (the tab's explanation) also sits flush.
      if (el.previousElementSibling)
        el.previousElementSibling.style.marginBottom = "0";
    });
    const broken = await insightPresentation(panel);
    expect(broken.native).toBe(true);
    expect(broken.radius).toBeLessThan(8);
    expect(broken.previousGap).toBeLessThan(20);
  });
}

test("malformed routing status is contained and does not remove the circuit panel", async ({
  page,
}) => {
  const { panel } = await openResilience(page);
  await expect(
    panel.getByRole("heading", {
      name: "Destination circuit breakers",
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    page
      .getByRole("region", { name: "Routing & destination capacity" })
      .getByRole("alert"),
  ).toContainText("Invalid process status response");
});
