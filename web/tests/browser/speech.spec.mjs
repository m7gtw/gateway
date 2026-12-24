import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold, openModelFold } from "./fixtures.mjs";

// The alias editor's Speech settings: delivery, the buffer limit and
// the declared voices are saved with the rest of the model, appear only on
// speech aliases, and a stored value stays visible with its flag off.
async function openEditor(
  page,
  {
    buffer = true,
    voices = true,
    speech,
    capabilities = ["audio_speech"],
  } = {},
) {
  const config = structuredClone(fixtures.config);
  config.features.speech_buffer = buffer;
  config.features.speech_voices = voices;
  config.models[0].capabilities = capabilities;
  if (speech) config.models[0].speech = speech;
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
  test(`whole clips only and declared voices are saved with the alias at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const writes = await openEditor(page);
    const field = page.getByRole("group", { name: "Speech", exact: true });
    await expect(
      field.getByRole("combobox", { name: "Delivery", exact: true }),
    ).toBeVisible();
    const delivery = field.getByLabel("Delivery");
    await expect(delivery).toHaveValue("stream");
    await expect(field.getByLabel("Largest clip, MiB")).toHaveCount(0);
    await delivery.selectOption("buffer");
    const limit = field.getByLabel("Largest clip, MiB");
    await expect(limit).toHaveAttribute("placeholder", "32 (default)");
    await limit.fill("8");
    // Typed key by key: the comma and the space after it must survive.
    await field
      .getByLabel("Declared voices")
      .pressSequentially("af_heart, bm_george");
    await expect(field.getByLabel("Declared voices")).toHaveValue(
      "af_heart, bm_george",
    );
    const box = await field.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(width);
    expect(
      await page.evaluate(
        () =>
          document.documentElement.scrollWidth <=
          document.documentElement.clientWidth,
      ),
    ).toBe(true);
    await page.getByRole("button", { name: /Save/ }).last().click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes).toHaveLength(1);
    expect(writes[0].body.model.speech).toEqual({
      delivery: "buffer",
      buffer_max_mib: 8,
      voices: ["af_heart", "bm_george"],
    });
  });

test("back to streamed clips removes the block, and a bad limit is refused before the save", async ({
  page,
}) => {
  const writes = await openEditor(page, {
    speech: { delivery: "buffer", buffer_max_mib: 16 },
  });
  const field = page.getByRole("group", { name: "Speech", exact: true });
  await expect(field.getByLabel("Delivery")).toHaveValue("buffer");
  await field.getByLabel("Largest clip, MiB").fill("300");
  await page.getByRole("button", { name: /Save/ }).last().click();
  // The field's own bounds stop the form; nothing is sent.
  expect(
    await field
      .getByLabel("Largest clip, MiB")
      .evaluate((input) => input.checkValidity()),
  ).toBe(false);
  expect(writes).toHaveLength(0);
  await field.getByLabel("Delivery").selectOption("stream");
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes).toHaveLength(1);
  expect("speech" in writes[0].body.model).toBe(false);
});

test("a stored choice stays visible with its flags off, and a chat alias has no speech settings", async ({
  page,
}) => {
  await openEditor(page, {
    buffer: false,
    voices: false,
    speech: { delivery: "buffer", voices: ["af_heart"] },
  });
  const field = page.getByRole("group", { name: "Speech", exact: true });
  await expect(
    field.getByText(
      "Speech buffer mode disabled; the stored choice is inactive and clips are streamed",
    ),
  ).toBeVisible();
  await expect(field.getByLabel("Declared voices")).toHaveValue("af_heart");
  await expect(
    field.getByText("Voice discovery disabled; the stored list is inactive"),
  ).toBeVisible();
});

test("a chat alias has no speech settings", async ({ page }) => {
  await openEditor(page, { capabilities: ["chat"] });
  await openModelFold(page, "Context and inputs");
  await expect(page.getByLabel("Request body limit")).toBeVisible();
  await expect(
    page.getByRole("group", { name: "Speech", exact: true }),
  ).toHaveCount(0);
});
