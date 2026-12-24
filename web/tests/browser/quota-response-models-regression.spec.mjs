import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import {
  setupQuotas,
  quotaCatalog,
  quotaFingerprint,
  openQuotaFold,
} from "./quota-fixture.mjs";
for (const width of [1440, 390])
  test(`independent approved response models stay explicit and frozen with decimal rates at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests, advance } = await setupQuotas(page, { conflict: true });
    await openQuotaFold(page, "Approved rates");
    await page
      .getByRole("button", { name: "Edit approved rates", exact: true })
      .click();
    const form = formDialog(page, "Edit approved quota rates");
    const field = form.getByLabel("Approved rates JSON");
    const rates = quotaCatalog().rates;
    for (const invalid of [null, ["gpt-*"], ["duplicate", "duplicate"], [42]]) {
      await field.fill(
        JSON.stringify([{ ...rates[0], response_models: invalid }]),
      );
      await form
        .getByRole("button", { name: "Save approved rates", exact: true })
        .click();
      await expect(form.getByRole("alert")).toBeVisible();
      expect(requests.filter((r) => r.method === "PUT")).toHaveLength(0);
    }
    rates[0].response_models = [
      "text-synthetic-2026-10-24",
      "Provider/Exact:Revision+2",
    ];
    rates[0].input_usd_per_million = "0.150001";
    rates[0].output_usd_per_million = "0.600001";
    const raw = JSON.stringify(rates);
    await field.fill(raw);
    advance();
    await form
      .getByRole("button", { name: "Refresh quotas", exact: true })
      .click();
    await form
      .getByRole("button", { name: "Save approved rates", exact: true })
      .click();
    await expect(page.getByRole("alert").last()).toContainText(
      "Quota version conflict",
    );
    const write = requests.filter((r) => r.method === "PUT");
    expect(write).toHaveLength(1);
    expect(write[0]).toMatchObject({
      csrf: "synthetic-csrf",
      body: { version: 7, base_fingerprint: quotaFingerprint, rates },
    });
    await expect(field).toHaveValue(raw);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });
