import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";
import { skillFixture } from "./skill-fixture.mjs";

// The skills page shows the installable feed settings and a client
// snippet with a placeholder key. Synthetic API only.
const settings = {
  enabled: true,
  skill_marketplace: { public_base_url: "https://gateway.example.test" },
  marketplace_url:
    "https://gateway.example.test/v1/skill-marketplace/marketplace.json",
  marketplace_name: "m7gtw",
  source: "yaml",
  restart_required: true,
  key_scope: "skills:install",
  plugin_name_rule: "^[a-z0-9][a-z0-9-]{0,63}$",
  signing_required: true,
};
async function setup(
  page,
  { feature = true, value = settings, role = "user" } = {},
) {
  const config = structuredClone(fixtures.config),
    scoped = role !== "admin",
    skills = skillFixture({ scoped });
  config.admin_role = role;
  config.can_manage = role === "admin";
  config.viewer_team_ids = scoped ? ["team_reader"] : [];
  config.features.skill_registry = true;
  config.features.skill_marketplace = feature;
  config.permissions = [
    ...config.permissions.filter((p) => !p.startsWith("skills:")),
    "skills:read",
  ];
  const requests = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const path = new URL(route.request().url()).pathname.replace(
      "/api/v1/admin",
      "",
    );
    requests.push(path);
    const json =
      path === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : path === "/config"
          ? config
          : path === "/analytics"
            ? fixtures.report
            : path === "/skills"
              ? skills.page
              : path === "/skill-marketplace"
                ? value
                : { data: [], items: [] };
    return route.fulfill({ json });
  });
  await page.goto("/ui/");
  if (page.viewportSize().width < 800)
    await page
      .getByRole("button", { name: "Open navigation", exact: true })
      .click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Skill registry", exact: true })
    .click();
  return requests;
}

for (const width of [1440, 390])
  test(`installable feed settings and client snippet fit at ${width}px`, async ({
    page,
  }) => {
    await page.setViewportSize({ width, height: 1000 });
    await setup(page);
    const panel = page.locator(".skill-marketplace");
    await expect(
      panel.getByText("Install skills in a coding-agent client", {
        exact: true,
      }),
    ).toBeVisible();
    await expect(
      panel.getByText(settings.marketplace_url).first(),
    ).toBeVisible();
    const snippet = page.getByLabel("Client marketplace settings", {
      exact: true,
    });
    const text = await snippet.textContent();
    const parsed = JSON.parse(text);
    expect(parsed.extraKnownMarketplaces["m7gtw"].source).toEqual({
      source: "url",
      url: settings.marketplace_url,
      headers: { Authorization: "Bearer <your gateway key>" },
    });
    await expect(
      panel.getByText("Only revisions with a verified signature are listed.", {
        exact: false,
      }),
    ).toBeVisible();
    await expect(
      panel.getByText("claude plugin install <skill-id>@m7gtw", {
        exact: true,
      }),
    ).toBeVisible();
    expect(
      await page.evaluate(() => document.documentElement.scrollWidth),
    ).toBeLessThanOrEqual(width + 1);
  });

test("feed off shows the operator steps and no snippet", async ({ page }) => {
  await setup(page, {
    value: {
      ...settings,
      enabled: false,
      marketplace_url: "",
      skill_marketplace: { public_base_url: "" },
    },
  });
  await page
    .getByText("Install skills in a coding-agent client", { exact: true })
    .click();
  await expect(
    page.getByText("The installable feed is off.", { exact: false }),
  ).toBeVisible();
  await expect(
    page.getByLabel("Client marketplace settings", { exact: true }),
  ).toHaveCount(0);
});

test("flag off makes no settings request", async ({ page }) => {
  const requests = await setup(page, { feature: false });
  await expect(page.locator(".skill-marketplace")).toHaveCount(0);
  expect(requests).not.toContain("/skill-marketplace");
});
