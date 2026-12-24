import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold, openModelFold } from "./fixtures.mjs";

// The read-only file inputs view on the provider page and the alias
// editor's File defaults, which are saved with the rest of the model.
function status(overrides = {}) {
  return {
    gemini_file_inputs: true,
    gemini_file_defaults: true,
    gemini_interactions: false,
    file_inputs: {
      reference_prefixes: [
        "gs://documents-bucket/",
        "https://generativelanguage.googleapis.com/v1beta/files/",
      ],
      page_tokens: 560,
    },
    files_api_references: true,
    aliases: [
      {
        id: "contracts",
        file_defaults: { resolution: "low", start_page: 1, end_page: 5 },
      },
      {
        id: "ledgers",
        file_defaults: {
          sheet_index: 2,
          visible_cells: "A1:F200",
          spreadsheet_layers: ["data", "formulas"],
        },
      },
    ],
    ...overrides,
  };
}

const noOverflow = (page) =>
  page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);

async function mock(page, { features = {}, model, answer }) {
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    weighted_routing: false,
    destination_limits: false,
    latency_routing: false,
    adaptive_routing: false,
    routing_affinity: false,
    shared_routing_state: false,
    image_input_translation: false,
    image_url_download: false,
    gemini_file_inputs: false,
    gemini_file_defaults: false,
    gemini_interactions: false,
    ...features,
  });
  if (model) Object.assign(config.models[0], model);
  const calls = [],
    writes = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    calls.push({ path, method: req.method() });
    if (req.method() !== "GET") {
      writes.push({ path, method: req.method(), body: req.postDataJSON() });
      return route.fulfill({
        status: 409,
        json: { error: { message: "Synthetic conflict" } },
      });
    }
    if (path === "/file-inputs") return route.fulfill(answer());
    const data =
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
                : { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const button = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await button.isVisible()) await button.click();
  return { calls, writes };
}

async function openPanel(page, options) {
  const state = await mock(page, options);
  await page.getByRole("button", { name: "Providers", exact: true }).click();
  if (await page.getByRole("tab", { name: "Resilience", exact: true }).count())
    await page.getByRole("tab", { name: "Resilience", exact: true }).click();
  return state;
}

async function openEditor(page, options) {
  const state = await mock(page, {
    answer: () => ({ json: status() }),
    ...options,
  });
  await page
    .getByRole("button", { name: "Model catalog", exact: true })
    .click();
  await editModel(page);
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Request and streaming",
  );
  return state;
}

for (const width of [1440, 390])
  test(`file inputs panel at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    await openPanel(page, {
      features: { gemini_file_inputs: true, gemini_file_defaults: true },
      answer: () => ({ json: status() }),
    });
    const region = page.getByRole("region", { name: "File inputs" });
    await expect(region).toContainText(
      "File parts on the translated routes on",
    );
    await expect(region).toContainText("Default slice per alias on");
    await expect(region).toContainText("Interactions API off");
    await expect(region).toContainText(
      "Approved reference prefixes: gs://documents-bucket/, https://generativelanguage.googleapis.com/v1beta/files/",
    );
    await expect(region).toContainText("560 input tokens reserved per page");
    await expect(region).not.toContainText("share the provider project");
    await expect(region.getByRole("row", { name: /contracts/ })).toContainText(
      "low resolution · pages 1-5",
    );
    await expect(region.getByRole("row", { name: /ledgers/ })).toContainText(
      "sheet 2 · cells A1:F200 · spreadsheet layers data, formulas",
    );
    expect(await noOverflow(page)).toBeLessThanOrEqual(0);
    expect(errors).toEqual([]);
  });

test("file inputs panel: inline only, a shared provider project, a malformed answer", async ({
  page,
}) => {
  let answer = () => ({
    json: status({
      gemini_file_defaults: false,
      gemini_interactions: true,
      file_inputs: { reference_prefixes: [], page_tokens: 280 },
      files_api_references: false,
      aliases: [],
    }),
  });
  await openPanel(page, {
    features: { gemini_interactions: true },
    answer: () => answer(),
  });
  const region = page.getByRole("region", { name: "File inputs" });
  await expect(region).toContainText(
    "No reference prefix approved: files are sent inline.",
  );
  await expect(region).toContainText(
    "Organizations share the provider project: Files API URIs are refused whatever the prefixes say.",
  );
  await expect(region).toContainText("Default slice per alias off");
  await expect(region).toContainText("Interactions API on");
  await expect(region).toContainText("280 input tokens reserved per page");
  await expect(region).toContainText("No model sets file defaults.");
  answer = () => ({ json: { gemini_file_inputs: "yes" } });
  await region.getByRole("button", { name: "Refresh file inputs" }).click();
  await expect(region.getByRole("alert")).toContainText(
    "File inputs unavailable: unexpected answer",
  );
  await expect(region).not.toContainText("File references");
});

test("file inputs panel is not mounted with the three flags off", async ({
  page,
}) => {
  const { calls } = await openPanel(page, {
    answer: () => ({ json: status() }),
  });
  await expect(page.getByRole("region", { name: "File inputs" })).toHaveCount(
    0,
  );
  expect(calls.some((c) => c.path === "/file-inputs")).toBe(false);
});

for (const width of [1440, 390])
  test(`file defaults are saved with the alias at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.message));
    const { writes } = await openEditor(page, {
      features: { gemini_file_defaults: true },
    });
    const field = page.getByRole("group", {
      name: "File defaults",
      exact: true,
    });
    await expect(
      field.getByRole("combobox", { name: "Resolution", exact: true }),
    ).toBeVisible();
    await expect(field.getByLabel("Resolution")).toHaveValue("");
    await field.getByLabel("Resolution").selectOption("low");
    await field.getByLabel("First page").fill("1");
    await field.getByLabel("Last page").fill("5");
    await field.getByLabel("Page text").check();
    await field.getByLabel("Sheet", { exact: true }).fill("2");
    await field.getByLabel("Visible cells").fill("A1:F200");
    await field.getByLabel("Visual").check();
    await field.getByLabel("Data").check();
    const box = await field.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(width);
    expect(await noOverflow(page)).toBeLessThanOrEqual(0);
    await page.getByRole("button", { name: /Save/ }).last().click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes).toHaveLength(1);
    expect(writes[0].method).toBe("PUT");
    expect(writes[0].body.model.file_defaults).toEqual({
      resolution: "low",
      start_page: 1,
      end_page: 5,
      document_layers: ["page_text"],
      sheet_index: 2,
      visible_cells: "A1:F200",
      spreadsheet_layers: ["data", "visual"],
    });
    expect(errors).toEqual([]);
  });

test("an untouched alias sends no file defaults, and a reversed page range is refused before the save", async ({
  page,
}) => {
  const { writes } = await openEditor(page, {
    features: { gemini_file_defaults: true },
  });
  const field = page.getByRole("group", { name: "File defaults", exact: true });
  await field.getByLabel("First page").fill("5");
  await field.getByLabel("Last page").fill("4");
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect(
    page.getByText("Last page cannot be before the first page"),
  ).toBeVisible();
  expect(writes).toHaveLength(0);
  await field.getByLabel("First page").fill("");
  await field.getByLabel("Last page").fill("");
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes).toHaveLength(1);
  expect("file_defaults" in writes[0].body.model).toBe(false);
});

test("stored file defaults stay visible with the flag off", async ({
  page,
}) => {
  await openEditor(page, {
    model: { file_defaults: { resolution: "high", end_page: 10 } },
  });
  const field = page.getByRole("group", { name: "File defaults", exact: true });
  await expect(
    field.getByText(
      "File defaults disabled; the values are stored but not applied",
    ),
  ).toBeVisible();
  await expect(field.getByLabel("Resolution")).toHaveValue("high");
  await expect(field.getByLabel("Last page")).toHaveValue("10");
});

test("an alias has no file defaults field with the flag off and nothing stored", async ({
  page,
}) => {
  await openEditor(page, {});
  await openModelFold(page, "Context and inputs");
  await expect(page.getByLabel("Request body limit")).toBeVisible();
  await expect(
    page.getByRole("group", { name: "File defaults", exact: true }),
  ).toHaveCount(0);
});
