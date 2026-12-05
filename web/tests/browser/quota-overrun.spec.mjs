import { test, expect } from "./audited.mjs";
import { setupQuotas, quotaLedger } from "./quota-fixture.mjs";

for (const width of [1440, 390])
  test(`a settlement above its reservation shows the overrun at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await setupQuotas(page);
    const ledger = quotaLedger();
    ledger.items = [
      {
        ...ledger.items[0],
        state: "settled",
        reserved_tokens: 5000,
        input_tokens: 10,
        output_tokens: 90000,
        overrun_tokens: 85010,
        overrun_usd: "0.17501",
        actual_usd: "0.18001",
      },
      { ...ledger.items[1], overrun_tokens: undefined },
    ];
    await page.route("**/api/v1/admin/quota-policies/ledger?**", (route) =>
      route.fulfill({ json: ledger }),
    );
    await page
      .getByRole("button", { name: "Refresh quotas", exact: true })
      .click();
    const history = page.getByRole("region", {
      name: "Quota reservations ledger",
    });
    await expect(history).toContainText(
      "Over the reservation by 85,010 tokens",
    );
    await expect(history).toContainText("Over the reservation by US$0.17501");
    // Only the overrun row carries the notes, one per unit.
    await expect(history.getByText("Over the reservation by")).toHaveCount(2);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(1);
  });
