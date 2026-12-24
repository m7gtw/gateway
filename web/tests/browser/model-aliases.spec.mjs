import { openManage } from "./row-menu.mjs";
import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import {
  chooseRowAction,
  fixtures,
  editModel,
  modelRow,
  openFold,
  revealHelp,
} from "./fixtures.mjs";

// Model aliases: the editor's "Alias of" choice hides targets and
// policies and saves only the alias fields; the request log names both.
async function mock(page, { enabled = true } = {}) {
  const config = structuredClone(fixtures.config);
  config.features.model_aliases = enabled;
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
                : path === "/logs"
                  ? {
                      items: [
                        {
                          ...fixtures.event,
                          request_id: "request_alias_0123456789abcdef",
                          requested_model: "chat-legacy",
                        },
                        fixtures.event,
                      ],
                      has_more: false,
                      next_offset: 0,
                    }
                  : { items: [] };
    return route.fulfill({ json: data });
  });
  return writes;
}

async function openCatalog(page) {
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
}

for (const width of [1440, 390])
  test(`an alias shows its canonical model and saves only alias fields at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const writes = await mock(page);
    await openCatalog(page);
    const alias = modelRow(page, "chat-legacy");
    await expect(alias).toContainText("Alias of chat-default");
    await editModel(page, "chat-legacy");
    await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Advanced");
    const select = page.getByLabel("Alias of", { exact: true });
    await expect(select).toHaveValue("chat-default");
    // The canonical choices exclude the alias itself and other aliases.
    await expect(select.locator("option")).toHaveText([
      "None: this model has its own targets",
      "chat-default",
      "research-embedding",
      "disabled-chat",
    ]);
    await expect(page.getByLabel("Upstream request timeout")).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: "+ Add fallback target" }),
    ).toHaveCount(0);
    await page.getByRole("button", { name: /Save/ }).last().click();
    await expect(page.locator(".form-error")).toContainText(
      "Synthetic conflict",
    );
    expect(writes).toHaveLength(1);
    expect(writes[0].path).toBe("/models/chat-legacy");
    expect(writes[0].body.model).toEqual({
      id: "chat-legacy",
      alias_of: "chat-default",
      targets: [],
      passthrough: null,
    });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });

test("turning a model into an alias hides its targets, and back restores them", async ({
  page,
}) => {
  const writes = await mock(page);
  await openCatalog(page);
  await editModel(page, "research-embedding");
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Fallback targets",
  );
  await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Advanced");
  await expect(
    page.getByRole("button", { name: "+ Add fallback target" }),
  ).toBeVisible();
  const select = page.getByLabel("Alias of", { exact: true });
  await page.getByRole("button", { name: "Preview", exact: true }).click();
  const json = page.locator('pre[aria-label="API request body"]');
  const yaml = page.locator('pre[aria-label="YAML configuration"]');
  await expect(json).toContainText("BAAI/bge-large-en-v1.5");
  await expect(select.locator("option")).not.toContainText(["chat-legacy"]);
  await select.selectOption("chat-default");
  await expect(
    page.getByRole("button", { name: "+ Add fallback target" }),
  ).toHaveCount(0);
  await select.selectOption("");
  await openFold(
    formDialog(page, /^(Create model|Edit .+)$/),
    "Fallback targets",
  );
  await expect(
    page.getByRole("button", { name: "+ Add fallback target" }),
  ).toBeVisible();
  await expect(page.getByText("BAAI/bge-large-en-v1.5").first()).toBeAttached();
  await select.selectOption("chat-default");
  await expect(yaml).toContainText('alias_of: "chat-default"');
  const payload = JSON.parse(await json.innerText());
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect(page.locator(".form-error")).toContainText("Synthetic conflict");
  expect(writes.at(-1).body).toEqual(payload);
  expect(writes.at(-1).body.model).toEqual({
    id: "research-embedding",
    alias_of: "chat-default",
    targets: [],
    passthrough: null,
  });
});

test("with the flag off a saved alias stays editable and says it serves nothing", async ({
  page,
}) => {
  await mock(page, { enabled: false });
  await openCatalog(page);
  await editModel(page, "chat-legacy");
  await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Advanced");
  await expect(
    await revealHelp(
      formDialog(page, "Edit chat-legacy"),
      /Model aliases are disabled/,
    ),
  ).toBeVisible();
  await formDialog(page, /^(Create model|Edit .+)$/)
    .getByRole("button", { name: "Close", exact: true })
    .click();
  // No "Alias of" choice is offered for an ordinary model while disabled.
  await editModel(page, "chat-default");
  await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Advanced");
  await expect(page.getByLabel("Alias of", { exact: true })).toHaveCount(0);
});

test("the request log shows the canonical model and the alias the client sent", async ({
  page,
}) => {
  await mock(page);
  await page.goto("/ui/#/logs");
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Request logs",
  );
  const rows = page.locator(".request-log-table tbody tr");
  await expect(rows.first()).toContainText("chat-default via chat-legacy");
  await expect(rows.nth(1)).not.toContainText("via");
});

async function mockProviderModels(
  page,
  { stale = false, failFirst = true } = {},
) {
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, {
    provider_catalog: true,
    provider_management: true,
    provider_presets: false,
    admin_model_editor: true,
    external_model_catalog: true,
    provider_model_discovery: true,
    wildcard_aliases: true,
  });
  config.providers.forEach((provider) => {
    provider.model_listing = true;
  });
  const writes = [];
  await page.route("**/api/v1/admin/**", (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace("/api/v1/admin", "");
    const body = req.postDataJSON();
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/session") {
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    }
    if (path === "/catalog/models") {
      const provider = url.searchParams.get("provider_id");
      const model =
        provider === "deepinfra" ? "Qwen/backup-model" : "new-upstream";
      if (req.method() === "POST") writes.push({ path, body });
      return route.fulfill({
        json: {
          source: url.searchParams.get("source"),
          source_url: "https://models.example.test/v1/models",
          fetched_at: "2026-01-01T00:00:00Z",
          stale,
          models: [{ id: model, name: model }],
        },
      });
    }
    if (req.method() === "PUT") {
      writes.push({ path, body });
      if (body.version !== config.version) {
        return route.fulfill({
          status: 409,
          json: { error: { message: "Version changed" } },
        });
      }
      if (path === "/models/new-upstream" && failFirst) {
        failFirst = false;
        return route.fulfill({
          status: 503,
          json: { error: { message: "Write unavailable" } },
        });
      }
      if (body.provider) config.providers.push(body.provider);
      if (body.model) {
        config.models = config.models.filter(
          (model) => model.id !== body.model.id,
        );
        config.models.push(body.model);
      }
      return route.fulfill({ json: { version: ++config.version } });
    }
    return route.fulfill({ json: { data: [], items: [] } });
  });
  return writes;
}

async function openProviderOnboarding(page, credential) {
  await openCatalog(page);
  await page.getByRole("button", { name: "Providers", exact: true }).click();
  await page.getByRole("button", { name: "Add provider", exact: true }).click();
  const form = page.locator(".identity-form");
  await form.getByLabel("Provider ID").fill("new-connection");
  await form.getByLabel("Base URL").fill("https://models.example.test/v1");
  await form.getByLabel("API key", { exact: true }).fill(credential);
  await form.getByRole("button", { name: "Next: Models" }).click();
  return formDialog(page, /^(Models|Review) · .+$/);
}

test("provider onboarding previews writes and retries only the failed alias", async ({
  page,
}) => {
  const writes = await mockProviderModels(page);
  const draftCredential = ["draft", "browser", "value"].join("-");
  const setup = await openProviderOnboarding(page, draftCredential);
  await setup.getByRole("button", { name: "Test connection" }).click();
  await setup
    .getByRole("checkbox", { name: "new-upstream", exact: true })
    .check();
  await setup.getByRole("button", { name: "Review", exact: true }).click();
  await expect(setup.getByText("new-upstream · Disabled")).toBeVisible();
  await setup.getByRole("button", { name: "Preview", exact: true }).click();
  await expect(
    setup.locator('pre[aria-label="API request body"]'),
  ).toContainText('"secret": "••••"');
  await expect(setup).not.toContainText(draftCredential);
  expect(writes.map(({ path }) => path)).toEqual(["/catalog/models"]);
  await setup.getByRole("button", { name: "Save", exact: true }).click();
  await expect(setup.getByText("Failed · Write unavailable")).toBeVisible();
  await setup.getByRole("button", { name: "Retry failed" }).click();
  await expect(setup.getByText("Created", { exact: true })).toHaveCount(2);
  expect(writes.map(({ path }) => path)).toEqual([
    "/catalog/models",
    "/providers/new-connection",
    "/models/new-upstream",
    "/models/new-upstream",
  ]);
  expect(writes.at(-1).body.model).toMatchObject({
    id: "new-upstream",
    disabled: true,
    targets: [{ provider: "new-connection", model: "new-upstream" }],
  });
  expect(writes.at(-1).body.version).toBe(writes[1].body.version + 1);
});

test("provider onboarding enables selected aliases and Model catalog can toggle them", async ({
  page,
}) => {
  const writes = await mockProviderModels(page, { failFirst: false });
  const setup = await openProviderOnboarding(
    page,
    ["draft", "model"].join("-"),
  );
  const enable = setup.getByLabel("Enable the aliases right away");
  await expect(enable).not.toBeChecked();
  await enable.check();
  await setup.getByRole("button", { name: "Test connection" }).click();
  await setup
    .getByRole("checkbox", { name: "new-upstream", exact: true })
    .check();
  await setup.getByRole("button", { name: "Review", exact: true }).click();
  await expect(setup.getByText("new-upstream · Enabled")).toBeVisible();
  await setup.getByRole("button", { name: "Save", exact: true }).click();
  await expect(setup.getByText("Created", { exact: true })).toHaveCount(2);
  await setup.getByRole("button", { name: "Done", exact: true }).click();
  await openCatalog(page);
  const row = modelRow(page, "new-upstream");
  await chooseRowAction(page, row, "Disable");
  await expect(row.locator(".active-pill")).toHaveText("Disabled");
  await chooseRowAction(page, row, "Enable");
  await expect(row.getByRole("status")).toHaveText("Enabled");
  const aliasWrites = writes.filter(
    ({ path }) => path === "/models/new-upstream",
  );
  expect(aliasWrites.map(({ body }) => body.model.disabled)).toEqual([
    false,
    true,
    false,
  ]);
  expect(aliasWrites.map(({ body }) => body.version)).toEqual([
    writes[1].body.version + 1,
    writes[1].body.version + 2,
    writes[1].body.version + 3,
  ]);
  expect(aliasWrites.map(({ body }) => body.model.targets)).toEqual(
    Array.from({ length: 3 }, () => [
      { provider: "new-connection", model: "new-upstream" },
    ]),
  );
});

test("model changes can append a backup from another connection", async ({
  page,
}) => {
  const writes = await mockProviderModels(page);
  await page.goto("/ui/#/providers");
  await openManage(page, "openai");
  await page
    .getByRole("button", { name: "Review model changes", exact: true })
    .click();
  const review = formDialog(page, /^Review model changes(?: · .+)?$/);
  await expect(review.getByText("Listed without an alias (1)")).toBeVisible();
  await review.getByLabel("Change for chat-default").selectOption("backup");
  await review.getByLabel("Backup provider").selectOption("deepinfra");
  await review.getByLabel("Backup model").selectOption("Qwen/backup-model");
  await review
    .getByRole("button", { name: "Apply 1 change", exact: true })
    .click();
  await expect(review.getByText("Updated", { exact: true })).toBeVisible();
  expect(writes).toHaveLength(1);
  expect(writes[0]).toMatchObject({
    path: "/models/chat-default",
    body: {
      model: {
        id: "chat-default",
        capabilities: ["chat", "responses"],
        targets: [
          ...fixtures.config.models[0].targets,
          { provider: "deepinfra", model: "Qwen/backup-model" },
        ],
      },
    },
  });
});

test("a stale listing cannot propose model retirements", async ({ page }) => {
  const writes = await mockProviderModels(page, { stale: true });
  await page.goto("/ui/#/providers");
  await openManage(page, "openai");
  await page
    .getByRole("button", { name: "Review model changes", exact: true })
    .click();
  const review = formDialog(page, /^Review model changes(?: · .+)?$/);
  await expect(review.getByRole("alert")).toContainText(
    "A current listing is unavailable",
  );
  await expect(review.getByRole("button", { name: /Apply/ })).toHaveCount(0);
  expect(writes).toHaveLength(0);
});
