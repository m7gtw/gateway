import type { Endpoint } from "./endpointCatalog";
const quote = (s: string) => `'${s.replaceAll("'", "'\\''")}'`;
export function customRoleExampleFor(e: Endpoint, origin: string): string {
  const prefix = `set -eu\nBASE_URL=${quote(origin)}\n: "${"${GATEWAY_ADMIN_TOKEN:?Set GATEWAY_ADMIN_TOKEN to a builtin global administrator token}"}"\nCOOKIE_FILE=$(mktemp)\ntrap 'rm -f "$COOKIE_FILE"' EXIT\nCSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)`;
  const fetch = `CATALOG=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/custom-roles")\nprintf '%s' "$CATALOG" | jq '{version,base_fingerprint,base_mismatch,enabled,management_enabled,roles,bindings,permission_catalog}'`;
  if (e.method === "GET") return `${prefix}\n${fetch}`;
  const auth = `-b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json'`;
  let path = e.path,
    extra = "",
    body = `'{version,expected_base_fingerprint:.base_fingerprint}'`;
  if (path.includes("/users/")) {
    path = path.replace("{id}", "$USER_ID");
    extra = `\n# Select an existing named user; refine or paginate if needed.\nUSERS=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/users/page?limit=25")\nprintf '%s' "$USERS" | jq '.items[]|{id,name,role,version}'\n: "${"${USER_ID:?Set USER_ID to the reviewed existing named user}"}"\ncase "$USER_ID" in *[!a-z0-9_]*|"") exit 1;; esac\nUSER=$(printf '%s' "$USERS" | jq -ec --arg id "$USER_ID" '.items[]|select(.id==$id)')`;
    body = `--argjson user "$USER" '{version,expected_base_fingerprint:.base_fingerprint,user_version:$user.version${e.method === "PUT" ? ",role_id:null" : ""}}'`;
    extra +=
      "\n# PUT below explicitly clears the binding; replace null with a reviewed compatible role ID to restrict. DELETE restores YAML.";
  } else if (path.includes("{id}")) {
    path = path.replace("{id}", "$ROLE_ID");
    extra = `\n: "${"${ROLE_ID:?Set ROLE_ID to a reviewed custom role ID from this catalog, or a new valid ID for PUT}"}"\ncase "$ROLE_ID" in *[!a-z0-9_-]*|"") exit 1;; esac`;
    if (e.method === "PUT") {
      extra += `\n: "${"${ROLE_FILE:?Set ROLE_FILE to a complete reviewed role JSON with id/name/base_role/permissions/disabled}"}"`;
      body = `--slurpfile role "$ROLE_FILE" '{version,expected_base_fingerprint:.base_fingerprint,role:$role[0]}'`;
    }
  } else
    extra =
      "\n# Review the full declared YAML role/binding changes before adoption.";
  return `${prefix}\n${fetch}${extra}\nprintf '%s' "$CATALOG" | jq ${body} | curl --fail-with-body -sS -X ${e.method} ${auth} --data-binary @- "$BASE_URL${path}"\n# A successful write returns 204; fetch the catalog again before another edit.`;
}
