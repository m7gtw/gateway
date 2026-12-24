import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

// The alias editor's Stream usage choice: it saves stream_usage with
// the rest of the model, keeps a stored value visible when the flag is off,
// and returns to the client's choice by omitting the field.
async function openEditor(page, { enabled = true, existing = false } = {}) {
  const config = structuredClone(fixtures.config);
  config.features.stream_usage = enabled;
  if (existing) config.models[0].stream_usage = "inject";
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
    "Request and streaming",
  );
  return writes;
}

for (const width of [1440, 390])
  test(`stream usage inject is saved with the alias at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const writes = await openEditor(page);
    const field = page.getByRole("group", { name: "Stream usage" });
    await expect(
      field.getByRole("combobox", { name: "Usage of streamed chat" }),
    ).toBeVisible();
    const select = field.getByLabel("Usage of streamed chat");
    await expect(select).toHaveValue("client");
    await select.selectOption("inject");
    const box = await field.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(width);
    await page.getByRole("button", { name: /Save/ }).last().click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes).toHaveLength(1);
    expect(writes[0].body.model.stream_usage).toBe("inject");
  });

test("a stored inject stays visible with the flag off and can be removed", async ({
  page,
}) => {
  const writes = await openEditor(page, { enabled: false, existing: true });
  const field = page.getByRole("group", { name: "Stream usage" });
  await expect(
    field.getByText(
      "Stream usage metering disabled; the stored choice is inactive",
    ),
  ).toBeVisible();
  const select = field.getByLabel("Usage of streamed chat");
  await expect(select).toHaveValue("inject");
  await select.selectOption("client");
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes).toHaveLength(1);
  expect(writes[0].body.model.stream_usage).toBeUndefined();
});

test("the choice is hidden while the flag is off and nothing is stored", async ({
  page,
}) => {
  await openEditor(page, { enabled: false });
  await expect(page.getByRole("group", { name: "Stream usage" })).toHaveCount(
    0,
  );
});
