import type { Endpoint } from "./endpointCatalog";
const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;

export function promptPublicExampleFor(
  endpoint: Endpoint,
  origin: string,
): string {
  const setup = `set -eu
BASE_URL=${quote(origin)}
: "\${GATEWAY_API_KEY:?Set GATEWAY_API_KEY to a key of the owning team with ${endpoint.scope}}"
: "\${PROMPT_ID:?Set an existing published prompt ID}"
PROMPT_PATH=$(jq -rn --arg id "$PROMPT_ID" '$id|@uri')`;
  if (endpoint.method === "GET")
    return `${setup}\ncurl --fail-with-body -sS -H "Authorization: Bearer $GATEWAY_API_KEY" "$BASE_URL/v1/prompts/$PROMPT_PATH"`;
  return `${setup}
# Assertion of the current publication, never a draft/history selector.
: "\${PROMPT_REVISION:?Set the reviewed current published revision number}"
: "\${PROMPT_VARIABLES_FILE:?Set a JSON object of string variables for this template}"
jq -e 'type=="object" and all(.[];type=="string")' "$PROMPT_VARIABLES_FILE" >/dev/null
jq -en --argjson revision "$PROMPT_REVISION" '$revision|type=="number" and .>=1 and .<=100 and floor==.' >/dev/null
jq -nc --argjson revision "$PROMPT_REVISION" --slurpfile variables "$PROMPT_VARIABLES_FILE" '{revision:$revision,variables:$variables[0]}' | curl --fail-with-body -sS -X POST -H "Authorization: Bearer $GATEWAY_API_KEY" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/v1/prompts/$PROMPT_PATH/render"`;
}

export function promptExampleFor(endpoint: Endpoint, origin: string): string {
  const token =
    endpoint.method === "GET" ? "GATEWAY_CONSOLE_TOKEN" : "GATEWAY_ADMIN_TOKEN";
  const role =
    endpoint.method === "GET"
      ? "an authorized global admin or opt-in team-scoped console token"
      : "a global administrator console token";
  const setup = `set -eu
BASE_URL=${quote(origin)}
: "\${${token}:?Set ${role}}"
COOKIE_FILE=$(mktemp)
DETAIL_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE" "$DETAIL_FILE"' EXIT
CSRF_TOKEN=$(printf '%s' "$${token}" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)`;
  if (endpoint.path === "/api/v1/admin/prompts")
    return `${setup}\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/prompts?offset=0"`;
  const identify = `
: "\${PROMPT_ID:?Set a reviewed prompt ID}"
PROMPT_PATH=$(jq -rn --arg id "$PROMPT_ID" '$id|@uri')`;
  const versionPath = endpoint.path.endsWith("/{revision}")
    ? `
: "\${PROMPT_REVISION:?Set an existing immutable revision number}"
printf '%s' "$PROMPT_REVISION" | jq -e 'tonumber|.>=1 and .<=100' >/dev/null`
    : "";
  const path = endpoint.path
    .replace("{id}", "$PROMPT_PATH")
    .replace("{revision}", "$PROMPT_REVISION");
  if (endpoint.method === "GET")
    return `${setup}${identify}${versionPath}\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${path}"`;
  const read = `
STATUS=$(curl -sS -b "$COOKIE_FILE" -o "$DETAIL_FILE" -w '%{http_code}' "$BASE_URL/api/v1/admin/prompts/$PROMPT_PATH")
if [ "$STATUS" = 200 ]; then
  PROMPT_VERSION=$(jq -er .entry.version "$DETAIL_FILE")
  BASE_FINGERPRINT=$(jq -r .entry.base_fingerprint "$DETAIL_FILE")
elif [ "$STATUS" = 404 ] && [ '${endpoint.method}' = PUT ]; then
  PROMPT_VERSION=0
  BASE_FINGERPRINT=''
else
  cat "$DETAIL_FILE" >&2
  exit 1
fi`;
  const guard = `--argjson version "$PROMPT_VERSION" --arg base "$BASE_FINGERPRINT"`;
  let payload: string;
  if (endpoint.method === "PUT")
    payload = `
: "\${PROMPT_DEFINITION_FILE:?Set a reviewed JSON definition with a real active team ID and schema_profile flat_strings_v1}"
jq -e --arg id "$PROMPT_ID" '.id==$id and (.team|type=="string")' "$PROMPT_DEFINITION_FILE" >/dev/null
jq -n ${guard} --slurpfile prompt "$PROMPT_DEFINITION_FILE" '{version:$version,expected_base_fingerprint:$base,prompt:$prompt[0]}'`;
  else if (endpoint.path.endsWith("/publish"))
    payload = `
# Review the immutable revision body before publication. Zero explicitly materializes a new YAML base.
: "\${PROMPT_REVISION:?Set a reviewed revision number, or 0 for a new YAML base}"
jq -n ${guard} --argjson revision "$PROMPT_REVISION" '{version:$version,expected_base_fingerprint:$base,revision:$revision}'`;
  else if (endpoint.path.endsWith("/render"))
    payload = `
# This renders the current published template locally; it does not invoke a model.
: "\${PROMPT_VARIABLES_FILE:?Set a JSON object containing only string values; values are not persisted}"
jq -e 'type=="object" and all(.[];type=="string")' "$PROMPT_VARIABLES_FILE" >/dev/null
jq -n ${guard} --slurpfile vars "$PROMPT_VARIABLES_FILE" '{version:$version,expected_base_fingerprint:$base,variables:$vars[0]}'`;
  else
    payload = `
# Reversion unpublishes; a console-only prompt becomes a retained tombstone.
jq -n ${guard} '{version:$version,expected_base_fingerprint:$base}'`;
  return `${setup}${identify}${read}${payload} | curl --fail-with-body -sS -X ${endpoint.method} -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL${path}"`;
}
