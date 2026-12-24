import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import {
  chooseRowAction,
  providerRow,
  openFold,
  fixtures,
} from "./fixtures.mjs";
import { trustedParameterCatalog } from "../../src/parameterCatalog.ts";
import parameterCatalog from "../../src/parameterCatalog.generated.json" with { type: "json" };
import { scrollBelow } from "./page-scroll.mjs";

async function open(
  page,
  {
    width = 1440,
    viewer = false,
    malformed = false,
    oldMetadata = false,
    status = 200,
    access = { pool_write: true, cooldown_write: true },
  } = {},
) {
  await page.setViewportSize({ width, height: 1100 });
  const config = structuredClone(fixtures.config);
  config.provider_credential_access = access;
  config.infrastructure = {
    parameter_catalog: structuredClone(parameterCatalog),
  };
  if (oldMetadata) {
    config.infrastructure.parameter_catalog = trustedParameterCatalog(12);
  }
  config.features.provider_catalog = true;
  config.features.provider_management = true;
  config.features.provider_credential_pools = false;
  config.features.provider_credential_cooldowns = false;
  if (viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (v) => !v.endsWith(":manage"),
    );
  }
  const entry = (id) => ({
    id,
    weight: 1,
    weight_source: "default",
    cooldown: "1.001s",
    cooldown_source: "yaml",
    disabled: false,
    credential_configured: true,
    credential_source: "yaml",
  });
  config.providers = [
    {
      network_policy: {
        configured: false,
        source: "global",
        inherits_global: true,
        ca_configured: false,
        mtls_configured: false,
        proxy_configured: false,
        no_proxy_rules: 0,
        operational_enabled: true,
      },
      id: "pool",
      protocol: "openai",
      base_url: "https://api.openai.com/v1",
      source: "yaml",
      declared: true,
      credential_configured: true,
      auth_type: "bearer",
      credentials: [entry("first"), entry("second")],
      primary_credential_id: "first",
      credential_pool_source: "yaml",
      credential_cooldown_statuses: [401, 429],
      credential_cooldown_statuses_source: "default",
      credential_selection_max_body_bytes: 65536,
      credential_selection_max_body_bytes_source: "default",
    },
  ];
  if (malformed)
    config.providers[0].credentials[0].private_secret = "PRIVATE_POOL_CANARY";
  const writes = [],
    errors = [],
    configQueries = [];
  let hold = false,
    held = null;
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    if (request.method() !== "GET") {
      if (path === "/providers/pool") {
        writes.push({
          path,
          method: request.method(),
          body: request.postDataJSON(),
          csrf: request.headers()["x-csrf-token"],
        });
        if (hold) {
          hold = false;
          await new Promise((resolve) => {
            held = resolve;
          });
        }
        return route
          .fulfill({
            status,
            json:
              status === 200
                ? { version: config.version + 1 }
                : { error: { message: "Denied" } },
          })
          .catch(() => {});
      }
      return route.fulfill({ json: {} });
    }
    if (path === "/config") configQueries.push(new URL(request.url()).search);
    return route.fulfill({
      json:
        path === "/config"
          ? config
          : path === "/session"
            ? { csrf_token: "synthetic-csrf" }
            : path === "/analytics"
              ? fixtures.report
              : path === "/provider-presets"
                ? { data: [] }
                : { data: [], items: [] },
    });
  });
  await page.goto("/ui/#/providers");
  await page.locator(".app-shell").waitFor();
  const card = providerRow(page, "pool");
  async function edit() {
    await chooseRowAction(page, card, "Edit");
    const form = formDialog(page, /^(Add provider|Edit .+)$/);
    await form.waitFor();
    if (
      await form
        .locator("summary")
        .filter({ hasText: /^Credentials pool$/ })
        .count()
    )
      await openFold(form, "Credentials pool");
    return form;
  }
  return {
    config,
    card,
    edit,
    writes,
    errors,
    configQueries,
    hold() {
      hold = true;
    },
    held: () => held,
    release() {
      held?.();
      held = null;
    },
  };
}
for (const width of [1440, 390])
  test(`provider credential pool layout and exact blank preservation at ${width}`, async ({
    page,
  }, info) => {
    const { edit, writes, errors } = await open(page, { width }),
      form = await edit(),
      panel = form.getByRole("region", { name: "Provider credential pool" });
    await expect(panel).toContainText(
      "Weighting disabled: all operations use primary",
    );
    await expect(
      panel.getByLabel("Credential 1 cooldown", { exact: true }),
    ).toHaveValue("1.001s");
    await expect(
      panel.getByLabel("Credential 1 API key", { exact: true }),
    ).toHaveValue("");
    await expect(panel).toContainText("Loaded policy: yaml");
    await panel.evaluate(scrollBelow, 88);
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await page.screenshot({
      path: info.outputPath(`provider-pool-${width}-viewport.png`),
    });
    await panel.getByLabel("Credential 1 weight", { exact: true }).fill("3");
    await panel
      .getByLabel("Primary credential ID", { exact: true })
      .selectOption("second");
    await form
      .getByRole("button", { name: "Save provider", exact: true })
      .click();
    await expect.poll(() => writes.length).toBe(1);
    expect(writes[0].body.credential_secrets).toEqual({});
    expect(writes[0].body.secret).toBe("");
    expect(writes[0].body.provider.primary_credential_id).toBe("second");
    expect(writes[0].body.provider.credentials[0].weight).toBe(3);
    expect(writes[0].body.provider.credentials[0]).not.toHaveProperty(
      "api_key_env",
    );
    expect(writes[0].csrf).toBe("synthetic-csrf");
    expect(errors).toEqual([]);
  });
test("pool editor adds a new secret, rejects duplicate IDs and sends explicit empty signals/default limit", async ({
  page,
}) => {
  const { edit, writes } = await open(page),
    form = await edit(),
    panel = form.getByRole("region", { name: "Provider credential pool" });
  await panel
    .getByRole("button", { name: "Add credential", exact: true })
    .click();
  await panel.getByLabel("Credential 3 ID", { exact: true }).fill("first");
  await panel
    .getByLabel("Credential 3 API key", { exact: true })
    .fill("synthetic-new");
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  expect(writes).toEqual([]);
  await panel.getByLabel("Credential 3 ID", { exact: true }).fill("third");
  await panel.getByLabel("Cooldown HTTP statuses", { exact: true }).fill("");
  await panel
    .getByLabel("Selection body limit (bytes)", { exact: true })
    .fill("0");
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body.credential_secrets).toEqual({ third: "synthetic-new" });
  expect(writes[0].body.provider.credential_cooldown_statuses).toEqual([]);
  expect(writes[0].body.provider.credential_selection_max_body_bytes).toBe(0);
});
test("viewer sees safe pool policy without mutation controls", async ({
  page,
}) => {
  const { card, writes } = await open(page, { viewer: true });
  await card.locator(".provider-item-title .help-tip-button").click();
  await expect(card).toContainText("cooldown 1.001s");
  await expect(card).toContainText("not provider health");
  await expect(
    card.getByRole("button", { name: "Edit", exact: true }),
  ).toHaveCount(0);
  expect(writes).toEqual([]);
});
for (const options of [{ malformed: true }, { oldMetadata: true }])
  test(`unsupported pool metadata prevents destructive provider edit ${JSON.stringify(options)}`, async ({
    page,
  }) => {
    const { edit, writes } = await open(page, options),
      form = await edit();
    await expect(form.getByRole("alert")).toContainText("read-only");
    await expect(
      form.getByRole("button", { name: "Save provider", exact: true }),
    ).toBeDisabled();
    expect(await page.textContent("body")).not.toContain("PRIVATE_POOL_CANARY");
    expect(writes).toEqual([]);
  });
test("denied pool write discards secret drafts", async ({ page }) => {
  const { edit, writes, card } = await open(page, { status: 403 }),
    form = await edit();
  await form
    .getByLabel("Credential 1 API key", { exact: true })
    .fill("synthetic-discard");
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect(formDialog(page, /^(Add provider|Edit .+)$/)).toHaveCount(0);
  expect(writes.length).toBe(1);
  await expect(
    card.getByRole("button", { name: "Edit", exact: true }),
  ).toHaveCount(0);
  await page.reload();
  await page.locator(".app-shell").waitFor();
  const fresh = await edit();
  await expect(
    fresh.getByLabel("Credential 1 API key", { exact: true }),
  ).toHaveValue("");
});
test("canceling an in-flight pool save cannot close a later editor or restore its secrets", async ({
  page,
}) => {
  const state = await open(page),
    form = await state.edit();
  state.hold();
  await form
    .getByLabel("Credential 1 API key", { exact: true })
    .fill("synthetic-discard");
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect.poll(() => !!state.held()).toBe(true);
  await form.getByRole("button", { name: "Cancel", exact: true }).click();
  const fresh = await state.edit();
  state.release();
  await expect(fresh).toBeVisible();
  await expect(
    fresh.getByLabel("Credential 1 API key", { exact: true }),
  ).toHaveValue("");
  expect(state.errors).toEqual([]);
});

test("session loss aborts a held pool mutation without restoring its draft", async ({
  page,
}) => {
  const state = await open(page),
    form = await state.edit();
  state.hold();
  await form
    .getByLabel("Credential 1 API key", { exact: true })
    .fill("synthetic-discard");
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect.poll(() => !!state.held()).toBe(true);
  // Drive the session-loss handler while the native dialog blocks pointer
  // interaction with the sidebar.
  await page
    .locator(".sidebar button.logout")
    .evaluate((button) => button.click());
  await expect(page.locator(".app-shell")).toHaveCount(0);
  state.release();
  await expect(formDialog(page, /^(Add provider|Edit .+)$/)).toHaveCount(0);
  expect(await page.textContent("body")).not.toContain("synthetic-discard");
  expect(state.errors).toEqual([]);
});

test("pool drafts discard keys after auth-option changes and negotiate the current catalog explicitly", async ({
  page,
}) => {
  const state = await open(page),
    form = await state.edit();
  expect(state.configQueries[0]).toBe("?parameter_catalog_version=27");
  await form
    .getByLabel("Credential 1 API key", { exact: true })
    .fill("synthetic-discard");
  await openFold(form, "Connection");
  await form
    .getByLabel("Authentication", { exact: true })
    .selectOption("header");
  await expect(
    form.getByLabel("Credential 1 API key", { exact: true }),
  ).toHaveValue("");
  await form.getByLabel("Header name", { exact: true }).fill("api-key");
  await form
    .getByLabel("Credential 1 API key", { exact: true })
    .fill("synthetic-discard");
  await form.getByLabel("Header name", { exact: true }).fill("x-custom-key");
  await expect(
    form.getByLabel("Credential 1 API key", { exact: true }),
  ).toHaveValue("");
  expect(state.writes).toEqual([]);
  expect(state.errors).toEqual([]);
});

for (const access of [
  { pool_write: false, cooldown_write: false },
  null,
  { pool_write: false, cooldown_write: true },
])
  test(`pool capability unavailable is read-only ${JSON.stringify(access)}`, async ({
    page,
  }, info) => {
    const state = await open(page, {
        access,
        width: access === null ? 390 : 1440,
      }),
      form = await state.edit();
    await expect(
      form.getByLabel("Credential 1 weight", { exact: true }),
    ).toBeDisabled();
    await expect(
      form.getByLabel("Credential 1 API key", { exact: true }),
    ).toBeDisabled();
    await expect(
      form.getByLabel("Credential 1 cooldown", { exact: true }),
    ).toBeDisabled();
    await expect(
      form.getByRole("button", { name: "Save provider", exact: true }),
    ).toBeDisabled();
    expect(state.writes).toEqual([]);
    if (access === null) {
      const panel = form.getByRole("region", {
        name: "Provider credential pool",
      });
      await panel.evaluate(scrollBelow, 88);
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= innerWidth,
        ),
      ).toBe(true);
      await page.screenshot({
        path: info.outputPath("provider-pool-readonly-390-viewport.png"),
      });
    }
  });
test("free pool edits preserve a read-only enterprise cooldown policy", async ({
  page,
}) => {
  const state = await open(page, {
      access: { pool_write: true, cooldown_write: false },
    }),
    form = await state.edit();
  await expect(
    form.getByLabel("Credential 1 cooldown", { exact: true }),
  ).toBeDisabled();
  await expect(
    form.getByLabel("Cooldown HTTP statuses", { exact: true }),
  ).toBeDisabled();
  await expect(
    form.getByRole("button", { name: "Remove credential 1", exact: true }),
  ).toBeDisabled();
  await form.getByLabel("Credential 1 weight", { exact: true }).fill("5");
  await form
    .getByLabel("Credential 1 API key", { exact: true })
    .fill("synthetic-renewed");
  await form
    .getByRole("button", { name: "Save provider", exact: true })
    .click();
  await expect.poll(() => state.writes.length).toBe(1);
  expect(state.writes[0].body.provider.credentials[0]).toMatchObject({
    id: "first",
    weight: 5,
    cooldown: "1.001s",
  });
  expect(state.writes[0].body.provider.credential_cooldown_statuses).toEqual([
    401, 429,
  ]);
  expect(state.writes[0].body.credential_secrets).toEqual({
    first: "synthetic-renewed",
  });
});
