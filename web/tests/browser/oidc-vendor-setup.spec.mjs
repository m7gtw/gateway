import { test, expect } from "./audited.mjs";
import { fixtures, controlHeight } from "./fixtures.mjs";
import { oidcCatalog } from "../oidcProvidersFixtures.mjs";
const tenant = "12345678-1234-1234-1234-123456789abc";
function vendors() {
  const c = oidcCatalog();
  c.enabled.runtime = true;
  c.items = ["google", "microsoft"].map((id) => {
    const p = structuredClone(c.items[0]);
    p.id = id;
    p.effective.label = p.declared.label =
      id === "google" ? "Google organization" : "Microsoft organization";
    p.trust.issuer_url =
      id === "google"
        ? "https://accounts.google.com"
        : `https://login.microsoftonline.com/${tenant}/v2.0`;
    p.trust.redirect_url = `https://gateway.example/api/v1/admin/auth/oidc/${id}/callback`;
    return p;
  });
  return c;
}
async function open(page, { hold = false } = {}) {
  const config = structuredClone(fixtures.config);
  config.version = 7;
  config.permissions.push("oidc_providers:manage");
  Object.assign(config.features, {
    oidc_providers: true,
    oidc_provider_management: true,
    google_oidc_login: false,
    identity_inventory: false,
  });
  delete config.features.microsoft_oidc_login;
  const requests = [];
  let held = null;
  await page.route("**/api/v1/admin/**", async (route) => {
    const r = route.request(),
      p = new URL(r.url()).pathname.replace("/api/v1/admin", "");
    requests.push({ path: p, method: r.method(), body: r.postDataJSON() });
    if (p === "/oidc-providers") return route.fulfill({ json: vendors() });
    if (p.startsWith("/oidc-providers/") && r.method() === "PUT") {
      if (hold) {
        held = route;
        return;
      }
      return route.fulfill({ status: 204 });
    }
    const json =
      p === "/session"
        ? { csrf_token: "synthetic-csrf" }
        : p === "/config"
          ? config
          : p === "/users"
            ? { data: [] }
            : p === "/teams"
              ? { data: fixtures.teams }
              : p === "/analytics"
                ? fixtures.report
                : { items: [] };
    return route.fulfill({ json });
  });
  await page.goto("/ui/#/users");
  await page
    .locator("summary")
    .filter({ hasText: "Named OIDC providers" })
    .click();
  await expect(
    page.getByRole("heading", { name: "Console users", exact: true }),
  ).toBeVisible();
  return {
    requests,
    held: () => held,
    release: async () => {
      await held.fulfill({ status: 204 }).catch(() => {});
    },
  };
}
for (const width of [1440, 390])
  test(`named vendor setup at ${width} is read only and distinguishes admission from policy management`, async ({
    page,
  }, testInfo) => {
    await page.setViewportSize({ width, height: 1100 });
    const errors = [];
    page.on("pageerror", (e) => errors.push(e.name));
    const f = await open(page);
    const panel = page.getByRole("region", {
      name: "Named OIDC providers",
      exact: true,
    });
    await expect(panel).toContainText(
      "unavailable (google_oidc_login disabled)",
    );
    await panel
      .getByRole("button", { name: "Review OIDC google", exact: true })
      .click();
    const setup = page.getByRole("complementary", {
      name: "Google OIDC setup",
      exact: true,
    });
    await expect(setup).toContainText("Named-provider admission: disabled");
    await expect(setup).toContainText(
      "https://gateway.example/api/v1/admin/auth/oidc/google/callback",
    );
    await expect(setup).toContainText("openid");
    await expect(setup).toContainText("legacy OIDC profile is unchanged");
    await expect(setup.locator("input,textarea,select")).toHaveCount(0);
    await expect(
      page.getByRole("button", {
        name: "Save OIDC access policy",
        exact: true,
      }),
    ).toBeEnabled();
    await expect(setup.getByRole("link")).toHaveAttribute(
      "href",
      "https://developers.google.com/identity/openid-connect/openid-connect",
    );
    await page
      .getByRole("button", { name: "Close OIDC review", exact: true })
      .click();
    await panel
      .getByRole("button", { name: "Review OIDC microsoft", exact: true })
      .click();
    const ms = page.getByRole("complementary", {
      name: "Microsoft OIDC setup",
      exact: true,
    });
    await expect(ms).toContainText("Named-provider admission: enabled");
    await expect(ms).toContainText(tenant);
    await expect(ms).toContainText("Graph permissions are not required");
    await expect(ms).toContainText("Configuration does not prove consent");
    const style = await page
      .getByRole("textbox", { name: "Provider label", exact: true })
      .evaluate((n) => {
        const b = n.getBoundingClientRect(),
          s = getComputedStyle(n);
        return {
          height: b.height,
          box: s.boxSizing,
          background: s.backgroundColor,
        };
      });
    expect(style.height).toBeGreaterThanOrEqual(await controlHeight(page));
    expect(style.box).toBe("border-box");
    expect(style.background).not.toBe("rgb(255, 255, 255)");
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    ).toBe(true);
    await ms.scrollIntoViewIfNeeded();
    await page.screenshot({
      path: testInfo.outputPath(`vendor-setup-${width}.png`),
    });
    expect(f.requests.filter((r) => r.method !== "GET")).toHaveLength(0);
    expect(errors).toEqual([]);
  });
test("closing a vendor policy review fences a late saved response while vendor admission is off", async ({
  page,
}) => {
  const f = await open(page, { hold: true });
  await page
    .getByRole("button", { name: "Review OIDC google", exact: true })
    .click();
  await page
    .getByRole("textbox", { name: "Provider label", exact: true })
    .fill("Private unsaved draft");
  await page
    .getByRole("button", { name: "Save OIDC access policy", exact: true })
    .click();
  await expect.poll(() => !!f.held()).toBe(true);
  await page
    .getByRole("button", { name: "Close OIDC review", exact: true })
    .click();
  await f.release();
  await expect(
    page.getByRole("form", { name: "Named OIDC access policy", exact: true }),
  ).toHaveCount(0);
  await page
    .getByRole("button", { name: "Review OIDC microsoft", exact: true })
    .click();
  await expect(
    page.getByRole("textbox", { name: "Provider label", exact: true }),
  ).toHaveValue("Microsoft organization");
  const sent = f.requests.find((r) => r.method === "PUT");
  expect(Object.keys(sent.body.provider).sort()).toEqual([
    "disabled",
    "group_policy",
    "label",
    "session_epoch",
    "subject_users",
  ]);
  expect(sent.body.version).toBe(7);
  expect(sent.body.provider.label).toBe("Private unsaved draft");
});
