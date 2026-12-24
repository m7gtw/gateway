import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import {
  setupQuotas,
  quotaCatalog,
  quotaFingerprint,
  openQuotaFold,
} from "./quota-fixture.mjs";
test("response model approvals remain explicit in captured rate draft", async ({
  page,
}) => {
  const { requests } = await setupQuotas(page);
  const catalog = quotaCatalog();
  catalog.rates[0].response_models = ["model-revision-2026"];
  await page.route("**/api/v1/admin/quota-policies", (route) =>
    route.fulfill({ json: catalog }),
  );
  await page
    .getByRole("button", { name: "Refresh quotas", exact: true })
    .click();
  await openQuotaFold(page, "Approved rates");
  await expect(
    page.getByRole("region", { name: "Approved quota rates" }),
  ).toContainText("Approved responses: model-revision-2026");
  await page
    .getByRole("button", { name: "Edit approved rates", exact: true })
    .click();
  const form = formDialog(page, "Edit approved quota rates");
  await form
    .getByRole("textbox", { name: "Approved rates JSON", exact: true })
    .fill(JSON.stringify([{ ...catalog.rates[0], response_models: ["*"] }]));
  await form
    .getByRole("button", { name: "Save approved rates", exact: true })
    .click();
  await expect(form.getByRole("alert")).toBeVisible();
  expect(
    requests.some((r) => r.path === "/quota-rates" && r.method === "PUT"),
  ).toBe(false);
  await form
    .getByRole("textbox", { name: "Approved rates JSON", exact: true })
    .fill(JSON.stringify(catalog.rates));
  await form
    .getByRole("button", { name: "Save approved rates", exact: true })
    .click();
  await expect(form).toHaveCount(0);
  expect(
    requests.find((r) => r.path === "/quota-rates" && r.method === "PUT"),
  ).toMatchObject({
    csrf: "synthetic-csrf",
    body: {
      version: 7,
      base_fingerprint: quotaFingerprint,
      rates: catalog.rates,
    },
  });
});
