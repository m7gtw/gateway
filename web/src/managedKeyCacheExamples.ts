import type { Endpoint } from "./endpointCatalog";
const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;
export function managedKeyCacheExampleFor(
  endpoint: Endpoint,
  origin: string,
): string {
  const setup = `set -eu
BASE_URL=${quote(origin)}
: "\${GATEWAY_ADMIN_TOKEN:?Set an authorized console token}"
COOKIE_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE"' EXIT
CSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)`;
  const path = "/api/v1/admin/security/managed-key-cache";
  if (endpoint.method === "GET")
    return `${setup}\n# Safe policy and this-replica counters; eligibility is not database health.\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${path}"`;
  const current = `\nCURRENT_POLICY=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${path}")
POLICY_VERSION=$(printf '%s' "$CURRENT_POLICY" | jq -er .version)
BASE_FINGERPRINT=$(printf '%s' "$CURRENT_POLICY" | jq -er .base_fingerprint)`;
  const payload =
    endpoint.method === "PUT"
      ? `\n# Review TTL/stale exposure before saving. The default operational flag remains separate.
: "\${MANAGED_KEY_CACHE_POLICY_FILE:?Set a reviewed JSON policy file with ttl,stale_on_database_error,max_entries,max_bytes_mib}"
jq -e 'type=="object" and (keys|sort)==(["ttl","stale_on_database_error","max_entries","max_bytes_mib"]|sort)' "$MANAGED_KEY_CACHE_POLICY_FILE" >/dev/null
jq -n --slurpfile policy "$MANAGED_KEY_CACHE_POLICY_FILE" --argjson version "$POLICY_VERSION" --arg base "$BASE_FINGERPRINT" '{version:$version,expected_base_fingerprint:$base,managed_key_cache:$policy[0]}'`
      : `\n# Reversion restores the reviewed YAML/default policy and flushes cached snapshots.
jq -n --argjson version "$POLICY_VERSION" --arg base "$BASE_FINGERPRINT" '{version:$version,expected_base_fingerprint:$base}'`;
  return `${setup}${current}${payload} | curl --fail-with-body -sS -X ${endpoint.method} -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL${path}"
# Reload after the 204 response; never infer a saved policy from a stale draft.
curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${path}"`;
}
