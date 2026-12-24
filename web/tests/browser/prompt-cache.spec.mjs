import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

// Prompt cache points of a Claude target: shown for anthropic and
// bedrock targets only, saved through the model API as prompt_cache.
async function openEditor(
  page,
  { protocol = "anthropic", existing, model } = {},
) {
  const config = structuredClone(fixtures.config);
  config.providers.push({
    id: "claude",
    protocol,
    base_url:
      protocol === "anthropic"
        ? "https://api.anthropic.com/v1"
        : "https://bedrock-runtime.us-east-1.amazonaws.com",
    source: "yaml",
    declared: true,
    credential_configured: true,
  });
  config.models[0].targets = [
    {
      provider: "claude",
      model:
        model ??
        (protocol === "anthropic"
          ? "claude-haiku-5-5"
          : "us.anthropic.claude-haiku-5-5"),
      prompt_cache: existing,
    },
    { provider: "openai", model: "gpt-5-mini" },
  ];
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
  test(`prompt cache auto saves ttl, points and minimum at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const writes = await openEditor(page);
    const groups = page.getByRole("group", { name: "Target prompt cache" });
    // Only the Claude target shows the block.
    await expect(groups).toHaveCount(1);
    const cache = groups.first();
    await expect(
      cache.getByText(/cache_control the client sends/),
    ).toBeVisible();
    await cache.getByLabel("Automatic cache points").selectOption("auto");
    await cache.getByLabel("Cache lifetime").selectOption("1h");
    // The defaults are checked; history off, last turn on.
    await expect(cache.getByLabel("End of the system prompt")).toBeChecked();
    await cache
      .getByLabel("End of the conversation before the last turn")
      .uncheck();
    await cache.getByLabel("End of the last turn").check();
    await cache.getByLabel("Minimum prefix tokens").fill("2048");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await page.getByRole("button", { name: /Save/ }).last().click();
    await expect(
      page.getByRole("alert").or(page.locator(".form-error")),
    ).toContainText("Synthetic conflict");
    expect(writes).toHaveLength(1);
    const targets = writes[0].body.model.targets;
    expect(targets[0].prompt_cache).toEqual({
      mode: "auto",
      ttl: "1h",
      points: ["tools", "system", "last_message"],
      min_prefix_tokens: 2048,
    });
    expect(targets[1].prompt_cache).toBeUndefined();
  });

test("prompt cache off removes a stored policy on a Bedrock target", async ({
  page,
}) => {
  const writes = await openEditor(page, {
    protocol: "bedrock",
    existing: { mode: "auto", points: ["system"] },
  });
  const cache = page.getByRole("group", { name: "Target prompt cache" });
  await expect(cache.getByLabel("Automatic cache points")).toHaveValue("auto");
  // The last point cannot be unchecked: an empty list means the defaults.
  await expect(cache.getByLabel("End of the system prompt")).toBeDisabled();
  await cache.getByLabel("Automatic cache points").selectOption("off");
  await expect(cache.getByLabel("Cache lifetime")).toHaveCount(0);
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes).toHaveLength(1);
  expect(writes[0].body.model.targets[0].prompt_cache).toBeUndefined();
});

test("auto is offered only for a Claude model on Bedrock", async ({ page }) => {
  await openEditor(page, {
    protocol: "bedrock",
    model: "amazon.nova-pro-v1:0",
  });
  const cache = page.getByRole("group", { name: "Target prompt cache" });
  await expect(cache.getByText(/Auto needs a Claude model ID/)).toBeVisible();
  await expect(cache.locator('option[value="auto"]')).toHaveJSProperty(
    "disabled",
    true,
  );
});

test("a provider change leaves a removable prompt cache", async ({ page }) => {
  const writes = await openEditor(page, { existing: { mode: "auto" } });
  await page
    .locator(".model-essentials")
    .locator("select")
    .first()
    .selectOption("openai");
  const cache = page.getByRole("group", { name: "Target prompt cache" });
  await expect(
    cache.getByText(/Anthropic and Bedrock Claude targets only/),
  ).toBeVisible();
  await cache.getByRole("button", { name: "Remove prompt cache" }).click();
  await expect(cache).toHaveCount(0);
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes).toHaveLength(1);
  expect(writes[0].body.model.targets[0].prompt_cache).toBeUndefined();
});
