import type { Endpoint } from "./endpointCatalog";
const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;

// These examples read the live entity version; no control-plane version or
// hard-coded team identity is substituted into an entitlement mutation.
export function entitlementExampleFor(
  endpoint: Endpoint,
  origin: string,
): string {
  const setup = `set -eu
BASE_URL=${quote(origin)}
: "\${GATEWAY_ADMIN_TOKEN:?Set a global administrator console token}"
COOKIE_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE"' EXIT
CSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)`;
  if (endpoint.method === "GET")
    return (
      setup +
      '\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/entitlements"'
    );
  const plan = endpoint.path.endsWith("/plans");
  const organization = endpoint.path.endsWith("/organizations");
  const id = plan ? "PLAN_ID" : organization ? "ORGANIZATION_ID" : "TEAM_ID";
  const collection = plan
    ? "plans"
    : organization
      ? "organization_bindings"
      : "team_bindings";
  const field = plan ? "id" : organization ? "organization_id" : "team_id";
  const catalog = `\nCATALOG=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/entitlements")
BASE_FINGERPRINT=$(printf '%s' "$CATALOG" | jq -er .base_fingerprint)
: "\${${id}:?Select an explicit ${plan ? "plan ID" : organization ? "existing active organization ID" : "existing active team ID"}}"
ENTITY_VERSION=$(printf '%s' "$CATALOG" | jq -r --arg id "$${id}" '[.${collection}[]? | select(.${field}==$id) | .version] | first // 0')`;
  let body: string;
  let selection = "";
  if (endpoint.method === "DELETE") {
    selection = `\nprintf '%s' "$CATALOG" | jq -e --arg id "$${id}" '.${collection}[]? | select(.${field}==$id and .source=="console")' >/dev/null`;
    body = `jq -n --arg id "$${id}" --arg base "$BASE_FINGERPRINT" --argjson version "$ENTITY_VERSION" '{${field}:$id,base_fingerprint:$base,version:$version}'`;
  } else if (plan) {
    selection =
      '\n: "${PLAN_FILE:?Set a reviewed JSON file with id,name,rights,disabled; no rights are granted implicitly}"\njq -e --arg id "$PLAN_ID" \'type=="object" and .id==$id\' "$PLAN_FILE" >/dev/null';
    body = `jq -n --slurpfile plan "$PLAN_FILE" --arg base "$BASE_FINGERPRINT" --argjson version "$ENTITY_VERSION" '{plan:$plan[0],base_fingerprint:$base,version:$version}'`;
  } else {
    selection = `\nDIRECTORY=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/${organization ? "organizations" : "teams"}")
printf '%s' "$DIRECTORY" | jq -r '.data[] | [.id,.name] | @tsv'
printf '%s' "$DIRECTORY" | jq -e --arg id "$${id}" '.data[] | select(.id==$id)' >/dev/null
: "\${PLAN_ID:?Choose an existing enabled plan ID from CATALOG}"
printf '%s' "$CATALOG" | jq -e --arg id "$PLAN_ID" '.plans[] | select(.id==$id and .source!="none" and .disabled==false)' >/dev/null`;
    body = `jq -n --arg entity "$${id}" --arg plan "$PLAN_ID" --arg base "$BASE_FINGERPRINT" --argjson version "$ENTITY_VERSION" '{binding:{${field}:$entity,plan_id:$plan,disabled:false},base_fingerprint:$base,version:$version}'`;
  }
  return `${setup}${catalog}${selection}\n${body} | curl --fail-with-body -sS -X ${endpoint.method} -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL${endpoint.path}"`;
}
