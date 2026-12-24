import { formDialog } from "./form-dialog.mjs";
import { controlHeight } from "./fixtures.mjs";
import { test, expect } from "./audited.mjs";
import { dropBaseFieldRule, restoreRule } from "./layout-probe.mjs";
import {
  setupQuotas,
  quotaFingerprint,
  openQuotaFold,
} from "./quota-fixture.mjs";
for (const width of [1440, 390])
  test(`quota dashboard and frozen policy editor at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests, advance } = await setupQuotas(page, { direct: true });
    await expect(
      page.getByRole("heading", { name: "Budget & TPM", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("region", { name: "Current quota usage" }),
    ).toContainText("US$0.125000000001 / US$19.875");
    await expect(
      page.getByRole("region", { name: "Quota reservations ledger" }),
    ).toContainText("unknown");
    await page
      .getByRole("button", { name: "Manage platform_limit", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Edit quota platform_limit", exact: true })
      .click();
    const editor = formDialog(page, /^((New|Edit) quota policy)$/);
    await expect(
      editor.getByLabel("Policy ID", { exact: true }),
    ).toBeDisabled();
    const themed = await editor
      .getByLabel("Budget USD", { exact: true })
      .evaluate((el) => {
        const s = getComputedStyle(el);
        return {
          bg: s.backgroundColor,
          radius: parseFloat(s.borderRadius),
          height: el.getBoundingClientRect().height,
        };
      });
    expect(themed.radius).toBeGreaterThanOrEqual(8);
    expect(themed.height).toBeGreaterThanOrEqual(await controlHeight(page));
    expect(themed.bg).toBe("rgb(12, 24, 35)");
    // Without the editor's class and the base rule every field starts from,
    // the field is the browser's own.
    await editor
      .locator("form")
      .evaluate((el) => el.classList.remove("quota-editor"));
    const base = await dropBaseFieldRule(page);
    expect(
      await editor
        .getByLabel("Budget USD", { exact: true })
        .evaluate((el) => getComputedStyle(el).backgroundColor),
    ).not.toBe(themed.bg);
    await restoreRule(page, base);
    await editor
      .locator("form")
      .evaluate((el) => el.classList.add("quota-editor"));
    advance();
    await editor
      .getByRole("button", { name: "Refresh quotas", exact: true })
      .click();
    await expect(
      page.getByText("Loading quota observations…", { exact: true }),
    ).toHaveCount(0);
    await editor.getByLabel("Budget USD", { exact: true }).fill("21.000001");
    await editor
      .getByRole("button", { name: "Save quota policy", exact: true })
      .click();
    await expect(editor).toHaveCount(0);
    expect(requests.find((r) => r.method === "PUT")).toMatchObject({
      path: "/quota-policies/platform_limit",
      csrf: "synthetic-csrf",
      body: {
        version: 7,
        base_fingerprint: quotaFingerprint,
        policy: { budget_usd: "21.000001", tpm: 10000, subject: "team" },
      },
    });
    expect(requests.some((r) => ["/keys", "/teams"].includes(r.path))).toBe(
      false,
    );
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });
test("quota missing observations never display zero and outage clears availability", async ({
  page,
}) => {
  await setupQuotas(page, { unknown: true });
  const status = page.getByRole("region", { name: "Current quota usage" });
  await expect(status).toContainText("Unavailable / Unavailable");
  await expect(status).not.toContainText("$0 / $0");
  await page.route("**/quota-policies", (route) =>
    route.fulfill({
      status: 503,
      json: { error: { message: "Synthetic quota outage" } },
    }),
  );
  await page
    .getByRole("button", { name: "Refresh quotas", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText("Synthetic quota outage");
  await expect(status).toHaveCount(0);
});
test("quota rate editing preserves exact strings and rejects unapproved identity", async ({
  page,
}) => {
  const { requests } = await setupQuotas(page);
  await openQuotaFold(page, "Approved rates");
  await page
    .getByRole("button", { name: "Edit approved rates", exact: true })
    .click();
  const form = formDialog(page, "Edit approved quota rates");
  await form
    .getByLabel("Approved rates JSON")
    .fill('[{"provider_id":"synthetic","model":"fake"}]');
  await form
    .getByRole("button", { name: "Save approved rates", exact: true })
    .click();
  await expect(form.getByRole("alert")).toBeVisible();
  expect(requests.filter((r) => r.method === "PUT")).toHaveLength(0);
  await form.getByLabel("Approved rates JSON").fill(
    JSON.stringify([
      {
        provider_id: "synthetic",
        connection: "a".repeat(64),
        model: "text-synthetic",
        revision: "review-2",
        input_usd_per_million: "0.000001",
        output_usd_per_million: "2.000001",
      },
    ]),
  );
  await form
    .getByRole("button", { name: "Save approved rates", exact: true })
    .click();
  await expect(form).toHaveCount(0);
  expect(
    requests.find((r) => r.method === "PUT").body.rates[0]
      .input_usd_per_million,
  ).toBe("0.000001");
});
test("quota conflict keeps draft and original reviewed concurrency evidence", async ({
  page,
}) => {
  const { requests } = await setupQuotas(page, { conflict: true });
  await page
    .getByRole("button", { name: "Manage platform_limit", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota platform_limit", exact: true })
    .click();
  const form = formDialog(page, /^((New|Edit) quota policy)$/);
  await form.getByLabel("TPM ceiling").fill("12000");
  for (let i = 0; i < 2; i++) {
    await form
      .getByRole("button", { name: "Save quota policy", exact: true })
      .click();
    await expect(form.getByRole("alert")).toContainText(
      "Quota version conflict",
    );
    await expect(
      form.getByRole("button", { name: "Save quota policy", exact: true }),
    ).toBeEnabled();
  }
  expect(
    requests.filter((r) => r.method === "PUT").map((r) => r.body.version),
  ).toEqual([7, 7]);
  await expect(form.getByLabel("TPM ceiling")).toHaveValue("12000");
});
for (const role of ["viewer", "operator"])
  test(`quota ${role} reads without financial mutation controls`, async ({
    page,
  }) => {
    const { requests } = await setupQuotas(page, { role });
    await expect(
      page.getByRole("region", { name: "Current quota usage" }),
    ).toBeVisible();
    await expect(
      page.getByRole("button", { name: "Add quota policy", exact: true }),
    ).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: "Edit approved rates", exact: true }),
    ).toHaveCount(0);
    expect(requests.every((r) => r.method === "GET")).toBe(true);
  });
for (const role of ["user", "team_viewer", "team_admin"])
  test(`quota ${role} has no global quota menu or network calls`, async ({
    page,
  }) => {
    const { menu, requests } = await setupQuotas(page, { role });
    await expect(menu).toHaveCount(0);
    expect(requests.some((r) => r.path.startsWith("/quota"))).toBe(false);
  });
test("latent quota management and explicit base adoption preserve state", async ({
  page,
}) => {
  const { requests } = await setupQuotas(page, {
    flags: false,
    baseMismatch: true,
  });
  await expect(page.getByLabel("Quota enforcement state")).toContainText(
    "Budgets Disabled",
  );
  await expect(page.getByLabel("Quota enforcement state")).toContainText(
    "TPM Disabled",
  );
  page.once("dialog", (d) => d.accept());
  await page
    .getByRole("button", { name: "Approve reviewed YAML base", exact: true })
    .click();
  await expect(
    page.getByRole("region", { name: "Quota base mismatch" }),
  ).toHaveCount(0);
  expect(requests.find((r) => r.method === "POST")).toMatchObject({
    path: "/quota-policies/adopt-base",
    body: { version: 7, base_fingerprint: quotaFingerprint },
  });
});
test("all quota flags disabled avoids the feature", async ({ page }) => {
  const { menu, requests } = await setupQuotas(page, {
    flags: false,
    management: false,
  });
  await expect(menu).toHaveCount(0);
  expect(requests.some((r) => r.path.startsWith("/quota"))).toBe(false);
});
test("quota console handles empty catalog, status and ledger", async ({
  page,
}) => {
  await setupQuotas(page, { empty: true });
  await expect(
    page.getByText("No quota policies yet.", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("No active quota windows to display.", { exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Next reservations", exact: true }),
  ).toBeDisabled();
});

test("quota create, disable and revert keep explicit subject and reviewed state", async ({
  page,
}) => {
  const { requests } = await setupQuotas(page);
  await page
    .getByRole("button", { name: "Add quota policy", exact: true })
    .click();
  const form = formDialog(page, /^((New|Edit) quota policy)$/);
  await form.getByLabel("Policy ID", { exact: true }).fill("key_budget");
  await form.getByLabel("Subject", { exact: true }).selectOption("key");
  await form.getByLabel("Subject ID", { exact: true }).fill("key_synthetic");
  await form.getByLabel("Budget USD", { exact: true }).fill("10.000001");
  await form.getByLabel("Budget period", { exact: true }).selectOption("month");
  await form
    .getByText("Budget overrides, child limits and alerts", { exact: true })
    .click();
  await form.getByLabel("Disable this policy").check();
  await form
    .getByRole("button", { name: "Save quota policy", exact: true })
    .click();
  await expect(form).toHaveCount(0);
  expect(requests.find((r) => r.method === "PUT").body).toMatchObject({
    version: 7,
    base_fingerprint: quotaFingerprint,
    policy: {
      id: "key_budget",
      subject: "key",
      subject_id: "key_synthetic",
      budget_usd: "10.000001",
      budget_period: "month",
      disabled: true,
    },
  });
  page.once("dialog", (dialog) => dialog.accept());
  await page
    .getByRole("button", { name: "Manage key_budget", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Revert quota key_budget", exact: true })
    .click();
  await expect(
    page.getByText("No quota policies yet.", { exact: true }),
  ).toBeVisible();
  expect(requests.find((r) => r.method === "DELETE")).toMatchObject({
    path: "/quota-policies/key_budget",
    body: { version: 8, base_fingerprint: quotaFingerprint },
  });
});
test("quota rates revert uses YAML source and preserves explicit confirmation", async ({
  page,
}) => {
  const { requests } = await setupQuotas(page);
  page.once("dialog", (dialog) => dialog.dismiss());
  await openQuotaFold(page, "Approved rates");
  await page
    .getByRole("button", { name: "Revert rates to YAML", exact: true })
    .click();
  expect(requests.some((r) => r.method === "DELETE")).toBe(false);
  page.once("dialog", (dialog) => dialog.accept());
  await openQuotaFold(page, "Approved rates");
  await page
    .getByRole("button", { name: "Revert rates to YAML", exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: "Revert rates to YAML", exact: true }),
  ).toHaveCount(0);
  expect(requests.find((r) => r.method === "DELETE")).toMatchObject({
    path: "/quota-rates",
    body: { version: 7, base_fingerprint: quotaFingerprint },
    csrf: "synthetic-csrf",
  });
});

test("TPM-only reservations never present synthetic USD zero as measured money", async ({
  page,
}) => {
  await setupQuotas(page);
  const row = page
    .getByRole("region", { name: "Quota reservations ledger" })
    .getByRole("row")
    .filter({ hasText: "chat-tpm-only" });
  await expect(row).toContainText("500 / Not applied");
  await expect(row).not.toContainText("$0");
  await expect(row.getByRole("cell").last()).toContainText("Not applied");
});

test("F02 quota settings conflict retains the reviewed draft and original guards", async ({
  page,
}) => {
  const { requests, advance } = await setupQuotas(page, { conflict: true });
  await openQuotaFold(page, "Quota configuration");
  await page
    .getByRole("button", { name: "Edit quota settings", exact: true })
    .click();
  const editor = formDialog(page, "Quota settings editor");
  await editor.getByLabel(/^Max messages per request/).fill("2048");
  advance();
  const response = page.waitForResponse(
    (r) =>
      new URL(r.url()).pathname.endsWith("/quota-policies") &&
      r.request().method() === "GET",
  );
  const refresh = editor.getByRole("button", {
    name: "Refresh quotas",
    exact: true,
  });
  await refresh.click();
  expect((await (await response).json()).version).toBe(10);
  await expect(refresh).toBeEnabled();
  await editor
    .getByRole("button", { name: "Save quota settings", exact: true })
    .click();
  await expect(editor.getByRole("alert")).toHaveText("Quota version conflict");
  await expect(editor).toBeVisible();
  await expect(editor.getByLabel(/^Max messages per request/)).toHaveValue(
    "2048",
  );
  expect(
    requests.findLast(
      (r) => r.path === "/quota-settings" && r.method === "PUT",
    ),
  ).toMatchObject({
    csrf: "synthetic-csrf",
    body: {
      version: 7,
      base_fingerprint: quotaFingerprint,
      settings: { max_items: 2048 },
    },
  });
});
