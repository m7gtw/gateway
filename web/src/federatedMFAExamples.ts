import type { Endpoint } from "./endpointCatalog";
const quote = (v: string) => `'${v.replaceAll("'", "'\\''")}'`;
export function federatedMFAExample(e: Endpoint, origin: string): string {
  const path = "/api/v1/admin/security/federated-mfa";
  const setup = `set -eu
BASE_URL=${quote(origin)}
: "\${GATEWAY_ADMIN_TOKEN:?Set a builtin global administrator token}"
COOKIE_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE"' EXIT
CSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)
CURRENT=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${path}")`;
  if (e.method === "GET") return `${setup}\nprintf '%s' "$CURRENT" | jq .`;
  const review =
    e.method === "POST"
      ? "Review declared requirements and base drift before adoption."
      : e.method === "DELETE"
        ? "Reversion restores the reviewed YAML requirements; affected sessions are invalidated."
        : "Review exact signed proof requirements for real configured providers; [] explicitly removes all requirements.";
  const payload =
    e.method === "PUT"
      ? `
: "\${FEDERATED_MFA_POLICY_FILE:?Set a reviewed JSON requirement-array file using actual provider IDs}"
jq -e 'type=="array"' "$FEDERATED_MFA_POLICY_FILE" >/dev/null
printf '%s' "$CURRENT" | jq --slurpfile policies "$FEDERATED_MFA_POLICY_FILE" '{version,expected_base_fingerprint:.base_fingerprint,federated_mfa:$policies[0]}'`
      : `
printf '%s' "$CURRENT" | jq '{version,expected_base_fingerprint:.base_fingerprint}'`;
  return `${setup}
# ${review}
printf '%s' "$CURRENT" | jq '{source,declared,effective,base_mismatch,enabled,access}'
printf '%s' "$CURRENT" | jq -e '.access.write==true' >/dev/null
# A configured requirement blocks sign-in while federated_mfa is off; staging is still available.
${payload} | curl --fail-with-body -sS -X ${e.method} -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL${e.path}"
# 204 means committed. Reload the catalog before another reviewed edit.
curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${path}" | jq .`;
}
