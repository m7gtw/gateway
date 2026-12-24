import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import {
  openModelFold,
  fixtures,
  editModel,
  modelRow,
  openFold,
} from "./fixtures.mjs";

// Moving model aliases: the editor saves only the follows fields and
// shows the server's resolution and candidates read-only; the card names
// what the alias serves; the request log names both models.
const resolution = {
  alias: "chat-latest",
  family: "gpt-4o",
  provider: "openai",
  model: "chat-default",
  upstream_model: "gpt-4o-2024-11-20",
  version: "2024-11-20",
  enabled: true,
  serving: true,
  candidates: [
    {
      model: "chat-default",
      upstream_model: "gpt-4o-2024-11-20",
      version: "2024-11-20",
    },
    {
      model: "disabled-chat",
      upstream_model: "gpt-4o-2025-01-01",
      version: "2025-01-01",
      skipped: "disabled",
    },
  ],
};

async function mock(page, { enabled = true } = {}) {
  const config = structuredClone(fixtures.config);
  config.features.model_aliases = enabled;
  config.features.model_follows = enabled;
  config.models.push({
    id: "chat-latest",
    follows: { family: "gpt-4o", provider: "openai" },
    follow_resolution: { ...resolution, enabled, serving: enabled },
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
                          request_id: "request_follow_0123456789abcdef",
                          requested_model: "chat-latest",
                        },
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
  test(`a moving alias shows its resolution and saves only follows fields at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const writes = await mock(page);
    await openCatalog(page);
    const alias = modelRow(page, "chat-latest");
    await expect(alias).toContainText(
      "Follows gpt-4o on openai · serves chat-default",
    );
    await editModel(page, "chat-latest");
    await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Advanced");
    await expect(page.getByLabel("Family", { exact: true })).toHaveValue(
      "gpt-4o",
    );
    await expect(page.getByLabel("Provider", { exact: true })).toHaveValue(
      "openai",
    );
    // An alias_of choice and the targets do not apply to a moving alias.
    await expect(page.getByLabel("Alias of", { exact: true })).toHaveCount(0);
    await expect(
      page.getByRole("button", { name: "+ Add fallback target" }),
    ).toHaveCount(0);
    const status = page.locator(".follows-resolution");
    await expect(status).toContainText("serves chat-default");
    await expect(status).toContainText("gpt-4o-2024-11-20");
    const rows = status.locator(".follows-candidates li");
    await expect(rows).toHaveCount(2);
    await expect(rows.nth(0)).toContainText("selected");
    await expect(rows.nth(1)).toContainText("disabled");
    await page.getByLabel("Family", { exact: true }).fill("gpt-4o-mini");
    // The saved resolution no longer describes the draft.
    await expect(status).toHaveCount(0);
    await page.getByRole("button", { name: /Save/ }).last().click();
    await expect(page.locator(".form-error")).toContainText(
      "Synthetic conflict",
    );
    expect(writes).toHaveLength(1);
    expect(writes[0].path).toBe("/models/chat-latest");
    expect(writes[0].body.model).toEqual({
      id: "chat-latest",
      follows: { family: "gpt-4o-mini", provider: "openai" },
      targets: [],
      passthrough: null,
    });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });

test("turning a model into a moving alias hides its targets, and back restores them", async ({
  page,
}) => {
  const writes = await mock(page);
  await openCatalog(page);
  await editModel(page, "research-embedding");
  await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Advanced");
  const toggle = page.getByLabel(
    "Follow the newest declared version of a model family",
  );
  await toggle.check();
  await expect(
    page.getByRole("button", { name: "+ Add fallback target" }),
  ).toHaveCount(0);
  await expect(page.getByLabel("Alias of", { exact: true })).toHaveCount(0);
  await toggle.uncheck();
  await openModelFold(page, "Fallback targets");
  await expect(
    page.getByRole("button", { name: "+ Add fallback target" }),
  ).toBeVisible();
  await expect(page.getByText("BAAI/bge-large-en-v1.5").first()).toBeAttached();
  await toggle.check();
  // A moving alias needs a family before it can be saved.
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect(page.locator(".form-error")).toContainText(
    "needs a family and a provider",
  );
  expect(writes).toHaveLength(0);
  await page.getByLabel("Family", { exact: true }).fill("bge-large");
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect(page.locator(".form-error")).toContainText("Synthetic conflict");
  expect(writes.at(-1).body.model).toEqual({
    id: "research-embedding",
    follows: { family: "bge-large", provider: "openai" },
    targets: [],
    passthrough: null,
  });
});

test("with the flag off a saved moving alias stays editable and says it serves nothing", async ({
  page,
}) => {
  await mock(page, { enabled: false });
  await openCatalog(page);
  await editModel(page, "chat-latest");
  await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Advanced");
  await expect(page.getByText(/Moving aliases are disabled/)).toBeVisible();
  await expect(page.locator(".follows-resolution")).toContainText(
    "not serving while disabled",
  );
  await formDialog(page, /^(Create model|Edit .+)$/)
    .getByRole("button", { name: "Close", exact: true })
    .click();
  await editModel(page, "chat-default");
  await openFold(formDialog(page, /^(Create model|Edit .+)$/), "Advanced");
  await expect(
    page.getByLabel("Follow the newest declared version of a model family"),
  ).toHaveCount(0);
});

test("the request log shows the resolved model and the moving alias", async ({
  page,
}) => {
  await mock(page);
  await page.goto("/ui/#/logs");
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Request logs",
  );
  await expect(
    page.locator(".request-log-table tbody tr").first(),
  ).toContainText("chat-default via chat-latest");
});
