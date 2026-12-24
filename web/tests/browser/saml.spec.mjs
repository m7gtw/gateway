import { test, expect } from "./audited.mjs";
import { fixtures, openSettingsGroup } from "./fixtures.mjs";
const userID = "usr_" + "a".repeat(32);
const defaults = {
  label: "Corporate SAML",
  request_ttl: "5m",
  assertion_max_age: "5m",
  clock_skew: "30s",
  max_response_bytes: 262144,
  max_xml_tokens: 20000,
  max_concurrent_callbacks: 4,
};
const policy = () => ({
  ...defaults,
  entity_id: "urn:example:gateway",
  acs_url: "https://gateway.example.test/api/v1/admin/saml/callback",
  idp_entity_id: "https://idp.example.test/realms/company",
  idp_sso_url: "https://idp.example.test/realms/company/protocol/saml",
  idp_signing_certificates_pem: [
    "-----BEGIN CERTIFICATE-----\nSynthetic public material\n-----END CERTIFICATE-----",
  ],
  subject_users: { "persistent-subject": userID },
  session_epoch: "revision-1",
});
async function settings(
  page,
  {
    width = 1440,
    role = "admin",
    enabled = true,
    response = "ok",
    configured = true,
  } = {},
) {
  await page.setViewportSize({ width, height: 1000 });
  const config = structuredClone(fixtures.config);
  config.admin_role = role;
  config.permissions = [
    ...new Set([
      ...config.permissions,
      "users:manage",
      "config:read",
      "features:read",
    ]),
  ];
  config.features.saml_login = false;
  config.features.saml_management = enabled;
  const state = {
    version: 7,
    source: configured ? "yaml" : "default",
    saml: configured ? policy() : null,
    defaults,
    metadata_url: configured
      ? "https://gateway.example.test/api/v1/admin/saml/metadata"
      : null,
    enabled: false,
  };
  const writes = [],
    reads = [],
    errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  await page.route("**/api/v1/admin/**", async (route) => {
    const request = route.request(),
      path = new URL(request.url()).pathname.replace("/api/v1/admin", "");
    reads.push([request.method(), path]);
    if (path === "/saml/settings") {
      if (request.method() === "GET") return route.fulfill({ json: state });
      writes.push({
        method: request.method(),
        body: request.postDataJSON(),
        csrf: request.headers()["x-csrf-token"],
      });
      if (response === "conflict")
        return route.fulfill({
          status: 409,
          json: { error: { message: "synthetic stale version" } },
        });
      if (response === "denied")
        return route.fulfill({
          status: 403,
          json: { error: { message: "synthetic revoked" } },
        });
      if (request.method() === "DELETE") {
        state.source = "yaml";
        state.saml = policy();
      } else {
        state.source = "console";
        state.saml = request.postDataJSON().saml;
      }
      state.version++;
      return route.fulfill({ status: 204 });
    }
    if (path === "/price-book")
      return route.fulfill({
        json: {
          version: config.version,
          source: "yaml",
          prices: config.price_book ?? [],
        },
      });
    const json =
      path === "/session"
        ? { csrf_token: "synthetic-saml-csrf" }
        : path === "/config"
          ? config
          : path === "/users"
            ? {
                data: [
                  {
                    id: userID,
                    name: "Local viewer",
                    role: "viewer",
                    created_at: "2026-11-01T10:00:00Z",
                  },
                ],
              }
            : path === "/analytics"
              ? fixtures.report
              : { data: [], items: [], providers: [] };
    return route.fulfill({ json });
  });
  await page.goto("/ui/#/configuration");
  await openSettingsGroup(page, "Access control");
  await expect(
    page.getByRole("heading", { name: "Settings & sources" }),
  ).toBeVisible();
  if (config.admin_role === "admin" && config.features.saml_management) {
    await page
      .getByRole("button", { name: "Edit SAML settings", exact: true })
      .click();
  }
  return { state, writes, reads, errors, config };
}
for (const width of [1440, 390])
  test(`SAML settings edit a typed policy while login is disabled at ${width}px`, async ({
    page,
  }, info) => {
    const { writes, errors } = await settings(page, { width });
    const panel = page.getByRole("region", { name: "SAML login settings" });
    await expect(panel).toContainText("Disabled · yaml");
    await expect(panel.getByLabel("Maximum concurrent callbacks")).toHaveValue(
      "4",
    );
    await expect(panel.getByLabel("Local user 1")).toHaveValue(userID);
    // Fields use the console theme tokens, not browser-default white.
    for (const label of [
      "SP entity ID",
      "IdP signing certificate 1",
      "Local user 1",
    ])
      expect(
        await panel.getByLabel(label).evaluate((el) => {
          const s = getComputedStyle(el);
          return [s.backgroundColor, s.color];
        }),
      ).toEqual(["rgb(12, 24, 35)", "rgb(244, 248, 251)"]);
    await panel.getByLabel("Login button label").fill("Company SAML");
    await panel.getByLabel("Maximum concurrent callbacks").fill("6");
    // After a save the form stays locked until the reload has put the stored
    // policy back; unlocked in between, what is typed then is discarded.
    await panel.evaluate((node) => {
      window.__samlUnlocks = 0;
      new MutationObserver((records) => {
        for (const record of records)
          if (record.oldValue !== null) window.__samlUnlocks++;
      }).observe(node, {
        subtree: true,
        attributes: true,
        attributeFilter: ["disabled"],
        attributeOldValue: true,
      });
    });
    await panel.getByRole("button", { name: "Save SAML policy" }).click();
    await expect(panel).toContainText("Disabled · console");
    await expect(panel.getByRole("dialog")).toHaveCount(0);
    // Nothing was unlocked on the old form before it closed.
    expect(await page.evaluate(() => window.__samlUnlocks)).toBe(0);
    await panel
      .getByRole("button", { name: "Edit SAML settings", exact: true })
      .click();
    await expect(panel.getByLabel("Login button label")).toBeEnabled();
    expect(writes).toHaveLength(1);
    expect(writes[0]).toMatchObject({
      method: "PUT",
      csrf: "synthetic-saml-csrf",
      body: {
        version: 7,
        saml: {
          label: "Company SAML",
          max_concurrent_callbacks: 6,
          subject_users: { "persistent-subject": userID },
        },
      },
    });
    await expect(panel).toContainText("Version 8");
    await panel.getByRole("button", { name: "Revert SAML to YAML" }).click();
    await expect(panel).toContainText("Disabled · yaml");
    expect(writes[1]).toMatchObject({ method: "DELETE", body: { version: 8 } });
    expect(
      await page.evaluate(
        () =>
          document.documentElement.scrollWidth >
          document.documentElement.clientWidth,
      ),
    ).toBe(false);
    await panel.scrollIntoViewIfNeeded();
    await page.screenshot({ path: info.outputPath("saml-settings.png") });
    expect(errors).toEqual([]);
  });
test("SAML policy conflict preserves the draft and blocks blind overwrite", async ({
  page,
}) => {
  const { writes } = await settings(page, { response: "conflict" });
  const panel = page.getByRole("region", { name: "SAML login settings" });
  await panel.getByLabel("Login button label").fill("Unsaved company label");
  await panel.getByRole("button", { name: "Save SAML policy" }).click();
  await expect(panel.getByRole("alert")).toContainText("draft has been kept");
  await expect(panel.getByLabel("Login button label")).toHaveValue(
    "Unsaved company label",
  );
  await expect(
    panel.getByRole("button", { name: "Save SAML policy" }),
  ).toBeDisabled();
  expect(writes).toHaveLength(1);
});
test("revoked SAML management authority clears the old policy and stops writes", async ({
  page,
}) => {
  const { writes } = await settings(page, { response: "denied" });
  const panel = page.getByRole("region", { name: "SAML login settings" });
  await panel.getByRole("button", { name: "Save SAML policy" }).click();
  await expect(panel.getByRole("alert")).toContainText("permissions changed");
  await expect(panel.getByLabel("IdP signing certificate 1")).toHaveCount(0);
  await expect(
    panel.getByRole("button", { name: "Save SAML policy" }),
  ).toHaveCount(0);
  expect(writes).toHaveLength(1);
});
for (const params of [{ role: "viewer" }, { enabled: false }])
  test(`SAML management hidden without authority ${JSON.stringify(params)}`, async ({
    page,
  }) => {
    const { reads } = await settings(page, params);
    await expect(
      page.getByRole("region", { name: "SAML login settings" }),
    ).toHaveCount(0);
    expect(reads.some(([, path]) => path === "/saml/settings")).toBe(false);
  });
test("unconfigured SAML starts from server defaults and requires explicit existing identity", async ({
  page,
}) => {
  await settings(page, { configured: false });
  const panel = page.getByRole("region", { name: "SAML login settings" });
  await expect(panel).toContainText("Disabled · default");
  await expect(panel.getByLabel("Login button label")).toHaveValue(
    "Corporate SAML",
  );
  await expect(
    panel.getByRole("button", { name: "Save SAML policy" }),
  ).toBeDisabled();
  await panel.getByRole("button", { name: "Add identity binding" }).click();
  await expect(panel.getByLabel("Local user 1").locator("option")).toHaveText([
    "Choose an existing user",
    `Local viewer · ${userID}`,
  ]);
});
test("login discovers SAML only through its canonical same-origin start link", async ({
  page,
}) => {
  await page.route("**/api/v1/admin/**", (route) => {
    const path = new URL(route.request().url()).pathname;
    return path.endsWith("/session")
      ? route.fulfill({ status: 401 })
      : route.fulfill({
          json: {
            providers: [
              {
                id: "saml",
                label: "Company SAML",
                login_url: "/api/v1/admin/saml/start",
              },
              {
                id: "saml",
                label: "Untrusted",
                login_url: "https://evil.example.test/start",
              },
              {
                id: "oidc",
                label: "OIDC SSO",
                login_url: "/api/v1/admin/auth/oidc/start",
              },
            ],
          },
        });
  });
  await page.goto("/ui/");
  await expect(
    page.getByRole("link", { name: "Continue with Company SAML" }),
  ).toHaveAttribute("href", "/api/v1/admin/saml/start");
  await expect(
    page.getByRole("link", { name: "Continue with OIDC SSO" }),
  ).toBeVisible();
  await expect(
    page.getByRole("link", { name: "Continue with Untrusted" }),
  ).toHaveCount(0);
});
for (const width of [1440, 390])
  test(`SAML encryption and Single Logout fields save typed values at ${width}px`, async ({
    page,
  }) => {
    const { writes, errors } = await settings(page, { width });
    const panel = page.getByRole("region", { name: "SAML login settings" });
    await expect(
      panel.getByLabel("Refuse unencrypted assertions"),
    ).not.toBeChecked();
    await expect(panel.getByLabel("IdP Single Logout URL")).toHaveValue("");
    // An untouched policy sends none of the optional fields.
    await panel.getByRole("button", { name: "Save SAML policy" }).click();
    await expect(panel).toContainText("Version 8");
    expect(Object.keys(writes[0].body.saml)).not.toContain("idp_slo_url");
    expect(Object.keys(writes[0].body.saml)).not.toContain(
      "require_encrypted_assertions",
    );
    await panel
      .getByRole("button", { name: "Edit SAML settings", exact: true })
      .click();
    await panel.getByLabel("Refuse unencrypted assertions").check();
    await panel
      .getByLabel("IdP Single Logout URL")
      .fill("https://idp.example.test/realms/company/protocol/saml");
    await panel
      .getByLabel("Gateway logout URL")
      .fill("https://gateway.example.test/api/v1/admin/saml/slo");
    await panel.getByRole("button", { name: "Save SAML policy" }).click();
    await expect(panel).toContainText("Version 9");
    expect(writes[1].body.saml).toMatchObject({
      require_encrypted_assertions: true,
      idp_slo_url: "https://idp.example.test/realms/company/protocol/saml",
      slo_url: "https://gateway.example.test/api/v1/admin/saml/slo",
    });
    // The saved policy reads back with the optional fields.
    await panel
      .getByRole("button", { name: "Edit SAML settings", exact: true })
      .click();
    await expect(
      panel.getByLabel("Refuse unencrypted assertions"),
    ).toBeChecked();
    await expect(panel.getByLabel("Gateway logout URL")).toHaveValue(
      "https://gateway.example.test/api/v1/admin/saml/slo",
    );
    expect(
      await page.evaluate(
        () =>
          document.documentElement.scrollWidth >
          document.documentElement.clientWidth,
      ),
    ).toBe(false);
    expect(errors).toEqual([]);
  });

// A first SAML setup starts from the gateway's own addresses when the
// console is served over HTTPS (tests/samlSettings.test.mjs). This preview
// is plain HTTP, so the fields stay empty and the panel says what to enter.
for (const width of [1440, 390])
  test(`a first SAML setup says which addresses to enter at ${width}px`, async ({
    page,
  }) => {
    await settings(page, { width, configured: false });
    const panel = page.getByRole("region", { name: "SAML login settings" });
    await expect(panel.getByLabel("SP entity ID")).toHaveValue("");
    await expect(panel.getByLabel("ACS URL")).toHaveValue("");
    await expect(panel).toContainText(
      "This console is not served over HTTPS, so the SP entity ID and ACS URL are left for you",
    );
    await expect(panel).toContainText("/api/v1/admin/saml/callback");
  });
