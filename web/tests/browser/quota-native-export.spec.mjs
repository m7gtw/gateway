import { controlHeight, openFold } from "./fixtures.mjs";
import { test, expect } from "./audited.mjs";
import { setupQuotas } from "./quota-fixture.mjs";
async function changeConfig(page, patch) {
  await page.evaluate((patch) => {
    let f =
      document.querySelector(".content")[
        Object.keys(document.querySelector(".content")).find((k) =>
          k.startsWith("__reactFiber$"),
        )
      ];
    while (f) {
      let h = f.memoizedState;
      while (h && typeof h === "object") {
        const v = h.memoizedState;
        if (v?.features?.quota_management !== undefined && h.queue?.dispatch) {
          h.queue.dispatch({
            ...v,
            ...patch,
            features: { ...v.features, ...patch.features },
          });
          return;
        }
        h = h.next;
      }
      f = f.return;
    }
    throw Error("No synthetic config");
  }, patch);
  await page.evaluate(
    () =>
      new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))),
  );
}
const report = (version) => ({
  version,
  currency: "USD",
  trust: "operator_attested_export",
  invoice_coverage: "not_verified",
  total_lines: 0,
  matched_lines: 0,
  unmatched_lines: 0,
  aggregate_lines: 0,
  charges_usd: "0.000000000001",
  credits_usd: "0",
  taxes_usd: "0",
  adjustments_usd: "0",
  net_usd: "0.000000000001",
  linked_estimated_usd: "0",
  imports: [],
  lines: [],
  has_more: false,
});
async function setup(
  page,
  { role = "admin", conflict = false, delayed = false } = {},
) {
  await setupQuotas(page, { role });
  let version = 4,
    reads = 0,
    release;
  const writes = [];
  await page.route("**/quota-finance/**", async (route) => {
    const r = route.request();
    if (r.method() === "GET") {
      reads++;
      return route.fulfill({ json: report(version) });
    }
    writes.push({ raw: r.postData(), csrf: r.headers()["x-csrf-token"] });
    if (delayed) await new Promise((r) => (release = r));
    return route.fulfill(
      conflict
        ? {
            status: 409,
            json: { error: { message: "Independent version conflict" } },
          }
        : { json: { version: ++version } },
    );
  });
  await changeConfig(page, { features: { quota_finance: true } });
  await page
    .getByRole("tab", { name: "Finance & reconciliation", exact: true })
    .click();
  await expect(
    page.getByRole("heading", {
      name: "Provider billing & reconciliation",
      exact: true,
    }),
  ).toBeVisible();
  if (role === "admin") await openFold(page, "Provider cost exports");
  return {
    writes,
    advance: () => version++,
    reads: () => reads,
    release: () => release?.(),
  };
}
test("independent native export preserves duplicate keys for backend validation, frozen version, CSRF and refresh", async ({
  page,
}) => {
  const s = await setup(page);
  await page
    .getByRole("button", { name: "Start native import", exact: true })
    .click();
  const raw = '{ "id":"first", "id":"last", "amount":"0.000000000001" }';
  await page.getByLabel("Native billing statement JSON").fill(raw);
  s.advance();
  await page
    .getByRole("button", { name: "Refresh report", exact: true })
    .click();
  const before = s.reads();
  await page
    .getByRole("button", { name: "Import native export", exact: true })
    .click();
  await openFold(page, "Provider cost exports");
  await expect(
    page.getByRole("button", { name: "Start native import", exact: true }),
  ).toBeEnabled();
  expect(s.writes).toHaveLength(1);
  expect(s.writes[0]).toEqual({
    raw: `{"version":4,"statement":${raw}}`,
    csrf: "synthetic-csrf",
  });
  await expect.poll(() => s.reads()).toBeGreaterThan(before);
  expect(
    await page.evaluate(() =>
      JSON.stringify({ ...localStorage, ...sessionStorage }),
    ),
  ).not.toContain('"id":"first"');
});
test("independent native export conflict never rebases the draft or clears original evidence", async ({
  page,
}) => {
  const s = await setup(page, { conflict: true });
  await page
    .getByRole("button", { name: "Start native import", exact: true })
    .click();
  const raw = '{"id":"keep-original"}';
  await page.getByLabel("Native billing statement JSON").fill(raw);
  s.advance();
  for (let i = 0; i < 2; i++) {
    await page
      .getByRole("button", { name: "Import native export", exact: true })
      .click();
    await expect(page.getByRole("alert")).toContainText(
      "Independent version conflict",
    );
  }
  expect(s.writes.map((w) => JSON.parse(w.raw).version)).toEqual([4, 4]);
  await expect(page.getByLabel("Native billing statement JSON")).toHaveValue(
    raw,
  );
  await page
    .getByRole("button", { name: "Discard draft", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Start native import", exact: true })
    .click();
  await expect(page.getByLabel("Native billing statement JSON")).toHaveValue(
    "",
  );
  await expect(
    page.getByText("Draft finance version 5.", { exact: false }),
  ).toBeVisible();
});
test("independent native export pending success cannot restore evidence after role and feature loss", async ({
  page,
}) => {
  const s = await setup(page, { delayed: true });
  await page
    .getByRole("button", { name: "Start native import", exact: true })
    .click();
  await page
    .getByLabel("Native billing statement JSON")
    .fill('{"id":"sensitive-synthetic-draft"}');
  await page
    .getByRole("button", { name: "Import native export", exact: true })
    .click();
  await expect.poll(() => s.writes.length).toBe(1);
  await changeConfig(page, {
    admin_role: "viewer",
    permissions: ["quotas:read"],
    features: { quota_finance: false },
  });
  s.release();
  await expect(page.getByLabel("Native billing statement JSON")).toHaveCount(0);
  await expect(
    page.getByRole("tab", { name: "Finance & reconciliation", exact: true }),
  ).toHaveCount(0);
  await changeConfig(page, {
    admin_role: "admin",
    permissions: ["quotas:read", "quotas:manage"],
    features: { quota_finance: true },
  });
  await page
    .getByRole("tab", { name: "Finance & reconciliation", exact: true })
    .click();
  await openFold(page, "Provider cost exports");
  await expect(
    page.getByRole("button", { name: "Start native import", exact: true }),
  ).toBeEnabled();
  expect(s.writes).toHaveLength(1);
});
test("independent finance viewer offers read-only retention preview and no import controls", async ({
  page,
}) => {
  await setup(page, { role: "viewer" });
  for (const label of [
    "Start native import",
    "Confirm archival",
    "Import statement",
  ])
    await expect(
      page.getByRole("button", { name: label, exact: true }),
    ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Preview archival", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Browse archive", exact: true }),
  ).toBeVisible();
});
for (const width of [1440, 390])
  test(`independent native billing controls use theme and bounded layout at ${width}px with inverse style control`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("console", (m) => {
      if (m.type() === "error") errors.push(m.text());
    });
    await setup(page);
    await page
      .getByRole("button", { name: "Start native import", exact: true })
      .click();
    await page
      .getByLabel("Native billing statement JSON")
      .fill('{"id":"synthetic"}');
    await expect(
      page.getByLabel("Native billing statement JSON"),
    ).toBeVisible();
    const metrics = async () =>
      page
        .locator(".quota-native-import button")
        .first()
        .evaluate((el) => {
          const s = getComputedStyle(el);
          return {
            radius: parseFloat(s.borderRadius),
            height: el.getBoundingClientRect().height,
            border: s.borderStyle,
            overflow: document.documentElement.scrollWidth > innerWidth,
          };
        });
    const styled = await metrics();
    expect(styled.radius).toBeGreaterThanOrEqual(6);
    expect(styled.height).toBeGreaterThanOrEqual(await controlHeight(page));
    expect(styled.border).not.toBe("outset");
    expect(styled.overflow).toBe(false);
    expect(
      errors.filter((s) => /Content Security Policy|Refused to/.test(s)),
    ).toEqual([]);
    await page.evaluate(() => {
      for (const sheet of document.styleSheets)
        for (let i = sheet.cssRules.length - 1; i >= 0; i--)
          if (sheet.cssRules[i].selectorText === ".quota-native-import button")
            sheet.deleteRule(i);
    });
    const inverse = await metrics();
    expect(
      inverse.radius < 6 || inverse.height < 36 || inverse.border === "outset",
    ).toBe(true);
  });

test("independent finance observation failure removes stale totals instead of presenting them as current", async ({
  page,
}) => {
  await setup(page);
  await openFold(page, "Imported billing totals");
  const totals = page.getByRole("region", { name: "Imported billing totals" });
  await expect(totals).toContainText("$0.000000000001");
  await page.route("**/quota-finance/report?**", (r) =>
    r.fulfill({
      status: 503,
      json: { error: { message: "Independent finance unavailable" } },
    }),
  );
  await page
    .getByRole("button", { name: "Refresh report", exact: true })
    .click();
  await expect(page.getByRole("alert")).toContainText(
    "Independent finance unavailable",
  );
  await expect(totals).toHaveCount(0);
});

test("independent finance estimate subtotal displays unknown and legacy coverage explicitly", async ({
  page,
}) => {
  await setup(page);
  await openFold(page, "Imported billing totals");
  const total = page
    .getByRole("region", { name: "Imported billing totals" })
    .locator("article")
    .filter({ hasText: "Linked gateway estimates" });
  await expect(total).toContainText("Estimate coverage unavailable");
  await page.route("**/quota-finance/report?**", (r) =>
    r.fulfill({
      json: {
        ...report(5),
        linked_estimate_lines: 0,
        linked_unestimated_lines: 2,
      },
    }),
  );
  await page
    .getByRole("button", { name: "Refresh report", exact: true })
    .click();
  await expect(total).toContainText(
    "0 estimated · 2 unknown · linked lines only",
  );
  await expect(total).not.toContainText("Estimate coverage unavailable");
});
