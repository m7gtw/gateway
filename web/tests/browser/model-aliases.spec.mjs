import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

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

function card(page, id) {
  return page
    .locator(".model-card")
    .filter({ has: page.getByRole("heading", { name: id, exact: true }) });
}

for (const width of [1440, 390])
  test(`an alias shows its canonical model and saves only alias fields at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const writes = await mock(page);
    await openCatalog(page);
    const alias = card(page, "chat-legacy");
    await expect(alias).toContainText("Alias of chat-default");
    await alias.getByRole("button", { name: /Edit routing/ }).click();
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
  await card(page, "research-embedding")
    .getByRole("button", { name: /Edit routing/ })
    .click();
  await expect(
    page.getByRole("button", { name: "+ Add fallback target" }),
  ).toBeVisible();
  const select = page.getByLabel("Alias of", { exact: true });
  await expect(select.locator("option")).not.toContainText(["chat-legacy"]);
  await select.selectOption("chat-default");
  await expect(
    page.getByRole("button", { name: "+ Add fallback target" }),
  ).toHaveCount(0);
  await select.selectOption("");
  await expect(
    page.getByRole("button", { name: "+ Add fallback target" }),
  ).toBeVisible();
  await expect(page.getByText("BAAI/bge-large-en-v1.5").first()).toBeAttached();
  await select.selectOption("chat-default");
  await page.getByRole("button", { name: /Save/ }).last().click();
  await expect(page.locator(".form-error")).toContainText("Synthetic conflict");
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
  await card(page, "chat-legacy")
    .getByRole("button", { name: /Edit routing/ })
    .click();
  await expect(page.getByText(/Model aliases are disabled/)).toBeVisible();
  await page.locator(".editor .close-button").click();
  // No "Alias of" choice is offered for an ordinary model while disabled.
  await card(page, "chat-default")
    .getByRole("button", { name: /Edit routing/ })
    .click();
  await expect(page.getByLabel("Alias of", { exact: true })).toHaveCount(0);
});

test("the request log shows the canonical model and the alias the client sent", async ({
  page,
}) => {
  await mock(page);
  await page.goto("/ui/#/logs");
  await expect(page.locator(".content h1")).toHaveText("Request logs");
  const rows = page.locator(".request-log-table tbody tr");
  await expect(rows.first()).toContainText("chat-default via chat-legacy");
  await expect(rows.nth(1)).not.toContainText("via");
});
