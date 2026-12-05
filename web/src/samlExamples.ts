import type { Endpoint } from "./endpointCatalog";
const quote = (v: string) => `'${v.replaceAll("'", "'\\''")}'`;
export function samlExampleFor(endpoint: Endpoint, origin: string): string {
  const base = `set -eu\nBASE_URL=${quote(origin)}`;
  if (endpoint.path.endsWith("/metadata"))
    return `${base}\ncurl --fail-with-body -sS "$BASE_URL${endpoint.path}"`;
  if (endpoint.path.endsWith("/start"))
    return `${base}\n# Use a browser for the complete IdP login. This inspects only the initial redirect.\nCOOKIE_FILE=$(mktemp)\ntrap 'rm -f "$COOKIE_FILE"' EXIT\ncurl --fail-with-body -sS -i -c "$COOKIE_FILE" "$BASE_URL${endpoint.path}"`;
  if (endpoint.path.endsWith("/callback"))
    return `${base}
# Protocol diagnostic only: preserve the original browser flow cookie and relay.
: "\${COOKIE_FILE:?Path to the original browser flow cookies}"
: "\${SAML_RESPONSE_FILE:?File containing the IdP-signed base64 SAMLResponse}"
: "\${SAML_RELAY_STATE:?Exact RelayState from the same login flow}"
curl --fail-with-body -sS -i -b "$COOKIE_FILE" -c "$COOKIE_FILE" -X POST --data-urlencode "SAMLResponse@$SAML_RESPONSE_FILE" --data-urlencode "RelayState=$SAML_RELAY_STATE" "$BASE_URL${endpoint.path}"`;
  const auth = `${base}
: "\${GATEWAY_ADMIN_TOKEN:?Set a global administrator console token}"
COOKIE_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE"' EXIT
CSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)`;
  if (endpoint.method === "GET")
    return `${auth}\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${endpoint.path}"`;
  const version = `\nVERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${endpoint.path}" | jq -er .version)`;
  const body =
    endpoint.method === "DELETE"
      ? `jq -n --argjson version "$VERSION" '{version:$version}'`
      : `: "\${SAML_POLICY_FILE:?JSON file with the complete validated SAML policy and real local user IDs}"
jq -n --argjson version "$VERSION" --slurpfile saml "$SAML_POLICY_FILE" '{version:$version,saml:$saml[0]}'`;
  return `${auth}${version}\n${body} | curl --fail-with-body -sS -X ${endpoint.method} -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL${endpoint.path}"`;
}
