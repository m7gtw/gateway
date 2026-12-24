import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { dialogOverflow, openFormDialog } from "./form-dialog.mjs";
import { routeFixtures } from "./layout-probe.mjs";
import { keySetting } from "./row-menu.mjs";
import { chatAnswer } from "./playground-helpers.mjs";

// The UX changes approved with the redesign: a long filter form shows
// its six most used fields and folds the rest behind "More filters"; a table
// row offers one "Manage" menu, including its lifecycle actions.

async function open(page, hash, seed = () => {}) {
  await page.addInitScript(seed);
  await routeFixtures(page, fixtures);
  await page.goto("/ui/#/" + hash);
}

test("the request log shows six filters and folds the rest behind More filters", async ({
  page,
}) => {
  await open(page, "logs", () => {
    if (window.sessionStorage.getItem("seeded")) return;
    window.sessionStorage.setItem("seeded", "1");
    window.localStorage.removeItem("filters-more:Request log filters");
  });
  await expect(page.locator(".content h1")).toHaveAccessibleName(
    "Request logs",
  );
  const form = page.getByRole("form", { name: "Request log filters" });
  for (const label of [
    "Time range",
    "Status",
    "Team",
    "Model",
    "Provider",
    "Request ID",
  ])
    await expect(form.getByLabel(label, { exact: true })).toBeVisible();
  const principal = form.getByLabel("Principal", { exact: true });
  await expect(principal).toBeHidden();
  const more = form.getByRole("button", { name: "More filters" });
  await expect(more).toHaveAttribute("aria-expanded", "false");
  await more.click();
  const fewer = form.getByRole("button", { name: "Fewer filters" });
  await expect(fewer).toHaveAttribute("aria-expanded", "true");
  await expect(principal).toBeVisible();
  await expect(form.getByLabel("Trace ID", { exact: true })).toBeVisible();
  // A draft survives folding, and the button says a folded filter is set.
  await principal.fill("checkout-service");
  await fewer.click();
  await expect(principal).toBeHidden();
  await expect(
    form.getByRole("button", { name: "More filters · 1 active" }),
  ).toBeVisible();
  await form.getByRole("button", { name: /More filters/ }).click();
  await expect(principal).toHaveValue("checkout-service");
  // The choice is remembered.
  await page.reload();
  await expect(
    page
      .getByRole("form", { name: "Request log filters" })
      .getByLabel("Principal", { exact: true }),
  ).toBeVisible();
});

for (const width of [1440, 390])
  test(`a key row offers one Manage menu with Revoke and Delete at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 900 });
    await open(page, "keys");
    await expect(page.locator(".content h1")).toHaveText("Virtual keys");
    const row = page
      .locator(".identity-row")
      .filter({ hasText: "Production assistant" });
    const settings = page.locator(".row-menu-items").getByRole("button", {
      name: "Settings",
      exact: true,
    });
    await expect(settings).toBeHidden();
    const manage = row.getByRole("button", {
      name: "Manage Production assistant",
    });
    await expect(manage).toHaveAttribute("aria-expanded", "false");
    await manage.click();
    const menu = page.getByRole("group", {
      name: "Manage Production assistant",
    });
    await expect(
      menu.getByRole("button", { name: "Revoke", exact: true }),
    ).toBeVisible();
    await expect(
      menu.getByRole("button", { name: "Delete", exact: true }),
    ).toBeVisible();
    await expect(settings).toBeVisible();
    // The menu stays inside the window.
    const box = await menu.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(width);
    await page.keyboard.press("Escape");
    await expect(menu).toBeHidden();
    await expect(manage).toBeFocused();
    // Choosing an action opens its panel and closes the menu.
    await manage.click();
    await settings.click();
    await keySetting(page.locator(".key-detail"), "Source networks")
      .getByRole("button", { name: "Edit", exact: true })
      .click();
    await expect(
      page.getByRole("heading", {
        name: "Source restrictions · Production assistant",
      }),
    ).toBeVisible();
    await expect(menu).toBeHidden();
  });

const homeChat = [
  {
    alias: "team-chat",
    provider: "configured",
    model: "actual-chat-model",
    protocol: "openai",
    capabilities: ["chat"],
  },
  {
    alias: "team-embed",
    provider: "configured",
    model: "actual-embedding-model",
    protocol: "openai",
    capabilities: ["embeddings"],
  },
];

async function openHome(
  page,
  missing,
  { viewer = false, surface = "home", canCreateTeam = true } = {},
) {
  const config = structuredClone(fixtures.config);
  config.features.playground = true;
  config.features.chat_completions = true;
  config.features.identity_management = true;
  config.features.identity_inventory =
    missing === "policy" || missing === "team";
  config.inference_capability_flags.chat = "chat_completions";
  config.providers =
    missing === "provider"
      ? []
      : [
          {
            id: "configured",
            protocol: "openai",
            credential_configured: missing !== "credential",
          },
        ];
  config.models = [...homeChat, { ...homeChat[0], alias: "other-chat" }].map(
    (model) => ({
      id: model.alias,
      capabilities: model.capabilities,
      targets: [{ provider: model.provider, model: model.model }],
    }),
  );
  if (missing === "team") {
    config.providers = [];
    config.models = [];
  }
  if (viewer) {
    config.admin_role = "viewer";
    config.permissions = config.permissions.filter(
      (p) => p !== "playground:use",
    );
  }
  if (!canCreateTeam) {
    config.permissions = config.permissions.filter((p) => p !== "teams:manage");
  }
  const teams =
    missing === "team"
      ? []
      : [
          { id: "team-a", name: "Team A" },
          { id: "team-b", name: "Team B" },
        ];
  const keys =
    missing === "key"
      ? []
      : teams.map(({ id }) => ({
          id: id + "-key",
          alias: id,
          team: id,
          scopes: ["route:chat"],
          allowed_models: ["team-chat"],
        }));
  await routeFixtures(page, { ...fixtures, keys }, { config });
  if (config.features.identity_inventory) {
    await page.route("**/api/v1/admin/teams/page?*", (route) => {
      const id = new URL(route.request().url()).searchParams.get("team_id");
      const items = teams
        .filter((team) => !id || team.id === id)
        .map((team) => ({ ...team, source: "console", version: 1 }));
      return route.fulfill({
        json: {
          items,
          total: items.length,
          limit: 25,
          offset: 0,
          truncated: false,
        },
      });
    });
  }
  const calls = [];
  await page.route("**/api/v1/admin/playground/**", (route) => {
    const req = route.request();
    const url = new URL(req.url());
    if (url.pathname.endsWith("/catalog")) {
      calls.push({ method: req.method() });
      const team = url.searchParams.get("team") || teams[0]?.id || "";
      if (missing === "policy" && team === "team-a") {
        return route.fulfill({
          status: 403,
          json: { team, teams, error: { code: "team_policy_required" } },
        });
      }
      return route.fulfill({
        json: {
          team,
          teams,
          models: !team
            ? []
            : missing === "alias"
              ? homeChat.slice(1)
              : homeChat,
        },
      });
    }
    calls.push({
      method: req.method(),
      path: url.pathname,
      headers: req.headers(),
      body: req.postDataJSON(),
    });
    return route.fulfill(
      chatAnswer("Hello from Home", {}, { "X-Gateway-Cost-USD": "0.000043" }),
    );
  });
  await page.goto("/ui/#/" + surface);
  if (surface === "playground") {
    return { card: page.locator(".playground-page"), calls };
  }
  await page.getByRole("button", { name: "Test request", exact: true }).click();
  return {
    card: page.getByRole("region", { name: "Test request", exact: true }),
    calls,
  };
}

for (const surface of ["home", "playground"]) {
  test(`${surface} opens the selected team's policy editor and lets users switch teams`, async ({
    page,
  }) => {
    const { card } = await openHome(page, "policy", { surface });
    const notice = card.getByText("Team A has no access policy yet.");
    await expect(notice).toBeVisible();
    await card.getByLabel("Team", { exact: true }).selectOption("team-b");
    await expect(notice).toBeHidden();
    if (surface === "home") {
      await expect(
        card.getByRole("button", { name: "Send", exact: true }),
      ).toBeVisible();
    }
    await card.getByLabel("Team", { exact: true }).selectOption("team-a");
    await card.getByRole("link", { name: "Edit access policy" }).click();
    await expect(
      page.getByRole("dialog", { name: "Edit access policy for Team A" }),
    ).toBeVisible();
  });

  test(`${surface} opens team creation when there are no teams`, async ({
    page,
  }) => {
    const { card } = await openHome(page, "team", { surface });
    await expect(
      card.getByText("Create a team to run Playground requests."),
    ).toBeVisible();
    await card.getByRole("link", { name: "Create team" }).click();
    await expect(
      page.getByRole("dialog", { name: "Create team" }),
    ).toBeVisible();
  });
}

test("Playground asks users without team creation rights to join a team", async ({
  page,
}) => {
  const { card } = await openHome(page, "team", {
    surface: "playground",
    canCreateTeam: false,
  });
  await expect(
    card.getByText("Join an active team to run Playground requests."),
  ).toBeVisible();
  await expect(card.getByRole("link", { name: "Create team" })).toHaveCount(0);
});

test("Home sends one team-scoped chat and copies matching client code", async ({
  page,
}) => {
  await page.addInitScript(() => {
    Object.defineProperty(navigator, "clipboard", {
      value: {
        writeText: async (text) => {
          window.copiedHomeCode = text;
        },
      },
    });
  });
  const { card, calls } = await openHome(page);
  const alias = card.getByLabel("Chat alias", { exact: true });
  await expect(alias).toHaveValue("team-chat");
  await expect(alias.locator("option")).toHaveText([
    "team-chat · actual-chat-model",
  ]);
  await card.getByLabel("Team", { exact: true }).selectOption("team-b");
  await card.getByRole("button", { name: "Send", exact: true }).click();
  await expect(card.getByText("Hello from Home")).toBeVisible();
  await expect(card.getByText(/Latency \d+ ms/)).toBeVisible();
  await expect(card.getByText("Cost US$0.000043")).toHaveAttribute(
    "title",
    "US$0.000043",
  );
  const sent = calls.filter((call) => call.method === "POST");
  expect(sent).toHaveLength(1);
  expect(sent[0].path).toBe("/api/v1/admin/playground/v1/chat/completions");
  expect(sent[0].headers["x-gateway-playground-team"]).toBe("team-b");
  expect(sent[0].headers["x-csrf-token"]).toBe("synthetic-csrf");
  expect(sent[0].headers.authorization).toBeUndefined();
  const code = await openFormDialog(
    page,
    card.getByRole("button", { name: "Code", exact: true }),
    "Request code",
  );
  const curl = await code.locator("code").textContent();
  expect(curl).toContain(new URL(page.url()).origin + "/v1/chat/completions");
  expect(curl).toContain("Bearer YOUR_GATEWAY_KEY");
  // The snippet is the basic call: the same model and message as Send.
  expect(JSON.parse(curl.split("-d '")[1].slice(0, -1))).toEqual({
    model: sent[0].body.model,
    messages: sent[0].body.messages,
  });
  await code.getByRole("button", { name: "Python", exact: true }).click();
  await code.getByRole("button", { name: "Copy code", exact: true }).click();
  await expect(code.getByRole("button", { name: "Copied" })).toBeVisible();
  const python = await code.locator("code").textContent();
  expect(await page.evaluate(() => window.copiedHomeCode)).toBe(python);
  expect(python).toContain("Bearer YOUR_GATEWAY_KEY");
  expect(await dialogOverflow(code)).toBeLessThanOrEqual(1);
  await expect(page.locator(".home-boards > section")).toHaveCount(6);
});

for (const [missing, href] of [
  ["provider", "#/providers"],
  ["credential", "#/providers"],
  ["alias", "#/models"],
  ["key", "#/keys?new=1"],
]) {
  test(`Home links to the next step when the ${missing} is missing`, async ({
    page,
  }) => {
    const { card } = await openHome(page, missing);
    await expect(card.getByRole("link")).toHaveAttribute("href", href);
    await expect(
      card.getByRole("button", { name: "Send", exact: true }),
    ).toHaveCount(0);
    await expect(card.locator("code")).toHaveCount(0);
  });
}

test("Home offers client code alone to a read-only viewer", async ({
  page,
}) => {
  const { card, calls } = await openHome(page, undefined, { viewer: true });
  await expect(
    card.getByRole("button", { name: "Send", exact: true }),
  ).toHaveCount(0);
  const code = await openFormDialog(
    page,
    card.getByRole("button", { name: "Code", exact: true }),
    "Request code",
  );
  const snippet = await code.locator("code").textContent();
  expect(JSON.parse(snippet.split("-d '")[1].slice(0, -1)).model).toBe(
    "team-chat",
  );
  expect(calls).toEqual([]);
});
