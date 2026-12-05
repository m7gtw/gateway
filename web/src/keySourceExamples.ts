import type { Endpoint } from "./endpointCatalog";
const quote = (v: string) => `'${v.replaceAll("'", "'\\''")}'`;
export function keySourceExampleFor(endpoint: Endpoint, origin: string) {
  const setup = `set -eu
BASE_URL=${quote(origin)}
: "\${GATEWAY_ADMIN_TOKEN:?Set an authorized console token}"
COOKIE_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE"' EXIT
CSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)
curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/keys" | jq -r '.data[] | [.id,.alias,.source] | @tsv'
: "\${KEY_ID:?Choose an actual authorized key ID from the list}"
KEY_PATH=$(jq -rn --arg id "$KEY_ID" '$id|@uri')
POLICY_URL="$BASE_URL/api/v1/admin/keys/$KEY_PATH/source-cidrs"`;
  if (endpoint.method === "GET")
    return `${setup}\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$POLICY_URL"`;
  return `${setup}
CURRENT_POLICY=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$POLICY_URL")
POLICY_VERSION=$(printf '%s' "$CURRENT_POLICY" | jq -er 'select(.source=="console")|.version')
: "\${SOURCE_CIDRS_FILE:?Set a reviewed JSON array file; [] explicitly removes this key restriction}"
jq -se 'length==1 and (.[0]|type=="array") and (.[0]|all(.[];type=="string"))' "$SOURCE_CIDRS_FILE" >/dev/null
jq -n --slurpfile cidrs "$SOURCE_CIDRS_FILE" --argjson version "$POLICY_VERSION" '{version:$version,allowed_source_cidrs:$cidrs[0]}' | curl --fail-with-body -sS -X PUT -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$POLICY_URL"
# Source enforcement is a separate operator flag; a staged policy grants no access.
curl --fail-with-body -sS -b "$COOKIE_FILE" "$POLICY_URL"`;
}
