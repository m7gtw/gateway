import { formDialog } from "./form-dialog.mjs";
import { test, expect } from "./audited.mjs";
import { fixtures } from "./fixtures.mjs";

// Invitations by e-mail and SSO-only invitations.
const token = "gw_invite_" + "d".repeat(64);
const team = fixtures.teams[0];

test("an SSO-only invitation offers only the console SSO and issues no token", async ({
  page,
}) => {
  const calls = [];
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    calls.push({ method: req.method(), path, body: req.postDataJSON?.() });
    if (path === "/session")
      return route.fulfill({ status: 401, json: { error: { message: "no" } } });
    if (path === "/auth/providers")
      return route.fulfill({
        json: {
          providers: [
            {
              id: "oidc",
              label: "Corporate login",
              login_url: "/api/v1/admin/auth/oidc/start",
            },
            {
              id: "partner",
              label: "Partner IdP",
              login_url: "/api/v1/admin/auth/oidc/providers/partner/start",
            },
          ],
        },
      });
    if (path === "/invitations/accept")
      return route.fulfill({
        status: 202,
        json: { sso_required: true, expires_in_seconds: 900 },
      });
    return route.fulfill({ json: { data: [] } });
  });
  await page.goto("/ui/#invite=" + token);
  await expect.poll(() => page.evaluate(() => window.location.hash)).toBe("");
  await page.getByRole("button", { name: "Accept invitation" }).click();
  const step = page.getByLabel("Finish with single sign-on");
  await expect(step).toContainText("no token is issued");
  await expect(
    step.getByRole("link", { name: "Continue with Corporate login" }),
  ).toHaveAttribute("href", "/api/v1/admin/auth/oidc/start");
  await expect(step.getByRole("link", { name: /Partner IdP/ })).toHaveCount(0);
  await expect(page.getByLabel("Your access token")).toHaveCount(0);
  expect(calls.find((c) => c.path === "/invitations/accept").body).toEqual({
    token,
  });
  for (const c of calls) expect(c.path).not.toContain(token);
});

async function mockAdmin(page, envelope) {
  const writes = [];
  const config = structuredClone(fixtures.config);
  config.features.user_invitations = true;
  config.features.invitation_email = true;
  config.features.identity_inventory = false;
  await page.route("**/api/v1/admin/**", async (route) => {
    const req = route.request();
    const path = new URL(req.url()).pathname.replace("/api/v1/admin", "");
    if (req.method() !== "GET") {
      const body = req.postDataJSON?.();
      writes.push({ method: req.method(), path, body });
      if (path === "/invitations")
        return route.fulfill({
          status: 201,
          json: {
            invitation: {
              id: "inv_" + "e".repeat(24),
              email: body.email,
              sso_only: true,
            },
            emailed: true,
          },
        });
      if (path === "/invitation-email" && req.method() === "PUT")
        return route.fulfill({
          json: {
            ...envelope,
            version: envelope.version + 1,
            source: "console",
            effective: {
              ...body,
              password_configured: true,
            },
          },
        });
      if (path === "/invitation-email/test")
        return route.fulfill({ json: { delivered: true } });
      return route.fulfill({ status: 204, body: "" });
    }
    let data = { data: [], items: [] };
    if (path === "/session") data = { csrf_token: "c" };
    else if (path === "/config") data = config;
    else if (path === "/teams") data = { data: fixtures.teams };
    else if (path === "/users") data = { data: fixtures.users };
    else if (path === "/invitation-email") data = envelope;
    else if (path === "/analytics") data = fixtures.report;
    else if (path === "/price-book")
      data = { version: 1, source: "yaml", prices: config.price_book };
    else if (path === "/pricing") data = { items: [] };
    return route.fulfill({ json: data });
  });
  await page.goto("/ui/");
  const toggle = page.getByRole("button", {
    name: "Open navigation",
    exact: true,
  });
  await page.locator(".app-shell").waitFor();
  if (await toggle.isVisible()) await toggle.click();
  await page
    .locator(".sidebar nav")
    .getByRole("button", { name: "Console users", exact: true })
    .click();
  return { writes };
}

const stored = {
  version: 3,
  source: "console",
  effective: {
    host: "smtp.example.com",
    port: 587,
    tls: "starttls",
    username: "mailer",
    from: "Gateway <gateway@example.com>",
    console_url: "https://gateway.example.com",
    default_expiry_hours: 72,
    password_configured: true,
  },
  base: null,
  trust: { allow_plaintext_loopback: false, allowed_private_cidrs: [] },
  sso_only: true,
};

test("an e-mailed invitation never shows its link to the administrator", async ({
  page,
}) => {
  const { writes } = await mockAdmin(page, stored);
  await page.locator("summary").filter({ hasText: "Invitations" }).click();
  const panel = page.getByLabel("Invitations", { exact: true });
  await panel.getByRole("button", { name: "New invitation" }).click();
  const form = formDialog(page, "New invitation");
  await form.getByLabel("Name").fill("Mail Example");
  await form.getByLabel("Role").selectOption("team_viewer");
  await form
    .getByRole("combobox", { name: "Team", exact: true })
    .selectOption(team.id);
  await form.getByLabel("E-mail (optional)").fill("mail@example.com");
  await form.getByRole("button", { name: "Send invitation" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0].body).toEqual({
    name: "Mail Example",
    role: "team_viewer",
    team_ids: [team.id],
    expires_in_hours: 72,
    email: "mail@example.com",
  });
  await expect(panel.getByRole("status")).toContainText(
    "Invitation e-mailed to mail@example.com; the invitee signs in through single sign-on",
  );
  await expect(panel.locator(".secret-once")).toHaveCount(0);
});

test("SMTP settings keep the password write-only and send a test", async ({
  page,
}) => {
  const { writes } = await mockAdmin(page, stored);
  await page
    .locator("summary")
    .filter({ hasText: "Invitation e-mail settings" })
    .click();
  const settings = page.getByLabel("Invitation e-mail settings");
  await expect(settings).toContainText("From the console");
  await expect(settings).toContainText("only pre-provisions the user");
  const password = settings.getByLabel("Password", { exact: true });
  await expect(password).toHaveValue("");
  await expect(password).toHaveAttribute(
    "placeholder",
    "Stored; type to replace",
  );
  // Plaintext is not offered without the boot allowance.
  await expect(
    settings.getByLabel("TLS").locator("option[value=plaintext]"),
  ).toHaveCount(0);
  await settings.getByLabel("SMTP host").fill("smtp2.example.com");
  await settings.getByRole("button", { name: "Save settings" }).click();
  await expect.poll(() => writes.length).toBe(1);
  expect(writes[0]).toEqual({
    method: "PUT",
    path: "/invitation-email",
    body: {
      version: 3,
      host: "smtp2.example.com",
      port: 587,
      tls: "starttls",
      username: "mailer",
      from: "Gateway <gateway@example.com>",
      console_url: "https://gateway.example.com",
      default_expiry_hours: 72,
    },
  });
  await expect(settings.getByRole("status")).toContainText("Saved.");
  await password.fill("new-smtp-secret");
  await settings.getByRole("button", { name: "Save settings" }).click();
  await expect.poll(() => writes.length).toBe(2);
  expect(writes[1].body.password).toBe("new-smtp-secret");
  expect(writes[1].body.version).toBe(4);
  // The saved answer clears the typed password from the form.
  await expect(password).toHaveValue("");
  await settings.getByLabel("Send a test message to").fill("ops@example.com");
  await settings.getByRole("button", { name: "Send test" }).click();
  await expect.poll(() => writes.length).toBe(3);
  expect(writes[2]).toEqual({
    method: "POST",
    path: "/invitation-email/test",
    body: { to: "ops@example.com" },
  });
  await expect(settings.getByRole("status")).toContainText(
    "Test message sent to ops@example.com",
  );
});

for (const [width, height] of [
  [1440, 900],
  [390, 844],
]) {
  test(`invitation e-mail settings fit at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height });
    await mockAdmin(page, stored);
    await page
      .locator("summary")
      .filter({ hasText: "Invitation e-mail settings" })
      .click();
    await expect(page.getByLabel("Invitation e-mail settings")).toBeVisible();
    expect(
      await page.evaluate(
        () => document.documentElement.scrollWidth - innerWidth,
      ),
    ).toBeLessThanOrEqual(0);
  });
}
