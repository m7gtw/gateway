import type { Endpoint } from "./endpointCatalog";
const quote = (v: string) => `'${v.replaceAll("'", "'\\''")}'`;

export function quotaControlExampleFor(
  endpoint: Endpoint,
  origin: string,
): string | null {
  const route = endpoint.path;
  if (
    !/^\/api\/v1\/admin\/quota-(accounts|attributions|alerts|finance)(\/|$)/.test(
      route,
    )
  )
    return null;
  let path = route;
  const setup = `set -eu
BASE_URL=${quote(origin)}
: "\${GATEWAY_ADMIN_TOKEN:?Set an authorized global console token}"
COOKIE_FILE=$(mktemp)
SNAPSHOT=$(mktemp)
trap 'rm -f "$COOKIE_FILE" "$SNAPSHOT"' EXIT
CSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)`;
  let prep = "",
    body = "";
  for (const [placeholder, variable] of [
    ["{id}", "QUOTA_RESOURCE_ID"],
    ["{key_id}", "GATEWAY_KEY_ID"],
  ])
    if (path.includes(placeholder)) {
      prep += `\n: "\${${variable}:?Set an existing authorized resource ID}"\nRESOURCE_ID=$(printf '%s' "$${variable}" | jq -sRr @uri)`;
      path = path.replace(placeholder, "$RESOURCE_ID");
    }
  if (endpoint.method === "GET") {
    if (route.endsWith("/evidence")) {
      prep += `\n: "\${QUOTA_RESERVATION_ID:?Set the internal 32-character reservation ID}"\nRESERVATION_ID=$(printf '%s' "$QUOTA_RESERVATION_ID" | jq -sRr @uri)`;
      path += "?reservation_id=$RESERVATION_ID";
    }
    return `${setup}${prep}\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${path}"`;
  }
  if (route.endsWith("/ack")) body = "printf '{}'";
  else if (route.endsWith("/retention")) {
    prep += `\n: "\${QUOTA_RETAIN_DAYS:?Set reviewed retention days from 32 to 3650}"\ncurl --fail-with-body -sS -b "$COOKIE_FILE" --get --data-urlencode "retain_days=$QUOTA_RETAIN_DAYS" --data-urlencode 'limit=500' "$BASE_URL/api/v1/admin/quota-finance/retention" > "$SNAPSHOT"\n# Review eligible counts and immutable fingerprint before confirming.\n: "\${CONFIRM_LEDGER_FINGERPRINT:?Set the reviewed preview fingerprint}"\n[ "$(jq -er .fingerprint "$SNAPSHOT")" = "$CONFIRM_LEDGER_FINGERPRINT" ]`;
    body = `jq '{preview:.,confirmation:"ARCHIVE_TERMINAL_LEDGER"}' "$SNAPSHOT"`;
  } else {
    prep += `\n: "\${QUOTA_MUTATION_FILE:?Set a reviewed JSON object without version}"\njq -se 'length==1 and (.[0] | type=="object" and (has("version")|not))' "$QUOTA_MUTATION_FILE" >/dev/null`;
    let version = "0";
    if (route.includes("quota-finance")) {
      prep += `\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/quota-finance/report?limit=1" > "$SNAPSHOT"\nCURRENT_VERSION=$(jq -er .version "$SNAPSHOT")`;
      version = "$CURRENT_VERSION";
      if (route.endsWith("/imports") || route.endsWith("/import-native"))
        body = `jq -n --argjson version "$CURRENT_VERSION" --slurpfile statement "$QUOTA_MUTATION_FILE" '{version:$version,statement:$statement[0]}'`;
    } else if (endpoint.method === "PUT") {
      const collection = route.includes("quota-accounts")
        ? "quota-accounts"
        : "quota-attributions";
      const field = collection === "quota-accounts" ? "id" : "key_id";
      const variable = field === "id" ? "QUOTA_RESOURCE_ID" : "GATEWAY_KEY_ID";
      prep += `\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/${collection}" > "$SNAPSHOT"\nCURRENT_VERSION=$(jq -er --arg id "$${variable}" '[.items[]|select(.${field}==$id)|.version] | if length==1 then .[0] else ${field === "key_id" ? 'if length==0 then 0 else error("Ambiguous attribution") end' : 'error("Account not found or ambiguous")'} end' "$SNAPSHOT")`;
      version = "$CURRENT_VERSION";
    }
    if (!body)
      body = `jq --argjson version "${version}" '. + {version:$version}' "$QUOTA_MUTATION_FILE"`;
  }
  return `${setup}${prep}\n${body} | curl --fail-with-body -sS -X ${endpoint.method} -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL${path}"`;
}
