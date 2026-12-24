import { fillKeyPrincipal, newKeyDialog } from "./form-dialog.mjs";
import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { openManage } from "./row-menu.mjs";
import { fixtures, controlHeight } from "./fixtures.mjs";
import { roleCatalog, customUser } from "../customRolesFixtures.mjs";
import { keyCatalog, keySettings } from "../keyPolicyFixtures.mjs";
async function open(
  page,
  {
    width = 1440,
    deny = false,
    hold = false,
    management = true,
    keyProfile = false,
    unbound = false,
    denyTeams = false,
    creator = false,
    creatorOnly = false,
    rolesManage = true,
  } = {},
) {
  await page.setViewportSize({ width, height: 1100 });
  const config = structuredClone(fixtures.config);
  config.features.identity_inventory = false;
  config.features.custom_roles = false;
  config.features.custom_roles_management = management;
  if (rolesManage) config.permissions.push("roles:manage");
  if (keyProfile) {
    config.admin_role = "team_admin";
    config.can_manage = false;
    config.can_manage_keys = true;
    config.admin_team_ids = [fixtures.teams[0].id];
    config.viewer_team_ids = [fixtures.teams[0].id];
    config.permissions = [
      "session:read",
      "config:read",
      "keys:read",
      "keys:rotate",
    ];
    config.features.custom_roles = true;
    config.features.attribution_requirements = true;
    config.features.key_rotation = true;
    config.parameter_catalog = keyCatalog();
    delete config.infrastructure;
    config.key_policy_view = {
      policy: keySettings().key_policy,
      enabled: false,
    };
    if (!unbound) config.custom_role_id = "rotate_keys_only";
    if (unbound) config.permissions.push("teams:read");
    if (creator) config.permissions.push("keys:create");
    if (creatorOnly)
      config.permissions = [
        "session:read",
        "config:read",
        "keys:create",
        "teams:read",
      ];
  }
  const catalog = roleCatalog(config.version),
    writes = [],
    reads = [],
    errors = [];
  let release,
    finish,
    started = false;
  const done = new Promise((r) => (finish = r));
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      writes.push({ path, method: req.method(), body: req.postDataJSON() });
      return route.fulfill({
        status: deny ? 403 : 409,
        json: {
          error: {
            message: deny ? "Authority changed" : "Reviewed role conflict",
          },
        },
      });
    }
    reads.push(path);
    if (path === "/teams" && denyTeams)
      return route.fulfill({
        status: 403,
        json: { error: { message: "Team catalog not granted" } },
      });
    if (path.endsWith("/credentials"))
      return route.fulfill({
        json: {
          key_id: fixtures.keys[0].id,
          version: 1,
          has_more: false,
          items: [
            {
              id: "credential_fixture",
              version: 1,
              created_at: "2030-01-01T00:00:00Z",
              status: "active",
            },
          ],
        },
      });
    if (path === "/custom-roles" && hold) {
      hold = false;
      started = true;
      await new Promise((r) => (release = r));
      return route
        .fulfill({ json: catalog })
        .catch(() => {})
        .finally(() => finish());
    }
    return route.fulfill({
      json:
        path === "/config"
          ? config
          : path === "/session"
            ? { csrf_token: "fixture-csrf" }
            : path === "/custom-roles"
              ? catalog
              : path === "/keys"
                ? { data: fixtures.keys }
                : path === "/users"
                  ? { data: [customUser] }
                  : path === "/teams"
                    ? { data: fixtures.teams }
                    : path === "/analytics"
                      ? fixtures.report
                      : path === "/catalog/models"
                        ? fixtures.catalog
                        : { data: [], items: [] },
    });
  });
  await page.goto(keyProfile ? "/ui/#/keys" : "/ui/#/users");
  if (!keyProfile && rolesManage) {
    await page
      .locator("summary")
      .filter({ hasText: "Custom role ceilings and user assignments" })
      .click();
  }
  await page.locator(".app-shell").waitFor();
  return {
    config,
    writes,
    reads,
    errors,
    held: () => started,
    release: async () => {
      release?.();
      await done;
    },
  };
}
async function create(page) {
  await page
    .getByRole("button", { name: "Create custom role", exact: true })
    .click();
  await page
    .getByRole("textbox", { name: "Role ID", exact: true })
    .fill("read_models");
  await page
    .getByRole("textbox", { name: "Role name", exact: true })
    .fill("Read models only");
  await page
    .getByRole("checkbox", { name: "models:read", exact: true })
    .check();
}
test("an administrator without roles:manage neither sees nor requests the custom role catalog", async ({
  page,
}) => {
  const f = await open(page, { rolesManage: false });
  await expect(
    page.getByRole("heading", { name: "Console users", exact: true }),
  ).toBeVisible();
  await expect(page.getByText(customUser.name).first()).toBeVisible();
  await expect(
    page.getByRole("region", { name: "Custom role ceilings", exact: true }),
  ).toHaveCount(0);
  await expect(page.getByRole("alert")).toHaveCount(0);
  expect(f.reads).not.toContain("/custom-roles");
  expect(f.errors).toEqual([]);
});
for (const width of [1440, 390])
  test(`custom role ceiling editor ${width} has bounded geometry and complete conflict-preserving input`, async ({
    page,
  }) => {
    const f = await open(page, { width });
    await expect(
      page.getByText(
        "Runtime disabled: users assigned a custom role are denied access.",
        { exact: false },
      ),
    ).toBeVisible();
    await create(page);
    const form = formDialog(page, "Custom role definition");
    const controls = await form
      .locator("input:not([type=checkbox]),select")
      .evaluateAll((nodes) =>
        nodes.map((n) => {
          const b = n.getBoundingClientRect(),
            s = getComputedStyle(n);
          return {
            left: b.left,
            right: b.right,
            height: b.height,
            bg: s.backgroundColor,
            box: s.boxSizing,
          };
        }),
      );
    for (const x of controls) {
      expect(x.left).toBeGreaterThanOrEqual(0);
      expect(x.right).toBeLessThanOrEqual(width);
      expect(x.height).toBeGreaterThanOrEqual(await controlHeight(page));
      expect(x.bg).not.toBe("rgba(0, 0, 0, 0)");
      expect(x.box).toBe("border-box");
    }
    await page
      .getByRole("button", { name: "Save custom role", exact: true })
      .click();
    await expect(
      page.getByRole("alert").filter({ hasText: "Reviewed role conflict" }),
    ).toBeVisible();
    expect(f.writes).toHaveLength(1);
    expect(f.writes[0].body).toEqual({
      version: f.config.version,
      expected_base_fingerprint: "a".repeat(64),
      role: {
        id: "read_models",
        name: "Read models only",
        base_role: "viewer",
        permissions: ["models:read"],
        disabled: false,
      },
    });
    await expect(
      page.getByRole("textbox", { name: "Role name", exact: true }),
    ).toHaveValue("Read models only");
    await page
      .getByRole("button", { name: "Close role review", exact: true })
      .click();
    await page
      .getByRole("button", { name: "Review limited_analyst", exact: true })
      .click();
    await page
      .getByRole("textbox", { name: "Role name", exact: true })
      .fill("Reviewed existing analyst");
    await page
      .getByRole("button", { name: "Save custom role", exact: true })
      .click();
    await expect.poll(() => f.writes.length).toBe(2);
    expect(f.writes[1].body.role).toEqual({
      id: "limited_analyst",
      name: "Reviewed existing analyst",
      base_role: "team_viewer",
      permissions: ["keys:read"],
      disabled: false,
    });
    expect(Object.keys(f.writes[1].body.role).sort()).toEqual(
      ["id", "name", "base_role", "permissions", "disabled"].sort(),
    );
    expect(f.errors).toEqual([]);
  });
test("known denial discards drafts and same-config remount cannot restore custom writers", async ({
  page,
}) => {
  const f = await open(page, { deny: true });
  await create(page);
  await page
    .getByRole("button", { name: "Save custom role", exact: true })
    .click();
  await expect(
    page.getByText(
      "Access changed. Recheck permissions and reload the console to restore editing.",
      { exact: true },
    ),
  ).toBeVisible();
  await expect(formDialog(page, "Custom role definition")).toHaveCount(0);
  await page
    .getByRole("button", { name: "Reload custom roles", exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: "Create custom role", exact: true }),
  ).toBeDisabled();
  await page.evaluate(() => (location.hash = "#/teams"));
  await page.getByRole("heading", { name: "Teams", exact: true }).waitFor();
  await page.evaluate(() => (location.hash = "#/users"));
  await page
    .locator("summary")
    .filter({ hasText: "Custom role ceilings and user assignments" })
    .click();
  await expect(
    page.getByRole("button", { name: "Create custom role", exact: true }),
  ).toBeDisabled();
  expect(f.writes).toHaveLength(1);
  const stale = await page.context().newPage();
  const oldCatalog = await open(stale, { management: false });
  await expect(
    stale.getByRole("button", { name: "Create custom role", exact: true }),
  ).toBeDisabled();
  expect(oldCatalog.writes).toEqual([]);
  await stale.close();
});
test("assignment explicit clear carries user and control CAS; an abandoned catalog cannot reopen the panel", async ({
  page,
}) => {
  const f = await open(page);
  await page
    .getByRole("combobox", { name: "Named user", exact: true })
    .selectOption(customUser.id);
  await page
    .getByRole("combobox", { name: "Custom role", exact: true })
    .selectOption("limited_analyst");
  await page
    .getByRole("button", { name: "Save user ceiling", exact: true })
    .click();
  await expect(
    page.getByText("Reviewed role conflict", { exact: true }),
  ).toBeVisible();
  expect(f.writes[0].body).toMatchObject({
    version: f.config.version,
    user_version: 7,
    role_id: "limited_analyst",
  });
  await page
    .getByRole("combobox", { name: "Custom role", exact: true })
    .selectOption("");
  await page
    .getByRole("button", { name: "Save user ceiling", exact: true })
    .click();
  await expect.poll(() => f.writes.length).toBe(2);
  expect(f.writes[1].body.role_id).toBeNull();
  const p = await page.context().newPage();
  const held = await open(p, { hold: true });
  await expect.poll(held.held).toBe(true);
  await p.evaluate(() => (location.hash = "#/teams"));
  await p.getByRole("heading", { name: "Teams", exact: true }).waitFor();
  await held.release();
  await expect(
    p.getByRole("region", { name: "Custom role ceilings" }),
  ).toHaveCount(0);
  expect(held.writes).toEqual([]);
  await p.close();
});

test("custom key-action ceiling hides unqualified attribution while preserving rotation and builtin controls", async ({
  page,
}) => {
  const restricted = await open(page, { keyProfile: true, denyTeams: true });
  await expect(
    page.getByRole("button", { name: "Create key", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Revoke", exact: true }),
  ).toHaveCount(0);
  await expect(
    page.getByRole("button", { name: "Delete", exact: true }),
  ).toHaveCount(0);
  await openManage(page, fixtures.keys[0].alias);
  await expect(
    page.getByRole("button", { name: /^Attribution of / }),
  ).toHaveCount(0);
  await page.getByRole("button", { name: "Settings", exact: true }).click();
  const settings = page.locator(".key-detail");
  await settings
    .locator(".key-setting-row")
    .filter({ hasText: "Credentials" })
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: "Rotate credential", exact: true }),
  ).toBeEnabled();
  expect(restricted.writes).toEqual([]);
  expect(restricted.reads).toContain("/keys");
  expect(restricted.reads).not.toContain("/teams");
  await expect(
    settings
      .locator(".key-detail-meta")
      .getByText(`Team ${fixtures.keys[0].team}`, {
        exact: true,
      }),
  ).toBeVisible();
  const legacy = await page.context().newPage();
  await open(legacy, { keyProfile: true, unbound: true });
  await expect(
    legacy.getByRole("button", { name: "Create key", exact: true }),
  ).toBeVisible();
  await openManage(legacy, fixtures.keys[0].alias);
  await legacy.getByRole("button", { name: "Settings", exact: true }).click();
  await expect(
    legacy
      .locator(".key-setting-row")
      .filter({ hasText: "Attribution" })
      .getByRole("button", { name: "Edit", exact: true }),
  ).toBeVisible();
  await legacy.close();
});

test("creator-only custom permission explains console policy-catalog dependency without unauthorized team reads", async ({
  page,
}) => {
  const f = await open(page, {
    keyProfile: true,
    creator: true,
    denyTeams: true,
  });
  await expect(
    page.locator(".identity-row").filter({ hasText: fixtures.keys[0].id }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", { name: "Create key", exact: true }),
  ).toBeDisabled();
  await expect(
    page.getByRole("note").filter({
      hasText: "Creating a key here also needs the teams:read permission.",
    }),
  ).toBeVisible();
  expect(f.reads).toContain("/keys");
  expect(f.reads).not.toContain("/teams");
  expect(f.writes).toEqual([]);
});

test("creator with team policy read but no key read enters the key page and receives actual allowed policy choices only", async ({
  page,
}) => {
  const f = await open(page, { keyProfile: true, creatorOnly: true });
  await expect(
    page.getByRole("heading", { name: "Virtual keys", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByText("This role may create keys but not list them.", {
      exact: true,
    }),
  ).toBeVisible();
  await expect(
    page.getByRole("search", { name: "Virtual keys filters", exact: true }),
  ).toHaveCount(0);
  await expect(page.locator(".identity-row")).toHaveCount(0);
  await page.getByRole("button", { name: "Create key", exact: true }).click();
  await page
    .getByRole("combobox", { name: "Team", exact: true })
    .selectOption(fixtures.teams[0].id);
  await newKeyDialog(page)
    .getByRole("textbox", { name: "Name", exact: true })
    .fill("Creator-only fixture");
  await fillKeyPrincipal(newKeyDialog(page), "fixture-app");
  await expect(
    newKeyDialog(page).getByRole("button", { name: "Create key", exact: true }),
  ).toBeEnabled();
  expect(f.reads).toContain("/teams");
  expect(f.reads).not.toContain("/keys");
  expect(f.reads).not.toContain("/keys/page");
  expect(f.writes).toEqual([]);
});

// The content permissions appear in the ceiling editor with a
// label that says what each one reads, and only for the bases that hold it.
for (const width of [1440, 390])
  test(`custom role ceiling editor labels the content permissions at ${width}px`, async ({
    page,
  }) => {
    const f = await open(page, { width });
    await create(page);
    const form = formDialog(page, "Custom role definition");
    const structure = form.getByRole("checkbox", {
      name: "Content: structure (record metadata and span shape, no text) (content_structure:read)",
      exact: true,
    });
    await expect(structure).toBeVisible();
    // A viewer's ceiling is not offered the sent view: it never grants.
    await expect(form.getByText("content_sent:read")).toHaveCount(0);
    await structure.check();
    const label = await form
      .locator("label.custom-role-check")
      .filter({ hasText: "content_structure:read" })
      .boundingBox();
    expect(label.x).toBeGreaterThanOrEqual(0);
    expect(label.x + label.width).toBeLessThanOrEqual(width);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= window.innerWidth,
      ),
    ).toBe(true);
    await page
      .getByRole("button", { name: "Save custom role", exact: true })
      .click();
    await expect.poll(() => f.writes.length).toBe(1);
    expect(f.writes[0].body.role.permissions).toEqual([
      "models:read",
      "content_structure:read",
    ]);
  });
