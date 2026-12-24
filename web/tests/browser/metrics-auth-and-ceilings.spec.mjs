import { fillKeyPrincipal } from "./form-dialog.mjs";
import { keySetting, openKeySettings } from "./row-menu.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures, openFold } from "./fixtures.mjs";

// With metrics_auth on, a global administrator can create a key with
// the metrics:read scope for the Prometheus scrape; a team administrator
// never sees the option. A Vertex AI connection edits its static request
// labels as name: value lines.
async function openKeys(page, role, features = {}, { create = true } = {}) {
  await page.setViewportSize({ width: 1440, height: 1000 });
  const config = structuredClone(fixtures.config);
  Object.assign(config.features, features);
  config.admin_role = role;
  let created;
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    if (route.request().method() === "POST" && path === "/keys") {
      created = route.request().postDataJSON();
      return route.fulfill({
        status: 201,
        json: {
          key: { id: "synthetic-created-key" },
          secret: "synthetic-secret-not-real",
        },
      });
    }
    if (route.request().method() !== "GET")
      return route.fulfill({
        status: 405,
        json: { error: { message: "Synthetic fixture blocks mutation" } },
      });
    await route.fulfill({
      json:
        path === "/session"
          ? { csrf_token: "synthetic-csrf" }
          : path === "/config"
            ? config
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
  await page.getByRole("button", { name: "Virtual keys", exact: true }).click();
  if (create)
    await page.getByRole("button", { name: "Create key", exact: true }).click();
  return () => created;
}

test("metrics:read is offered to global administrators with metrics_auth on", async ({
  page,
}) => {
  const created = await openKeys(page, "admin", { metrics_auth: true });
  const form = page.locator(".identity-form");
  await openFold(form, "Access");
  const scope = form.getByRole("checkbox", { name: /^Metrics scrape/ });
  await expect(scope).toBeVisible();
  await scope.check();
  await expect(form.locator(".identity-form-foot")).toContainText(
    "metrics:read",
  );
  await form
    .getByRole("textbox", { name: "Name", exact: true })
    .fill("Prometheus scrape");
  await fillKeyPrincipal(form, "Prometheus");
  await form.getByLabel("Team").selectOption(fixtures.teams[0].id);
  await form.getByRole("button", { name: "Create key", exact: true }).click();
  await expect.poll(() => created()?.scopes).toContain("metrics:read");
});

test("metrics:read is hidden with the flag off and from team administrators", async ({
  page,
}) => {
  await openKeys(page, "admin");
  await openFold(page.locator(".identity-form"), "Access");
  await expect(page.getByLabel(/Metrics scrape/)).toHaveCount(0);
  await page.unroute("**/api/v1/admin/**");
  await openKeys(page, "team_admin", { metrics_auth: true });
  await openFold(page.locator(".identity-form"), "Access");
  await expect(page.getByLabel(/Metrics scrape/)).toHaveCount(0);
});

// A key's request ceilings open from its row menu, show where the
// effective ceiling comes from and save only what is set.
test("request ceilings of a key are read and saved from the key list", async ({
  page,
}) => {
  const key = fixtures.keys[0];
  let saved;
  await openKeys(page, "admin", { request_ceilings: true }, { create: false });
  // Registered after the fixture routes, so it answers first.
  await page.route(
    `**/api/v1/admin/keys/${key.id}/request-ceiling`,
    async (route) => {
      if (route.request().method() === "PUT") {
        saved = route.request().postDataJSON();
        return route.fulfill({
          json: {
            scope: "key",
            id: key.id,
            team: key.team,
            max_output_tokens: 800,
            source: "stored",
            version: 1,
            enabled: true,
            effective: {
              max_output_tokens: 800,
              reasoning_effort: "low",
              levels: ["team:yaml", "key:stored"],
            },
          },
        });
      }
      return route.fulfill({
        json: {
          scope: "key",
          id: key.id,
          team: key.team,
          source: "none",
          version: 0,
          enabled: true,
          effective: { reasoning_effort: "low", levels: ["team:yaml"] },
        },
      });
    },
  );
  await keySetting(await openKeySettings(page, key.alias), "Request ceilings")
    .getByRole("button", { name: "Edit", exact: true })
    .click();
  const panel = page.getByRole("region", {
    name: `Request ceilings of ${key.alias}`,
  });
  await expect(panel.getByRole("status")).toContainText(
    "reasoning up to low (from team)",
  );
  await panel.getByLabel("Max output tokens").fill("800");
  await panel.getByRole("button", { name: "Save ceilings" }).click();
  await expect
    .poll(() => saved)
    .toEqual({ version: 0, max_output_tokens: 800 });
  await expect(panel.getByRole("status")).toContainText("800 output tokens");
});
