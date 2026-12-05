import type { Endpoint } from "./endpointCatalog";

const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;

export function quotaExampleFor(endpoint: Endpoint, origin: string): string {
  const setup = `set -eu
BASE_URL=${quote(origin)}
: "\${GATEWAY_ADMIN_TOKEN:?Set an authorized global console token}"
COOKIE_FILE=$(mktemp)
QUOTA_SNAPSHOT=$(mktemp)
trap 'rm -f "$COOKIE_FILE" "$QUOTA_SNAPSHOT"' EXIT
CSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)
curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/quota-policies" > "$QUOTA_SNAPSHOT"`;
  if (endpoint.method === "GET") {
    return endpoint.path === "/api/v1/admin/quota-policies"
      ? `${setup}\ncat "$QUOTA_SNAPSHOT"`
      : `${setup}\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${endpoint.path}${endpoint.query ? `?${endpoint.query}` : ""}"`;
  }
  let prepare = `
# Review this version and base before applying the mutation.
QUOTA_VERSION=$(jq -er .version "$QUOTA_SNAPSHOT")
BASE_FINGERPRINT=$(jq -er .base_fingerprint "$QUOTA_SNAPSHOT")`;
  let route = endpoint.path;
  let body = `jq -n --argjson version "$QUOTA_VERSION" --arg base "$BASE_FINGERPRINT" '{version:$version,base_fingerprint:$base}'`;
  if (route.endsWith("/{id}")) {
    if (endpoint.method === "PUT") {
      prepare += `
: "\${QUOTA_POLICY_FILE:?Set a reviewed JSON quota policy file with an active subject ID}"
jq -e 'type=="object" and (.id|type=="string")' "$QUOTA_POLICY_FILE" >/dev/null
QUOTA_POLICY_ID=$(jq -er '.id|@uri' "$QUOTA_POLICY_FILE")`;
      body = `(printf '{"version":%s,"base_fingerprint":"%s","policy":' "$QUOTA_VERSION" "$BASE_FINGERPRINT"
 cat "$QUOTA_POLICY_FILE"
 printf '}')`;
    } else {
      prepare += `
: "\${QUOTA_POLICY_ID:?Set the existing console quota policy ID to delete or revert}"
jq -e --arg id "$QUOTA_POLICY_ID" '.policies[]|select(.id==$id and .source=="console")' "$QUOTA_SNAPSHOT" >/dev/null
QUOTA_POLICY_ID=$(printf '%s' "$QUOTA_POLICY_ID" | jq -sRr @uri)`;
    }
    route = route.replace("{id}", "$QUOTA_POLICY_ID");
  } else if (route.endsWith("quota-rates") && endpoint.method === "PUT") {
    prepare += `
: "\${QUOTA_RATES_FILE:?Set a reviewed JSON array of exact connection/model rates}"
jq -e 'type=="array"' "$QUOTA_RATES_FILE" >/dev/null`;
    body = `(printf '{"version":%s,"base_fingerprint":"%s","rates":' "$QUOTA_VERSION" "$BASE_FINGERPRINT"
 cat "$QUOTA_RATES_FILE"
 printf '}')`;
  } else if (route.endsWith("quota-settings") && endpoint.method === "PUT") {
    prepare += `
: "\${QUOTA_SETTINGS_FILE:?Set a reviewed JSON object of quota settings}"
jq -e 'type=="object"' "$QUOTA_SETTINGS_FILE" >/dev/null`;
    body = `(printf '{"version":%s,"base_fingerprint":"%s","settings":' "$QUOTA_VERSION" "$BASE_FINGERPRINT"
 cat "$QUOTA_SETTINGS_FILE"
 printf '}')`;
  } else if (route.endsWith("/adopt-base")) {
    prepare += `
: "\${CONFIRM_QUOTA_BASE_FINGERPRINT:?Set the fingerprint reviewed after draining obsolete replicas}"
[ "$CONFIRM_QUOTA_BASE_FINGERPRINT" = "$BASE_FINGERPRINT" ]`;
  }
  return `${setup}${prepare}\n${body} | curl --fail-with-body -sS -X ${endpoint.method} -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL${route}"`;
}
