import { test, expect } from "./audited.mjs";
import { fixtures, openSettingsGroup, modelRow } from "./fixtures.mjs";

// GitOps: with the file as the source of truth, declared objects are
// read-only and the dry run is reviewed before an apply sends its digest.
async function open(page) {
  const config = structuredClone(fixtures.config);
  config.features.gitops_source_of_truth = true;
  config.source_of_truth = {
    mode: "file",
    prune: false,
    declared: { models: ["chat-default"], features: ["ui"] },
  };
  const plan = {
    source_of_truth: "file",
    prune: false,
    version: 7,
    kinds: ["models", "features"],
    declared: config.source_of_truth.declared,
    shadowed: [{ kind: "models", id: "chat-default", reason: "shadowed" }],
    database_only: [
      { kind: "models", id: "console-only-alias", reason: "database_only" },
    ],
    digest: "a".repeat(64),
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
      if (path === "/source-of-truth/apply")
        return route.fulfill({
          json: {
            version: 8,
            plan: { ...plan, version: 8, shadowed: [], digest: "b".repeat(64) },
          },
        });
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
              : path === "/source-of-truth"
                ? plan
                : { items: [] };
    await route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  return { writes };
}

async function navigate(page, label) {
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: label, exact: true })
    .click();
}

for (const width of [1440, 390]) {
  test(`file-owned objects are read-only and the dry run applies by digest at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    const { writes } = await open(page);
    await expect(
      page.getByText("GitOps: the YAML file is the source of truth"),
    ).toBeVisible();
    await navigate(page, "Model catalog");
    await expect(page.getByText("YAML-owned").first()).toBeVisible();
    // The declared model stays read-only. Both other rows can be edited.
    for (const id of ["chat-default", "research-embedding", "disabled-chat"]) {
      const manage = modelRow(page, id).getByRole("button", {
        name: `Manage ${id}`,
        exact: true,
      });
      await manage.click();
      const edit = page.getByRole("button", {
        name: "Edit routing",
        exact: true,
      });
      await expect(edit).toHaveCount(id === "chat-default" ? 0 : 1);
      await page.keyboard.press("Escape");
    }
    await navigate(page, "Settings & sources");
    await openSettingsGroup(page, "Cost attribution");
    const panel = page.getByRole("region", { name: "Source of truth" });
    await panel.getByRole("button", { name: "Dry run" }).click();
    const dry = panel.getByRole("region", { name: "Dry run" });
    await expect(dry.getByText("console override ignored")).toBeVisible();
    await expect(dry.getByText("kept (prune off)")).toBeVisible();
    await panel
      .getByRole("button", { name: /Apply this plan \(1 rows\)/ })
      .click();
    await expect(
      panel.getByText("Applied at configuration revision 8."),
    ).toBeVisible();
    expect(writes).toEqual([
      {
        path: "/source-of-truth/apply",
        body: { digest: "a".repeat(64) },
        csrf: "synthetic-csrf",
      },
    ]);
    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(0);
  });
}
