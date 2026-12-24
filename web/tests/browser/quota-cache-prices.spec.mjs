import { formDialog } from "./form-dialog.mjs";
import { openFold } from "./fixtures.mjs";
import { test, expect } from "./audited.mjs";
import { setupQuotas, openQuotaFold } from "./quota-fixture.mjs";

const cacheRate = {
  provider_id: "synthetic",
  connection: "a".repeat(64),
  model: "agent-synthetic",
  revision: "cache-1",
  input_usd_per_million: "3",
  output_usd_per_million: "15",
  cache_read_usd_per_million: "0.3",
  cache_write_usd_per_million: "3.75",
};

for (const width of [1440, 390])
  test(`quota rate cache prices save exactly and show in the table at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests } = await setupQuotas(page);
    await openQuotaFold(page, "Approved rates");
    await openFold(page.locator(".quota-page details"), "Approved rates");
    await page
      .getByRole("button", { name: "Edit approved rates", exact: true })
      .click();
    const form = formDialog(page, "Edit approved quota rates");
    await expect(form).toContainText("cache_read_usd_per_million");
    const field = form.getByLabel("Approved rates JSON");
    const save = form.getByRole("button", {
      name: "Save approved rates",
      exact: true,
    });
    // A cache price on a physical-unit rate, a malformed cache price and a
    // lone audio price are refused before any request.
    for (const bad of [
      {
        ...cacheRate,
        input_usd_per_million: "0",
        output_usd_per_million: "0",
        unit: "image",
        variant: "1024x1024_standard",
        unit_usd: "0.04",
      },
      { ...cacheRate, cache_read_usd_per_million: 0.3 },
      { ...cacheRate, cache_write_usd_per_million: "3.7500001" },
      { ...cacheRate, audio_input_usd_per_million: "32" },
    ]) {
      await field.fill(JSON.stringify([bad]));
      await save.click();
      await expect(form.getByRole("alert")).toBeVisible();
    }
    expect(requests.filter((r) => r.method === "PUT")).toHaveLength(0);
    await field.fill(JSON.stringify([cacheRate]));
    await save.click();
    await expect(form).toHaveCount(0);
    const sent = requests.find((r) => r.method === "PUT").body.rates[0];
    expect(sent.cache_read_usd_per_million).toBe("0.3");
    expect(sent.cache_write_usd_per_million).toBe("3.75");
    const row = page.getByRole("row").filter({ hasText: "agent-synthetic" });
    await expect(row).toContainText("Cache read:");
    await expect(row).toContainText("Cache write:");
    // A long-context tier, one-hour writes and an image ceiling save as
    // sent and show beside the base prices.
    await openQuotaFold(page, "Approved rates");
    await openFold(page.locator(".quota-page details"), "Approved rates");
    await page
      .getByRole("button", { name: "Edit approved rates", exact: true })
      .click();
    const tiered = {
      ...cacheRate,
      revision: "cache-2",
      cache_write_1h_usd_per_million: "6",
      long_context: {
        threshold_tokens: 200000,
        input_usd_per_million: "6",
        output_usd_per_million: "22.5",
      },
      image_input_tokens: 1600,
      max_images: 20,
    };
    const again = formDialog(page, "Edit approved quota rates");
    await again
      .getByLabel("Approved rates JSON")
      .fill(JSON.stringify([tiered]));
    await again
      .getByRole("button", { name: "Save approved rates", exact: true })
      .click();
    await expect(again).toHaveCount(0);
    const saved = requests.filter((r) => r.method === "PUT").at(-1).body
      .rates[0];
    expect(saved.long_context.threshold_tokens).toBe(200000);
    expect(saved.image_input_tokens).toBe(1600);
    await expect(row).toContainText("Cache write 1h:");
    await expect(row).toContainText("Above 200000 input tokens:");
    await expect(row).toContainText(
      "Image ceiling: 1600 tokens, up to 20 images",
    );
    // A long fingerprint wraps inside its own cell instead of running into
    // the prices beside it (cells do not wrap by default).
    const fits = await row
      .locator("td")
      .first()
      .evaluate((cell) => {
        const code = cell.querySelector("code:last-of-type");
        return {
          wraps: getComputedStyle(code).whiteSpace,
          inside:
            code.getBoundingClientRect().right <=
            cell.getBoundingClientRect().right + 1,
        };
      });
    expect(fits).toEqual({ wraps: "normal", inside: true });
    // The prices sit in the table's own cells; the page does not scroll
    // sideways on a phone.
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
    // A ceiling below what an image can bill on the model's family is
    // warned beside the rate, and still saved: the operator decides.
    await expect(row.getByRole("note")).toHaveCount(0);
    await openQuotaFold(page, "Approved rates");
    await openFold(page.locator(".quota-page details"), "Approved rates");
    await page
      .getByRole("button", { name: "Edit approved rates", exact: true })
      .click();
    const nova = {
      ...tiered,
      model: "amazon.nova-lite-v1:0",
      revision: "nova-1",
      image_input_tokens: 2000,
    };
    const third = formDialog(page, "Edit approved quota rates");
    await third
      .getByLabel("Approved rates JSON")
      .fill(JSON.stringify([tiered, nova]));
    await third
      .getByRole("button", { name: "Save approved rates", exact: true })
      .click();
    await expect(third).toHaveCount(0);
    expect(
      requests.filter((r) => r.method === "PUT").at(-1).body.rates,
    ).toHaveLength(2);
    const novaRow = page
      .getByRole("row")
      .filter({ hasText: "amazon.nova-lite-v1:0" });
    await expect(novaRow.getByRole("note")).toContainText(
      "up to 2621 input tokens",
    );
    const widened = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(widened).toBeLessThanOrEqual(1);
  });
