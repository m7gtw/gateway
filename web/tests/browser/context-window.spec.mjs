import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, editModel, openFold } from "./fixtures.mjs";

// Pre-dispatch context window check: each target of a
// text-generation alias edits max_input_tokens and its margin, saved
// through the model API as the target's own fields.
async function openEditor(page, { targets, capabilities, flag = true } = {}) {
  const config = structuredClone(fixtures.config);
  config.features = { ...config.features, context_window_check: flag };
  config.models[0].targets = targets ?? [
    { provider: "openai", model: "gpt-5-mini" },
    { provider: "openai", model: "gpt-5" },
  ];
  if (capabilities) config.models[0].capabilities = capabilities;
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
  test(`context window saves the limit and margin per target at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const writes = await openEditor(page);
    const groups = page.getByRole("group", { name: "Target context window" });
    await expect(groups).toHaveCount(2);
    const first = groups.first();
    // The margin appears once a limit is set; unset means no check.
    await expect(first.getByLabel("Margin above the limit (%)")).toHaveCount(0);
    await first.getByLabel("Maximum input tokens").fill("128000");
    await first.getByLabel("Margin above the limit (%)").fill("0");
    await expect(
      first.getByText(/skipped without a provider call/),
    ).toBeVisible();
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
    expect(targets[0].max_input_tokens).toBe(128000);
    expect(targets[0].max_input_tokens_margin_percent).toBe(0);
    expect(targets[1].max_input_tokens).toBeUndefined();
    expect(targets[1].max_input_tokens_margin_percent).toBeUndefined();
  });

test("clearing the limit removes the margin too", async ({ page }) => {
  const writes = await openEditor(page, {
    targets: [
      {
        provider: "openai",
        model: "gpt-5-mini",
        max_input_tokens: 8000,
        max_input_tokens_margin_percent: 25,
      },
    ],
    flag: false,
  });
  const group = page.getByRole("group", { name: "Target context window" });
  await expect(group.getByLabel("Maximum input tokens")).toHaveValue("8000");
  await expect(group.getByLabel("Margin above the limit (%)")).toHaveValue(
    "25",
  );
  await expect(
    group.getByText(/context_window_check is off: the limit is saved/),
  ).toBeVisible();
  await group.getByLabel("Maximum input tokens").fill("");
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes).toHaveLength(1);
  const target = writes[0].body.model.targets[0];
  expect(target.max_input_tokens).toBeUndefined();
  expect(target.max_input_tokens_margin_percent).toBeUndefined();
});

test("an embeddings alias offers only to remove a stored limit", async ({
  page,
}) => {
  const writes = await openEditor(page, {
    capabilities: ["embeddings"],
    targets: [
      {
        provider: "openai",
        model: "text-embedding-3-small",
        max_input_tokens: 8191,
      },
      { provider: "openai", model: "text-embedding-3-large" },
    ],
  });
  const groups = page.getByRole("group", { name: "Target context window" });
  await expect(groups).toHaveCount(1);
  await expect(groups.getByText(/generate_content aliases only/)).toBeVisible();
  await groups.getByRole("button", { name: "Remove context window" }).click();
  await expect(groups).toHaveCount(0);
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes).toHaveLength(1);
  expect(writes[0].body.model.targets[0].max_input_tokens).toBeUndefined();
});
