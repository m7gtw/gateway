import { formDialog } from "./form-dialog.mjs";
import catalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

async function open(page, { enabled = true } = {}) {
  const config = structuredClone(fixtures.config);
  config.infrastructure = {
    ...config.infrastructure,
    parameter_catalog: structuredClone(catalog),
  };
  config.features.prompt_compression = enabled;
  config.models[0].capabilities = ["chat"];
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    calls.push({ path, method: req.method(), body: req.postDataJSON() });
    if (req.method() !== "GET")
      return route.fulfill({
        status: 409,
        json: { error: { message: "Synthetic conflict" } },
      });
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/analytics"
              ? fixtures.report
              : path === "/catalog/models"
                ? fixtures.catalog
                : path === "/teams"
                  ? { data: fixtures.teams }
                  : { items: [] },
    });
  });
  await page.goto("/ui/");
  return calls;
}

async function editRouting(page) {
  const button = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await button.isVisible()) await button.click();
  await page
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  await expect
    .poll(() =>
      page
        .locator(".sidebar")
        .evaluate(
          (el) => innerWidth > 768 || el.getBoundingClientRect().right <= 1,
        ),
    )
    .toBe(true);
  await editModel(page);
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Context and inputs",
  );
}

for (const width of [1440, 390])
  test(`prompt compression policy at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const calls = await open(page);
    await editRouting(page);
    const group = page.getByRole("group", {
      name: "Prompt compression policy",
    });
    await expect(group).toContainText("nothing is summarized");
    await group.getByLabel("Compress Chat prompts of this alias").check();
    await group.getByLabel("Minimum messages size (bytes)").fill("4000");
    await expect
      .poll(() =>
        formDialog(page, /^(Create model|Edit .+)$/).evaluate(
          (e) => e.scrollWidth <= e.clientWidth + 1,
        ),
      )
      .toBe(true);
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    await expect(page.locator(".form-error")).toContainText(
      "Synthetic conflict",
    );
    const write = calls.find((c) => c.method === "PUT");
    expect(write.body.model.prompt_compression).toEqual({
      mode: "structural",
      min_chars: 4000,
    });
    // An out-of-range minimum is refused before any write.
    const writes = calls.filter((c) => c.method === "PUT").length;
    await group.getByLabel("Minimum messages size (bytes)").fill("10000001");
    await page.getByRole("button", { name: "Save model", exact: true }).click();
    // The browser's range check and the editor's own validation both stop
    // it; no write is sent.
    expect(
      await group
        .getByLabel("Minimum messages size (bytes)")
        .evaluate((e) => e.validity.rangeOverflow),
    ).toBe(true);
    await page.waitForTimeout(200);
    expect(calls.filter((c) => c.method === "PUT").length).toBe(writes);
    expect(errors).toEqual([]);
  });

test("prompt compression section hidden with the flag off", async ({
  page,
}) => {
  await open(page, { enabled: false });
  await editRouting(page);
  await expect(
    page.getByRole("group", { name: "Prompt compression policy" }),
  ).toHaveCount(0);
});
