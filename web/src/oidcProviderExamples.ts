import type { Endpoint } from "./endpointCatalog";
const quote = (v: string) => `'${v.replaceAll("'", "'\\''")}'`;
export function oidcProviderExample(e: Endpoint, origin: string): string {
  const base = `set -eu\nBASE_URL=${quote(origin)}`;
  if (e.path.includes("/auth/oidc/{id}/")) {
    const discover = `${base}\nPROVIDERS=$(curl --fail-with-body -sS "$BASE_URL/api/v1/admin/auth/providers")\nPROVIDER_ID=$(printf '%s' "$PROVIDERS" | jq -er '[.providers[] | select(.id != "oidc" and .id != "saml")][0].id // error("No enabled named OIDC provider")')`;
    if (e.path.endsWith("/start"))
      return `${discover}\n# Open this URL in the browser. It creates a browser-bound state/PKCE flow.\nprintf '%s\\n' "$BASE_URL/api/v1/admin/auth/oidc/$PROVIDER_ID/start"`;
    if (e.path.endsWith("/callback"))
      return `${discover}\n# The IdP redirects the SAME browser to this callback with its one-use code/state.\n# Do not construct, replay or paste another provider's callback parameters.\nprintf '%s\\n' "$BASE_URL/api/v1/admin/auth/oidc/$PROVIDER_ID/callback"`;
    return `${discover}\n: "${"${OIDC_LOGOUT_TOKEN:?Set OIDC_LOGOUT_TOKEN to an authentic IdP-signed logout token for the selected provider}"}"\nprintf '%s' "$OIDC_LOGOUT_TOKEN" | jq -Rjs '"logout_token=" + @uri' | curl --fail-with-body -sS -X POST -H 'Content-Type: application/x-www-form-urlencoded' --data-binary @- "$BASE_URL/api/v1/admin/auth/oidc/$PROVIDER_ID/backchannel-logout"`;
  }
  const login = `${base}\n: "${"${GATEWAY_ADMIN_TOKEN:?Set GATEWAY_ADMIN_TOKEN to a builtin global administrator token}"}"\nCOOKIE_FILE=$(mktemp)\ntrap 'rm -f "$COOKIE_FILE"' EXIT\nCSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)\nCATALOG=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/oidc-providers")`;
  if (e.path.endsWith("oidc-providers"))
    return `${login}\nprintf '%s' "$CATALOG" | jq .`;
  if (e.path.endsWith("/adopt-base"))
    return `${login}\n# Review all declared policies, configured trust and drift before adopting YAML.\nprintf '%s' "$CATALOG" | jq '{version,base_fingerprint,base_mismatch,items}'\nprintf '%s' "$CATALOG" | jq '{version,expected_base_fingerprint:.base_fingerprint}' | curl --fail-with-body -sS -X POST -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/oidc-providers/adopt-base"`;
  const select = `\nPROVIDER_ID=$(printf '%s' "$CATALOG" | jq -er '.items[0].id // error("Declare a named provider in YAML and restart first")')`;
  if (e.method === "GET")
    return `${login}${select}\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/oidc-providers/$PROVIDER_ID" | jq .`;
  return `${login}${select}\n# Review before changing. PUT below preserves the current effective access policy.\n# Trust/secret references cannot be changed here. DELETE reverts only the override.\nprintf '%s' "$CATALOG" | jq --arg id "$PROVIDER_ID" '${e.method === "PUT" ? "{version,expected_base_fingerprint:.base_fingerprint,provider:(.items[] | select(.id==$id) | .effective)}" : "{version,expected_base_fingerprint:.base_fingerprint}"}' | curl --fail-with-body -sS -X ${e.method} -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/oidc-providers/$PROVIDER_ID"\n# Success returns 204. GET the catalog before another edit.`;
}
