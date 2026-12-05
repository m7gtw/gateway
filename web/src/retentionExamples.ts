import type { Endpoint } from "./endpointCatalog";
const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;

export function retentionExampleFor(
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
    return `${setup}\n# Reading policy or preview never executes a purge.\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${endpoint.path}"`;
  const current = `\nCURRENT_POLICY=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/retention")
BASE_FINGERPRINT=$(printf '%s' "$CURRENT_POLICY" | jq -er .base_fingerprint)
POLICY_VERSION=$(printf '%s' "$CURRENT_POLICY" | jq -er .version)
: "\${CONFIRM_DELETE_EXPIRED_METADATA:?Set explicit JSON true to authorize irreversible deletion, or false to preserve}"
printf '%s' "$CONFIRM_DELETE_EXPIRED_METADATA" | jq -e 'type=="boolean"' >/dev/null`;
  const plan =
    endpoint.method === "PUT"
      ? `\n: "\${RETENTION_POLICY_FILE:?Set a reviewed JSON file with retain_days,batch_size,interval; 0 days preserves}"
jq -e 'type=="object" and has("retain_days") and has("batch_size") and has("interval")' "$RETENTION_POLICY_FILE" >/dev/null
jq -n --slurpfile policy "$RETENTION_POLICY_FILE" --arg base "$BASE_FINGERPRINT" --argjson version "$POLICY_VERSION" --argjson confirm "$CONFIRM_DELETE_EXPIRED_METADATA" '{policy:$policy[0],base_fingerprint:$base,version:$version,confirm_delete_expired_metadata:$confirm}'`
      : `\n# Reversion can reactivate a destructive YAML policy. Review CURRENT_POLICY.base first.
jq -n --arg base "$BASE_FINGERPRINT" --argjson version "$POLICY_VERSION" --argjson confirm "$CONFIRM_DELETE_EXPIRED_METADATA" '{base_fingerprint:$base,version:$version,confirm_delete_expired_metadata:$confirm}'`;
  return `${setup}${current}${plan} | curl --fail-with-body -sS -X ${endpoint.method} -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/retention"`;
}
