import type { Endpoint } from "./endpointCatalog";
const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;
export function usageTagExampleFor(endpoint: Endpoint, origin: string): string {
  const setup = `set -eu
BASE_URL=${quote(origin)}
: "\${GATEWAY_ADMIN_TOKEN:?Set a global administrator console token}"
COOKIE_FILE=$(mktemp)
POLICY_SNAPSHOT=$(mktemp)
trap 'rm -f "$COOKIE_FILE" "$POLICY_SNAPSHOT"' EXIT
CSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)
curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/usage-tags" > "$POLICY_SNAPSHOT"`;
  if (endpoint.method === "GET") return `${setup}\ncat "$POLICY_SNAPSHOT"`;
  const guard = `
POLICY_VERSION=$(jq -er .version "$POLICY_SNAPSHOT")
BASE_FINGERPRINT=$(jq -er .base_fingerprint "$POLICY_SNAPSHOT")`;
  const body =
    endpoint.method === "PUT"
      ? `
: "\${USAGE_TAG_POLICY_FILE:?Set a reviewed JSON file containing an allowed_values object}"
jq -e 'type=="object" and (.allowed_values|type=="object")' "$USAGE_TAG_POLICY_FILE" >/dev/null
# Preserve the reviewed raw JSON so the gateway can reject duplicate names.
(printf '{"version":%s,"expected_base_fingerprint":"%s","policy":' "$POLICY_VERSION" "$BASE_FINGERPRINT"
 cat "$USAGE_TAG_POLICY_FILE"
 printf '}')`
      : `
jq -n --argjson version "$POLICY_VERSION" --arg base "$BASE_FINGERPRINT" '{version:$version,expected_base_fingerprint:$base}'`;
  return `${setup}${guard}${body} | curl --fail-with-body -sS -X ${endpoint.method} -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/usage-tags"`;
}
