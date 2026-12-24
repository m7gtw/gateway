import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { setupQuotas, quotaFingerprint } from "./quota-fixture.mjs";
import { fixtures } from "./fixtures.mjs";

const team = () => fixtures.teams[0].id;
const template = () => ({
  id: "team_tree",
  subject: "team",
  subject_id: team(),
  tpm: 10000,
  budget_usd: "20",
  budget_period: "day",
  child: { selector: "key", tpm: 2000, budget_usd: "5" },
  source: "console",
});
const children = (path) => ({
  policy_id: decodeURIComponent(path.split("/")[2]),
  subject: "team",
  subject_id: team(),
  child: { selector: "key", tpm: 2000, budget_usd: "5" },
  budget_period: "day",
  observed_at: "2026-11-14T12:00:00Z",
  truncated: false,
  children: [
    {
      child_id: "key_alpha",
      tokens_used: 1500,
      tokens_remaining: 500,
      committed_usd: "4.5",
      remaining_usd: "0.5",
    },
    {
      child_id: "key_beta",
      tokens_used: 10,
      tokens_remaining: 1990,
      committed_usd: "0.01",
      remaining_usd: "4.99",
    },
  ],
});

for (const width of [1440, 390])
  test(`per-child template editor and usage at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const { requests } = await setupQuotas(page, {
      features: { hierarchical_quotas: true },
      policies: [template()],
      children,
    });
    const usage = page.getByRole("region", { name: "Per-child usage" });
    await expect(usage).toContainText("key_alpha");
    await expect(usage).toContainText("500 left");
    await expect(usage).toContainText("4.99 left");
    expect(
      requests.some((r) => r.path === "/quota-policies/team_tree/children"),
    ).toBe(true);
    await expect(
      page.getByRole("region", { name: "Quota policies" }),
    ).toContainText("Each key:");
    await page
      .getByRole("button", { name: "Manage team_tree", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Edit quota team_tree", exact: true })
      .click();
    const form = formDialog(page, /^((New|Edit) quota policy)$/);
    await form
      .getByText("Budget overrides, child limits and alerts", { exact: true })
      .click();
    await expect(form.getByLabel("Child selector")).toHaveValue("key");
    await expect(form.getByLabel("Per-child TPM")).toHaveValue("2000");
    // A child ceiling above the parent's is refused before any write.
    await form.getByLabel("Per-child TPM").fill("20000");
    await form
      .getByRole("button", { name: "Save quota policy", exact: true })
      .click();
    await expect(form.getByRole("alert")).toContainText(
      "cannot exceed the parent",
    );
    expect(requests.filter((r) => r.method === "PUT")).toHaveLength(0);
    await form.getByLabel("Per-child TPM").fill("3000");
    await form.getByLabel("Per-child TPD").fill("50000");
    await form.getByLabel("Per-child budget period").selectOption("month");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await form
      .getByRole("button", { name: "Save quota policy", exact: true })
      .click();
    await expect(form).toHaveCount(0);
    expect(requests.find((r) => r.method === "PUT").body).toMatchObject({
      version: 7,
      base_fingerprint: quotaFingerprint,
      policy: {
        id: "team_tree",
        child: {
          selector: "key",
          tpm: 3000,
          tpd: 50000,
          budget_usd: "5",
          budget_period: "month",
        },
      },
    });
    expect(errors).toEqual([]);
  });

test("per-child template is read only and usage hidden without the flag", async ({
  page,
}) => {
  const { requests } = await setupQuotas(page, {
    policies: [template()],
    children,
  });
  await expect(
    page.getByRole("region", { name: "Quota policies" }),
  ).toContainText("Each key:");
  await expect(
    page.getByRole("region", { name: "Per-child usage" }),
  ).toHaveCount(0);
  expect(requests.some((r) => r.path.endsWith("/children"))).toBe(false);
  await page
    .getByRole("button", { name: "Manage team_tree", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit quota team_tree", exact: true })
    .click();
  const form = formDialog(page, /^((New|Edit) quota policy)$/);
  await expect(form).toContainText("require the hierarchical_quotas flag");
  await expect(
    form.getByRole("button", { name: "Save quota policy", exact: true }),
  ).toBeDisabled();
});
