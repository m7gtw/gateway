import { test, expect } from "./audited.mjs";
import { setupQuotas } from "./quota-fixture.mjs";
async function governance(page, options = {}) {
  const setup = await setupQuotas(page, options);
  const requests = [];
  let version = 4;
  const account = {
    id: "qa_syntheticorg",
    kind: "organization",
    name: "Synthetic organization",
    parent_id: "",
    version: 4,
    disabled: false,
    created_at: "2026-10-24T12:00:00Z",
  };
  await page.route(
    /\/api\/v1\/admin\/quota-(accounts|attributions|alerts)/,
    async (route) => {
      const req = route.request(),
        path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
      requests.push({
        path,
        method: req.method(),
        body: req.postDataJSON(),
        csrf: req.headers()["x-csrf-token"],
      });
      if (req.method() !== "GET")
        return route.fulfill({
          status: req.method() === "POST" && path.endsWith("/ack") ? 204 : 200,
          json:
            req.method() === "POST" && path.endsWith("/ack")
              ? undefined
              : { ...account, version: version + 1 },
        });
      return route.fulfill({
        json: {
          items:
            path === "/quota-accounts"
              ? [{ ...account, version }]
              : path === "/quota-attributions"
                ? [
                    {
                      key_id: "key_synthetic",
                      user_id: "usr_synthetic",
                      project_id: "",
                      organization_id: account.id,
                      version: 3,
                      disabled: false,
                    },
                  ]
                : [
                    {
                      id: "qalert_synthetic",
                      policy_id: "soft_limit",
                      subject: "organization",
                      subject_id: account.id,
                      threshold: 80,
                      committed_usd: "8.000000000001",
                      budget_usd: "10",
                      basis: "reservation",
                      request_id: "synthetic-request",
                      trace_id: "a".repeat(32),
                      created_at: "2026-10-24T12:00:00Z",
                    },
                  ],
        },
      });
    },
  );
  await page
    .getByRole("tab", { name: "Attribution & alerts", exact: true })
    .click();
  return {
    ...setup,
    requests,
    advance: () => {
      version = 9;
    },
  };
}
for (const width of [1440, 390])
  test(`financial account frozen draft and responsive controls ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests, advance } = await governance(page);
    await expect(
      page.getByRole("heading", { name: "Financial attribution & alerts" }),
    ).toBeVisible();
    await expect(page.getByText("US$8.000000000001 / US$10")).toBeVisible();
    await page
      .getByRole("button", { name: "Edit Synthetic organization", exact: true })
      .click();
    const form = page.getByRole("form", { name: "Budget account editor" });
    await expect(
      form.getByLabel("Account kind", { exact: true }),
    ).toBeDisabled();
    const input = form.getByLabel("Account name", { exact: true });
    const style = await input.evaluate((el) => {
      const s = getComputedStyle(el);
      return {
        radius: parseFloat(s.borderRadius),
        height: el.getBoundingClientRect().height,
      };
    });
    expect(style.radius).toBeGreaterThanOrEqual(8);
    expect(style.height).toBeGreaterThanOrEqual(36);
    advance();
    await page
      .getByRole("button", { name: "Refresh governance", exact: true })
      .click();
    await expect(form).toContainText("version 4");
    await input.fill("Reviewed organization");
    await form
      .getByRole("button", { name: "Save budget account", exact: true })
      .click();
    await expect(form).toHaveCount(0);
    expect(requests.find((r) => r.method === "PUT")).toMatchObject({
      path: "/quota-accounts/qa_syntheticorg",
      csrf: "synthetic-csrf",
      body: { version: 4, name: "Reviewed organization", kind: "organization" },
    });
    expect(requests.find((r) => r.method === "PUT").body.id).toBeUndefined();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });
test("financial attribution submits captured version and soft policy rejects invalid thresholds", async ({
  page,
}) => {
  const { requests } = await governance(page);
  await page
    .getByRole("button", {
      name: "Edit attribution key_synthetic",
      exact: true,
    })
    .click();
  const form = page.getByRole("form", { name: "Key attribution editor" });
  await expect(
    form.getByLabel("Attribution key ID", { exact: true }),
  ).toBeDisabled();
  await form
    .getByRole("button", { name: "Save attribution", exact: true })
    .click();
  await expect
    .poll(() =>
      requests.some(
        (r) => r.path.includes("quota-attributions/") && r.method === "PUT",
      ),
    )
    .toBe(true);
  expect(
    requests.find(
      (r) => r.path.includes("quota-attributions/") && r.method === "PUT",
    ),
  ).toMatchObject({
    body: {
      version: 3,
      key_id: "key_synthetic",
      user_id: "usr_synthetic",
      organization_id: "qa_syntheticorg",
    },
  });
  await page
    .getByRole("tab", { name: "Limits & reservations", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota platform_limit", exact: true })
    .click();
  const policy = page.getByRole("form", { name: "Quota policy editor" });
  await policy.getByLabel("Alert thresholds", { exact: true }).fill("80, 80");
  await policy
    .getByRole("button", { name: "Save quota policy", exact: true })
    .click();
  await expect(policy.getByRole("alert")).toContainText("sorted unique");
});
test("read-only budget viewers cannot create accounts or acknowledge alerts", async ({
  page,
}) => {
  await governance(page, { role: "viewer" });
  await expect(
    page.getByRole("heading", { name: "Financial attribution & alerts" }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Create budget account", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: /Acknowledge alert/ }),
  ).toHaveCount(0);
  await expect(page.getByText("Unacknowledged", { exact: true })).toBeVisible();
});
