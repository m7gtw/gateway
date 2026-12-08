import { test, expect, auditNow } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// The "Connect a coding client" dialog on the keys page: what a member sees
// from opening it to the first request through the plan, and what it says
// when the gateway is not ready.

// Built at run time: no credential-shaped literal in a test.
const secret = ["gw", "5e".repeat(32)].join("_");
const team = fixtures.teams[0];

async function open(
  page,
  {
    width = 1440,
    role = "admin",
    ready = true,
    connectAfter = 1,
    createStatus = 201,
    latest = null,
    clock = false,
    failKeyReads = 0,
    codexAliases = null,
  } = {},
) {
  await page.setViewportSize({ width, height: 900 });
  // The status poll runs on timers this test then drives.
  if (clock) await page.clock.install();
  const c = structuredClone(fixtures.config);
  c.features.identity_inventory = false;
  c.admin_role = role;
  if (role !== "admin") {
    c.can_manage = false;
    c.can_manage_keys = false;
    c.permissions = ["keys:read", "teams:read", "config:read"];
    c.viewer_team_ids = [team.id];
  }
  const writes = [],
    reads = [],
    errors = [];
  let keyReads = 0;
  page.on("pageerror", (e) => errors.push(e.message));
  const key = {
    id: "vk_connect_01",
    alias: "Claude Code, 2026-12-05",
    kind: "virtual",
    principal: "user_synthetic_admin",
    team: team.id,
    allowed_models: ["claude-sonnet-4-5"],
    scopes: ["route:messages", "route:models"],
    source: "console",
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      url = new URL(req.url()),
      path = url.pathname.replace("/api/v1/admin", "");
    if (path === "/client-connect") {
      reads.push(url.search);
      const clients = {
        claude_code: { route_enabled: ready, connection: ready },
        codex: { route_enabled: ready, connection: ready },
      };
      const out = { subscription_passthrough: ready, clients };
      if (url.searchParams.get("team_id"))
        out.team = {
          id: url.searchParams.get("team_id"),
          aliases: { claude_code: ["claude-sonnet-4-5"], codex: [] },
        };
      if (url.searchParams.get("key_id")) {
        keyReads++;
        if (keyReads <= failKeyReads)
          return route.fulfill({
            status: 503,
            json: { error: { message: "Key unavailable" } },
          });
        out.key = {
          id: key.id,
          status: "active",
          requests: "available",
          ...(latest ? { latest } : {}),
          since: "2026-11-28T00:00:00Z",
          clients: {
            claude_code: {
              aliases: ["claude-sonnet-4-5"],
              route: true,
              ...(keyReads > connectAfter
                ? {
                    last: {
                      at: new Date().toISOString(),
                      model: "claude-sonnet-4-5",
                      status: 200,
                    },
                  }
                : {}),
            },
            codex: codexAliases
              ? { aliases: codexAliases, route: true }
              : { aliases: [], route: false },
          },
        };
      }
      return route.fulfill({ json: out });
    }
    if (path === "/keys" && req.method() === "POST") {
      writes.push(req.postDataJSON());
      if (createStatus !== 201)
        return route.fulfill({
          status: createStatus,
          json: {
            error: {
              code: "outside_team_policy",
              message: "Outside the team policy: route:messages",
            },
          },
        });
      return route.fulfill({ status: 201, json: { key, secret } });
    }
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
  const opener = page.getByRole("button", {
    name: "Connect a coding client",
    exact: true,
  });
  await opener.click();
  const dialog = page.getByRole("dialog", { name: "Connect a coding client" });
  await expect(dialog).toBeVisible();
  return { dialog, opener, writes, reads, errors, keyReads: () => keyReads };
}

for (const width of [1440, 390])
  test(`connecting Claude Code from the keys page at ${width}`, async ({
    page,
    context,
  }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"]);
    const { dialog, opener, writes, errors } = await open(page, { width });
    // No key secret on the page: the dialog offers a key for the client.
    await expect(dialog).toContainText(
      "Your key's secret is shown only once, when it is created",
    );
    const create = dialog.getByRole("button", {
      name: "Create a key for Claude Code",
    });
    await expect(create).toBeDisabled();
    await dialog.getByLabel("Team").selectOption(team.id);
    await expect(create).toBeEnabled();
    await create.click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes).toEqual([
      {
        alias: expect.stringMatching(/^Claude Code, \d{4}-\d{2}-\d{2}$/),
        principal: "user_synthetic_admin",
        kind: "virtual",
        team: team.id,
        allowed_models: ["claude-sonnet-4-5"],
        scopes: ["route:messages", "route:models"],
      },
    ]);
    // The ready command, with this gateway's address and the new key.
    const command = dialog.getByLabel("Setup command for Claude Code");
    await expect(command).toContainText("sh <<'M7GTW'");
    await expect(command).toContainText(`M7GTW_KEY='${secret}'`);
    const origin = new URL(page.url()).origin;
    await expect(command).toContainText(`M7GTW_URL='${origin}'`);
    await expect(dialog).toContainText("Waiting for your first request…");
    // The layout audit of the dialog with its command, at every width.
    await auditNow(page);
    await dialog.getByRole("button", { name: "Copy command" }).click();
    await expect(dialog.getByRole("button", { name: "Copied" })).toBeVisible();
    const copied = await page.evaluate(() => navigator.clipboard.readText());
    expect(copied).toBe(await command.textContent());
    // Windows: the PowerShell command for the same key.
    await dialog.getByRole("button", { name: "Windows PowerShell" }).click();
    await expect(command).toContainText("& {");
    await expect(command).toContainText("ConvertFrom-Json");
    // The first request through the plan arrives.
    await expect(dialog).toContainText(
      /Connected: last request at .+, model claude-sonnet-4-5\./,
      { timeout: 15_000 },
    );
    // Codex: this key cannot call a ChatGPT plan's model.
    await dialog.getByRole("button", { name: "Codex", exact: true }).click();
    await expect(dialog).toContainText(
      "cannot call a model served by your ChatGPT plan",
    );
    await expect(dialog).toContainText("codex login");
    await expect(dialog).toContainText("--profile m7gtw");
    await expect(dialog).toContainText("Using Orca?");
    // The shared background server step, and what an Orca chat needs.
    await expect(dialog).toContainText("--no-daemon");
    await expect(dialog).toContainText("shared background server");
    await expect(dialog).toContainText(
      "select the gateway's provider in config.toml for chats",
    );
    // The focus stays in the dialog; Escape closes it and returns focus.
    const close = dialog.getByRole("button", { name: "Close" });
    await close.focus();
    await page.keyboard.press("Shift+Tab");
    expect(
      await dialog.evaluate((d) => d.contains(document.activeElement)),
    ).toBe(true);
    // Tab from the last control comes back to the first, the close button.
    await page.keyboard.press("Tab");
    await expect(close).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(opener).toBeFocused();
    // The key is never written to the page's storage or logged.
    const stored = await page.evaluate(() =>
      JSON.stringify({ ...localStorage, ...sessionStorage }),
    );
    expect(stored).not.toContain(secret);
    expect(errors).toEqual([]);
  });

test("a member sees what is missing and whom to ask", async ({ page }) => {
  const { dialog, reads } = await open(page, { role: "user", ready: false });
  await expect(dialog).toContainText("Not ready yet for Claude Code");
  await expect(dialog).toContainText("Subscription passthrough is off");
  await expect(dialog).toContainText(
    "Ask an administrator of this gateway to set it up.",
  );
  await expect(
    dialog.getByRole("button", { name: "Copy command" }),
  ).toHaveCount(0);
  await expect(
    dialog.getByRole("button", { name: "Turn it on in feature flags" }),
  ).toHaveCount(0);
  expect(reads).toEqual([""]);
});

test("an administrator is taken to what fixes it", async ({ page }) => {
  const { dialog } = await open(page, { ready: false, width: 390 });
  await expect(dialog).toContainText(
    "No model here is served by a Claude plan",
  );
  await expect(
    dialog.getByRole("button", { name: "Add the provider" }).first(),
  ).toBeVisible();
  await dialog
    .getByRole("button", { name: "Turn it on in feature flags" })
    .first()
    .click();
  await expect(dialog).toBeHidden();
  await expect(page).toHaveURL(/#\/configuration/);
});

test("a refused key creation says why and shows no command", async ({
  page,
}) => {
  const { dialog, errors } = await open(page, { createStatus: 403 });
  await dialog.getByLabel("Team").selectOption(team.id);
  await dialog
    .getByRole("button", { name: "Create a key for Claude Code" })
    .click();
  await expect(dialog.getByRole("alert")).toContainText(
    "The key could not be created: Outside the team policy: route:messages.",
  );
  await expect(dialog.getByLabel("Setup command for Claude Code")).toHaveCount(
    0,
  );
  expect(errors).toEqual([]);
});

test("the check survives a failed read, names a refusal and stops once connected", async ({
  page,
}) => {
  const refusedAt = new Date().toISOString();
  const { dialog, keyReads } = await open(page, {
    clock: true,
    failKeyReads: 1,
    connectAfter: 3,
    latest: { at: refusedAt, model: "claude-sonnet-4-5", status: 403 },
  });
  await dialog.getByLabel("Team").selectOption(team.id);
  await dialog
    .getByRole("button", { name: "Create a key for Claude Code" })
    .click();
  // A failed read is said, and the next one is tried.
  await expect(dialog).toContainText(
    "The connection check failed (Key unavailable)",
  );
  await page.clock.runFor(4100);
  await expect(dialog).not.toContainText("The connection check failed");
  // A refusal that never reached the plan is named, not waited on, and is
  // not taken for a sign-in problem.
  await expect(dialog).toContainText(
    /Your last request with this key, at .+ for claude-sonnet-4-5, was refused with status 403\. The request log shows the reason\./,
  );
  await page.clock.runFor(4100);
  await expect(dialog).toContainText(/was refused with status 403/);
  await page.clock.runFor(4100);
  await expect(dialog).toContainText(/Connected: last request at/);
  const reads = keyReads();
  // Connected: no more reads in three more poll periods.
  await page.clock.runFor(3 * 4100);
  expect(keyReads()).toBe(reads);
});

test("a Codex command names the first alias it can use, not a wildcard", async ({
  page,
}) => {
  const { dialog } = await open(page, {
    codexAliases: ["chatgpt/*", "gpt-5-codex"],
  });
  await dialog.getByLabel("Team").selectOption(team.id);
  await dialog
    .getByRole("button", { name: "Create a key for Claude Code" })
    .click();
  await dialog.getByRole("button", { name: "Codex", exact: true }).click();
  const command = dialog.getByLabel("Setup command for Codex");
  await expect(command).toContainText('model = "gpt-5-codex"');
  await expect(command).not.toContainText("chatgpt/*");
});
