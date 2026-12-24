import { keySetting, openKeySettings } from "./row-menu.mjs";
import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

// The settle-on-disconnect override of a model alias (in the alias
// editor) and of a key (from its row menu). inherit is stored as the
// absent field on the alias; a key saves its value with its version.
async function openConsole(page, features, setup) {
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, features);
  config.admin_role = "admin";
  setup?.(config);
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
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/catalog/models"
              ? fixtures.catalog
              : path === "/analytics"
                ? fixtures.report
                : path === "/keys"
                  ? { data: fixtures.keys }
                  : path === "/teams"
                    ? { data: fixtures.teams }
                    : { items: [], has_more: false, next_offset: 0 },
    });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  return writes;
}

async function openAliasEditor(page) {
  await page
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  await editModel(page);
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Request and streaming",
  );
  return page.getByRole("group", { name: "Settle on disconnect" });
}

for (const width of [1440, 390])
  test(`an alias override is saved with the alias at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const writes = await openConsole(page, {
      stream_usage: true,
      stream_settle_overrides: true,
    });
    const field = await openAliasEditor(page);
    await expect(
      field.getByText("inherit follows the global flag (off)"),
    ).toBeVisible();
    const select = field.getByLabel("When the client disconnects");
    await expect(select).toHaveValue("inherit");
    await select.selectOption("on");
    const box = await field.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(width);
    await page.getByRole("button", { name: /Save/ }).last().click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes).toHaveLength(1);
    expect(writes[0].body.model.stream_settle_on_disconnect).toBe("on");
  });

test("a stored alias override stays visible with the flag off and inherit removes it", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  const writes = await openConsole(page, { stream_usage: true }, (config) => {
    config.models[0].stream_settle_on_disconnect = "off";
  });
  const field = await openAliasEditor(page);
  await expect(field.getByText(/the stored choice is inactive/)).toBeVisible();
  const select = field.getByLabel("When the client disconnects");
  await expect(select).toHaveValue("off");
  await select.selectOption("inherit");
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes).toHaveLength(1);
  expect(writes[0].body.model.stream_settle_on_disconnect).toBeUndefined();
});

test("the alias control is hidden while the overrides are off and nothing is stored", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  await openConsole(page, { stream_usage: true });
  const field = await openAliasEditor(page);
  await expect(field).toHaveCount(0);
});

for (const width of [1440, 390])
  test(`a key override is read and saved from the key list at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const key = fixtures.keys[0];
    let saved;
    await openConsole(page, {
      stream_usage: true,
      stream_settle_overrides: true,
      stream_settle_on_disconnect: true,
    });
    // Registered after the fixture routes, so it answers first.
    await page.route(
      `**/api/v1/admin/keys/${key.id}/stream-settle`,
      async (route) => {
        const view = {
          id: key.id,
          source: "console",
          stream_settle_on_disconnect: "inherit",
          version: 0,
          enabled: true,
          global: true,
        };
        if (route.request().method() === "PUT") {
          saved = route.request().postDataJSON();
          return route.fulfill({
            json: { ...view, ...saved, version: 1 },
          });
        }
        return route.fulfill({ json: view });
      },
    );
    await page
      .getByRole("button", { name: "Virtual keys", exact: true })
      .click();
    await keySetting(
      await openKeySettings(page, key.alias),
      "Settle on disconnect",
    )
      .getByRole("button", { name: "Edit", exact: true })
      .click();
    const panel = page.getByRole("region", {
      name: `Settle on disconnect of ${key.alias}`,
    });
    await expect(panel.getByRole("status")).toContainText("Overrides are read");
    await expect(panel.getByRole("status")).toContainText("global flag (on)");
    const select = panel.getByLabel(/When the client disconnects/);
    await expect(select).toHaveValue("inherit");
    await select.selectOption("off");
    const box = await panel.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(width);
    await panel.getByRole("button", { name: "Save", exact: true }).click();
    await expect
      .poll(() => saved)
      .toEqual({ version: 0, stream_settle_on_disconnect: "off" });
    await expect(panel.getByRole("alert")).toContainText("Saved");
  });

test("the key action is hidden without stream_usage", async ({ page }) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  const key = fixtures.keys[0];
  await openConsole(page, { stream_usage: false });
  await page.getByRole("button", { name: "Virtual keys", exact: true }).click();
  const detail = await openKeySettings(page, key.alias);
  await expect(keySetting(detail, "Settle on disconnect")).toHaveCount(0);
});
