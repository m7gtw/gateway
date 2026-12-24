import { fillKeyPrincipal, newKeyDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// "Use it from an app" under a new key's secret: the first call from the
// clients the key's scopes allow, with this gateway's address, the key and
// a model it may call filled in.

// Built at run time: no credential-shaped literal in a test.
const secret = ["gw", "7c".repeat(32)].join("_");
const team = fixtures.teams[0];

async function createKey(page, { width, scopes, models }) {
  await page.setViewportSize({ width, height: 900 });
  const c = structuredClone(fixtures.config);
  c.features.identity_inventory = false;
  // The catalog the console checks each app's model against.
  c.models = [
    ...c.models,
    { id: "claude-sonnet-4-5", targets: [], capabilities: ["messages"] },
    { id: "embed-small", targets: [], capabilities: ["embeddings"] },
  ];
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (path === "/keys" && req.method() === "POST")
      return route.fulfill({
        status: 201,
        json: {
          key: {
            id: "vk_snippets_01",
            alias: "first-app",
            kind: "virtual",
            principal: "app",
            team: team.id,
            allowed_models: models,
            scopes,
            source: "console",
          },
          secret,
        },
      });
    if (req.method() !== "GET") return route.fulfill({ status: 403, json: {} });
    return route.fulfill({
      json:
        path === "/config"
          ? c
          : path === "/session"
            ? { csrf_token: "synthetic-csrf" }
            : path === "/analytics"
              ? fixtures.report
              : path === "/keys"
                ? { data: [] }
                : path === "/teams"
                  ? { data: fixtures.teams }
                  : { data: [], items: [] },
    });
  });
  await page.goto("/ui/#/keys");
  await page.locator(".app-shell").waitFor();
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await newKeyDialog(page)
    .getByRole("textbox", { name: "Name", exact: true })
    .fill("first-app");
  await fillKeyPrincipal(newKeyDialog(page), "app");
  await page
    .getByRole("combobox", { name: "Team", exact: true })
    .selectOption(team.id);
  await newKeyDialog(page)
    .getByRole("button", { name: "Create key", exact: true })
    .click();
  const panel = page.locator(".secret-once");
  await expect(panel).toContainText("Copy your new key now");
  return { panel, errors };
}

for (const width of [1440, 390])
  test(`a new key's first call from each app at ${width}`, async ({
    page,
    context,
  }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    const { panel, errors } = await createKey(page, {
      width,
      scopes: ["route:*"],
      models: ["chat-default"],
    });
    await expect(panel).toContainText("Use it from an app");
    const apps = panel.getByRole("group", { name: "App" });
    await expect(apps.getByRole("button")).toHaveText([
      "curl",
      "Python (OpenAI SDK)",
      "Claude Code",
      "Codex",
    ]);
    const origin = new URL(page.url()).origin;
    const curl = panel.getByLabel("First call from curl");
    await expect(curl).toContainText(`export GATEWAY_KEY='${secret}'`);
    await expect(curl).toContainText(`curl --config -`);
    await expect(curl).toContainText(`${origin}/v1/chat/completions`);
    // The key reaches curl on stdin, not in its arguments.
    await expect(curl).not.toContainText('-H "Authorization');
    await expect(curl).toContainText('"model": "chat-default"');
    await apps.getByRole("button", { name: "Codex" }).click();
    const codex = panel.getByLabel("First call from Codex");
    await expect(codex).toContainText(`base_url="${origin}/v1"`);
    await expect(codex).toContainText('env_key="GATEWAY_KEY"');
    await panel.getByRole("button", { name: "Copy", exact: true }).click();
    await expect(panel.getByRole("button", { name: "Copied" })).toBeVisible();
    expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(
      await codex.textContent(),
    );
    await apps.getByRole("button", { name: "Claude Code" }).click();
    // chat-default does not serve Messages: no model is named for it.
    await expect(panel).toContainText(
      "No model this key may call is listed for Claude Code",
    );
    expect(errors).toEqual([]);
  });

test("a key for Messages only is offered Claude Code only", async ({
  page,
}) => {
  const { panel } = await createKey(page, {
    width: 1440,
    scopes: ["route:messages", "route:models"],
    models: ["claude-sonnet-4-5"],
  });
  const apps = panel.getByRole("group", { name: "App" });
  await expect(apps.getByRole("button")).toHaveText(["Claude Code"]);
  await expect(panel.getByLabel("First call from Claude Code")).toContainText(
    "ANTHROPIC_MODEL='claude-sonnet-4-5' claude",
  );
  await expect(panel).toContainText("billed per token");
});

test("a key for embeddings only gets no app snippet", async ({ page }) => {
  const { panel } = await createKey(page, {
    width: 1440,
    scopes: ["route:embeddings"],
    models: ["chat-default"],
  });
  await expect(panel).not.toContainText("Use it from an app");
  await expect(panel.getByRole("button", { name: "Copy key" })).toBeVisible();
});

test("an app whose route no allowed model serves says so instead of naming one", async ({
  page,
}) => {
  const { panel } = await createKey(page, {
    width: 1440,
    scopes: ["route:chat", "route:messages"],
    models: ["embed-small", "claude-sonnet-4-5"],
  });
  const apps = panel.getByRole("group", { name: "App" });
  await expect(apps.getByRole("button")).toHaveText([
    "curl",
    "Python (OpenAI SDK)",
    "Claude Code",
  ]);
  await expect(panel).toContainText(
    "No model this key may call is listed for curl in the model catalog you can see.",
  );
  await expect(panel.getByLabel("First call from curl")).toHaveCount(0);
  await apps.getByRole("button", { name: "Claude Code" }).click();
  await expect(panel.getByLabel("First call from Claude Code")).toContainText(
    "ANTHROPIC_MODEL='claude-sonnet-4-5' claude",
  );
});
