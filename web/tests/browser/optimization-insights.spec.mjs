import { openFold } from "./fixtures.mjs";
import { test, expect } from "./audited.mjs";
import { setupQuotas } from "./quota-fixture.mjs";

// Optimization insights: effects, baseline states and advisory
// recommendations; capturing a baseline is an administrator write.
const report = {
  basis: "approved rates captured in baseline ob_1",
  applies_changes: false,
  note: "Estimates from approved rates, priced per request, not provider charges or guaranteed savings.",
  effects: [
    {
      effect: "gateway_cache",
      state: "measured",
      requests: 10,
      estimated_usd: "3",
      unpriced_requests: 0,
    },
    {
      effect: "provider_prompt_cache",
      state: "measured",
      requests: 5,
      estimated_usd: "-0.16",
      unpriced_requests: 3,
      gross_savings_usd: "0.09",
      write_premium_usd: "0.25",
      cache_write_unknown_requests: 7,
    },
    {
      effect: "prompt_compression",
      state: "not_measured",
      requests: 0,
      estimated_usd: "0",
      unpriced_requests: 0,
    },
  ],
  models: [
    {
      model: "public",
      state: "workload_changed",
      baseline_requests: 60,
      window_requests: 60,
    },
    {
      model: "cheap",
      state: "comparable",
      baseline_requests: 80,
      window_requests: 90,
      baseline_estimated_usd_per_request: "0.0022",
      window_estimated_usd_per_request: "0.00085",
    },
  ],
  recommendations: [
    {
      kind: "prompt_cache_underused",
      model: "public",
      confidence: "low",
      sample_requests: 60,
      ceiling_usd: "1.08",
      prerequisites: ["a stable prompt prefix"],
      caveats: ["ceiling, not an expectation"],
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
              billing_connectors: false,
              optimization_insights: true,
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
  await page.route("**/api/v1/admin/optimization**", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    if (req.method() !== "GET") {
      writes.push({
        path: url.pathname,
        body: JSON.parse(req.postData()),
        csrf: req.headers()["x-csrf-token"],
      });
      return route.fulfill({
        status: 201,
        json: { id: "ob_" + "2".repeat(24) },
      });
    }
    if (url.pathname.endsWith("/baselines"))
      return route.fulfill({
        json: {
          items: [
            {
              id: "ob_" + "1".repeat(24),
              name: "before",
              from: "2026-10-01T00:00:00Z",
              to: "2026-10-31T00:00:00Z",
            },
          ],
        },
      });
    writes.push({ path: url.pathname, query: url.search });
    return route.fulfill({ json: report });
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
      return route.fulfill({ json: { items: [connector] } });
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
  await openFold(page, "Optimization insights");

  return { writes };
}

test("optimization insights show effects, states and recommendations without applying changes", async ({
  page,
}) => {
  const { writes } = await setup(page);
  const effects = page.getByRole("table", { name: "Measured effects" });
  await expect(effects).toContainText("Not measured");
  // The prompt-cache effect is net: read savings minus the write premium,
  // with the requests whose writes are unknown counted apart.
  const prompt = effects.getByRole("row", { name: /provider_prompt_cache/ });
  await expect(prompt).toContainText("-0.16");
  await expect(prompt).toContainText("0.09 / 0.25");
  await expect(prompt).toContainText("7");
  await expect(
    effects.getByRole("row", { name: /gateway_cache/ }),
  ).toContainText("—");
  await expect(
    page.getByText("Estimates from approved rates, priced per request"),
  ).toBeVisible();
  await expect(page.getByText(/not applied/)).toHaveCount(0);
  const models = page.getByRole("table", {
    name: "Models against the baseline",
  });
  await expect(models).toContainText("Workload changed; not comparable");
  await expect(models).toContainText("0.0022 → 0.00085");
  await expect(
    page.getByRole("list", { name: "Recommendations" }),
  ).toContainText("ceiling 1.08 USD");
  await page
    .getByRole("combobox", { name: "Baseline", exact: true })
    .selectOption({ label: "before · 2026-10-01 – 2026-10-31" });
  await expect
    .poll(() => writes.some((w) => w.query?.includes("baseline_id=ob_1")))
    .toBe(true);
  await page
    .getByRole("button", { name: "Capture baseline (the 30 days before)" })
    .click();
  await expect.poll(() => writes.some((w) => w.body?.name)).toBe(true);
});

test("viewers read optimization insights without capturing baselines", async ({
  page,
}) => {
  await setup(page, { role: "viewer" });
  await expect(
    page.getByRole("table", { name: "Measured effects" }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Capture baseline (the 30 days before)" }),
  ).toHaveCount(0);
});
