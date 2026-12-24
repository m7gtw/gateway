import { test, expect } from "./audited.mjs";
import { fixtures, openSettingsGroup } from "./fixtures.mjs";

// Catalog_review: the review screen shows the diff and sends exact
// decisions with CSRF; nothing is applied by the import itself.
async function openReview(page, { viewer = false } = {}) {
  const config = structuredClone(fixtures.config);
  config.features.catalog_review = true;
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (p) => !p.endsWith(":manage"),
    );
  }
  const draft = {
    id: "cd_test",
    source: "modelsdev",
    source_url: "https://models.dev/api.json",
    fetched_at: "2026-11-17T12:00:00Z",
    status: "open",
    entries: 2,
    pending: 2,
    created_at: "2026-11-17T12:00:01Z",
    created_by: "admin",
    items: [
      {
        entry: 1,
        kind: "price",
        change: "changed",
        provider_id: "openai",
        model_id: "gpt-4.1-mini-long-model-identifier-for-wrapping",
        input_per_million: "0.6",
        output_per_million: "2.4",
        previous_input_per_million: "0.4",
        previous_output_per_million: "1.6",
        decision: "pending",
      },
      {
        entry: 2,
        kind: "price",
        change: "removed",
        provider_id: "openai",
        model_id: "gpt-old",
        previous_input_per_million: "1",
        previous_output_per_million: "2",
        decision: "pending",
      },
    ],
  };
  const writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({
        path,
        body: req.postDataJSON(),
        csrf: req.headers()["x-csrf-token"],
      });
      if (path === "/catalog/drafts")
        return route.fulfill({ status: 201, json: draft });
      if (path === "/catalog/drafts/cd_test/decisions") {
        const body = req.postDataJSON();
        draft.items = draft.items.map((e) =>
          (body.approve || []).includes(e.entry)
            ? { ...e, decision: "approved" }
            : e,
        );
        draft.pending = draft.items.filter(
          (e) => e.decision === "pending",
        ).length;
        return route.fulfill({ json: { version: 9, draft } });
      }
      return route.fulfill({ status: 405, json: { error: { message: "no" } } });
    }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/price-book"
              ? {
                  version: config.version,
                  source: "yaml",
                  prices: config.price_book,
                }
              : path === "/catalog/drafts"
                ? { data: [draft] }
                : path === "/catalog/drafts/cd_test"
                  ? draft
                  : path === "/catalog/archive"
                    ? {
                        currency: "USD",
                        unit: "per_million_text_tokens",
                        data: [
                          {
                            id: 2,
                            kind: "price",
                            provider_id: "openai",
                            model_id: "gpt-4.1-mini",
                            input_per_million: "0.6",
                            output_per_million: "2.4",
                            effective_from: "2026-11-18T00:00:00Z",
                            state: "scheduled",
                            source: "modelsdev",
                            approved_by: "admin",
                          },
                          {
                            id: 1,
                            kind: "price",
                            provider_id: "openai",
                            model_id: "gpt-4.1-mini",
                            input_per_million: "0.4",
                            output_per_million: "1.6",
                            effective_from: "2026-11-01T00:00:00Z",
                            effective_to: "2026-11-18T00:00:00Z",
                            state: "current",
                            source: "modelsdev",
                            approved_by: "admin",
                          },
                        ],
                      }
                    : { items: [] };
    await route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Settings & sources", exact: true })
    .click();
  await openSettingsGroup(page, "Cost attribution");
  return {
    panel: page.getByRole("region", { name: "Catalog review" }),
    writes,
  };
}

for (const width of [1440, 390]) {
  test(`catalog review shows the diff and approves selected entries with CSRF at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    const { panel, writes } = await openReview(page);
    await panel.getByRole("button", { name: "Review", exact: true }).click();
    const diff = panel.getByRole("region", { name: "Draft diff" });
    await expect(diff.getByText("0.4 / 1.6")).toBeVisible();
    await expect(diff.getByText("0.6 / 2.4")).toBeVisible();
    await expect(diff.getByText("unpriced")).toBeVisible();
    await diff.getByLabel("Select entry 1").check();
    await diff.getByRole("button", { name: "Approve selected" }).click();
    await expect(diff.getByText("approved")).toBeVisible();
    expect(writes).toEqual([
      {
        path: "/catalog/drafts/cd_test/decisions",
        body: { approve: [1] },
        csrf: "synthetic-csrf",
      },
    ]);
    await panel.getByRole("button", { name: "Price archive" }).click();
    const archive = panel.getByRole("region", { name: "Price archive" });
    await expect(archive.getByText("scheduled")).toBeVisible();
    await expect(archive.getByText("current")).toBeVisible();
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(0);
  });
}

test("a catalog import is a draft and a viewer cannot decide", async ({
  page,
}) => {
  const { panel, writes } = await openReview(page);
  await panel.getByLabel("Catalog source").selectOption("modelsdev");
  await panel.getByRole("button", { name: "Import as draft" }).click();
  await expect(panel.getByRole("region", { name: "Draft diff" })).toBeVisible();
  expect(writes[0]).toEqual({
    path: "/catalog/drafts",
    body: { source: "modelsdev" },
    csrf: "synthetic-csrf",
  });
  await page.unrouteAll({ behavior: "ignoreErrors" });
  const viewer = await openReview(page, { viewer: true });
  await expect(
    viewer.panel.getByRole("button", { name: "Import as draft" }),
  ).toHaveCount(0);
  await viewer.panel
    .getByRole("button", { name: "Review", exact: true })
    .click();
  await expect(
    viewer.panel.getByRole("button", { name: "Approve selected" }),
  ).toHaveCount(0);
});
