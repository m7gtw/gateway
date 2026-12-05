import type { Endpoint } from "./endpointCatalog";

const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;

export function skillExampleFor(endpoint: Endpoint, origin: string): string {
  const read = endpoint.method === "GET";
  const token = read ? "GATEWAY_CONSOLE_TOKEN" : "GATEWAY_ADMIN_TOKEN";
  const setup = `set -eu
BASE_URL=${quote(origin)}
: "\${${token}:?Set an authorized ${read ? "console" : "global administrator"} token}"
COOKIE_FILE=$(mktemp)
DETAIL_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE" "$DETAIL_FILE"' EXIT
CSRF_TOKEN=$(printf '%s' "$${token}" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)`;
  if (endpoint.path === "/api/v1/admin/skills")
    return `${setup}\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/skills?limit=25&offset=0"`;
  const identify = `
: "\${SKILL_ID:?Set a reviewed skill ID}"
SKILL_PATH=$(jq -rn --arg id "$SKILL_ID" '$id|@uri')`;
  const revision = endpoint.path.endsWith("/{revision}")
    ? `
: "\${SKILL_REVISION:?Set an authorized immutable revision number}"
printf '%s' "$SKILL_REVISION" | jq -Re 'test("^(0|[1-9][0-9]{0,2})$") and (tonumber<=100)' >/dev/null`
    : "";
  const path = endpoint.path
    .replace("{id}", "$SKILL_PATH")
    .replace("{revision}", "$SKILL_REVISION");
  if (read) {
    const output = endpoint.path.endsWith("/bundle")
      ? ' --output "${SKILL_BUNDLE_FILE:?Set a local JSON destination path}"'
      : "";
    return `${setup}${identify}${revision}\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${path}"${output}`;
  }
  const current = `
STATUS=$(curl -sS -b "$COOKIE_FILE" -o "$DETAIL_FILE" -w '%{http_code}' "$BASE_URL/api/v1/admin/skills/$SKILL_PATH")
if [ "$STATUS" = 200 ]; then
  SKILL_VERSION=$(jq -er .entry.version "$DETAIL_FILE")
  BASE_FINGERPRINT=$(jq -r .entry.current_base_fingerprint "$DETAIL_FILE")
elif [ "$STATUS" = 404 ] && [ '${endpoint.method}' = PUT ]; then
  SKILL_VERSION=0
  BASE_FINGERPRINT=''
else
  cat "$DETAIL_FILE" >&2
  exit 1
fi`;
  const guard =
    '--argjson version "$SKILL_VERSION" --arg base "$BASE_FINGERPRINT"';
  let payload: string;
  if (endpoint.method === "PUT")
    payload = `
: "\${SKILL_DEFINITION_FILE:?Set a reviewed JSON definition with active owner/grant teams, published=false and SKILL.md}"
jq -e --arg id "$SKILL_ID" '.id==$id and .published==false and (.team|type=="string")' "$SKILL_DEFINITION_FILE" >/dev/null
jq -n ${guard} --slurpfile skill "$SKILL_DEFINITION_FILE" '{version:$version,base_fingerprint:$base,skill:$skill[0]}'`;
  else if (endpoint.path.endsWith("/publish"))
    payload = `
# Inspect the immutable revision content and team grants before publication.
: "\${SKILL_REVISION:?Set a reviewed revision number, or 0 for a declared YAML base}"
jq -n ${guard} --argjson revision "$SKILL_REVISION" '{version:$version,base_fingerprint:$base,revision:$revision}'`;
  else
    payload = `
: "\${SKILL_REMOVE_MODE:?Set disable or revert after reviewing its effect}"
case "$SKILL_REMOVE_MODE" in disable|revert) ;; *) echo 'Invalid mode' >&2; exit 1;; esac
jq -n ${guard} --arg mode "$SKILL_REMOVE_MODE" '{version:$version,base_fingerprint:$base,mode:$mode}'`;
  return `${setup}${identify}${current}${payload} | curl --fail-with-body -sS -X ${endpoint.method} -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL${path}"`;
}
