import { formDialog } from "./form-dialog.mjs";
import { openFold } from "./fixtures.mjs";
import { test, expect } from "./audited.mjs";
import { setupQuotas, openQuotaFold } from "./quota-fixture.mjs";

for (const width of [1440, 390])
  test(`quota settings, rate source and long-context cache prices at ${width}px`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests } = await setupQuotas(page);
    await openFold(page.locator(".quota-page details"), "Approved rates");
    const rates = page.getByRole("region", { name: "Approved quota rates" });
    await expect(rates).toContainText("Source: console");
    await openQuotaFold(page, "Quota configuration");
    const panel = page.getByRole("region", { name: "Quota settings" });
    await expect(panel).toContainText("Source: YAML");
    await expect(panel).toContainText("Max function tools per request");
    await expect(
      panel
        .locator("dl > div")
        .filter({ hasText: "Max output tokens per reservation" })
        .locator("dd"),
    ).toHaveText("1,000,000");
    await expect(panel).toContainText("128");
    for (const label of [
      "Overrun alert tolerance (%)",
      "Overrun alert dedupe window (seconds)",
    ]) {
      const value = panel.locator("dl > div").filter({ hasText: label });
      await expect(value.locator("dd")).toHaveText("0");
    }
    // Out-of-bound values are refused before any request.
    await panel
      .getByRole("button", { name: "Edit quota settings", exact: true })
      .click();
    const form = formDialog(page, "Quota settings editor").locator("form");
    const tools = form.getByLabel("Max function tools per request");
    await tools.fill("5000");
    await expect(tools).toHaveAttribute("max", "4096");
    expect(await tools.evaluate((input) => input.validity.rangeOverflow)).toBe(
      true,
    );
    expect(await tools.evaluate((input) => input.matches(":invalid"))).toBe(
      true,
    );
    await form
      .getByRole("button", { name: "Save quota settings", exact: true })
      .click();
    expect(requests.filter((r) => r.path === "/quota-settings")).toHaveLength(
      0,
    );
    await expect(form.getByRole("alert")).toHaveCount(0);
    await form.screenshot({
      path: testInfo.outputPath(`native-bound-${width}.png`),
    });
    // Deliberate test-only inverse: retain the HTML bound while exercising
    // the independent React guard. Production does not disable validation.
    const originalNoValidate = await form.evaluate(
      (element) => element.noValidate,
    );
    expect(originalNoValidate).toBe(false);
    try {
      await form.evaluate((element) => {
        element.noValidate = true;
      });
      await form
        .getByRole("button", { name: "Save quota settings", exact: true })
        .click();
      await expect(form.getByRole("alert")).toContainText("max_tools");
      expect(requests.filter((r) => r.path === "/quota-settings")).toHaveLength(
        0,
      );
      await expect(tools).toHaveAttribute("max", "4096");
      expect(
        await tools.evaluate((input) => input.validity.rangeOverflow),
      ).toBe(true);
      await form.screenshot({
        path: testInfo.outputPath(`custom-guard-${width}.png`),
      });
    } finally {
      await form.evaluate((element, original) => {
        element.noValidate = original;
      }, originalNoValidate);
    }
    expect(await form.evaluate((element) => element.noValidate)).toBe(false);
    await form.getByLabel("Max function tools per request").fill("64");
    const output = form.getByLabel("Max output tokens per reservation");
    await expect(output).toHaveAttribute("max", "10000000");
    await output.fill("200000");
    await form.getByLabel("Overrun alert tolerance (%)").fill("10");
    await form
      .getByRole("button", { name: "Save quota settings", exact: true })
      .click();
    await expect(panel).toContainText("Source: console");
    const sent = requests.find(
      (r) => r.path === "/quota-settings" && r.method === "PUT",
    );
    expect(sent.body.settings).toMatchObject({
      max_tools: 64,
      max_output_tokens: 200000,
      overrun_alert_tolerance_percent: 10,
      max_items: 1024,
    });
    expect(sent.body.version).toBe(7);
    expect(sent.csrf).toBe("synthetic-csrf");
    // Revert returns to the YAML base.
    page.once("dialog", (dialog) => dialog.accept());
    await panel
      .getByRole("button", { name: "Revert settings to YAML", exact: true })
      .click();
    await expect(panel).toContainText("Source: YAML");
    expect(
      requests.filter(
        (r) => r.path === "/quota-settings" && r.method === "DELETE",
      ),
    ).toHaveLength(1);
    // A long-context tier's cache prices show beside its input price.
    await openQuotaFold(page, "Approved rates");
    await page
      .getByRole("button", { name: "Edit approved rates", exact: true })
      .click();
    const editor = formDialog(page, "Edit approved quota rates");
    const tiered = {
      provider_id: "synthetic-openai",
      connection: "c".repeat(64),
      model: "text-synthetic",
      input_usd_per_million: "3",
      output_usd_per_million: "15",
      cache_read_usd_per_million: "0.3",
      long_context: {
        threshold_tokens: 200000,
        input_usd_per_million: "6",
        output_usd_per_million: "22.5",
        cache_read_usd_per_million: "0.6",
        cache_write_usd_per_million: "7.5",
        cache_write_1h_usd_per_million: "12",
      },
      image_input_tokens: 1600,
      image_floor: "ceiling",
      revision: "approved-r2",
    };
    await editor
      .getByLabel("Approved rates JSON")
      .fill(JSON.stringify([tiered]));
    await editor
      .getByRole("button", { name: "Save approved rates", exact: true })
      .click();
    await expect(editor).toHaveCount(0);
    const row = rates.getByRole("row").filter({ hasText: "text-synthetic" });
    await expect(row).toContainText("Above 200000, cache read:");
    await expect(row).toContainText("Above 200000, cache write:");
    await expect(row).toContainText("Above 200000, cache write 1h:");
    await expect(row).toContainText("provider rule off");
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
  });
