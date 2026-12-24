import { openFold } from "./fixtures.mjs";
import { test, expect } from "./audited.mjs";
import { setupQuotas } from "./quota-fixture.mjs";

// External usage connectors: runs, reporting-only notice,
// possible overlap and the deferred sources.
const connector = {
  id: "openai-usage",
  source: "openai_usage_completions",
  account_id: "org",
  provider_id: "openai",
  finalization_hours: 48,
  admin_key_env: "OPENAI_ADMIN_KEY",
  credential_configured: true,
  runs: [
    {
      id: "eur_" + "2".repeat(24),
      period_start: "2026-10-15T00:00:00Z",
      period_end: "2026-11-15T00:00:00Z",
      records: 24,
      new_records: 24,
      corrected_records: 0,
      withdrawn_records: 0,
      created_at: "2026-11-14T10:00:00Z",
    },
  ],
};
const days = [
  {
    day: "2026-11-10T00:00:00Z",
    connector_id: "openai-usage",
    tool: "openai_api",
    model: "gpt-mini",
    actors: 1,
    requests: 40,
    sessions: 0,
    input_tokens: 1000,
    output_tokens: 100,
    provider_estimated_usd: null,
    state: "synced",
    possible_overlap: true,
  },
];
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
              billing_connectors: false,
              optimization_insights: false,
              external_usage_connectors: true,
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
  await page.route("**/api/v1/admin/external-usage**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    if (req.method() !== "GET") {
      writes.push({
        path: url.pathname,
        body: JSON.parse(req.postData()),
        csrf: req.headers()["x-csrf-token"],
      });
      return route.fulfill({
        json: { id: "eur_" + "1".repeat(24), records: 0 },
      });
    }
    if (url.pathname.endsWith("/connectors"))
      return route.fulfill({
        json: {
          usage_connectors: [connector],
          deferred_sources: ["github_copilot", "cursor"],
        },
      });
    return route.fulfill({ json: { days } });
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
  await openFold(page, "External usage");

  return { writes };
}

test("external usage shows runs, overlap and deferred sources, and syncs with CSRF", async ({
  page,
}) => {
  const { writes } = await setup(page);
  await expect(
    page.getByText("last run 24 records (24 new, 0 corrected, 0 withdrawn)"),
  ).toBeVisible();
  await expect(
    page.getByRole("table", { name: "External usage by day" }),
  ).toContainText("synced · possible overlap");
  await expect(
    page.getByText("Not yet available: github_copilot, cursor."),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Sync openai-usage (last 30 days)" })
    .click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].path).toContain(
    "/external-usage/connectors/openai-usage/sync",
  );
  expect(writes[0].csrf).toBeTruthy();
});

test("viewers read external usage without syncing", async ({ page }) => {
  await setup(page, { role: "viewer" });
  await expect(
    page.getByRole("table", { name: "External usage by day" }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Sync openai-usage (last 30 days)" }),
  ).toHaveCount(0);
});
