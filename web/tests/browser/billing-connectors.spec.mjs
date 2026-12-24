import { openFold } from "./fixtures.mjs";
import { test, expect } from "./audited.mjs";
import { setupQuotas } from "./quota-fixture.mjs";

// Provider cost connectors: runs, sync with the frozen finance
// version and the daily reconciliation with explicit states.
const connector = {
  id: "anthropic-org",
  source: "anthropic_cost_report",
  provider_id: "anthropic",
  account_id: "org-main",
  admin_key_env: "ANTHROPIC_ADMIN_KEY",
  credential_configured: true,
  finalization_hours: 48,
  max_days: 31,
  runs: [
    {
      id: "bcr_" + "1".repeat(24),
      state: "imported",
      period_start: "2026-10-15T00:00:00Z",
      period_end: "2026-11-15T00:00:00Z",
      final_through: "2026-11-12T00:00:00Z",
      new_lines: 17,
      corrected_lines: 0,
      withdrawn_lines: 0,
      rows: 17,
      pages: 1,
      created_at: "2026-11-14T10:00:00Z",
    },
  ],
};
const recon = {
  provider_id: "anthropic",
  coverage: { provider_only: 1, comparable: 1, provisional: 1 },
  estimate_basis: "gateway valuation (estimate)",
  provider_basis: "provider cost report",
  days: [
    {
      day: "2026-11-10T00:00:00Z",
      state: "provider_only",
      provider_charged_usd: "0.12",
      gateway_requests: 0,
      gateway_estimated_usd: "0",
      gateway_not_fully_valued: 0,
      ledger_unknown_reservations: 0,
    },
    {
      day: "2026-11-11T00:00:00Z",
      state: "comparable",
      provider_charged_usd: "0.5",
      gateway_requests: 3,
      gateway_estimated_usd: "0.4",
      gateway_not_fully_valued: 0,
      ledger_unknown_reservations: 0,
      difference_usd: "0.1",
    },
    {
      day: "2026-11-13T00:00:00Z",
      state: "provisional",
      provider_charged_usd: null,
      gateway_requests: 0,
      gateway_estimated_usd: "0",
      gateway_not_fully_valued: 0,
      ledger_unknown_reservations: 0,
    },
  ],
};

async function setup(page, { role = "admin" } = {}) {
  await setupQuotas(page, { role });
  const writes = [];
  await page.evaluate(() => {
    const node = document.querySelector(".content");
    let f = node[Object.keys(node).find((k) => k.startsWith("__reactFiber$"))];
    while (f) {
      let h = f.memoizedState;
      while (h && typeof h === "object") {
        const v = h.memoizedState;
        if (v?.features?.quota_management !== undefined && h.queue?.dispatch) {
          h.queue.dispatch({
            ...v,
            features: {
              ...v.features,
              quota_finance: true,
              billing_connectors: true,
            },
          });
          return;
        }
        h = h.next;
      }
      f = f.return;
    }
    throw Error("synthetic config not found");
  });
  await page.route("**/api/v1/admin/quota-finance/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.split("/quota-finance/")[1];
    if (req.method() !== "GET") {
      writes.push({
        path,
        body: JSON.parse(req.postData()),
        csrf: req.headers()["x-csrf-token"],
      });
      return route.fulfill({
        json: { ...connector.runs[0], state: "no_change" },
      });
    }
    if (path === "connectors")
      return route.fulfill({ json: { billing_connectors: [connector] } });
    if (path === "reconciliation") return route.fulfill({ json: recon });
    if (path === "report")
      return route.fulfill({
        json: {
          version: 7,
          imports: [],
          lines: [],
          has_more: false,
          net_usd: "0",
          charges_usd: "0",
          credits_usd: "0",
          taxes_usd: "0",
          adjustments_usd: "0",
          total_lines: 0,
        },
      });
    return route.fulfill({ json: { items: [] } });
  });
  await page
    .getByRole("tab", { name: "Finance & reconciliation", exact: true })
    .click();
  await openFold(page, "Provider cost connectors");
  await expect(
    page.getByRole("heading", { name: "Provider cost connectors" }),
  ).toBeVisible();
  return { writes };
}

test("connectors list runs, sync with the finance version and show reconciliation states", async ({
  page,
}) => {
  const { writes } = await setup(page);
  await expect(
    page.getByText("Credential ANTHROPIC_ADMIN_KEY: set"),
  ).toBeVisible();
  await expect(
    page.getByRole("table", { name: "Runs of anthropic-org" }),
  ).toContainText("17 / 0 / 0");
  const daily = page.getByRole("table", { name: "Daily reconciliation" });
  await expect(daily.getByRole("row")).toHaveCount(4);
  await expect(daily).toContainText(
    "Provider only (traffic outside this gateway)",
  );
  await expect(daily).toContainText("0.1");
  await expect(page.getByLabel("Reconciliation coverage")).toContainText(
    "Comparable: 1",
  );
  await page.getByRole("button", { name: "Sync anthropic-org" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].path).toBe("connectors/anthropic-org/sync");
  expect(writes[0].body.version).toBe(7);
  expect(writes[0].csrf).toBeTruthy();
});

test("viewers read connectors without a sync button", async ({ page }) => {
  await setup(page, { role: "viewer" });
  await expect(
    page.getByRole("button", { name: "Sync anthropic-org" }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("table", { name: "Daily reconciliation" }),
  ).toBeVisible();
});
