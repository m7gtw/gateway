import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Concurrency caps: rate policies carry max_concurrent, edited in the
// rate policy form and sent with the same PUT as the RPM; the status answer
// says what this replica holds of each cap.
const [team] = fixtures.teams;

async function mockRates(page, flags = {}) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.admin_role = "admin";
  config.can_manage = true;
  config.features.rate_limits = true;
  config.features.rate_policy_management = true;
  config.features.concurrency_limits = true;
  Object.assign(config.features, flags);
  config.rate_policies = [
    {
      id: "platform-cap",
      subject: "team",
      subject_id: team.id,
      rpm: 0,
      max_concurrent: 4,
      disabled: false,
      source: "console",
      declared: false,
    },
    ...config.rate_policies,
  ];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ method: req.method(), path, body: req.postDataJSON() });
      return route.fulfill({ json: { version: config.version + 1 } });
    }
    let data;
    if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/keys") data = { data: fixtures.keys };
    else if (path === "/rate-policies/status")
      data = {
        window_start: fixtures.event.at,
        resets_at: "2026-10-23T15:01:00Z",
        items: [{ id: "platform-rpm", rpm: 120, used: 30, remaining: 90 }],
        concurrency: {
          scope: "process",
          process_instance_id: "replica-a",
          items: [{ id: "platform-cap", max_concurrent: 4, in_flight: 3 }],
        },
      };
    else data = { data: [], items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  return { writes };
}

async function openRates(page) {
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Rate policies", exact: true })
    .click();
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Rate policies",
  );
}

test("a concurrency cap shows what this replica holds and saves with the policy", async ({
  page,
}) => {
  const { writes } = await mockRates(page);
  await openRates(page);
  const card = page.locator(".rate-policy-card", { hasText: "platform-cap" });
  await expect(card).toContainText("4 concurrent / replica");
  await expect(card).toContainText("3 in flight on this replica");
  await expect(card).not.toContainText("requests / minute");
  await expect(card).toContainText("Active");
  // The RPM policy keeps its minute counter.
  await expect(
    page.locator(".rate-policy-card", { hasText: "platform-rpm" }),
  ).toContainText("30 admitted");

  await card.getByRole("button", { name: "Manage platform-cap" }).click();
  await page.getByRole("button", { name: "Edit", exact: true }).click();
  const form = page.locator(".identity-form");
  const cap = form.getByLabel("Concurrent requests per replica (0 for none)");
  const rpm = form.getByLabel("Requests per minute (0 for none)");
  await expect(cap).toHaveValue("4");
  await expect(rpm).toHaveValue("0");
  // Neither limit is no policy.
  await cap.fill("0");
  await expect(
    form.getByRole("button", { name: "Save policy" }),
  ).toBeDisabled();
  await cap.fill("2");
  await rpm.fill("30");
  await form.getByRole("button", { name: "Save policy" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].path).toBe("/rate-policies/platform-cap");
  expect(writes[0].body.policy).toEqual({
    id: "platform-cap",
    subject: "team",
    subject_id: team.id,
    rpm: 30,
    max_concurrent: 2,
    disabled: false,
  });
});

test("end-user policies have no concurrency field, and a cap is staged while the flag is off", async ({
  page,
}) => {
  await mockRates(page, {
    concurrency_limits: false,
    end_user_rate_limits: true,
  });
  await openRates(page);
  const card = page.locator(".rate-policy-card", { hasText: "platform-cap" });
  await expect(card).toContainText("Staged");
  await expect(card).not.toContainText("in flight");

  await page.getByRole("button", { name: "Add policy" }).click();
  const form = page.locator(".identity-form");
  const cap = form.getByLabel("Concurrent requests per replica (0 for none)");
  await cap.fill("3");
  await expect(form).toContainText(
    "Staged: enforced once concurrency_limits is on.",
  );
  await form.getByLabel("Subject").selectOption("end_user");
  await expect(cap).toHaveCount(0);
});

test("the rate policy form with the concurrency field fits a narrow viewport", async ({
  page,
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await mockRates(page);
  await openRates(page);
  await page.getByRole("button", { name: "Add policy" }).click();
  await expect(
    page.getByLabel("Concurrent requests per replica (0 for none)"),
  ).toBeVisible();
  const overflow = await page.evaluate(
    () => document.documentElement.scrollWidth - window.innerWidth,
  );
  expect(overflow).toBeLessThanOrEqual(0);
});
