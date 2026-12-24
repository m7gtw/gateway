import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { setupQuotas, quotaFingerprint } from "./quota-fixture.mjs";
import { fixtures } from "./fixtures.mjs";

// Budgets per AI coding tool. The policy editor's Clients field, the
// clients of a policy in the list and the per-client rows of the status.
const team = fixtures.teams[0].id;
const toolPolicy = {
  id: "eng_claude",
  subject: "team",
  subject_id: team,
  budget_usd: "120",
  budget_period: "month",
  clients: ["claude-code"],
  source: "console",
};

for (const width of [1440, 390])
  test(`clients of a quota policy at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const { requests } = await setupQuotas(page, {
      features: { ai_tool_budgets: true },
      policies: [toolPolicy],
      statusItems: [
        {
          id: "eng_claude",
          subject: "team",
          subject_id: team,
          client: "claude-code",
          budget_usd: "120",
          budget_period: "month",
          committed_usd: "31.5",
          remaining_usd: "88.5",
          budget_resets_at: "2026-11-01T00:00:00Z",
        },
      ],
    });
    // The list and the status name the client of the policy.
    await expect(
      page.getByRole("region", { name: "Quota policies" }),
    ).toContainText("Clients: claude-code");
    await expect(
      page.getByRole("region", { name: "Current quota usage" }),
    ).toContainText("client claude-code");

    await page
      .getByRole("button", { name: "Add quota policy", exact: true })
      .click();
    const form = formDialog(page, /^((New|Edit) quota policy)$/);
    await form.getByLabel("Policy ID", { exact: true }).fill("alex_copilot");
    await form.getByLabel("Subject", { exact: true }).selectOption("user");
    await form.getByLabel("Subject ID", { exact: true }).fill("usr_alex");
    await form.getByLabel("TPM ceiling", { exact: true }).fill("5000");
    const clients = form.getByLabel("Clients", { exact: true });
    await expect(clients).toBeEnabled();
    await expect(form).toContainText("never replaces them");
    // A name the server would refuse is refused before any write.
    await clients.fill("Copilot Chat!");
    await form
      .getByRole("button", { name: "Save quota policy", exact: true })
      .click();
    await expect(form.getByRole("alert")).toContainText("up to 16 unique");
    expect(requests.filter((r) => r.method === "PUT")).toHaveLength(0);
    // A model policy takes no clients.
    await form.getByLabel("Subject", { exact: true }).selectOption("model");
    await expect(clients).toBeDisabled();
    await form.getByLabel("Subject", { exact: true }).selectOption("user");
    // Changing the subject clears its ID.
    await form.getByLabel("Subject ID", { exact: true }).fill("usr_alex");
    await clients.fill("copilot, user-agent:githubcopilotchat");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth + 1,
      ),
    ).toBe(true);
    await page.screenshot({
      path: `../.playwright-mcp/quota-clients-${width}.png`,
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
        id: "alex_copilot",
        subject: "user",
        subject_id: "usr_alex",
        clients: ["copilot", "user-agent:githubcopilotchat"],
        tpm: 5000,
      },
    });
    expect(errors).toEqual([]);
  });

test("clients field follows the ai_tool_budgets flag", async ({ page }) => {
  // Flag off, no clients policy: the field is not offered.
  await setupQuotas(page);
  await page
    .getByRole("button", { name: "Add quota policy", exact: true })
    .click();
  const form = formDialog(page, /^((New|Edit) quota policy)$/);
  await expect(form.getByLabel("Clients", { exact: true })).toHaveCount(0);
});

test("a stored clients policy stays visible with the flag off", async ({
  page,
}) => {
  const { requests } = await setupQuotas(page, { policies: [toolPolicy] });
  await page
    .getByRole("region", { name: "Quota policies" })
    .getByRole("button", { name: /^Manage / })
    .first()
    .click();
  await page.getByRole("button", { name: /^Edit quota / }).click();
  const form = formDialog(page, /^((New|Edit) quota policy)$/);
  const clients = form.getByLabel("Clients", { exact: true });
  await expect(clients).toHaveValue("claude-code");
  await expect(clients).toBeDisabled();
  await expect(form).toContainText("Clients require the ai_tool_budgets flag.");
  // Saving another field keeps the list.
  await form
    .getByRole("button", { name: "Save quota policy", exact: true })
    .click();
  await expect(form).toHaveCount(0);
  expect(requests.find((r) => r.method === "PUT").body.policy.clients).toEqual([
    "claude-code",
  ]);
});
