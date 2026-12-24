import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { setupQuotas, quotaFingerprint } from "./quota-fixture.mjs";

// A budget policy over an explicit subject list and the membership
// subject, in the policy editor.
for (const width of [1440, 390])
  test(`subject list and membership policies at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const { requests } = await setupQuotas(page, {
      features: { quota_subject_lists: true, membership_budgets: true },
      policies: [
        {
          id: "shared_limits",
          subject: "subjects",
          subject_id: "",
          subjects: [
            { subject: "key", id: "key_alpha" },
            { subject: "membership", id: "user_ana/team_core" },
          ],
          tpm: 1000,
          source: "console",
        },
      ],
    });
    await expect(
      page.getByRole("region", { name: "Quota policies" }),
    ).toContainText("key:key_alpha, membership:user_ana/team_core");
    await page
      .getByRole("button", { name: "Add quota policy", exact: true })
      .click();
    const form = formDialog(page, /^((New|Edit) quota policy)$/);
    await form.getByLabel("Policy ID", { exact: true }).fill("listed");
    await form.getByLabel("Subject", { exact: true }).selectOption("subjects");
    const list = form.getByLabel("Listed subjects");
    // A malformed line is refused before any write.
    await list.fill("key:key_alpha\nmodel:public");
    await form.getByLabel("TPM ceiling", { exact: true }).fill("500");
    await form
      .getByRole("button", { name: "Save quota policy", exact: true })
      .click();
    await expect(form.getByRole("alert")).toContainText("Each listed subject");
    expect(requests.filter((r) => r.method === "PUT")).toHaveLength(0);
    await list.fill(
      "key:key_alpha\nteam:team_core\nmembership:user_ana/team_core",
    );
    await expect(form).toContainText("3 listed.");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `../.playwright-mcp/quota-subject-list-${width}.png`,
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
        id: "listed",
        subject: "subjects",
        subject_id: "",
        subjects: [
          { subject: "key", id: "key_alpha" },
          { subject: "team", id: "team_core" },
          { subject: "membership", id: "user_ana/team_core" },
        ],
        tpm: 500,
      },
    });
    expect(errors).toEqual([]);
  });

test("membership policy needs <user>/<team>; options hidden without the flags", async ({
  page,
}) => {
  await setupQuotas(page, { features: { membership_budgets: true } });
  await page
    .getByRole("button", { name: "Add quota policy", exact: true })
    .click();
  const form = formDialog(page, /^((New|Edit) quota policy)$/);
  const subject = form.getByLabel("Subject", { exact: true });
  await expect(subject.locator('option[value="subjects"]')).toHaveCount(0);
  await form.getByLabel("Policy ID", { exact: true }).fill("member");
  await subject.selectOption("membership");
  await form.getByLabel("Subject ID", { exact: true }).fill("user_ana");
  await form.getByLabel("TPM ceiling", { exact: true }).fill("50");
  await form
    .getByRole("button", { name: "Save quota policy", exact: true })
    .click();
  await expect(form.getByRole("alert")).toContainText(
    "A membership is <user ID>/<team ID>.",
  );
});
