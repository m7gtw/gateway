import { test, expect } from "./audited.mjs";
import {
  setupQuotas,
  quotaCatalog,
  quotaLedger,
  quotaFingerprint,
} from "./quota-fixture.mjs";
const physical = {
  provider_id: "synthetic-openai",
  connection: "c".repeat(64),
  model: "whisper-1",
  unit: "audio_second",
  variant: "whisper_duration",
  unit_usd: "0.0001",
  revision: "approved_audio",
};
for (const width of [1440, 390])
  test(`physical units stay separate from token counts at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const { requests, advance } = await setupQuotas(page);
    const catalog = quotaCatalog();
    catalog.rates = [physical];
    const ledger = quotaLedger();
    ledger.items = [
      {
        ...ledger.items[0],
        state: "settled",
        unit: "audio_second",
        variant: "whisper_duration",
        reserved_measurement: 2000000,
        actual_measurement: 1333333,
        reserved_tokens: 0,
        actual_usd: "0.0001333333",
        input_tokens: 0,
        output_tokens: 0,
      },
    ];
    await page.route("**/api/v1/admin/quota-policies", (route) =>
      route.fulfill({ json: catalog }),
    );
    await page.route("**/api/v1/admin/quota-policies/ledger?**", (route) =>
      route.fulfill({ json: ledger }),
    );
    await page
      .getByRole("button", { name: "Refresh quotas", exact: true })
      .click();
    const rates = page.getByRole("region", { name: "Approved quota rates" });
    await expect(rates).toContainText("$0.0001 / audio_second");
    await expect(rates).toContainText("whisper_duration");
    const history = page.getByRole("region", {
      name: "Quota reservations ledger",
    });
    await expect(history).toContainText("2 audio_second");
    await expect(history).toContainText("1.333333 audio_second");
    await expect(history).toContainText("$0.0001333333");
    await page
      .getByRole("button", { name: "Edit approved rates", exact: true })
      .click();
    const editor = page.getByRole("form", {
      name: "Approved quota rates editor",
    });
    await editor
      .getByRole("textbox", { name: "Approved rates JSON", exact: true })
      .fill(JSON.stringify([{ ...physical, input_usd_per_million: "1" }]));
    await editor
      .getByRole("button", { name: "Save approved rates", exact: true })
      .click();
    await expect(editor.getByRole("alert")).toBeVisible();
    expect(
      requests.filter((r) => r.path === "/quota-rates" && r.method === "PUT"),
    ).toHaveLength(0);
    advance();
    await editor
      .getByRole("textbox", { name: "Approved rates JSON", exact: true })
      .fill(JSON.stringify([physical]));
    await editor
      .getByRole("button", { name: "Save approved rates", exact: true })
      .click();
    await expect(editor).toHaveCount(0);
    expect(
      requests.find((r) => r.path === "/quota-rates" && r.method === "PUT"),
    ).toMatchObject({
      csrf: "synthetic-csrf",
      body: {
        version: 7,
        base_fingerprint: quotaFingerprint,
        rates: [physical],
      },
    });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    const workspace = page.locator(".budget-workspace");
    // The inverse control needs a table wider than the viewport: long
    // fingerprints now wrap inside their cells, so widen it explicitly.
    await workspace.evaluate((el) => {
      el.querySelector(".quota-table").style.minWidth = "2400px";
      el.style.gridTemplateColumns = "auto";
      el.querySelector('[role="tabpanel"]').style.minWidth = "auto";
    });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth > innerWidth,
      ),
    ).toBe(true);
    await workspace.evaluate((el) => {
      el.style.removeProperty("grid-template-columns");
      el.querySelector('[role="tabpanel"]').style.removeProperty("min-width");
    });
    // With the workspace constraints back, even the wide table scrolls
    // inside its own container, not the page.
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await workspace.evaluate((el) =>
      el.querySelector(".quota-table").style.removeProperty("min-width"),
    );
  });
