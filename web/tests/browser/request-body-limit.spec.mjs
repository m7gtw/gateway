import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

// The alias editor's request body limit: saved as
// max_request_body_mib with the rest of the model, omitted when empty, and
// refused before any write when outside 1-64 MiB.
async function openEditor(page, { existing } = {}) {
  const config = structuredClone(fixtures.config);
  if (existing) config.models[0].max_request_body_mib = existing;
  const writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ path, body: req.postDataJSON() });
      return route.fulfill({
        status: 409,
        json: { error: { message: "Synthetic conflict" } },
      });
    }
    const data =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/catalog/models"
            ? fixtures.catalog
            : path === "/teams"
              ? { data: fixtures.teams }
              : path === "/analytics"
                ? fixtures.report
                : { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const open = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await open.isVisible()) await open.click();
  await page
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  await editModel(page);
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Context and inputs",
  );
  return writes;
}

for (const width of [1440, 390])
  test(`the request body limit is saved with the alias at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const writes = await openEditor(page);
    const input = page.getByLabel("Request body limit (MiB)");
    await expect(input).toHaveValue("");
    await input.fill("16");
    const box = await input.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(width);
    await page.getByRole("button", { name: /Save/ }).last().click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes).toHaveLength(1);
    expect(writes[0].body.model.max_request_body_mib).toBe(16);
  });

test("a stored limit can be cleared to inherit the deployment limit", async ({
  page,
}) => {
  const writes = await openEditor(page, { existing: 32 });
  const input = page.getByLabel("Request body limit (MiB)");
  await expect(input).toHaveValue("32");
  await input.fill("");
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes).toHaveLength(1);
  expect(writes[0].body.model.max_request_body_mib).toBeUndefined();
});

test("a limit outside 1-64 MiB is refused before saving", async ({ page }) => {
  const writes = await openEditor(page);
  const input = page.getByLabel("Request body limit (MiB)");
  await input.fill("65");
  await page.getByRole("button", { name: /Save/ }).last().click();
  // The browser's own range check stops the form before the editor's.
  expect(await input.evaluate((e) => e.validity.rangeOverflow)).toBe(true);
  expect(writes).toHaveLength(0);
});
