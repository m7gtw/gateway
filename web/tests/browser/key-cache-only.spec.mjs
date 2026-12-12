import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// The cache-only setting of a key, from its row menu: read with its
// version, saved as a boolean, and offered only where the chat answer cache
// exists.
async function openConsole(page, features) {
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, features);
  config.admin_role = "admin";
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET")
      return route.fulfill({
        status: 409,
        json: { error: { message: "Synthetic conflict" } },
      });
    return route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
            : path === "/catalog/models"
              ? fixtures.catalog
              : path === "/analytics"
                ? fixtures.report
                : path === "/keys"
                  ? { data: fixtures.keys }
                  : path === "/teams"
                    ? { data: fixtures.teams }
                    : { items: [], has_more: false, next_offset: 0 },
    });
  });
  await page.goto("/ui/");
  await page.locator(".app-shell").waitFor();
  const nav = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  if (await nav.isVisible()) await nav.click();
}

for (const width of [1440, 390])
  test(`a key's cache-only setting is read and saved from the key list at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    const key = fixtures.keys[0];
    let saved;
    await openConsole(page, {
      semantic_cache: true,
      cache_only_requests: true,
    });
    // Registered after the fixture routes, so it answers first.
    await page.route(
      `**/api/v1/admin/keys/${key.id}/cache-only`,
      async (route) => {
        const view = {
          id: key.id,
          source: "console",
          cache_only: false,
          version: 0,
          enabled: true,
        };
        if (route.request().method() === "PUT") {
          saved = route.request().postDataJSON();
          return route.fulfill({
            json: { ...view, ...saved, version: 1 },
          });
        }
        return route.fulfill({ json: view });
      },
    );
    await page
      .getByRole("button", { name: "Virtual keys", exact: true })
      .click();
    await page
      .getByRole("button", { name: `Manage ${key.alias}`, exact: true })
      .click();
    await page
      .getByRole("button", { name: `Cache-only of ${key.alias}` })
      .click();
    const panel = page.getByRole("region", {
      name: `Cache-only of ${key.alias}`,
    });
    await expect(panel.getByRole("status")).toContainText(
      "The setting is read",
    );
    const select = panel.getByLabel(/Where this key's answers come from/);
    await expect(select).toHaveValue("off");
    await expect(
      panel.getByRole("button", { name: "Save", exact: true }),
    ).toBeDisabled();
    await select.selectOption("on");
    const box = await panel.boundingBox();
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(width);
    await panel.getByRole("button", { name: "Save", exact: true }).click();
    await expect.poll(() => saved).toEqual({ version: 0, cache_only: true });
    await expect(panel.getByRole("alert")).toContainText("Saved");
    await expect(select).toHaveValue("on");
  });

test("a stored setting says it is inactive while cache_only_requests is off", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  const key = fixtures.keys[0];
  await openConsole(page, { semantic_cache: true });
  await page.route(`**/api/v1/admin/keys/${key.id}/cache-only`, (route) =>
    route.fulfill({
      json: {
        id: key.id,
        source: "yaml",
        cache_only: true,
        version: 0,
        enabled: false,
      },
    }),
  );
  await page.getByRole("button", { name: "Virtual keys", exact: true }).click();
  await page
    .getByRole("button", { name: `Manage ${key.alias}`, exact: true })
    .click();
  await page
    .getByRole("button", { name: `Cache-only of ${key.alias}` })
    .click();
  const panel = page.getByRole("region", {
    name: `Cache-only of ${key.alias}`,
  });
  await expect(panel.getByRole("status")).toContainText(
    "cache_only_requests is off; the stored choice is inactive",
  );
  await expect(panel.getByRole("status")).toContainText(
    "Declared in the gateway YAML",
  );
  // A declared key is changed in the YAML: read-only here.
  await expect(
    panel.getByLabel(/Where this key's answers come from/),
  ).toBeDisabled();
  await expect(
    panel.getByRole("button", { name: "Save", exact: true }),
  ).toHaveCount(0);
});

test("the key action is hidden without the chat answer cache", async ({
  page,
}) => {
  await page.setViewportSize({ width: 1440, height: 1000 });
  const key = fixtures.keys[0];
  await openConsole(page, { semantic_cache: false });
  await page.getByRole("button", { name: "Virtual keys", exact: true }).click();
  await page
    .getByRole("button", { name: `Manage ${key.alias}`, exact: true })
    .click();
  await expect(
    page.getByRole("button", { name: `Cache-only of ${key.alias}` }),
  ).toHaveCount(0);
});
