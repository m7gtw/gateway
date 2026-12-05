import type { Endpoint } from "./endpointCatalog";
export function ratePolicyExample(
  endpoint: Endpoint,
  origin: string,
): string | null {
  if (!endpoint.path.startsWith("/api/v1/admin/rate-policies/")) return null;
  const quote = (s: string) => `'${s.replaceAll("'", `'\\''`)}'`;
  const login = `BASE_URL=${quote(origin)}
: "${"${GATEWAY_ADMIN_TOKEN:?Set GATEWAY_ADMIN_TOKEN}"}"
COOKIE_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE"' EXIT
CSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)`;
  if (endpoint.method === "GET")
    return `${login}
# V2 reports each request window independently; V1 remains the default for older clients.
curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/rate-policies/status?status_version=2"`;
  const current = `CONTROL_CONFIG=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/config?parameter_catalog_version=14")
CONTROL_VERSION=$(printf '%s' "$CONTROL_CONFIG" | jq -er .version)`;
  if (endpoint.method === "DELETE")
    return `${login}
${current}
printf '%s' "$CONTROL_CONFIG" | jq -r '.rate_policies[] | select(.source=="console") | [.id,.subject,.subject_id] | @tsv'
: "${"${POLICY_ID:?Select a console policy ID from the list above; deleting a declared override restores YAML}"}"
POLICY_PATH=$(printf '%s' "$POLICY_ID" | jq -sRr @uri)
jq -nc --argjson version "$CONTROL_VERSION" '{version:$version}' | curl --fail-with-body -sS -X DELETE -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/rate-policies/$POLICY_PATH"`;
  return `${login}
${current}
# Choose an exact canonical configured alias, never an alias_of or wildcard.
printf '%s' "$CONTROL_CONFIG" | jq -r '.models[] | select((.alias_of // "")=="") | select(.id!="*" and (.id|endswith("/*")|not)) | .id'
: "${"${MODEL_ALIAS:?Select a canonical alias from the list above}"}"
printf '%s' "$CONTROL_CONFIG" | jq -e --arg id "$MODEL_ALIAS" '.models[] | select(.id==$id and (.alias_of // "")=="") | select(.id!="*" and (.id|endswith("/*")|not))' >/dev/null
# An existing ID is replaced with CAS; review before applying. Flags may stage the policy.
POLICY_ID="${"${POLICY_ID:-model-hour}"}"
POLICY_PATH=$(printf '%s' "$POLICY_ID" | jq -sRr @uri)
# For a key×model policy use subject:key_model, a real key ID as subject_id, and model_id:$model.
jq -nc --argjson version "$CONTROL_VERSION" --arg id "$POLICY_ID" --arg model "$MODEL_ALIAS" '{version:$version,policy:{id:$id,subject:"model",subject_id:$model,requests_per_window:60,window:"1h",disabled:false}}' | curl --fail-with-body -sS -X PUT -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/rate-policies/$POLICY_PATH"`;
}
