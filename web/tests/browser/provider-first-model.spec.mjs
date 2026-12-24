import { openManage } from "./row-menu.mjs";
import { test, expect } from "./audited.mjs";
import { providerRow, fixtures } from "./fixtures.mjs";

// After a provider connection is saved, its card offers the next step: a
// model on it. The button opens the model catalog on that connection's
// live models, instead of the public catalog the page starts on.

async function open(page, { width, role = "admin" }) {
  await page.setViewportSize({ width, height: 900 });
  const c = structuredClone(fixtures.config);
  c.features.external_model_catalog = true;
  c.features.provider_model_discovery = true;
  c.providers = [
    ...c.providers,
    {
      id: "fresh-connection",
      protocol: "openai",
      base_url: "https://api.example.com/v1",
      source: "console",
      declared: false,
      credential_configured: true,
      model_listing: true,
    },
    // A plan connection holds no credential to list models with, and a
    // protocol the gateway cannot list ends in an error: no step offered.
    {
      id: "claude-plan",
      protocol: "anthropic",
      base_url: "https://api.anthropic.com",
      source: "yaml",
      declared: true,
      auth_type: "client_subscription",
      credential_configured: true,
      model_listing: false,
    },
    {
      id: "cohere-direct",
      protocol: "cohere",
      base_url: "https://api.cohere.com",
      source: "console",
      declared: false,
      credential_configured: true,
      model_listing: false,
    },
  ];
  if (role !== "admin")
    c.permissions = c.permissions.filter((p) => p !== "models:manage");
  const catalogReads = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request(),
      url = new URL(req.url()),
      path = url.pathname.replace("/api/v1/admin", "");
    if (path === "/catalog/models") {
      catalogReads.push(url.search);
      return route.fulfill({ json: fixtures.catalog });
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
              : path === "/teams"
                ? { data: fixtures.teams }
                : { data: [], items: [] },
    });
  });
  await page.goto("/ui/#/providers");
  await page.locator(".app-shell").waitFor();
  return { catalogReads };
}

for (const width of [1440, 390])
  test(`a new connection leads to its first model at ${width}`, async ({
    page,
  }) => {
    const { catalogReads } = await open(page, { width });
    // Inspect both menus: only the connection without an alias offers it.
    for (const id of ["openai", "claude-plan", "cohere-direct"]) {
      const manage = providerRow(page, id).getByRole("button", {
        name: `Manage ${id}`,
        exact: true,
      });
      if (await manage.count()) await manage.click();
      await expect(
        page.getByRole("button", { name: /^Add a model from / }),
      ).toHaveCount(0);
      await page.keyboard.press("Escape");
    }
    await openManage(page, "fresh-connection");
    await expect(
      page.getByRole("button", { name: /^Add a model from / }),
    ).toHaveCount(1);
    await page
      .getByRole("button", { name: "Add a model from fresh-connection" })
      .click();
    await expect(page).toHaveURL(/#\/models/);
    await expect(
      page
        .locator(".external-catalog")
        .getByRole("combobox", { name: "Catalog source", exact: true }),
    ).toHaveValue("connection");
    await expect(page.getByLabel("Provider connection")).toHaveValue(
      "fresh-connection",
    );
    await expect
      .poll(() => catalogReads.at(-1))
      .toBe("?source=connection&provider_id=fresh-connection");
    const source = page
      .locator(".external-catalog")
      .getByRole("combobox", { name: "Catalog source", exact: true });
    await source.selectOption("openrouter");
    await expect(source).toBeVisible();
    await expect(source).toHaveValue("openrouter");
  });

test("a role that cannot add models is not offered the step", async ({
  page,
}) => {
  await open(page, { width: 1440, role: "operator-without-models" });
  await expect(providerRow(page, "fresh-connection")).toBeVisible();
  await openManage(page, "fresh-connection");
  await expect(
    page.getByRole("button", { name: /^Add a model from / }),
  ).toHaveCount(0);
});
