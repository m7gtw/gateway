import type { Endpoint } from "./endpointCatalog";
const quote = (v: string) => `'${v.replaceAll("'", "'\\''")}'`;
export function promptDelegationExample(e: Endpoint, origin: string): string {
  const login = `set -eu\nBASE_URL=${quote(origin)}\n: "${"${GATEWAY_ADMIN_TOKEN:?Set GATEWAY_ADMIN_TOKEN to a builtin global administrator token}"}"\nCOOKIE_FILE=$(mktemp)\ntrap 'rm -f "$COOKIE_FILE"' EXIT\nCSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)`;
  const get = `POLICY=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/prompt-delegations")\nprintf '%s' "$POLICY" | jq '{version,base_fingerprint,base_mismatch,declared,effective,enabled,access}'`;
  if (e.method === "GET") return `${login}\n${get}`;
  const body =
    e.method === "PUT"
      ? "'{version,expected_base_fingerprint:.base_fingerprint,prompt_delegations:.effective}'"
      : "'{version,expected_base_fingerprint:.base_fingerprint}'";
  return `${login}\n${get}\n# Review current policy first. PUT below preserves it; enter only actual admitted team IDs when changing rows.\n# Adopt explicitly reviews declared YAML; DELETE restores the adopted base. No content or membership grant is implied.\nprintf '%s' "$POLICY" | jq ${body} | curl --fail-with-body -sS -X ${e.method} -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL${e.path}"\n# Success returns 204. Read current policy before the next edit.`;
}
