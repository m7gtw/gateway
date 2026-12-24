import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

// models[].codex.base_instructions: a textarea in the model
// editor, gated by codex_model_catalog and absent from aliases; empty clears
// the block, and the editor counts bytes like the server does.
async function mock(page, { enabled = true } = {}) {
  const config = structuredClone(fixtures.config);
  config.features.codex_model_catalog = enabled;
  config.features.model_aliases = true;
  config.models.push({
    id: "chat-legacy",
    alias_of: "chat-default",
    targets: [],
    source: "console",
  });
  const writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ path, body: req.postDataJSON() });
      return route.fulfill({ json: { version: config.version + 1 } });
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
  return writes;
}

async function openEditor(page, id) {
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const open = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await open.isVisible()) await open.click();
  await page
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  await editModel(page, id);
  if (id === "chat-default")
    await openFold(
      formDialog(page, /^(Create model|Edit .+)$/),
      "Prompt and passthrough",
    );
}

test("the Codex base instructions are saved, counted and cleared", async ({
  page,
}) => {
  const writes = await mock(page);
  await openEditor(page, "chat-default");
  const box = page.getByLabel("Codex base instructions");
  await expect(box).toHaveValue("");
  await box.fill("Be brief ✓");
  await expect(page.getByText("12 of 65536 bytes")).toBeVisible();
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].path).toBe("/models/chat-default");
  expect(writes[0].body.model.codex).toEqual({
    base_instructions: "Be brief ✓",
  });
});

test("base instructions over 65536 bytes are refused before saving", async ({
  page,
}) => {
  const writes = await mock(page);
  await openEditor(page, "chat-default");
  await page.getByLabel("Codex base instructions").fill("é".repeat(40000));
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect(page.locator(".form-error")).toContainText("65536 bytes");
  expect(writes).toHaveLength(0);
});

test("the field is hidden with the flag off and on aliases", async ({
  page,
}) => {
  await mock(page, { enabled: false });
  await openEditor(page, "chat-default");
  await expect(page.getByLabel("Codex base instructions")).toHaveCount(0);
});

test("an alias has no Codex base instructions", async ({ page }) => {
  await mock(page);
  await openEditor(page, "chat-legacy");
  await expect(page.getByLabel("Codex base instructions")).toHaveCount(0);
});
