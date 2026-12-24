import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { setupQuotas, quotaFingerprint } from "./quota-fixture.mjs";
import { fixtures } from "./fixtures.mjs";

// Budget tiers (budget_fallbacks) on a quota policy, in the policy
// editor and the policy list.
const tiered = () => ({
  id: "tiered_budget",
  subject: "team",
  subject_id: fixtures.teams[0].id,
  budget_usd: "50",
  budget_period: "month",
  budget_fallbacks: [
    { at_percent: 80, model: "public-mini", from: ["public"] },
    { at_percent: 95, model: "public-nano" },
  ],
  disabled: false,
  source: "console",
});

for (const width of [1440, 390])
  test(`budget fallbacks are listed and edited at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const { requests } = await setupQuotas(page, {
      features: { budget_fallbacks: true },
      policies: [tiered()],
    });
    await expect(
      page.getByRole("region", { name: "Quota policies" }),
    ).toContainText("Budget fallbacks · 80% → public-mini, 95% → public-nano");
    await page
      .getByRole("button", { name: "Manage tiered_budget", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Edit quota tiered_budget", exact: true })
      .click();
    const form = formDialog(page, /^((New|Edit) quota policy)$/);
    await form
      .getByText("Budget overrides, child limits and alerts", { exact: true })
      .click();
    const tiers = form.getByLabel("Budget fallbacks", { exact: true });
    await expect(tiers).toHaveValue(
      "80 = public-mini from public\n95 = public-nano",
    );
    // A line that is not a tier, or a tier at 100%, is refused before any
    // write.
    await tiers.fill("80 public-mini");
    await form
      .getByRole("button", { name: "Save quota policy", exact: true })
      .click();
    await expect(form.getByRole("alert")).toContainText(
      "Write one budget fallback per line",
    );
    await tiers.fill("100 = public-mini");
    await form
      .getByRole("button", { name: "Save quota policy", exact: true })
      .click();
    await expect(form.getByRole("alert")).toContainText(
      "ascending unique numbers from 1 to 99",
    );
    expect(requests.filter((r) => r.method === "PUT")).toHaveLength(0);
    await tiers.fill(
      "70 = public-mini from public, public-pro\n90 = public-nano",
    );
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `../.playwright-mcp/quota-budget-fallbacks-${width}.png`,
      fullPage: true,
    });
    await form
      .getByRole("button", { name: "Save quota policy", exact: true })
      .click();
    await expect(form).toHaveCount(0);
    expect(requests.find((r) => r.method === "PUT").body).toMatchObject({
      version: 7,
      base_fingerprint: quotaFingerprint,
      policy: {
        id: "tiered_budget",
        budget_usd: "50",
        budget_fallbacks: [
          {
            at_percent: 70,
            model: "public-mini",
            from: ["public", "public-pro"],
          },
          { at_percent: 90, model: "public-nano" },
        ],
      },
    });
    expect(errors).toEqual([]);
  });

test("budget fallbacks are hidden without the flag and need a budget", async ({
  page,
}) => {
  const { requests } = await setupQuotas(page, {
    features: { budget_fallbacks: true },
  });
  await page
    .getByRole("button", { name: "Add quota policy", exact: true })
    .click();
  const form = formDialog(page, /^((New|Edit) quota policy)$/);
  // Without a budget the tiers cannot be written.
  await expect(
    form.getByLabel("Budget fallbacks", { exact: true }),
  ).toBeDisabled();
  await form.getByLabel("Policy ID", { exact: true }).fill("tiers_new");
  await form
    .getByLabel("Subject ID", { exact: true })
    .fill(fixtures.teams[0].id);
  await form.getByLabel("Budget USD", { exact: true }).fill("10");
  await form
    .getByText("Budget overrides, child limits and alerts", { exact: true })
    .click();
  await form
    .getByLabel("Budget fallbacks", { exact: true })
    .fill("75 = public-mini");
  await form
    .getByRole("button", { name: "Save quota policy", exact: true })
    .click();
  await expect(form).toHaveCount(0);
  expect(requests.find((r) => r.method === "PUT").body.policy).toMatchObject({
    id: "tiers_new",
    budget_usd: "10",
    budget_fallbacks: [{ at_percent: 75, model: "public-mini" }],
  });

  await page.unrouteAll({ behavior: "ignoreErrors" });
  await setupQuotas(page);
  await page
    .getByRole("button", { name: "Add quota policy", exact: true })
    .click();
  await expect(
    formDialog(page, /^((New|Edit) quota policy)$/).getByLabel(
      "Budget fallbacks",
      { exact: true },
    ),
  ).toHaveCount(0);
});
