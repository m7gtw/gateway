import type { Endpoint } from "./endpointCatalog";
const quote = (v: string) => `'${v.replaceAll("'", "'\\''")}'`;
export function keyPolicyExampleFor(e: Endpoint, origin: string): string {
  const login = `set -eu\nBASE_URL=${quote(origin)}\n: "${"${GATEWAY_ADMIN_TOKEN:?Set GATEWAY_ADMIN_TOKEN to an authorized console token}"}"\nCOOKIE_FILE=$(mktemp)\ntrap 'rm -f "$COOKIE_FILE"' EXIT\nCSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)`;
  const auth = `-b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json'`;
  if (e.path.endsWith("/security/key-policy")) {
    const read = `POLICY=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/security/key-policy")`;
    if (e.method === "GET")
      return `${login}\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${e.path}"`;
    const body =
      e.method === "DELETE"
        ? `'{version,expected_base_fingerprint:.base_fingerprint}'`
        : `'{version,expected_base_fingerprint:.base_fingerprint,key_policy:.effective.key_policy,key_lifecycle:.effective.key_lifecycle}'`;
    return `${login}\n${read}\n# Review these policies first. This PUT preserves the fetched effective settings; Never remains available.\nprintf '%s' "$POLICY" | jq ${body} | curl --fail-with-body -sS -X ${e.method} ${auth} --data-binary @- "$BASE_URL${e.path}"`;
  }
  const select = `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/keys/page?limit=25" | jq -r '.items[] | [.id,.alias] | @tsv'\n: "${"${KEY_ID:?Set KEY_ID to an authorized managed key from the page; refine or paginate if needed}"}"\ncase "$KEY_ID" in *[!a-z0-9_-]*|"") echo 'Invalid managed key ID' >&2; exit 1;; esac`;
  const path = e.path.replace("{id}", "$KEY_ID");
  if (e.method === "GET")
    return `${login}\n${select}\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${path}"`;
  if (e.path.endsWith("/tags"))
    return `${login}\n${select}\nTAGS_VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${path}" | jq -er .version)\n: "${"${KEY_TAGS_FILE:?Set KEY_TAGS_FILE to a JSON object of static name/value metadata, or {} to clear}"}"\njq -n --argjson version "$TAGS_VERSION" --slurpfile tags "$KEY_TAGS_FILE" '{version:$version,tags:$tags[0]}' | curl --fail-with-body -sS -X PUT ${auth} --data-binary @- "$BASE_URL${path}"`;
  const base = "/api/v1/admin/keys/$KEY_ID/rotation-schedule";
  const status = `SCHEDULE=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${base}")`;
  if (e.method === "DELETE")
    return `${login}\n${select}\n${status}\nprintf '%s' "$SCHEDULE" | jq '{version}' | curl --fail-with-body -sS -X DELETE ${auth} --data-binary @- "$BASE_URL${base}"`;
  if (e.path.endsWith("/confirm"))
    return `${login}\n${select}\n${status}\n: "${"${CONFIRMATION_NONCE:?Set CONFIRMATION_NONCE from the one-time prepare response, after saving its secret securely}"}"\nexport CONFIRMATION_NONCE\n# Confirmation is explicit. No secret or nonce can be retrieved after a lost prepare response.\nprintf '%s' "$SCHEDULE" | jq '{version,confirmation_nonce:env.CONFIRMATION_NONCE}' | curl --fail-with-body -sS -X POST ${auth} --data-binary @- "$BASE_URL${path}"\nunset CONFIRMATION_NONCE`;
  return `${login}\n${select}\n${status}\n: "${"${ROTATION_ACTIVATE_AT:?Set a future RFC3339 activation date with timezone}"}"\n# Never is explicit below. Alternatively choose expires_in for validity after ACTUAL activation, or expires_at for a fixed deadline.\n# This response contains the secret and independent confirmation nonce ONCE; save securely. It does not arm automatically.\nprintf '%s' "$SCHEDULE" | jq --arg at "$ROTATION_ACTIVATE_AT" '{version,credential_version,activate_at:$at,overlap_seconds:900,expires_at:null}' | curl --fail-with-body -sS -X POST ${auth} --data-binary @- "$BASE_URL${base}"`;
}
