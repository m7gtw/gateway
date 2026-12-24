import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { fixtures, revealHelp } from "./fixtures.mjs";
const actions = ["prompts:write", "prompts:publish", "prompts:delete"];
const entry = {
  id: "support-text",
  team: "platform",
  name: "Owned support template",
  description: "Reviewed draft",
  version: 3,
  current_revision: 2,
  published_revision: 1,
  revision_count: 2,
  source: "console",
  declared: false,
  base_changed: false,
  base_fingerprint: "",
  disabled: false,
  deleted: false,
  owner_active: true,
  actions: { write: true, publish: false, delete: false },
};
const prompt = {
  id: entry.id,
  team: entry.team,
  name: entry.name,
  description: entry.description,
  disabled: false,
  schema_profile: "flat_strings_v1",
  messages: [{ role: "user", content: "Help {{input}}" }],
  variables: { input: { required: true, max_length: 8192 } },
};
const policy = () => ({
  version: 7,
  base_fingerprint: "a".repeat(64),
  stored_base_fingerprint: "a".repeat(64),
  base_mismatch: false,
  source: "console",
  declared: [],
  effective: [
    { team: "platform", actions: ["prompts:write", "prompts:publish"] },
  ],
  override: [
    { team: "platform", actions: ["prompts:write", "prompts:publish"] },
  ],
  actions,
  limits: { max_teams: 500, max_actions: 3 },
  enabled: { write: false, publish: false, management: true },
  access: { write: true, publish: false, adopt: true },
});
async function setup(
  page,
  { scoped = false, read = true, denied = false, publisher = false } = {},
) {
  const config = structuredClone(fixtures.config);
  config.parameter_catalog = structuredClone(parameterCatalog);
  delete config.infrastructure;
  Object.assign(config.features, {
    prompt_registry: true,
    prompt_management: true,
    prompt_scoped_read: true,
    prompt_scoped_write: true,
    prompt_scoped_publish: true,
    prompt_delegation_management: !scoped,
  });
  if (scoped) {
    config.admin_role = "user";
    config.can_manage = false;
    config.viewer_team_ids = ["platform"];
    config.permissions = [
      "config:read",
      "session:read",
      ...(read ? ["prompts:read"] : actions),
    ];
    config.prompt_author_teams = ["platform"];
    if (!read) config.custom_role_id = "action_only_author";
    if (denied) config.permissions.push("endpoints:read");
  } else config.permissions.push("prompts:read", "prompts:manage");
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    requests.push({ path, method: req.method(), body: req.postDataJSON() });
    if (req.method() !== "GET")
      return route.fulfill({
        status: denied ? 403 : 409,
        json: {
          error: {
            message: denied
              ? "Current scoped authority denied"
              : "Reviewed version conflict",
          },
        },
      });
    if (path === "/config") return route.fulfill({ json: config });
    if (path === "/session")
      return route.fulfill({ json: { csrf_token: "synthetic-csrf" } });
    if (path === "/prompt-delegations")
      return route.fulfill({ json: policy() });
    const e = { ...entry, actions: { ...entry.actions, publish: publisher } };
    if (path === "/prompts")
      return route.fulfill({
        json: { items: scoped ? [e] : [], has_more: false, next_offset: 0 },
      });
    if (path === `/prompts/${entry.id}`)
      return route.fulfill({
        json: { entry: e, prompt, published_revision: 1 },
      });
    if (path.endsWith("/versions"))
      return route.fulfill({ json: { entry: e, items: [] } });
    if (path === "/analytics") return route.fulfill({ json: fixtures.report });
    return route.fulfill({ json: { items: [] } });
  });
  await page.goto("/ui/#/prompts");
  await expect(
    page.getByRole("heading", { name: "Prompt registry", exact: true }),
  ).toBeVisible();
  return requests;
}
for (const width of [1440, 390])
  test(`typed delegation staging preserves child readonly and reviewed CAS at ${width}`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const requests = await setup(page);
    await page.getByText("Prompt delegations", { exact: true }).click();
    const panel = page.getByRole("region", {
      name: "Prompt authoring delegations",
    });
    await expect(
      panel.getByRole("checkbox", { name: "prompts:publish", exact: true }),
    ).toBeDisabled();
    await expect(
      panel.getByRole("textbox", { name: "Owner team ID", exact: true }),
    ).toBeDisabled();
    await expect(
      panel.getByRole("button", { name: "Remove delegation row 1" }),
    ).toBeDisabled();
    await panel
      .getByRole("checkbox", { name: "prompts:delete", exact: true })
      .check();
    await panel
      .getByRole("button", { name: "Save prompt delegations", exact: true })
      .click();
    await expect(panel.getByRole("alert")).toContainText(
      "Reviewed version conflict",
    );
    await expect(
      panel.getByRole("checkbox", { name: "prompts:delete", exact: true }),
    ).toBeChecked();
    expect(requests.find((x) => x.method === "PUT").body).toEqual({
      version: 7,
      expected_base_fingerprint: "a".repeat(64),
      prompt_delegations: [
        {
          team: "platform",
          actions: ["prompts:write", "prompts:publish", "prompts:delete"],
        },
      ],
    });
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
  });
test("scoped resource actions permit owned draft edit without publication or rendering authority", async ({
  page,
}) => {
  const requests = await setup(page, { scoped: true });
  await page
    .getByRole("button", { name: "Owned support template", exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: "Edit owned draft", exact: true }),
  ).toBeVisible();
  await expect(
    page.getByRole("button", {
      name: "Publish current owned draft",
      exact: true,
    }),
  ).toHaveCount(0);
  await expect(
    page.getByText(
      "Publishing requires the current explicit owner-team publication action, feature and plan rights.",
      { exact: false },
    ),
  ).toBeVisible();
  await page
    .getByRole("button", { name: "Edit owned draft", exact: true })
    .click();
  const editor = formDialog(page, /^(New prompt|Edit prompt draft)$/);
  await expect(
    editor.getByRole("textbox", { name: "Owner team ID", exact: true }),
  ).toBeDisabled();
  await expect(
    editor.getByRole("checkbox", { name: "Disable this revision" }),
  ).toHaveCount(0);
  await editor
    .getByRole("textbox", { name: "Name", exact: true })
    .fill("Reviewed scoped draft");
  await editor.getByRole("button", { name: "Save draft revision" }).click();
  await expect(editor.getByRole("alert")).toContainText(
    "Reviewed version conflict",
  );
  const put = requests.find((x) => x.method === "PUT");
  expect(put.path).toBe("/prompts/support-text");
  expect(put.body.version).toBe(3);
  expect(put.body.prompt.team).toBe("platform");
  expect(put.body.prompt.disabled).toBe(false);
  expect(
    requests.some((x) => x.path.endsWith("/render") || x.path === "/teams"),
  ).toBe(false);
});
test("known scoped denial discards draft and remains readonly after page remount", async ({
  page,
}) => {
  const requests = await setup(page, { scoped: true, denied: true });
  await page
    .getByRole("button", { name: "Owned support template", exact: true })
    .click();
  await page
    .getByRole("button", { name: "Edit owned draft", exact: true })
    .click();
  await page.getByRole("button", { name: "Save draft revision" }).click();
  await expect(
    page.getByText(
      "Access changed. Recheck permissions and reload the console to restore editing.",
      { exact: false },
    ),
  ).toBeVisible();
  await expect(
    formDialog(page, /^(New prompt|Edit prompt draft)$/),
  ).toHaveCount(0);
  await page.evaluate(() => {
    location.hash = "#/access";
  });
  await expect(
    page.getByRole("heading", { name: "Prompt registry", exact: true }),
  ).toHaveCount(0);
  await page.evaluate(() => {
    location.hash = "#/prompts";
  });
  await page
    .getByRole("button", { name: "Owned support template", exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: "Edit owned draft", exact: true }),
  ).toHaveCount(0);
  expect(requests.filter((x) => x.method === "PUT")).toHaveLength(1);
});
test("action-only profile explains content prerequisite without fetching inventories", async ({
  page,
}) => {
  const requests = await setup(page, { scoped: true, read: false });
  await expect(
    await revealHelp(page, /requires prompts:read and content access/),
  ).toBeVisible();
  expect(
    requests.some(
      (x) =>
        x.path === "/prompts" ||
        x.path.startsWith("/prompts/") ||
        x.path === "/teams",
    ),
  ).toBe(false);
});

test("unbound builtin creator uses admitted team grant without a synthetic global write permission", async ({
  page,
}) => {
  const requests = await setup(page, { scoped: true });
  await page
    .getByRole("button", { name: "Create owned prompt draft", exact: true })
    .click();
  const editor = formDialog(page, /^(New prompt|Edit prompt draft)$/);
  await editor
    .getByRole("textbox", { name: "Prompt ID", exact: true })
    .fill("new-owned");
  await editor
    .getByRole("combobox", { name: "Owner team ID", exact: true })
    .selectOption("platform");
  await editor
    .getByRole("textbox", { name: "Name", exact: true })
    .fill("New owned draft");
  await editor
    .getByRole("button", { name: "Save draft revision", exact: true })
    .click();
  await expect(editor.getByRole("alert")).toContainText(
    "Reviewed version conflict",
  );
  const put = requests.find((r) => r.method === "PUT");
  expect(put.path).toBe("/prompts/new-owned");
  expect(put.body.version).toBe(0);
  expect(put.body.prompt.team).toBe("platform");
  expect(requests.some((r) => r.path === "/teams")).toBe(false);
});
