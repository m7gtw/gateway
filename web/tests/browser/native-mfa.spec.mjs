import { test, expect } from "./audited.mjs";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { fixtures, openSettingsGroup } from "./fixtures.mjs";
import {
  enrollmentTicket,
  localMFACatalog,
  mfaStatus,
  pendingView,
  recoveryCodes,
  syntheticSecret,
  totpBegin,
  userMFAStatus,
} from "../nativeMFAFixtures.mjs";
import { scrollBelow } from "./page-scroll.mjs";

// Native console MFA against a synthetic, stateful server. The
// Go handlers own the real checks; these tests cover the console contract:
// headers, stages, one-time display and that nothing sensitive is stored.

const shotsDir = process.env.NATIVE_MFA_SHOTS || "";
async function shot(page, info, name) {
  const path = shotsDir
    ? join(shotsDir, `${name}.png`)
    : info.outputPath(`${name}.png`);
  if (shotsDir) mkdirSync(shotsDir, { recursive: true });
  await page.screenshot({ path, fullPage: true });
}

const goodCode = "123456",
  wrongCode = "000000",
  lockCode = "999999";
const ticketValue = "mfae_" + "Z".repeat(43);

function rpOptions(excludeIDs = []) {
  return {
    publicKey: {
      challenge: "c2ludGhldGljLXJlZ2lzdHJhdGlvbi1jaGFsbGVuZ2U",
      rp: { name: "m7gtw", id: "localhost" },
      user: {
        id: "c3ludGhldGljLXVzZXItaGFuZGxl",
        name: "alice",
        displayName: "Alice",
      },
      pubKeyCredParams: [
        { type: "public-key", alg: -7 },
        { type: "public-key", alg: -257 },
      ],
      excludeCredentials: excludeIDs.map((id) => ({ type: "public-key", id })),
      authenticatorSelection: {
        residentKey: "preferred",
        userVerification: "preferred",
      },
      timeout: 60000,
      attestation: "none",
    },
  };
}

async function mfaServer(page, options = {}) {
  const config = structuredClone(fixtures.config);
  config.features.local_mfa = true;
  config.features.federated_mfa = false;
  config.features.saml_management = false;
  if (options.viewer) {
    config.admin_role = "viewer";
    config.can_manage = false;
    config.permissions = config.permissions.filter(
      (p) => !p.endsWith(":manage"),
    );
  } else config.permissions.push("native_mfa:manage");
  const state = {
    session: options.session ? { csrf: "synthetic-session-csrf" } : null,
    pending: options.pending ?? null,
    loginStage: options.loginStage ?? "verify",
    status: mfaStatus(options.status),
    user: userMFAStatus(),
    policy: localMFACatalog(),
    credit: false,
    passkeys: [],
    retryAfter: options.retryAfter ?? 30,
  };
  const calls = [];
  const errors = [];
  page.on("pageerror", (e) => errors.push(e.message));
  const problem = (route, status, code, message, headers = {}) =>
    route.fulfill({
      status,
      headers,
      json: { error: { code, message } },
    });
  const signIn = () => {
    state.pending = null;
    state.session = { csrf: "synthetic-mfa-session-csrf" };
    return state.session.csrf;
  };
  await page.route("**/api/v1/admin/**", async (route) => {
    const r = route.request(),
      url = new URL(r.url()),
      path = url.pathname.replace("/api/v1/admin", ""),
      method = r.method(),
      headers = r.headers();
    let body = null;
    try {
      body = r.postDataJSON();
    } catch {
      body = null;
    }
    calls.push({
      path,
      method,
      body,
      challenge: headers["x-mfa-challenge"],
      csrf: headers["x-csrf-token"],
    });
    const challenge = headers["x-mfa-challenge"];
    const login = !!challenge;
    if (login && challenge !== state.pending?.challenge_csrf_token)
      return problem(
        route,
        401,
        "mfa_flow_invalid",
        "The MFA sign-in expired or is invalid; sign in again",
      );
    if (path === "/auth/providers")
      return route.fulfill({ json: { providers: [], token_login: true } });
    if (path === "/session" && method === "GET") {
      if (state.pending)
        return route.fulfill({ status: 202, json: state.pending });
      if (state.session)
        return route.fulfill({
          json: { authenticated: true, csrf_token: state.session.csrf },
        });
      return problem(route, 401, "unauthorized", "Sign in required");
    }
    if (path === "/login" && method === "POST") {
      if (options.loginRefused)
        return problem(
          route,
          403,
          "native_mfa_unavailable",
          "This identity requires console MFA, but no usable method is enabled; ask an administrator",
        );
      state.pending = pendingView(state.loginStage, {
        challenge_csrf_token: "synthetic-challenge-" + calls.length,
        ...(state.loginStage === "verify" && state.passkeys.length
          ? { methods: ["webauthn", "totp", "recovery"] }
          : {}),
      });
      return route.fulfill({ status: 202, json: state.pending });
    }
    if (path === "/logout" && method === "POST") {
      state.session = null;
      return route.fulfill({ status: 204 });
    }
    if (path === "/mfa/cancel") {
      state.pending = null;
      return route.fulfill({ status: 204 });
    }
    if (path === "/mfa/verify") {
      const code = body?.code;
      if (code === lockCode)
        return problem(
          route,
          429,
          "mfa_locked",
          "Too many MFA attempts; retry later",
          { "Retry-After": String(state.retryAfter) },
        );
      if (code !== goodCode && !recoveryCodes().includes(code))
        return problem(
          route,
          401,
          "invalid_mfa_proof",
          "The MFA code or credential was not accepted",
        );
      if (login)
        return route.fulfill({
          json: {
            authenticated: true,
            csrf_token: signIn(),
            mfa_method: body.method,
          },
        });
      state.credit = true;
      return route.fulfill({
        json: {
          verified: true,
          purpose: "manage",
          credit_expires_at: "2099-01-01T00:05:00Z",
        },
      });
    }
    if (path === "/mfa/enrollment-ticket") {
      if (body?.ticket !== ticketValue)
        return problem(
          route,
          401,
          "invalid_enrollment_ticket",
          "Invalid enrollment ticket",
        );
      state.pending = pendingView("enroll", {
        challenge_csrf_token: state.pending.challenge_csrf_token,
      });
      return route.fulfill({ json: state.pending });
    }
    if (path === "/mfa/totp/begin") {
      if (!login && state.status.enrolled && !state.credit)
        return problem(
          route,
          403,
          "fresh_proof_required",
          "Verify a current factor, then confirm this change",
        );
      state.credit = false;
      return route.fulfill({ json: totpBegin() });
    }
    if (path === "/mfa/totp/confirm") {
      if (body?.code !== goodCode)
        return problem(
          route,
          401,
          "invalid_mfa_proof",
          "The MFA code or credential was not accepted",
        );
      const extra = { activated: true, recovery_codes: recoveryCodes() };
      return route.fulfill({
        json: login
          ? {
              authenticated: true,
              csrf_token: signIn(),
              mfa_method: "totp",
              ...extra,
            }
          : extra,
      });
    }
    if (path === "/mfa/webauthn/register/options")
      return route.fulfill({ json: rpOptions(state.passkeys) });
    if (path === "/mfa/webauthn/register/finish") {
      state.passkeys.push(body.credential.rawId);
      const extra = { activated: true, recovery_codes: recoveryCodes() };
      return route.fulfill({
        json: login
          ? {
              authenticated: true,
              csrf_token: signIn(),
              mfa_method: "webauthn",
              ...extra,
            }
          : extra,
      });
    }
    if (path === "/mfa/webauthn/authenticate/options")
      return route.fulfill({
        json: {
          publicKey: {
            challenge: "c3ludGhldGljLWFzc2VydGlvbi1jaGFsbGVuZ2U",
            rpId: "localhost",
            allowCredentials: state.passkeys.map((id) => ({
              type: "public-key",
              id,
            })),
            userVerification: options.requireUV ? "required" : "preferred",
            timeout: 60000,
          },
        },
      });
    if (path === "/mfa/webauthn/authenticate/finish")
      return route.fulfill({
        json: login
          ? {
              authenticated: true,
              csrf_token: signIn(),
              mfa_method: "webauthn",
            }
          : {
              verified: true,
              purpose: "manage",
              credit_expires_at: "2099-01-01T00:05:00Z",
            },
      });
    if (path === "/mfa" && method === "GET")
      return route.fulfill({ json: state.status });
    if (path === "/mfa/challenge")
      return route.fulfill({
        json: {
          purpose: "manage",
          methods: ["totp", "recovery"],
          expires_at: "2099-01-01T00:05:00Z",
        },
      });
    if (
      (path === "/mfa/totp" || path.startsWith("/mfa/passkeys/")) &&
      method === "DELETE"
    ) {
      if (!state.credit)
        return problem(
          route,
          403,
          "fresh_proof_required",
          "Verify a current factor, then confirm this change",
        );
      state.credit = false;
      if (path === "/mfa/totp") {
        state.status = { ...state.status, totp: null };
        return route.fulfill({ json: { removed: true, signed_out: false } });
      }
      state.session = null;
      return route.fulfill({ json: { removed: true, signed_out: true } });
    }
    if (path === "/mfa/recovery-codes") {
      if (!state.credit)
        return problem(route, 403, "fresh_proof_required", "Verify first");
      state.credit = false;
      return route.fulfill({ json: { recovery_codes: recoveryCodes() } });
    }
    if (/^\/users\/[^/]+\/mfa$/.test(path))
      return route.fulfill({ json: state.user });
    if (/^\/users\/[^/]+\/mfa\/reset$/.test(path)) {
      if (body?.version !== state.user.version)
        return problem(
          route,
          409,
          "version_conflict",
          "The user changed; reload before resetting MFA",
        );
      state.user = {
        ...state.user,
        version: state.user.version + 1,
        enrolled: false,
        totp: false,
        passkeys: 0,
        recovery_remaining: 0,
        reset_pending: true,
        ticket_expires_at: "2099-01-01T01:00:00Z",
      };
      return route.fulfill({
        json: {
          user_id: state.user.user_id,
          enrollment_ticket: enrollmentTicket,
          ticket_expires_at: "2099-01-01T01:00:00Z",
        },
      });
    }
    if (path === "/security/local-mfa") {
      if (method === "GET") return route.fulfill({ json: state.policy });
      if (options.policyConflict)
        return problem(
          route,
          409,
          "version_conflict",
          "Configuration changed; reload and review",
        );
      if (method === "PUT") {
        state.policy.override = body.local_mfa;
        state.policy.effective = structuredClone(body.local_mfa);
        state.policy.source = "console";
        state.policy.stored_base_fingerprint = state.policy.base_fingerprint;
      } else {
        state.policy.override = null;
        state.policy.effective = structuredClone(state.policy.declared);
        state.policy.source = "yaml";
        state.policy.stored_base_fingerprint = "";
      }
      state.policy.version++;
      return route.fulfill({ status: 204 });
    }
    if (path === "/price-book")
      return route.fulfill({
        json: { version: config.version, source: "yaml", prices: [] },
      });
    if (!state.session)
      return problem(route, 401, "unauthorized", "Sign in required");
    const json =
      path === "/config"
        ? config
        : path === "/analytics"
          ? fixtures.report
          : path === "/users"
            ? { data: fixtures.users }
            : path === "/teams"
              ? { data: fixtures.teams }
              : { data: [], items: [], providers: [] };
    return route.fulfill({ json });
  });
  return { state, calls, errors };
}

// WebAuthn needs a domain RP ID; the preview listens on 127.0.0.1.
const local = (path) =>
  (process.env.PLAYWRIGHT_TEST_BASE_URL || "").replace(
    "127.0.0.1",
    "localhost",
  ) + path;

async function enterToken(page) {
  await page.getByLabel("Console access token").fill("synthetic-console-token");
  await page.getByRole("button", { name: "Open console" }).click();
}

const forbidden = [
  syntheticSecret,
  goodCode,
  ticketValue,
  enrollmentTicket,
  ...recoveryCodes(),
  "synthetic-challenge",
];
async function expectNothingStored(page) {
  const stored = await page.evaluate(() =>
    JSON.stringify({
      local: Object.entries(localStorage),
      session: Object.entries(sessionStorage),
      url: location.href,
    }),
  );
  for (const value of forbidden) expect(stored).not.toContain(value);
}

const card = (page) =>
  page.getByRole("region", { name: "Multi-factor sign-in" });

test.describe("native MFA", () => {
  for (const width of [1440, 390])
    test(`login verify with an authenticator code at ${width}`, async ({
      page,
    }, info) => {
      await page.setViewportSize({ width, height: 900 });
      const f = await mfaServer(page);
      await page.goto("/ui/");
      await enterToken(page);
      await expect(
        page.getByRole("heading", { name: "Verify it’s you" }),
      ).toBeVisible();
      await expect(
        page.getByRole("heading", { name: "Verify it’s you" }),
      ).toBeFocused();
      // The pending view grants nothing: no console chrome, no config read.
      await expect(page.locator("aside.sidebar")).toHaveCount(0);
      expect(f.calls.some((c) => c.path === "/config")).toBe(false);
      await expect(
        page.getByRole("button", { name: "Authenticator app", exact: true }),
      ).toHaveAttribute("aria-pressed", "true");
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= innerWidth,
        ),
      ).toBe(true);
      await shot(page, info, `login-verify-${width}`);
      await page.getByLabel("Authentication code").fill("123 456");
      await page.getByRole("button", { name: "Verify", exact: true }).click();
      await expect(page.locator("header.topbar")).toBeVisible();
      const verify = f.calls.find((c) => c.path === "/mfa/verify");
      expect(verify.body).toEqual({ method: "totp", code: goodCode });
      expect(verify.challenge).toMatch(/^synthetic-challenge-/);
      expect(verify.csrf).toBeUndefined();
      // The console then uses the session CSRF, never the challenge token.
      // The top bar can render before the /config read is recorded on a slow
      // runner, so wait for the call before inspecting it.
      await expect
        .poll(() => f.calls.some((c) => c.path === "/config"))
        .toBe(true);
      const config = f.calls.find((c) => c.path === "/config");
      expect(config.challenge).toBeUndefined();
      await expectNothingStored(page);
      expect(f.errors).toEqual([]);
    });

  test("wrong codes and lockouts are announced without leaving the step", async ({
    page,
  }) => {
    const f = await mfaServer(page, { retryAfter: 2 });
    await page.goto("/ui/");
    await enterToken(page);
    const code = page.getByLabel("Authentication code");
    const verify = page.getByRole("button", { name: "Verify", exact: true });
    await code.fill(wrongCode);
    await verify.click();
    await expect(page.getByRole("alert")).toContainText(
      "That code or credential was not accepted",
    );
    await expect(code).toHaveValue("");
    await code.fill(lockCode);
    await verify.click();
    await expect(page.getByRole("alert")).toContainText(
      "Too many attempts. Try again in 2 seconds.",
    );
    await expect(page.getByRole("status")).toContainText(
      "Verification is locked",
    );
    await code.fill(goodCode);
    await expect(verify).toBeDisabled();
    await expect(verify).toBeEnabled({ timeout: 5000 });
    await verify.click();
    await expect(page.locator("header.topbar")).toBeVisible();
    expect(f.calls.filter((c) => c.path === "/mfa/verify")).toHaveLength(3);
    await expectNothingStored(page);
  });

  for (const width of [1440, 390])
    test(`enroll at login shows the QR and recovery codes once at ${width}`, async ({
      page,
    }, info) => {
      await page.setViewportSize({ width, height: 900 });
      const f = await mfaServer(page, { loginStage: "enroll" });
      await page.goto("/ui/");
      await enterToken(page);
      await expect(
        page.getByRole("heading", {
          name: "Set up multi-factor authentication",
        }),
      ).toBeVisible();
      await page
        .getByRole("button", { name: /Use an authenticator app/ })
        .click();
      await expect(page.getByAltText(/QR code to add m7gtw/)).toBeVisible();
      await expect(page.getByLabel("Setup key")).toHaveText(
        "JBSW Y3DP EHPK 3PXP JBSW Y3DP EHPK 3PXP",
      );
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= innerWidth,
        ),
      ).toBe(true);
      await shot(page, info, `login-enroll-totp-${width}`);
      await page.getByLabel("Code from the app").fill(goodCode);
      await page
        .getByRole("button", { name: "Confirm authenticator app" })
        .click();
      const codes = page.getByRole("region", { name: "Recovery codes" });
      await expect(codes).toContainText(recoveryCodes()[0]);
      await expect(page.getByLabel("Setup key")).toHaveCount(0);
      const proceed = page.getByRole("button", { name: "Continue to console" });
      await expect(proceed).toBeDisabled();
      const download = page.waitForEvent("download");
      await page.getByRole("button", { name: "Download .txt" }).click();
      expect((await download).suggestedFilename()).toBe(
        "console-recovery-codes.txt",
      );
      await shot(page, info, `login-recovery-codes-${width}`);
      await page.getByLabel("I saved these recovery codes").check();
      await proceed.click();
      await expect(page.locator("header.topbar")).toBeVisible();
      await expect(page.getByText(recoveryCodes()[0])).toHaveCount(0);
      const confirm = f.calls.find((c) => c.path === "/mfa/totp/confirm");
      expect(confirm.body).toEqual({
        factor_id: "mfaf_synthetic_totp",
        code: goodCode,
      });
      expect(confirm.challenge).toMatch(/^synthetic-challenge-/);
      await expectNothingStored(page);
      expect(f.errors).toEqual([]);
    });

  test("a reload resumes the ticket stage and a valid ticket opens enrollment", async ({
    page,
  }) => {
    const f = await mfaServer(page, {
      pending: pendingView("ticket", { principal_kind: "user" }),
    });
    await page.goto("/ui/#login=mfa");
    await expect(
      page.getByRole("heading", { name: "Enter your enrollment ticket" }),
    ).toBeVisible();
    expect(await page.evaluate(() => location.hash)).toBe("");
    await page.getByLabel("Enrollment ticket").fill("mfae_" + "W".repeat(43));
    await page.getByRole("button", { name: "Continue", exact: true }).click();
    await expect(page.getByRole("alert")).toContainText(
      "invalid, expired or already used",
    );
    await expect(page.getByLabel("Enrollment ticket")).toHaveValue("");
    await page.getByLabel("Enrollment ticket").fill(ticketValue);
    await page.getByRole("button", { name: "Continue", exact: true }).click();
    await expect(page.getByRole("group", { name: "MFA method" })).toBeVisible();
    await expectNothingStored(page);
    // Cancelling returns to sign-in when no earlier session exists.
    await page.getByRole("button", { name: "Cancel sign-in" }).click();
    await expect(page.getByLabel("Console access token")).toBeVisible();
    expect(f.calls.some((c) => c.path === "/mfa/cancel")).toBe(true);
  });

  test("an SSO refusal and a refused token login show a clear notice", async ({
    page,
  }) => {
    await mfaServer(page, { loginRefused: true });
    await page.goto("/ui/#login=mfa_unavailable");
    await expect(page.getByRole("alert")).toContainText(
      "requires console MFA and no usable method is enabled",
    );
    expect(await page.evaluate(() => location.hash)).toBe("");
    await enterToken(page);
    await expect(page.locator("form .form-error")).toContainText(
      "no usable method is enabled",
    );
  });

  test("passkey enrollment and sign-in use a virtual authenticator; a cancelled prompt is not retried", async ({
    page,
  }) => {
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("WebAuthn.enable");
    const { authenticatorId } = await cdp.send(
      "WebAuthn.addVirtualAuthenticator",
      {
        options: {
          protocol: "ctap2",
          transport: "internal",
          hasResidentKey: true,
          hasUserVerification: true,
          isUserVerified: true,
        },
      },
    );
    const f = await mfaServer(page, { loginStage: "enroll", requireUV: true });
    await page.goto(local("/ui/"));
    await enterToken(page);
    await page.getByRole("button", { name: /Create a passkey/ }).click();
    await page.getByLabel("Passkey name (optional)").fill("Test key");
    await page.getByRole("button", { name: "Create passkey" }).click();
    await expect(
      page.getByRole("region", { name: "Recovery codes" }),
    ).toBeVisible();
    const finish = f.calls.find(
      (c) => c.path === "/mfa/webauthn/register/finish",
    );
    expect(finish.body.name).toBe("Test key");
    const cred = finish.body.credential;
    expect(cred.type).toBe("public-key");
    expect(cred.id).toBe(cred.rawId);
    for (const v of [
      cred.rawId,
      cred.response.clientDataJSON,
      cred.response.attestationObject,
    ])
      expect(v).toMatch(/^[A-Za-z0-9_-]+$/);
    const client = JSON.parse(
      Buffer.from(cred.response.clientDataJSON, "base64url").toString(),
    );
    expect(client.type).toBe("webauthn.create");
    expect(client.challenge).toBe(rpOptions().publicKey.challenge);
    await page.getByLabel("I saved these recovery codes").check();
    await page.getByRole("button", { name: "Continue to console" }).click();
    await page.getByRole("button", { name: "Sign out" }).click();
    // A new sign-in verifies with the registered passkey.
    f.state.loginStage = "verify";
    await enterToken(page);
    await expect(
      page.getByRole("button", { name: "Passkey", exact: true }),
    ).toHaveAttribute("aria-pressed", "true");
    await page.getByRole("button", { name: "Use passkey" }).click();
    await expect(page.locator("header.topbar")).toBeVisible();
    const assertion = f.calls.find(
      (c) => c.path === "/mfa/webauthn/authenticate/finish",
    ).body.credential;
    expect(assertion.rawId).toBe(cred.rawId);
    expect(
      JSON.parse(
        Buffer.from(assertion.response.clientDataJSON, "base64url").toString(),
      ).type,
    ).toBe("webauthn.get");
    expect(assertion.response.signature).toMatch(/^[A-Za-z0-9_-]+$/);
    // A failed user verification behaves like a dismissed prompt.
    await page.getByRole("button", { name: "Sign out" }).click();
    await cdp.send("WebAuthn.setUserVerified", {
      authenticatorId,
      isUserVerified: false,
    });
    await enterToken(page);
    const before = f.calls.filter(
      (c) => c.path === "/mfa/webauthn/authenticate/options",
    ).length;
    await page.getByRole("button", { name: "Use passkey" }).click();
    await expect(page.getByRole("alert")).toContainText(
      "cancelled or timed out",
    );
    await page.waitForTimeout(500);
    expect(
      f.calls.filter((c) => c.path === "/mfa/webauthn/authenticate/options"),
    ).toHaveLength(before + 1);
    expect(
      f.calls.filter((c) => c.path === "/mfa/webauthn/authenticate/finish"),
    ).toHaveLength(1);
    await expect(card(page)).toBeVisible();
    await expectNothingStored(page);
  });

  for (const width of [1440, 390])
    test(`account security removes a factor only after a fresh proof and confirmation at ${width}`, async ({
      page,
    }, info) => {
      await page.setViewportSize({ width, height: 900 });
      const f = await mfaServer(page, { session: true });
      await page.goto("/ui/#/account_security");
      await expect(
        page.getByRole("heading", { name: "Account security" }),
      ).toBeVisible();
      await expect(
        page.getByRole("region", { name: "Security factors" }),
      ).toContainText("Work laptop");
      await shot(page, info, `account-security-${width}`);
      await page
        .getByRole("button", { name: /^Manage authenticator app$/i })
        .click();
      await page
        .getByRole("button", { name: "Remove authenticator app" })
        .click();
      const flow = page.getByRole("region", {
        name: "Security change in progress",
      });
      await expect(
        flow.getByRole("heading", { name: "Verify it’s you" }),
      ).toBeVisible();
      await flow.getByLabel("Authentication code").fill(goodCode);
      await flow.getByRole("button", { name: "Verify", exact: true }).click();
      await expect(flow).toContainText("Identity verified");
      // The proof alone changed nothing.
      expect(f.calls.some((c) => c.method === "DELETE")).toBe(false);
      const proof = f.calls.find((c) => c.path === "/mfa/verify");
      expect(proof.challenge).toBeUndefined();
      expect(proof.csrf).toBe("synthetic-session-csrf");
      expect(f.calls.find((c) => c.path === "/mfa/challenge").body).toEqual({
        purpose: "manage",
      });
      await shot(page, info, `account-security-confirm-${width}`);
      await flow
        .getByRole("button", { name: "Remove authenticator app" })
        .click();
      await expect(
        page
          .getByRole("status")
          .filter({ hasText: "Authenticator app removed." }),
      ).toBeVisible();
      const removal = f.calls.find(
        (c) => c.path === "/mfa/totp" && c.method === "DELETE",
      );
      expect(removal.csrf).toBe("synthetic-session-csrf");
      // A removal that ends the session returns to sign-in.
      await page
        .getByRole("button", { name: "Manage Work laptop", exact: true })
        .click();
      await page
        .getByRole("button", { name: "Remove passkey Work laptop" })
        .click();
      await flow.getByLabel("Authentication code").fill(goodCode);
      await flow.getByRole("button", { name: "Verify", exact: true }).click();
      await flow.getByRole("button", { name: "Remove passkey" }).click();
      await expect(page.getByLabel("Console access token")).toBeVisible();
      await expect(page.getByRole("alert")).toContainText("this session ended");
      await expectNothingStored(page);
      expect(f.errors).toEqual([]);
    });

  test("account security regenerates recovery codes and shows them once", async ({
    page,
  }) => {
    const f = await mfaServer(page, { session: true });
    await page.goto("/ui/#/account_security");
    await page
      .locator("summary")
      .filter({ hasText: /^Recovery codes$/ })
      .click();
    await page
      .getByRole("button", { name: "Generate new recovery codes" })
      .click();
    const flow = page.getByRole("region", {
      name: "Security change in progress",
    });
    await flow
      .getByRole("button", { name: "Recovery code", exact: true })
      .click();
    await flow.getByLabel("Recovery code").fill(recoveryCodes()[3]);
    await flow.getByRole("button", { name: "Verify", exact: true }).click();
    expect(f.calls.some((c) => c.path === "/mfa/recovery-codes")).toBe(false);
    await flow
      .getByRole("button", { name: "Generate new recovery codes" })
      .click();
    await expect(
      flow.getByRole("region", { name: "Recovery codes" }),
    ).toContainText(recoveryCodes()[9]);
    await flow.getByLabel("I saved these recovery codes").check();
    await flow.getByRole("button", { name: "Done" }).click();
    await expect(page.getByText(recoveryCodes()[9])).toHaveCount(0);
    await expectNothingStored(page);
  });

  test("an administrator resets a user's MFA and sees the ticket once", async ({
    page,
  }, info) => {
    const f = await mfaServer(page, { session: true });
    await page.goto("/ui/#/users");
    await page
      .getByRole("button", { name: "Manage Research reader", exact: true })
      .click();
    await page.getByRole("button", { name: "MFA for Research reader" }).click();
    const panel = page.getByRole("region", { name: "MFA for Research reader" });
    await expect(panel).toContainText("Recovery codes left");
    page.once("dialog", (d) => d.accept());
    await panel.getByRole("button", { name: "Reset MFA" }).click();
    await expect(panel).toContainText(enrollmentTicket);
    await expect(panel).toContainText("Hand it to Research reader privately");
    await expect(panel).toContainText("Pending enrollment");
    const reset = f.calls.find((c) => c.path.endsWith("/mfa/reset"));
    expect(reset.body).toEqual({ version: 1 });
    expect(reset.csrf).toBe("synthetic-session-csrf");
    await shot(page, info, "admin-reset-ticket-1440");
    await panel
      .getByRole("button", { name: "Dismiss enrollment ticket" })
      .click();
    await expect(page.getByText(enrollmentTicket)).toHaveCount(0);
    await expectNothingStored(page);
  });

  for (const width of [1440, 390])
    test(`console MFA policy editor saves the complete policy at ${width}`, async ({
      page,
    }, info) => {
      await page.setViewportSize({ width, height: 1100 });
      const f = await mfaServer(page, { session: true });
      await page.goto("/ui/#/configuration");
      await openSettingsGroup(page, "Access control");
      const p = page.getByRole("region", { name: "Console MFA", exact: true });
      await expect(p).toContainText("set in YAML, restart required");
      await p
        .getByRole("button", { name: "Review console MFA policy" })
        .click();
      await p.getByLabel("Global viewer").check();
      await p.getByLabel("Protect the bootstrap admin token").check();
      await expect(p).toContainText(
        "also blocks Bearer use of the shared admin token",
      );
      const challenge = p.getByLabel(/Challenge lifetime/);
      await challenge.fill("10s");
      await expect(p.getByRole("alert")).toContainText(
        "Challenge lifetime must be whole seconds between 30s and 15m",
      );
      const save = p.getByRole("button", { name: "Save console MFA policy" });
      await expect(save).toBeDisabled();
      await challenge.fill("2m");
      expect(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= innerWidth,
        ),
      ).toBe(true);
      await p
        .getByRole("form", { name: "Console MFA policy editor" })
        .evaluate(scrollBelow, 80);
      await page.screenshot({
        path: shotsDir
          ? join(shotsDir, `policy-editor-${width}.png`)
          : info.outputPath(`policy-editor-${width}.png`),
      });
      await save.click();
      await expect(p).toContainText("Console MFA policy saved");
      const put = f.calls.find(
        (c) => c.path === "/security/local-mfa" && c.method === "PUT",
      );
      expect(put.body.version).toBe(7);
      expect(put.body.expected_base_fingerprint).toBe("a".repeat(64));
      expect(put.csrf).toBe("synthetic-session-csrf");
      expect(Object.keys(put.body.local_mfa)).toEqual(
        Object.keys(localMFACatalog().effective),
      );
      expect(put.body.local_mfa.required_roles).toEqual(["admin", "viewer"]);
      expect(put.body.local_mfa.protect_bootstrap).toBe(true);
      expect(put.body.local_mfa.challenge_ttl).toBe("2m");
      expect(put.body.local_mfa.totp).toEqual(localMFACatalog().effective.totp);
      await expect(p).toContainText("Source console");
      expect(f.errors).toEqual([]);
    });

  test("a policy conflict keeps the reviewed draft and version", async ({
    page,
  }) => {
    const f = await mfaServer(page, { session: true, policyConflict: true });
    await page.goto("/ui/#/configuration");
    await openSettingsGroup(page, "Access control");
    const p = page.getByRole("region", { name: "Console MFA", exact: true });
    await p.getByRole("button", { name: "Review console MFA policy" }).click();
    await p.getByLabel("Team member").check();
    await p.getByRole("button", { name: "Save console MFA policy" }).click();
    await expect(p.getByRole("alert")).toContainText(
      "This record changed since you loaded it",
    );
    await expect(p.getByLabel("Team member")).toBeChecked();
    await p.getByRole("button", { name: "Save console MFA policy" }).click();
    await expect
      .poll(
        () =>
          f.calls.filter(
            (c) => c.path === "/security/local-mfa" && c.method === "PUT",
          ).length,
      )
      .toBe(2);
    expect(
      f.calls
        .filter((c) => c.path === "/security/local-mfa" && c.method === "PUT")
        .map((c) => c.body.version),
    ).toEqual([7, 7]);
  });

  test("a viewer without native_mfa:manage sees no MFA administration", async ({
    page,
  }) => {
    const f = await mfaServer(page, { session: true, viewer: true });
    await page.goto("/ui/#/configuration");
    await openSettingsGroup(page, "Access control");
    await expect(
      page.getByRole("heading", { name: "Settings & sources", exact: true }),
    ).toBeVisible();
    await expect(
      page.getByRole("region", { name: "Console MFA", exact: true }),
    ).toHaveCount(0);
    await expect(page.getByRole("button", { name: /^MFA for / })).toHaveCount(
      0,
    );
    // Their own factors stay reachable.
    await page.getByRole("button", { name: "Account security" }).click();
    await expect(
      page.getByRole("heading", { name: "Account security" }),
    ).toBeVisible();
    expect(
      f.calls.filter(
        (c) =>
          c.path.startsWith("/security/local-mfa") ||
          /^\/users\/.+\/mfa/.test(c.path),
      ),
    ).toEqual([]);
  });
});
