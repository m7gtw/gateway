import type { Endpoint } from "./endpointCatalog";
const quote = (v: string) => `'${v.replaceAll("'", "'\\''")}'`;
export function resilienceExampleFor(e: Endpoint, origin: string): string {
  const login = `set -eu\nBASE_URL=${quote(origin)}\n: "${"${GATEWAY_ADMIN_TOKEN:?Set GATEWAY_ADMIN_TOKEN to an authorized console token}"}"\nCOOKIE_FILE=$(mktemp)\ntrap 'rm -f "$COOKIE_FILE"' EXIT\nCSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)`;
  if (e.method === "GET")
    return `${login}\n# V2 distinguishes configured policy from endpoint observations and shared admissions.\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${e.path}?version=2"`;
  const version = `VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/resiliency?version=2" | jq -er .version)`;
  if (e.method === "DELETE")
    return `${login}\n${version}\njq -n --argjson version "$VERSION" '{version:$version}' | curl --fail-with-body -sS -X DELETE -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/resiliency"`;
  return `${login}\n${version}\n: "${"${RESILIENCY_FILE:?Set a local JSON policy file containing explicit circuit settings and optional health/shared/state settings}"}"\n# Omitted new blocks/scalars retain the current policy; null clears to defaults.\njq -n --argjson version "$VERSION" --slurpfile policy "$RESILIENCY_FILE" '{version:$version,resiliency:$policy[0]}' | curl --fail-with-body -sS -X PUT -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/resiliency"`;
}
