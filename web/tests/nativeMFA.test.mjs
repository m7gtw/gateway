import test from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import {
  assertionToJSON,
  base64urlToBuffer,
  base64urlToBytes,
  bufferToBase64url,
  creationOptionsFromJSON,
  registrationToJSON,
  requestOptionsFromJSON,
  webauthnErrorMessage,
} from "../src/webauthnCodec.ts";
import {
  groupSecret,
  mfaProblemText,
  normalizeTOTPCode,
  readMFAStatus,
  readPendingView,
  readRecoveryCodes,
  readTOTPBegin,
  readUserMFAStatus,
  recoveryCodeValid,
  recoveryCodesFile,
  retryAfterSeconds,
  ticketValid,
  totpCodeValid,
  waitText,
} from "../src/nativeMFA.ts";
import {
  durationSeconds,
  localMFAPayload,
  localMFAPolicyError,
  readLocalMFACatalog,
  sameLocalMFAPolicy,
} from "../src/localMFA.ts";
import { endpoints } from "../src/endpointCatalog.ts";
import { endpointState, exampleFor } from "../src/endpointReference.ts";
import {
  enrollmentTicket,
  localMFACatalog,
  localMFALimits,
  localMFAPolicy,
  mfaStatus,
  pendingView,
  recoveryCodes,
  totpBegin,
  userMFAStatus,
} from "./nativeMFAFixtures.mjs";

const bytes = (...v) => new Uint8Array(v).buffer;

test("base64url round-trips every length without padding and rejects other alphabets", () => {
  for (let n = 0; n < 40; n++) {
    const raw = new Uint8Array(n).map((_, i) => (i * 37 + 251) & 255);
    const text = bufferToBase64url(raw.buffer);
    assert.doesNotMatch(text, /[=+/]/);
    assert.deepEqual(new Uint8Array(base64urlToBuffer(text)), raw);
    assert.deepEqual(bufferToBase64url(raw), text);
  }
  assert.equal(bufferToBase64url(bytes(0xfb, 0xff)), "-_8");
  assert.deepEqual([...base64urlToBytes("-_8")], [0xfb, 0xff]);
  for (const bad of ["a+b", "a/b", "ab==", "a", "a b", "é"])
    assert.throws(() => base64urlToBytes(bad), TypeError);
  // A view over a larger buffer encodes only its own bytes.
  const pool = new Uint8Array([9, 1, 2, 3, 9]);
  assert.equal(bufferToBase64url(pool.subarray(1, 4)), "AQID");
});

test("registration options decode binary fields and reject unusable payloads", () => {
  const raw = {
    publicKey: {
      challenge: "AQID",
      rp: { name: "m7gtw", id: "localhost" },
      user: { id: "BAUG", name: "alice", displayName: "Alice" },
      pubKeyCredParams: [
        { type: "public-key", alg: -7 },
        { type: "public-key", alg: -257 },
      ],
      excludeCredentials: [
        { type: "public-key", id: "BwgJ", transports: ["internal"] },
      ],
      authenticatorSelection: { residentKey: "preferred" },
      timeout: 60000,
      attestation: "none",
    },
  };
  const o = creationOptionsFromJSON(raw);
  assert.deepEqual([...new Uint8Array(o.challenge)], [1, 2, 3]);
  assert.deepEqual([...new Uint8Array(o.user.id)], [4, 5, 6]);
  assert.deepEqual([...new Uint8Array(o.excludeCredentials[0].id)], [7, 8, 9]);
  assert.deepEqual(o.excludeCredentials[0].transports, ["internal"]);
  assert.equal(o.rp.id, "localhost");
  assert.equal(o.timeout, 60000);
  assert.ok(creationOptionsFromJSON(raw.publicKey), "bare options");
  for (const change of [
    (p) => delete p.challenge,
    (p) => (p.challenge = "a+b"),
    (p) => (p.user.id = ""),
    (p) => (p.pubKeyCredParams = []),
    (p) => (p.pubKeyCredParams = [{ type: "public-key", alg: "ES256" }]),
    (p) => (p.excludeCredentials = [{ type: "password", id: "AQID" }]),
    (p) => (p.timeout = -1),
  ]) {
    const copy = structuredClone(raw);
    change(copy.publicKey);
    assert.equal(creationOptionsFromJSON(copy), null);
  }
});

test("authentication options decode allow lists and keep the relying party", () => {
  const o = requestOptionsFromJSON({
    publicKey: {
      challenge: "AQID",
      rpId: "localhost",
      allowCredentials: [{ type: "public-key", id: "BwgJ" }],
      userVerification: "required",
      timeout: 60000,
    },
  });
  assert.equal(o.rpId, "localhost");
  assert.equal(o.userVerification, "required");
  assert.deepEqual([...new Uint8Array(o.allowCredentials[0].id)], [7, 8, 9]);
  assert.equal(requestOptionsFromJSON({ publicKey: { rpId: "x" } }), null);
  assert.deepEqual(
    requestOptionsFromJSON({ challenge: "AQID" }).allowCredentials,
    [],
  );
});

test("credentials serialize to the server's base64url JSON shape", () => {
  const reg = registrationToJSON({
    id: "BwgJ",
    rawId: bytes(7, 8, 9),
    type: "public-key",
    authenticatorAttachment: "platform",
    getClientExtensionResults: () => ({ credProps: { rk: true } }),
    response: {
      clientDataJSON: bytes(1),
      attestationObject: bytes(2, 3),
      getTransports: () => ["internal", "hybrid"],
    },
  });
  assert.deepEqual(reg, {
    id: "BwgJ",
    rawId: "BwgJ",
    type: "public-key",
    authenticatorAttachment: "platform",
    response: {
      clientDataJSON: "AQ",
      attestationObject: "AgM",
      transports: ["internal", "hybrid"],
    },
    clientExtensionResults: { credProps: { rk: true } },
  });
  const assertion = assertionToJSON({
    id: "BwgJ",
    rawId: bytes(7, 8, 9),
    type: "public-key",
    getClientExtensionResults: () => ({
      prf: { results: { first: bytes(5) } },
    }),
    response: {
      clientDataJSON: bytes(1),
      authenticatorData: bytes(2),
      signature: bytes(3),
      userHandle: null,
    },
  });
  assert.equal(assertion.response.userHandle, null);
  assert.equal(assertion.response.signature, "Aw");
  assert.equal(assertion.clientExtensionResults.prf.results.first, "BQ");
  assert.equal(Object.hasOwn(assertion, "authenticatorAttachment"), false);
});

test("a dismissed passkey prompt is explained, never retried", () => {
  assert.match(
    webauthnErrorMessage({ name: "NotAllowedError" }),
    /cancelled or timed out/,
  );
  assert.match(
    webauthnErrorMessage({ name: "InvalidStateError" }),
    /already holds/,
  );
  assert.equal(webauthnErrorMessage(new Error("x")), "");
});

test("pending views are read strictly and grant nothing", () => {
  for (const stage of ["verify", "enroll", "ticket"])
    assert.ok(readPendingView(pendingView(stage)));
  for (const change of [
    (v) => (v.authenticated = true),
    (v) => (v.stage = "done"),
    (v) => (v.purpose = "manage"),
    (v) => (v.challenge_csrf_token = ""),
    (v) => (v.methods = ["sms"]),
    (v) => (v.methods = ["totp", "totp"]),
    (v) => (v.principal_kind = "admin"),
    (v) => (v.expires_at = "soon"),
  ]) {
    const v = pendingView();
    change(v);
    assert.equal(readPendingView(v), null);
  }
  assert.equal(readPendingView({ csrf_token: "x" }), null);
});

test("TOTP setup, codes, tickets and recovery files are normalized", () => {
  assert.ok(readTOTPBegin(totpBegin()));
  assert.equal(
    readTOTPBegin({ ...totpBegin(), qr_data_uri: "https://x/qr.png" }),
    null,
  );
  assert.equal(readTOTPBegin({ ...totpBegin(), digits: 7 }), null);
  assert.equal(groupSecret("JBSWY3DPEHPK3PXPJB"), "JBSW Y3DP EHPK 3PXP JB");
  assert.equal(normalizeTOTPCode(" 123 456 "), "123456");
  assert.equal(normalizeTOTPCode("1234-5678"), "12345678");
  assert.ok(totpCodeValid("123456"));
  assert.ok(totpCodeValid("12345678"));
  assert.ok(!totpCodeValid("1234567"));
  assert.ok(!totpCodeValid("12345678", 6));
  assert.ok(recoveryCodeValid(recoveryCodes()[0]));
  assert.ok(!recoveryCodeValid("123456"));
  assert.ok(ticketValid(enrollmentTicket));
  assert.ok(!ticketValid(recoveryCodes()[0]));
  assert.deepEqual(readRecoveryCodes(recoveryCodes()), recoveryCodes());
  assert.equal(readRecoveryCodes(["a", "a"]), null);
  assert.equal(readRecoveryCodes([]), null);
  assert.equal(readRecoveryCodes(["with space"]), null);
  const file = recoveryCodesFile(
    recoveryCodes(),
    "m7gtw",
    new Date("2026-11-14T00:00:00Z"),
  );
  assert.match(file, /^m7gtw console recovery codes\n/);
  assert.ok(recoveryCodes().every((c) => file.includes(c + "\n")));
});

test("lockouts read Retry-After and explain the wait", () => {
  assert.equal(retryAfterSeconds("42"), 42);
  assert.equal(retryAfterSeconds("0"), 1);
  assert.equal(retryAfterSeconds(null), null);
  assert.equal(retryAfterSeconds("soon"), null);
  assert.equal(
    retryAfterSeconds(new Date(10_000 + 30_000).toUTCString(), 10_000),
    30,
  );
  assert.equal(waitText(1), "1 second");
  assert.equal(waitText(61), "1 minute 1 second");
  assert.equal(waitText(120), "2 minutes");
  assert.equal(
    mfaProblemText({ code: "mfa_locked", retryAfter: 90 }),
    "Too many attempts. Try again in 1 minute 30 seconds.",
  );
  assert.match(mfaProblemText({ code: "invalid_mfa_proof" }), /not accepted/);
  assert.equal(mfaProblemText({ code: "other", message: "Server" }), "Server");
});

test("self-service and administrator status readers accept only safe shapes", () => {
  const s = readMFAStatus(mfaStatus());
  assert.equal(s.passkeys.length, 1);
  assert.equal(s.totp.kind, "totp");
  assert.ok(readMFAStatus(mfaStatus({ totp: null, passkeys: [] })));
  assert.equal(readMFAStatus(mfaStatus({ passkeys: [{ id: "x" }] })), null);
  assert.equal(readMFAStatus(mfaStatus({ verify_methods: ["sms"] })), null);
  const u = readUserMFAStatus(userMFAStatus());
  assert.equal(u.totp, true);
  assert.equal(u.passkeys, 1);
  // The factor-list shape of the self-service view is also accepted.
  const listed = readUserMFAStatus(
    userMFAStatus({ totp: mfaStatus().totp, passkeys: mfaStatus().passkeys }),
  );
  assert.equal(listed.totp, true);
  assert.equal(listed.passkeys, 1);
  assert.equal(readUserMFAStatus(userMFAStatus({ passkeys: -1 })), null);
  assert.equal(readUserMFAStatus(userMFAStatus({ version: "1" })), null);
});

test("console MFA policy catalog, durations and bounds mirror the server", () => {
  assert.ok(readLocalMFACatalog(localMFACatalog()));
  const override = localMFACatalog();
  override.override = localMFAPolicy({ required_roles: ["viewer"] });
  override.effective = structuredClone(override.override);
  override.source = "console";
  override.stored_base_fingerprint = "a".repeat(64);
  assert.ok(readLocalMFACatalog(override));
  for (const change of [
    (c) => (c.source = "console"),
    (c) => (c.base_mismatch = true),
    (c) => (c.restart_required = true),
    (c) => (c.webauthn.restart_required = false),
    (c) => (c.effective.totp.skew_steps = null),
    (c) => delete c.effective.max_passkeys,
    (c) => (c.extra = true),
    (c) => (c.limits.challenge_ttl = ["15m", "30s"]),
  ]) {
    const c = localMFACatalog();
    change(c);
    assert.equal(readLocalMFACatalog(c), null);
  }
  assert.equal(durationSeconds("5m0s"), 300);
  assert.equal(durationSeconds("1h30m"), 5400);
  assert.equal(durationSeconds("72h0m0s"), 259200);
  assert.equal(durationSeconds("90s"), 90);
  assert.equal(durationSeconds("1.5s"), 1.5);
  assert.equal(durationSeconds("5 minutes"), null);
  assert.equal(durationSeconds("500ms"), null);
  const l = localMFALimits();
  assert.equal(localMFAPolicyError(localMFAPolicy(), l), "");
  for (const [patch, pattern] of [
    [{ challenge_ttl: "10s" }, /Challenge lifetime/],
    [{ challenge_ttl: "1.5s" }, /whole seconds/],
    [{ enrollment_ticket_ttl: "73h" }, /Enrollment ticket/],
    [{ max_attempts: 11 }, /Maximum attempts/],
    [{ max_pending_total: Number.NaN }, /Pending sign-ins in total/],
    [{ required_roles: ["admin", "admin"] }, /distinct/],
    [{ required_roles: ["owner"] }, /distinct built-in/],
    [{ totp: { ...localMFAPolicy().totp, issuer: "A:B" } }, /issuer/],
    [{ totp: { ...localMFAPolicy().totp, issuer: "" } }, /issuer/],
    [{ totp: { ...localMFAPolicy().totp, digits: 7 } }, /digits/],
    [{ totp: { ...localMFAPolicy().totp, period_seconds: 10 } }, /period/],
    [{ totp: { ...localMFAPolicy().totp, skew_steps: 3 } }, /skew/],
  ])
    assert.match(localMFAPolicyError(localMFAPolicy(patch), l), pattern);
  assert.ok(
    sameLocalMFAPolicy(
      localMFAPolicy({ challenge_ttl: "5m" }),
      localMFAPolicy(),
    ),
  );
  assert.ok(
    !sameLocalMFAPolicy(
      localMFAPolicy({ protect_bootstrap: true }),
      localMFAPolicy(),
    ),
  );
  const payload = localMFAPayload(
    localMFAPolicy({ required_roles: ["team_admin", "admin"] }),
  );
  assert.deepEqual(Object.keys(payload), Object.keys(localMFAPolicy()));
  assert.deepEqual(payload.required_roles, ["admin", "team_admin"]);
});

const mfaEndpoints = endpoints.filter(
  (e) =>
    e.path.startsWith("/api/v1/admin/mfa") ||
    e.path === "/api/v1/admin/security/local-mfa" ||
    e.path.startsWith("/api/v1/admin/users/{id}/mfa"),
);

test("native MFA catalog entries have parseable examples without inline secrets", () => {
  assert.equal(mfaEndpoints.length, 19);
  const config = { version: 3, models: [], features: { ui: true } };
  for (const e of mfaEndpoints) {
    const example = exampleFor(e, config, "http://localhost:8080");
    const parsed = spawnSync("bash", ["-n"], {
      input: example,
      encoding: "utf8",
    });
    assert.equal(parsed.status, 0, `${e.method} ${e.path}: ${parsed.stderr}`);
    assert.match(example, /GATEWAY_ADMIN_TOKEN:\?/);
    assert.doesNotMatch(example, /\{id\}/);
    assert.doesNotMatch(example, /mfar_|mfae_[A-Za-z0-9]/);
  }
});

test("native MFA endpoint states follow flags, own-factor rights and the admin permission", () => {
  const base = {
    admin_role: "admin",
    permissions: ["session:read", "native_mfa:manage"],
    features: { ui: true, local_mfa: true },
  };
  const find = (m, p) =>
    mfaEndpoints.find((e) => e.method === m && e.path === "/api/v1/admin" + p);
  assert.equal(endpointState(find("POST", "/mfa/verify"), base), "Available");
  assert.equal(
    endpointState(find("POST", "/mfa/verify"), {
      ...base,
      features: { ui: true, local_mfa: false },
    }),
    "Disabled by flag",
  );
  assert.equal(
    endpointState(find("GET", "/mfa"), {
      ...base,
      features: { ui: true, local_mfa: false },
    }),
    "Available",
  );
  const viewer = {
    ...base,
    admin_role: "viewer",
    permissions: ["session:read"],
  };
  assert.equal(endpointState(find("DELETE", "/mfa/totp"), viewer), "Available");
  assert.equal(
    endpointState(find("PUT", "/security/local-mfa"), viewer),
    "Unavailable for role",
  );
  assert.equal(
    endpointState(find("POST", "/users/{id}/mfa/reset"), viewer),
    "Unavailable for role",
  );
  assert.equal(
    endpointState(find("GET", "/security/local-mfa"), base),
    "Available",
  );
});
