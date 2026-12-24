import { formDialog } from "./form-dialog.mjs";
import { controlHeight } from "./fixtures.mjs";
import { test, expect } from "./audited.mjs";
import { dropBaseFieldRule, restoreRule } from "./layout-probe.mjs";
import {
  setupQuotas,
  quotaCatalog,
  quotaStatus,
  quotaLedger,
  quotaFingerprint,
  openQuotaFold,
} from "./quota-fixture.mjs";

async function changeConfig(page, patch) {
  await page.evaluate((patch) => {
    const node = document.querySelector(".content");
    const name = Object.keys(node).find((k) => k.startsWith("__reactFiber$"));
    let fiber = node[name];
    while (fiber) {
      let hook = fiber.memoizedState;
      while (hook && typeof hook === "object") {
        const value = hook.memoizedState;
        if (
          value?.features?.quota_management !== undefined &&
          value?.permissions &&
          hook.queue?.dispatch
        ) {
          hook.queue.dispatch({
            ...value,
            ...patch,
            features: { ...value.features, ...patch.features },
          });
          return;
        }
        hook = hook.next;
      }
      fiber = fiber.return;
    }
    throw Error("Synthetic config state was not located");
  }, patch);
  await page.evaluate(
    () =>
      new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))),
  );
}

test("quota freezes rate approvals across refreshes and conflict retries", async ({
  page,
}) => {
  const { requests, advance } = await setupQuotas(page, { conflict: true });
  await openQuotaFold(page, "Approved rates");
  await page
    .getByRole("button", { name: "Edit approved rates", exact: true })
    .click();
  const form = formDialog(page, "Edit approved quota rates");
  const rates = quotaCatalog().rates;
  rates[0].input_usd_per_million = "0.000002";
  await form.getByLabel("Approved rates JSON").fill(JSON.stringify(rates));
  advance();
  await form
    .getByRole("button", { name: "Refresh quotas", exact: true })
    .click();
  await expect(
    page.getByText("Loading quota observations…", { exact: true }),
  ).toHaveCount(0);
  for (let i = 0; i < 2; i++) {
    await form
      .getByRole("button", { name: "Save approved rates", exact: true })
      .click();
    await expect(page.getByRole("alert")).toContainText(
      "Quota version conflict",
    );
    await expect(
      form.getByRole("button", { name: "Save approved rates", exact: true }),
    ).toBeEnabled();
  }
  const writes = requests.filter((r) => r.method === "PUT");
  expect(writes).toHaveLength(2);
  for (const write of writes)
    expect(write).toMatchObject({
      path: "/quota-rates",
      csrf: "synthetic-csrf",
      body: { version: 7, base_fingerprint: quotaFingerprint, rates },
    });
  await expect(form.getByLabel("Approved rates JSON")).toHaveValue(
    JSON.stringify(rates),
  );
});

test("quota discards stale usage and ledger after partial observation failures", async ({
  page,
}) => {
  await setupQuotas(page);
  const status = page.getByRole("region", { name: "Current quota usage" });
  const ledger = page.getByRole("region", {
    name: "Quota reservations ledger",
  });
  await expect(status).toContainText("$0.125000000001");
  await page.route("**/quota-policies/status", (r) =>
    r.fulfill({
      status: 503,
      json: { error: { message: "Review observations unavailable" } },
    }),
  );
  await page.route("**/quota-policies/ledger?**", (r) =>
    r.fulfill({
      status: 503,
      json: { error: { message: "Review ledger unavailable" } },
    }),
  );
  await page
    .getByRole("button", { name: "Refresh quotas", exact: true })
    .click();
  await expect(status).toContainText("Current usage unavailable.");
  await expect(status).not.toContainText("$0.125000000001");
  await expect(ledger).toContainText("Reservation history unavailable.");
  await expect(ledger).not.toContainText("text-synthetic");
  await expect(
    page.getByRole("region", { name: "Quota policies" }),
  ).toContainText("platform_limit");
  await expect(page.getByRole("alert")).toContainText(
    "Review ledger unavailable",
  );
});

test("quota bounded ledger page changes use requested offset and replace old observations", async ({
  page,
}) => {
  await setupQuotas(page);
  const first = quotaLedger();
  first.items = Array.from({ length: 100 }, (_, i) => ({
    ...first.items[0],
    id: `review-reservation-${i}`,
  }));
  const offsets = [];
  await page.route("**/quota-policies/ledger?**", (r) => {
    const offset = Number(
      new URL(r.request().url()).searchParams.get("offset"),
    );
    offsets.push(offset);
    return r.fulfill({
      json: offset === 0 ? first : { items: [], limit: 100, offset },
    });
  });
  await page
    .getByRole("button", { name: "Refresh quotas", exact: true })
    .click();
  const next = page.getByRole("button", {
    name: "Next reservations",
    exact: true,
  });
  await expect(next).toBeEnabled();
  await next.click();
  await expect(
    page.getByText("No reservations on this page.", { exact: true }),
  ).toBeVisible();
  await expect(next).toBeDisabled();
  await expect(page.locator("body")).not.toContainText("review-reservation-0");
  await page
    .getByRole("button", { name: "Previous reservations", exact: true })
    .click();
  await expect(
    page.getByRole("region", { name: "Quota reservations ledger" }),
  ).toContainText("review-reservation-99");
  expect(offsets).toEqual([0, 100, 0]);
});

test("quota cancelled base adoption cannot mutate and management-off remains read only", async ({
  page,
}) => {
  const { requests } = await setupQuotas(page, {
    baseMismatch: true,
    flags: false,
  });
  page.once("dialog", (d) => d.dismiss());
  await page
    .getByRole("button", { name: "Approve reviewed YAML base", exact: true })
    .click();
  expect(requests.some((r) => r.method !== "GET")).toBe(false);
  await expect(
    page.getByRole("alert", { name: "Quota base mismatch" }),
  ).toBeVisible();
  await changeConfig(page, {
    features: {
      quota_management: false,
      budget_limits: true,
      tpm_limits: true,
    },
  });
  await expect(
    page.getByRole("button", { name: "Add quota policy", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", {
      name: "Approve reviewed YAML base",
      exact: true,
    }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("region", { name: "Current quota usage" }),
  ).toBeVisible();
  expect(requests.some((r) => r.method !== "GET")).toBe(false);
});

test("quota role downgrade removes drafts and a delayed catalog cannot republish global state", async ({
  page,
}) => {
  await setupQuotas(page);
  await page
    .getByRole("button", { name: "Manage platform_limit", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota platform_limit", exact: true })
    .click();
  let entered, release;
  const enteredPromise = new Promise((r) => (entered = r)),
    held = new Promise((r) => (release = r));
  await page.route("**/quota-policies", async (r) => {
    entered();
    await held;
    try {
      await r.fulfill({
        json: {
          ...quotaCatalog(),
          policies: [
            { ...quotaCatalog().policies[0], id: "PRIVATE_DELAYED_POLICY" },
          ],
        },
      });
    } catch {
      /* request was aborted by context change */
    }
  });
  await page
    .getByRole("button", { name: "Refresh quotas", exact: true })
    .click();
  await enteredPromise;
  await changeConfig(page, {
    admin_role: "team_viewer",
    permissions: ["analytics:read"],
    viewer_team_ids: ["team_synthetic"],
  });
  release();
  await expect(formDialog(page, /^((New|Edit) quota policy)$/)).toHaveCount(0);
  await expect(
    page.getByRole("heading", { name: "Budget & TPM", exact: true }),
  ).toHaveCount(0);
  await expect(page.locator("body")).not.toContainText(
    "PRIVATE_DELAYED_POLICY",
  );
  await expect(page.locator("body")).not.toContainText("20.000001");
});

for (const width of [1440, 390])
  test(`quota controls, amount coverage and CSP renderer at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    await setupQuotas(page, { unknown: true });
    await expect(
      page.getByRole("region", { name: "Current quota usage" }),
    ).toContainText("Unavailable / Unavailable");
    await expect(
      page.getByRole("region", { name: "Quota reservations ledger" }),
    ).toContainText("unknown");
    await page
      .getByRole("button", { name: "Add quota policy", exact: true })
      .click();
    const form = formDialog(page, /^((New|Edit) quota policy)$/);
    const input = form.getByLabel("Budget USD", { exact: true });
    const original = await input.evaluate((el) => {
      const s = getComputedStyle(el);
      return {
        bg: s.backgroundColor,
        radius: parseFloat(s.borderRadius),
        height: el.getBoundingClientRect().height,
      };
    });
    expect(original.radius).toBeGreaterThanOrEqual(8);
    expect(original.height).toBeGreaterThanOrEqual(await controlHeight(page));
    // Without the editor's own class the field is still the design system's
    // (the base rule every field starts from), and without that rule
    // too it is the browser's own: the check can tell them apart.
    await form
      .locator("form")
      .evaluate((el) => el.classList.remove("quota-editor"));
    const fill = () =>
      input.evaluate((el) => getComputedStyle(el).backgroundColor);
    expect(await fill()).toBe(original.bg);
    const base = await dropBaseFieldRule(page);
    expect(await fill()).not.toBe(original.bg);
    await restoreRule(page, base);
    await form
      .locator("form")
      .evaluate((el) => el.classList.add("quota-editor"));
    expect(await fill()).toBe(original.bg);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    expect(errors).toEqual([]);
  });

test("quota distinguishes non-budgeted, approved zero and missing settlement without inventing financial zero", async ({
  page,
}) => {
  await setupQuotas(page);
  const base = quotaLedger().items[0];
  const cases = [
    {
      ...base,
      id: "review-tpm-only",
      state: "settled",
      budget_applied: false,
      reserved_usd: "0",
      actual_usd: "0",
    },
    {
      ...base,
      id: "review-approved-zero",
      state: "settled",
      budget_applied: true,
      reserved_usd: "0",
      actual_usd: "0",
    },
    {
      ...base,
      id: "review-missing-amounts",
      state: "unknown",
      budget_applied: true,
      reserved_usd: undefined,
      actual_usd: undefined,
    },
    {
      ...base,
      id: "review-missing-dimension",
      state: "unknown",
      budget_applied: undefined,
      reserved_usd: "0",
      actual_usd: "0",
    },
  ];
  await page.route("**/quota-policies/ledger?**", (r) =>
    r.fulfill({ json: { items: cases, limit: 100, offset: 0 } }),
  );
  await page
    .getByRole("button", { name: "Refresh quotas", exact: true })
    .click();
  const ledger = page.getByRole("region", {
    name: "Quota reservations ledger",
  });
  const row = (id) => ledger.getByRole("row").filter({ hasText: id });
  await expect(row("review-tpm-only")).toContainText("Not applied");
  await expect(row("review-tpm-only")).not.toContainText("$0");
  await expect(
    row("review-approved-zero").getByRole("cell").nth(4),
  ).toContainText("$0");
  await expect(
    row("review-approved-zero").getByRole("cell").nth(6),
  ).toContainText("$0");
  await expect(
    row("review-missing-amounts").getByRole("cell").nth(4),
  ).toContainText("Unavailable");
  await expect(
    row("review-missing-amounts").getByRole("cell").nth(6),
  ).toContainText("Unavailable");
  await expect(
    row("review-missing-dimension").getByRole("cell").nth(4),
  ).toContainText("Unavailable");
  await expect(
    row("review-missing-dimension").getByRole("cell").nth(6),
  ).toContainText("Unavailable");
});
