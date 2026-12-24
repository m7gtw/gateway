import type { Endpoint } from "./endpointCatalog";

// Native console MFA routes have their own examples and states.
export const nativeMFAPath = (path: string) =>
  path === "/api/v1/admin/mfa" ||
  path.startsWith("/api/v1/admin/mfa/") ||
  path === "/api/v1/admin/security/local-mfa" ||
  path === "/api/v1/admin/users/{id}/mfa" ||
  path === "/api/v1/admin/users/{id}/mfa/reset";

// Shell examples for native console MFA. Codes, tickets and
// credentials come from environment variables or files, never from the
// command line, and the cookie jar is removed on exit.
const quote = (v: string) => `'${v.replaceAll("'", "'\\''")}'`;
const prefix = "/api/v1/admin";

function start(origin: string, token: string) {
  return `set -eu
BASE_URL=${quote(origin)}
: "\${GATEWAY_ADMIN_TOKEN:?${token}}"
COOKIE_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE"' EXIT
LOGIN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -b "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL${prefix}/login")`;
}
// A session example first completes a pending MFA sign-in when the identity
// has a factor: 202 carries the challenge token for the second step.
function session(origin: string, token = "Set your console access token") {
  return `${start(origin, token)}
if [ "$(printf '%s' "$LOGIN" | jq -r .authenticated)" = false ]; then
  : "\${GATEWAY_TOTP_CODE:?This identity uses MFA; set GATEWAY_TOTP_CODE from your authenticator app}"
  CHALLENGE=$(printf '%s' "$LOGIN" | jq -er .challenge_csrf_token)
  LOGIN=$(jq -n --arg code "$GATEWAY_TOTP_CODE" '{method:"totp",code:$code}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -b "$COOKIE_FILE" -H "X-MFA-Challenge: $CHALLENGE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL${prefix}/mfa/verify")
fi
CSRF_TOKEN=$(printf '%s' "$LOGIN" | jq -er .csrf_token)`;
}
// A pending-flow example stops after the first factor and keeps the
// challenge token for the restricted second-step routes.
function pending(origin: string) {
  return `${start(origin, "Set the console token of the identity signing in")}
printf '%s' "$LOGIN" | jq -e '.authenticated==false' >/dev/null
printf '%s' "$LOGIN" | jq '{stage,methods,enroll_methods,expires_at,principal_kind}'
CHALLENGE=$(printf '%s' "$LOGIN" | jq -er .challenge_csrf_token)`;
}
const send = (method: string, path: string, header: "csrf" | "challenge") =>
  `curl --fail-with-body -sS -X ${method} -c "$COOKIE_FILE" -b "$COOKIE_FILE" ${header === "csrf" ? '-H "X-CSRF-Token: $CSRF_TOKEN"' : '-H "X-MFA-Challenge: $CHALLENGE"'} -H 'Content-Type: application/json' --data-binary @- "$BASE_URL${path}"`;

export function nativeMFAExample(e: Endpoint, origin: string): string {
  const path = e.path.slice(prefix.length);
  if (path === "/security/local-mfa") {
    const read = `${session(origin, "Set a global administrator token")}
CURRENT=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${e.path}")`;
    if (e.method === "GET") return `${read}\nprintf '%s' "$CURRENT" | jq .`;
    if (e.method === "DELETE")
      return `${read}
# Reverting restores the YAML policy for new sign-ins immediately.
printf '%s' "$CURRENT" | jq '{version,expected_base_fingerprint:.base_fingerprint}' | ${send("DELETE", e.path, "csrf")}`;
    return `${read}
: "\${LOCAL_MFA_POLICY_FILE:?Set a reviewed JSON file with every admin.local_mfa policy field}"
jq -e 'type=="object" and has("required_roles") and has("totp")' "$LOCAL_MFA_POLICY_FILE" >/dev/null
# WebAuthn trust (rp_id, origins) is YAML only and needs a restart; it is not part of this body.
printf '%s' "$CURRENT" | jq --slurpfile p "$LOCAL_MFA_POLICY_FILE" '{version,expected_base_fingerprint:.base_fingerprint,local_mfa:$p[0]}' | ${send("PUT", e.path, "csrf")}`;
  }
  if (path === "/users/{id}/mfa" || path === "/users/{id}/mfa/reset") {
    const head = `${session(origin, "Set a global administrator token")}
: "\${USER_ID:?Set the usr_ ID of the console user}"
STATUS=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${prefix}/users/$USER_ID/mfa")`;
    if (e.method === "GET") return `${head}\nprintf '%s' "$STATUS" | jq .`;
    return `${head}
# Confirm the person's identity out of band first. The ticket is shown once; hand it over privately.
printf '%s' "$STATUS" | jq '{version}' | ${send("POST", `${prefix}/users/$USER_ID/mfa/reset`, "csrf")} | jq '{user_id,ticket_expires_at,enrollment_ticket}'`;
  }
  // Restricted second step of a sign-in.
  if (path === "/mfa/enrollment-ticket")
    return `${pending(origin)}
: "\${MFA_ENROLLMENT_TICKET:?Set the mfae_ ticket an administrator gave you}"
printf '%s' "$MFA_ENROLLMENT_TICKET" | jq -Rs '{ticket:.}' | ${send("POST", e.path, "challenge")} | jq '{stage,enroll_methods,expires_at}'`;
  if (path === "/mfa/cancel")
    return `${pending(origin)}
printf '{}' | ${send("POST", e.path, "challenge")}`;
  if (path === "/mfa/verify")
    return `${pending(origin)}
: "\${GATEWAY_TOTP_CODE:?Set the current code from your authenticator app}"
# A session (no challenge header, with X-CSRF-Token) uses the same route for a fresh proof after POST /mfa/challenge.
jq -n --arg code "$GATEWAY_TOTP_CODE" '{method:"totp",code:$code}' | ${send("POST", e.path, "challenge")} | jq '{authenticated,mfa_method}'`;
  if (path === "/mfa/totp/begin" || path === "/mfa/totp/confirm") {
    const begin = `${session(origin)}
# Treat the answer as a secret: it holds the TOTP seed. A pending sign-in uses X-MFA-Challenge instead.
BEGIN=$(printf '{}' | ${send("POST", `${prefix}/mfa/totp/begin`, "csrf")})
printf '%s' "$BEGIN" | jq -r '.otpauth_uri'`;
    if (path === "/mfa/totp/begin") return begin;
    return `${begin}
: "\${GATEWAY_TOTP_CODE:?Add the key to your app, then set the first code it shows}"
printf '%s' "$BEGIN" | jq --arg code "$GATEWAY_TOTP_CODE" '{factor_id,code:$code}' | ${send("POST", e.path, "csrf")} | jq '{activated,recovery_codes}'`;
  }
  if (path.startsWith("/mfa/webauthn/")) {
    const finish = path.endsWith("/finish");
    return `${session(origin)}
# Passkey ceremonies run in a browser authenticator; the console performs them for you.
${
  finish
    ? `: "\${WEBAUTHN_CREDENTIAL_FILE:?Set a JSON file with the browser credential encoded as base64url}"
jq '{credential:.}' "$WEBAUTHN_CREDENTIAL_FILE" | ${send("POST", e.path, "csrf")}`
    : `printf '{}' | ${send("POST", e.path, "csrf")} | jq .publicKey`
}`;
  }
  if (path === "/mfa/challenge")
    return `${session(origin)}
# Opens a fresh-proof challenge; it changes nothing by itself.
printf '%s' '{"purpose":"manage"}' | ${send("POST", e.path, "csrf")}`;
  if (
    path === "/mfa/recovery-codes" ||
    path === "/mfa/totp" ||
    path === "/mfa/passkeys/{id}"
  ) {
    const target =
      path === "/mfa/passkeys/{id}"
        ? `: "\${PASSKEY_ID:?Set the passkey ID from GET /api/v1/admin/mfa}"\n`
        : "";
    const url =
      path === "/mfa/passkeys/{id}"
        ? `${prefix}/mfa/passkeys/$PASSKEY_ID`
        : e.path;
    return `${session(origin)}
${target}: "\${GATEWAY_TOTP_CODE:?Set a current authenticator code for the fresh proof}"
printf '%s' '{"purpose":"manage"}' | ${send("POST", `${prefix}/mfa/challenge`, "csrf")} >/dev/null
jq -n --arg code "$GATEWAY_TOTP_CODE" '{method:"totp",code:$code}' | ${send("POST", `${prefix}/mfa/verify`, "csrf")} | jq -e '.verified==true' >/dev/null
# The proof is single use and changes nothing; this request is the explicit change.
printf '{}' | ${send(e.method, url, "csrf")}`;
  }
  return `${session(origin)}
curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${e.path}" | jq .`;
}

export function nativeMFAEndpointState(
  e: Endpoint,
  config: {
    admin_role?: string;
    permissions?: string[];
    features: Record<string, boolean>;
  } | null,
): string {
  if (!config?.features.ui) return "Disabled by flag";
  const path = e.path.slice(prefix.length);
  const admin =
    path.startsWith("/security/local-mfa") || path.startsWith("/users/");
  if (admin) {
    if (path.endsWith("/reset") && !config.features.local_mfa)
      return "Disabled by flag";
    return config.admin_role === "admin" &&
      !!config.permissions?.includes("native_mfa:manage")
      ? "Available"
      : "Unavailable for role";
  }
  if (!(e.method === "GET" && path === "/mfa") && !config.features.local_mfa)
    return "Disabled by flag";
  return config.permissions?.includes("session:read")
    ? "Available"
    : "Unavailable for role";
}
