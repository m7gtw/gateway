import { test, expect } from "./audited.mjs";
import { fixtures, openSettingsGroup } from "./fixtures.mjs";

// Ask_ai.model and ask_ai.models. The m7 ai panel lists only the
// allowed models, preselects the default, and a remembered choice that is no
// longer allowed gives way to the default; Settings & sources edits them.
async function mock(page, { remembered, askAI } = {}) {
  const asks = [];
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.ask_ai = true;
  const chat = config.models.find((m) => m.id === "chat-default");
  config.models.push(
    { ...structuredClone(chat), id: "chat-b" },
    { ...structuredClone(chat), id: "chat-c" },
  );
  const effective =
    askAI === undefined
      ? { model: "chat-b", models: ["chat-default", "chat-b"] }
      : askAI;
  if (effective) config.ask_ai = effective;
  let settings = {
    version: config.version,
    settings: effective,
    yaml: effective,
    override: null,
    source: "yaml",
    default_model: effective?.model,
    allowed_models: effective?.models,
    eligible_models: ["chat-default", "chat-b", "chat-c"],
  };
  if (remembered !== undefined)
    await page.addInitScript((value) => {
      localStorage.setItem("ask-ai-model", value);
    }, remembered);
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() === "POST" && path === "/ask") {
      asks.push(req.postDataJSON());
      return route.fulfill({
        json: { answer: "ok", model: req.postDataJSON().model, steps: [] },
      });
    }
    if (path === "/ask/settings") {
      if (req.method() === "PUT") {
        writes.push(req.postDataJSON());
        const next = req.postDataJSON().ask_ai;
        settings = {
          ...settings,
          version: settings.version + 1,
          settings: next,
          override: next,
          source: "console",
          default_model: next.model || next.models[0] || "chat-default",
          allowed_models: next.models.length
            ? next.models
            : settings.eligible_models,
        };
        return route.fulfill({ status: 204, body: "" });
      }
      return route.fulfill({ json: settings });
    }
    let data = { items: [] };
    if (path === "/price-book")
      data = { version: config.version, source: "yaml", prices: [] };
    else if (path === "/session") data = { csrf_token: "synthetic-csrf" };
    else if (path === "/config") data = config;
    else if (path === "/analytics") data = fixtures.report;
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  return { asks, writes };
}

async function openPanel(page) {
  await page
    .getByRole("button", { name: "Ask m7 ai about this gateway" })
    .click();
  return page.getByRole("dialog", { name: "m7 ai" });
}

const options = (panel) =>
  panel
    .getByLabel("m7 ai model")
    .locator("option")
    .evaluateAll((list) => list.map((o) => o.value));

for (const width of [1440, 390]) {
  test(`the panel lists only allowed models and preselects the default at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    const { asks } = await mock(page);
    const panel = await openPanel(page);
    await expect(panel.getByLabel("m7 ai model")).toHaveValue("chat-b");
    // chat-c is eligible but not allowed; the disabled and embedding-only
    // models were never eligible.
    expect(await options(panel)).toEqual(["chat-default", "chat-b"]);
    await panel.getByLabel("m7 ai question").fill("How many requests?");
    await panel.getByLabel("m7 ai question").press("Enter");
    await expect(panel).toContainText("ok");
    expect(asks[0].model).toBe("chat-b");
    const box = await panel.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(width);
  });

  test(`a remembered model that is no longer allowed falls back to the default at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    await mock(page, { remembered: "chat-c" });
    const panel = await openPanel(page);
    await expect(panel.getByLabel("m7 ai model")).toHaveValue("chat-b");
    await expect
      .poll(() => page.evaluate(() => localStorage.getItem("ask-ai-model")))
      .toBe("chat-b");
  });
}

test("a remembered model that is still allowed is kept", async ({ page }) => {
  await mock(page, { remembered: "chat-default" });
  const panel = await openPanel(page);
  await expect(panel.getByLabel("m7 ai model")).toHaveValue("chat-default");
  await panel.getByLabel("m7 ai model").selectOption("chat-b");
  expect(await page.evaluate(() => localStorage.getItem("ask-ai-model"))).toBe(
    "chat-b",
  );
});

test("a gateway that sends no ask_ai block shows every eligible model", async ({
  page,
}) => {
  await mock(page, { askAI: null });
  const panel = await openPanel(page);
  await expect(panel.getByLabel("m7 ai model")).toHaveValue("chat-default");
  expect(await options(panel)).toEqual(["chat-default", "chat-b", "chat-c"]);
});

test("Settings & sources saves the default and the allowed models", async ({
  page,
}) => {
  const { writes } = await mock(page);
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Settings & sources", exact: true })
    .click();
  await openSettingsGroup(page, "Settings");
  const control = page.getByRole("region", { name: "m7 ai models" });
  await expect(control).toContainText("chat-default, chat-b");
  await expect(control).toContainText("YAML");
  await control.getByRole("checkbox", { name: "chat-default" }).uncheck();
  await expect(control.getByLabel("Default m7 ai model")).toHaveValue("chat-b");
  await control.getByRole("checkbox", { name: "chat-c" }).check();
  await control.getByLabel("Default m7 ai model").selectOption("chat-c");
  await control.getByRole("button", { name: "Save m7 ai models" }).click();
  await expect(control).toContainText("Console override");
  expect(writes).toEqual([
    { version: 4, ask_ai: { model: "chat-c", models: ["chat-b", "chat-c"] } },
  ]);
});
