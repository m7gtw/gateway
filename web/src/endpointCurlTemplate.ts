import {
  consoleLogin,
  endpointExampleOrigin,
  shellQuote as quote,
} from "./consoleCurl.ts";
import type { Endpoint } from "./endpointCatalog.ts";
import { endpointExampleTokens as tokens } from "./endpointExampleTokens.ts";

// Assemble the default recipe into the on-demand catalog. The console only
// substitutes values known when a reader opens the API reference.
export function endpointCurlTemplate(endpoint: Endpoint): string {
  const providerCreate =
    endpoint.method === "PUT" &&
    endpoint.path === "/api/v1/admin/providers/{id}";
  const identityDetail =
    /^\/api\/v1\/admin\/(keys|teams|users)\/\{id\}\/detail$/.exec(
      endpoint.path,
    );
  const keyCreate =
    endpoint.method === "POST" && endpoint.path === "/api/v1/admin/keys";
  const workloadCreate =
    endpoint.method === "POST" && endpoint.path === "/api/v1/admin/workloads";
  const workloadItem = endpoint.path.startsWith("/api/v1/admin/workloads/{id}");
  const workloadUpdate =
    workloadItem &&
    endpoint.method === "PUT" &&
    endpoint.path === "/api/v1/admin/workloads/{id}";
  const keyOwner = endpoint.path === "/api/v1/admin/keys/{id}/owner";
  const invitationCreate =
    endpoint.method === "POST" && endpoint.path === "/api/v1/admin/invitations";
  const invitationRevoke = endpoint.path === "/api/v1/admin/invitations/{id}";
  const invitationAccept = endpoint.path === "/api/v1/admin/invitations/accept";
  const bulkUsers = endpoint.path === "/api/v1/admin/users/bulk";
  const cacheBackendWrite =
    endpoint.method === "PUT" &&
    endpoint.path === "/api/v1/admin/cache-backend";
  const alertChannelWrite =
    endpoint.method === "PUT" &&
    endpoint.path === "/api/v1/admin/alert-channels/{id}";
  const alertRetry = endpoint.path.endsWith("/{channel}/{alert}/retry");
  const mcpTeamCredential =
    endpoint.method === "PUT" && endpoint.path.endsWith("/credentials/{team}");
  const rateCreate =
    endpoint.method === "PUT" &&
    endpoint.path === "/api/v1/admin/rate-policies/{id}";
  const userUpdate =
    endpoint.method === "PUT" && endpoint.path === "/api/v1/admin/users/{id}";
  const teamUpdate =
    endpoint.method === "PUT" && endpoint.path === "/api/v1/admin/teams/{id}";
  const teamPolicy = endpoint.path === "/api/v1/admin/teams/{id}/policy";
  const keyLifecycle = endpoint.feature === "key_rotation";
  const jwtBinding = endpoint.path === "/api/v1/admin/jwt-bindings";
  const jwtWrite = jwtBinding && endpoint.method !== "GET";
  const oidcLogout = Boolean(endpoint.urlEncoded);
  const scim = endpoint.path.startsWith("/scim/");
  const mcpExecution = endpoint.feature === "mcp_execution";
  const mcpCall = mcpExecution && endpoint.method === "POST";
  const keyRotate = keyLifecycle && endpoint.path.endsWith("/rotate");
  const keyRetire = keyLifecycle && endpoint.path.endsWith("/retire");
  const priceRevision = endpoint.path.endsWith("/price-book/history/{version}");
  const priceReplace =
    endpoint.method === "PUT" && endpoint.path === "/api/v1/admin/price-book";
  const versioned =
    typeof endpoint.body?.version === "number" &&
    !keyLifecycle &&
    !jwtBinding &&
    !priceReplace &&
    !userUpdate &&
    !teamUpdate &&
    !teamPolicy &&
    !workloadUpdate &&
    !keyOwner &&
    !cacheBackendWrite &&
    !alertChannelWrite;
  const destinationReplace =
    endpoint.path === "/api/v1/admin/log-destination-policy" &&
    endpoint.method === "PUT";
  const route = endpoint.path
    .replace("{version}", "$PRICE_REVISION")
    .replace("{agent_id}", "$AGENT_ID")
    .replace("{credential_id}", "$CREDENTIAL_ID")
    .replace("{channel}", "$ALERT_CHANNEL_ID")
    .replace("{team}", "$TEAM_ID")
    .replace("{alert}", "$ALERT_ID")
    .replace("{item_id}", "$ITEM_ID")
    .replace("{file_id}", "$CONTAINER_FILE_ID")
    .replace("{model}", tokens.routeModel)
    .replace(
      "{id}",
      identityDetail
        ? "$IDENTITY_ID"
        : endpoint.path.startsWith("/v1/conversations/")
          ? "$CONVERSATION_ID"
          : endpoint.path.includes("/interactions/")
            ? "$INTERACTION_ID"
            : endpoint.path.includes("/containers/")
              ? "$CONTAINER_ID"
              : endpoint.path.includes("/requests/")
                ? "<request-id>"
                : endpoint.path.includes("/models/")
                  ? tokens.pathModel
                  : endpoint.path.includes("/providers/")
                    ? "deepinfra"
                    : endpoint.path.includes("/rate-policies/")
                      ? "team-rpm"
                      : endpoint.path.includes("/mcp/servers/")
                        ? mcpExecution
                          ? "$MCP_SERVER_ID"
                          : "knowledge-base"
                        : endpoint.path.includes("/teams/")
                          ? teamUpdate || teamPolicy
                            ? "$TEAM_ID"
                            : "<team-id>"
                          : endpoint.path.includes("/users/")
                            ? userUpdate
                              ? "$USER_ID"
                              : "<user-id>"
                            : endpoint.path.includes("/workloads/")
                              ? "$WORKLOAD_ID"
                              : invitationRevoke
                                ? "$INVITATION_ID"
                                : endpoint.path.includes("/access-groups/")
                                  ? "chat-models"
                                  : endpoint.path.includes("/alert-channels/")
                                    ? "finance-slack"
                                    : endpoint.path.includes("/guardrails/")
                                      ? "pii-mask"
                                      : endpoint.path.includes("/sessions/")
                                        ? "$SESSION_ID"
                                        : keyLifecycle || keyOwner
                                          ? "$KEY_ID"
                                          : "<managed-key-id>",
    );
  const base = `BASE_URL=${quote(endpointExampleOrigin)}`;
  const args = [
    `curl --fail-with-body -sS -X ${endpoint.method} "\$BASE_URL${route}${endpoint.query ? `?${endpoint.query}` : ""}"`,
  ];
  const admin = endpoint.category === "Control plane";
  if (admin && endpoint.path !== "/api/v1/admin/login" && !endpoint.publicAuth)
    args.push(`  -b "\$COOKIE_FILE"`);
  if (endpoint.path === "/api/v1/admin/auth/oidc/start")
    args.push(`  -i -c "\$COOKIE_FILE"`);
  if (endpoint.path === "/api/v1/admin/auth/oidc/callback")
    args.push(`  -i -b "\$COOKIE_FILE"`);
  if (
    admin &&
    !endpoint.publicAuth &&
    endpoint.method !== "GET" &&
    endpoint.path !== "/api/v1/admin/login"
  )
    args.push(`  -H "X-CSRF-Token: \$CSRF_TOKEN"`);
  if (endpoint.category === "Inference")
    args.push(`  -H "Authorization: Bearer \$GATEWAY_API_KEY"`);
  if (scim) args.push(`  -H "Authorization: Bearer \$GATEWAY_SCIM_TOKEN"`);
  if (endpoint.multipart)
    args.push(
      `  -F ${quote(`model=${tokens.shellModel}`)}`,
      `  -F 'file=@audio.wav'`,
    );
  else if (endpoint.body) {
    args.push(
      `  -H 'Content-Type: ${oidcLogout ? "application/x-www-form-urlencoded" : "application/json"}'`,
    );
    const body = JSON.stringify({
      ...endpoint.body,
      ...(typeof endpoint.body.version === "number"
        ? { version: tokens.version }
        : {}),
    })
      .replaceAll(JSON.stringify(tokens.version), tokens.version)
      .replaceAll("$MODEL", tokens.jsonModel)
      .replaceAll("$PROVIDER", tokens.jsonProvider);
    if (
      endpoint.path === "/api/v1/admin/login" ||
      providerCreate ||
      oidcLogout ||
      cacheBackendWrite ||
      alertChannelWrite ||
      mcpTeamCredential ||
      invitationAccept
    )
      args.push(`  --data-binary @-`);
    else if (invitationCreate)
      args.push(
        `  --data-raw "$(jq -nc --arg team "$TEAM_ID" '{name:"Alice Example",role:"team_viewer",team_ids:[$team],expires_in_hours:72}')"`,
      );
    else if (bulkUsers)
      args.push(
        `  --data-raw "$(jq -nc --arg team "$TEAM_ID" '{dry_run:true,expires_in_hours:72,rows:[{name:"Alice Example",role:"team_viewer",team_ids:[$team]}]}')"`,
      );
    else if (workloadCreate)
      args.push(
        `  --data-raw "$(jq -nc --arg team "$TEAM_ID" '{team:$team,name:"Invoice agent",description:""}')"`,
      );
    else if (workloadUpdate)
      args.push(
        `  --data-raw "$(jq -nc --argjson version "$WORKLOAD_VERSION" '{version:$version,name:"Invoice agent",description:"",disabled:false}')"`,
      );
    else if (keyOwner)
      args.push(
        `  --data-raw "$(jq -nc --argjson version "$KEY_OWNER_VERSION" --arg user "$OWNER_USER_ID" '{version:$version,owner:{kind:"user",id:$user}}')"`,
      );
    else if (jwtWrite)
      args.push(
        endpoint.method === "PUT"
          ? `  --data-raw "$(jq -nc --arg subject "$JWT_SUBJECT" --arg key "$KEY_ID" --arg fingerprint "$JWT_TRUST_FINGERPRINT" --argjson version "$JWT_BINDING_VERSION" '{subject:$subject,key_id:$key,disabled:false,trust_fingerprint:$fingerprint,version:$version}')"`
          : `  --data-raw "$(jq -nc --arg subject "$JWT_SUBJECT" --arg fingerprint "$JWT_TRUST_FINGERPRINT" --argjson version "$JWT_BINDING_VERSION" '{subject:$subject,trust_fingerprint:$fingerprint,version:$version}')"`,
      );
    else if (mcpCall)
      args.push(
        `  --data-raw "$(jq -nc --arg name "$MCP_TOOL_NAME" --slurpfile arguments "$MCP_ARGUMENTS_FILE" '{name:$name,arguments:$arguments[0]}')"`,
      );
    else if (priceReplace) args.push(`  --data-binary "@$PRICE_BOOK_FILE"`);
    else if (keyRotate)
      args.push(
        `  --data-raw "$(jq -nc --argjson version "$KEY_CREDENTIAL_VERSION" '{version:$version,overlap_seconds:300,expires_at:null}')"`,
      );
    else if (keyRetire)
      args.push(
        `  --data-raw "$(jq -nc --argjson version "$KEY_CREDENTIAL_VERSION" '{version:$version}')"`,
      );
    else if (userUpdate)
      args.push(
        `  --data-raw "$(jq -nc --argjson version "$USER_VERSION" '{version:$version,name:"Alice Example",role:"viewer"}')"`,
      );
    else if (teamUpdate)
      args.push(
        `  --data-raw "$(jq -nc --argjson version "$TEAM_VERSION" '{version:$version,name:"Platform engineering"}')"`,
      );
    else if (teamPolicy && endpoint.method === "PUT")
      args.push(
        `  --data-raw "$(jq -nc --argjson version "$TEAM_VERSION" --arg model "$MODEL_ALIAS" '{version:$version,allowed_models:[$model],scopes:["route:models","route:chat"]}')"`,
      );
    else if (teamPolicy)
      args.push(
        `  --data-raw "$(jq -nc --argjson version "$TEAM_VERSION" '{version:$version}')"`,
      );
    else if (rateCreate)
      args.push(
        `  --data-raw "$(jq -nc --arg team "$TEAM_ID" --argjson version "$CONTROL_VERSION" '{version:$version,policy:{id:"team-rpm",subject:"team",subject_id:$team,rpm:60,disabled:false}}')"`,
      );
    else if (keyCreate)
      args.push(
        `  --data-raw "$(jq -nc --arg team "$TEAM_ID" --arg model "$MODEL_ALIAS" '{alias:"example-chat",kind:"virtual",principal:"example-app",team:$team,allowed_models:[$model],scopes:["route:models","route:chat"]}')"`,
      );
    else if (destinationReplace)
      args.push(
        `  --data-raw "$(jq -nc --argjson version "$CONTROL_VERSION" --arg template "$TEMPLATE_ID" '{version:$version,destinations:[{id:"console-export",template_id:$template,flush_seconds:10,max_batch:500,prefix:"gateway",service:"m7gtw"}]}')"`,
      );
    else if (versioned)
      args.push(
        `  --data-raw "$(printf '%s' ${quote(body)} | jq -c --argjson version "$CONTROL_VERSION" '.version=$version')"`,
      );
    else args.push(`  --data-raw ${quote(body)}`);
  }
  if (endpoint.output) args.push(`  --output ${quote(endpoint.output)}`);
  const payload =
    endpoint.path === "/api/v1/admin/login"
      ? `printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | `
      : invitationAccept
        ? `printf '%s' "$INVITATION_TOKEN" | jq -Rs '{token:.}' | `
        : cacheBackendWrite
          ? `printf '%s' "$CACHE_REDIS_URL" | jq -Rs --argjson version "$CONTROL_VERSION" '{version:$version,backend:"redis",namespace:"gateway_production",tls_enabled:true,url:.}' | `
          : mcpTeamCredential
            ? `printf '%s' "$MCP_TEAM_CREDENTIAL" | jq -Rs '{credential:.}' | `
            : alertChannelWrite
              ? `printf '%s' "$ALERT_WEBHOOK_URL" | jq -Rs --argjson version "$CONTROL_VERSION" '{version:$version,channel:{id:"finance-slack",name:"Finance Slack",kind:"slack",events:["quota_budget_threshold"],disabled:false},url:.}' | `
              : providerCreate
                ? `printf '%s' "$PROVIDER_API_KEY" | jq -Rs --argjson version "$CONTROL_VERSION" '{version:$version,provider:{id:"deepinfra",protocol:"openai",base_url:"https://api.deepinfra.com/v1/openai"},secret:.}' | `
                : oidcLogout
                  ? `printf '%s' "$OIDC_LOGOUT_TOKEN" | jq -sRr '"logout_token="+@uri' | `
                  : "";
  const command = payload + args.join(" \\\n");
  if (endpoint.publicAuth) {
    const cookie = oidcLogout
      ? ': "${OIDC_LOGOUT_TOKEN:?Use a signed IdP logout assertion matching boot trust}"\n'
      : scim
        ? ': "${GATEWAY_SCIM_TOKEN:?Set the provisioning token configured for the identity provider}"\n'
        : invitationAccept
          ? ': "${INVITATION_TOKEN:?Use the invitation token from the link fragment}"\n'
          : endpoint.path.endsWith("/start")
            ? "COOKIE_FILE=$(mktemp)\n# Complete SSO in the browser; preserve its flow cookie for the callback.\n"
            : endpoint.path.endsWith("/callback")
              ? '# Callback is issued by the identity provider, with the matching browser flow cookie.\n: "${COOKIE_FILE:?Use the SSO flow cookie jar}"\n'
              : "";
    return `${base}\n${cookie}${command}`;
  }
  if (!admin || endpoint.path === "/api/v1/admin/login") {
    const required = admin
      ? `: "${"${GATEWAY_ADMIN_TOKEN:?Set GATEWAY_ADMIN_TOKEN}"}"\n`
      : `: "${"${GATEWAY_API_KEY:?Set GATEWAY_API_KEY}"}"\n`;
    const mcpSetup = mcpExecution
      ? `: "${"${MCP_SERVER_ID:?Set MCP_SERVER_ID from authorized registry discovery}"}"\n${mcpCall ? `: "${"${MCP_TOOL_NAME:?Select a tool returned by tools discovery}"}"\n: "${"${MCP_ARGUMENTS_FILE:?Set a local JSON object file matching the discovered schema}"}"\n` : ""}`
      : "";
    const targetSetup = endpoint.path.includes("{agent_id}")
      ? `: "\${AGENT_ID:?Set an authorized agent ID from GET /v1/agents}"\n`
      : endpoint.path.includes("/interactions/{id}")
        ? `: "\${INTERACTION_ID:?Set the interaction ID returned by the gateway}"\n`
        : "";
    return `${base}\n${required}${mcpSetup}${targetSetup}${command}`;
  }
  const login = `COOKIE_FILE=$(mktemp)\n${consoleLogin("GATEWAY_ADMIN_TOKEN", "-r")}`;
  const control = [
    identityDetail
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/${identityDetail[1]}/page?limit=25&sort=name&order=asc" | jq -r '.items[] | [.id, (.alias // .name)] | @tsv'\n# Select an authorized ID from the page; refine filters or paginate if needed.\n: "${"${IDENTITY_ID:?Set IDENTITY_ID to the selected identity ID}"}"\ncase "$IDENTITY_ID" in *[!a-z0-9_-]*|"") echo 'Invalid identity ID' >&2; exit 1;; esac`
      : "",
    jwtWrite
      ? `: "${"${JWT_SUBJECT:?Set an explicit trusted workload subject}"}"\nJWT_BINDINGS=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/jwt-bindings")\nJWT_TRUST_FINGERPRINT=$(printf '%s' "$JWT_BINDINGS" | jq -r .trust_fingerprint)\nJWT_BINDING_VERSION=$(printf '%s' "$JWT_BINDINGS" | jq -r --arg subject "$JWT_SUBJECT" '[.items[] | select(.subject==$subject) | .version] | first // 0')${endpoint.method === "PUT" ? `\n: "${"${KEY_ID:?Set KEY_ID to an existing active managed identity}"}"` : ""}`
      : "",

    priceReplace
      ? `PRICE_BOOK_FILE=$(mktemp)\ncurl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/price-book" | jq '{version,prices}' > "$PRICE_BOOK_FILE"\n# Review or edit PRICE_BOOK_FILE before applying; without edits this preserves current rates.`
      : "",
    keyLifecycle
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/keys" | jq -r '.data[] | [.id,.alias] | @tsv'\n: "${"${KEY_ID:?Set KEY_ID to a managed key ID from the list above}"}"\nKEY_CREDENTIAL_VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/keys/$KEY_ID/credentials" | jq -r .version)${keyRetire ? `\n: "${"${CREDENTIAL_ID:?Set CREDENTIAL_ID to an old credential from history}"}"` : ""}`
      : "",
    priceRevision
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/price-book/history" | jq '.items[] | {version,at,source}'\n: "${"${PRICE_REVISION:?Set PRICE_REVISION to a preserved revision}"}"`
      : "",
    providerCreate ? `: "${"${PROVIDER_API_KEY:?Set PROVIDER_API_KEY}"}"` : "",
    cacheBackendWrite
      ? `: "${"${CACHE_REDIS_URL:?Set CACHE_REDIS_URL to rediss://user:password@host:port/db}"}"`
      : "",
    alertChannelWrite
      ? `: "${"${ALERT_WEBHOOK_URL:?Set ALERT_WEBHOOK_URL to the https webhook URL (a secret)}"}"`
      : "",
    endpoint.path === "/api/v1/admin/sessions/{id}"
      ? `: "${"${SESSION_ID:?Set SESSION_ID to an X-Gateway-Session-Id value}"}"`
      : "",
    endpoint.path.includes("/credentials/{team}")
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/teams" | jq -r '.data[] | [.id,.name] | @tsv'\n: "${"${TEAM_ID:?Set TEAM_ID to an active team ID from the list above}"}"${mcpTeamCredential ? `\n: "${"${MCP_TEAM_CREDENTIAL:?Set MCP_TEAM_CREDENTIAL (a secret, read from stdin)}"}"` : ""}`
      : "",
    alertRetry
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/alert-deliveries?status=failed&limit=50" | jq -r '.items[] | [.channel_id,.alert_id,.last_error_class] | @tsv'\n: "${"${ALERT_CHANNEL_ID:?Set ALERT_CHANNEL_ID from the failed list above}"}"\n: "${"${ALERT_ID:?Set ALERT_ID from the failed list above}"}"`
      : "",
    invitationCreate || bulkUsers
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/teams" | jq -r '.data[] | [.id,.name] | @tsv'\n: "${"${TEAM_ID:?Set TEAM_ID to an active team ID from the list above}"}"`
      : "",
    invitationRevoke
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/invitations" | jq -r '.data[] | [.id,.name,.status] | @tsv'\n: "${"${INVITATION_ID:?Set INVITATION_ID to a pending invitation from the list above}"}"`
      : "",
    workloadCreate
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/teams" | jq -r '.data[] | [.id,.name] | @tsv'\n: "${"${TEAM_ID:?Set TEAM_ID to an active team ID from the list above}"}"`
      : "",
    workloadItem
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/workloads?status=all&limit=100" | jq -r '.items[] | [.id,.name,.team,.version] | @tsv'\n: "${"${WORKLOAD_ID:?Set WORKLOAD_ID to a workload ID from the list above}"}"${workloadUpdate ? `\nWORKLOAD_VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/workloads/$WORKLOAD_ID" | jq -r .workload.version)` : ""}`
      : "",
    keyOwner
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/keys" | jq -r '.data[] | select(.source=="console") | [.id,.alias,.team,(.owner_version // 0)] | @tsv'\n: "${"${KEY_ID:?Set KEY_ID to a managed key ID from the list above}"}"\n: "${"${OWNER_USER_ID:?Set OWNER_USER_ID to an active console user allowed in the key team}"}"\nKEY_OWNER_VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/keys" | jq -r --arg id "$KEY_ID" '.data[] | select(.id==$id) | (.owner_version // 0)')`
      : "",
    destinationReplace
      ? `TEMPLATE_ID=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/log-destination-policy" | jq -er '.templates[0].id // empty')\n: "${"${TEMPLATE_ID:?Declare an operator YAML log destination template before using this example}"}"`
      : "",
    versioned || cacheBackendWrite || alertChannelWrite
      ? `CONTROL_VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/config" | jq -r .version)`
      : "",
    keyCreate
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/teams" | jq -r '.data[] | [.id,.name] | @tsv'\n: "${"${TEAM_ID:?Set TEAM_ID to an active team ID from the list above}"}"\nMODEL_ALIAS=${quote(tokens.shellModel)}`
      : "",
    rateCreate
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/teams" | jq -r '.data[] | [.id,.name] | @tsv'\n: "${"${TEAM_ID:?Set TEAM_ID to an active team ID from the list above}"}"`
      : "",
    userUpdate
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/users" | jq -r '.data[] | [.id,.name,.version] | @tsv'\n: "${"${USER_ID:?Set USER_ID to an active user ID from the list above}"}"\nUSER_VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/users" | jq -r --arg id "$USER_ID" '.data[] | select(.id==$id) | .version')\n: "${"${USER_VERSION:?User not found}"}"`
      : "",
    teamUpdate || teamPolicy
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/teams" | jq -r '.data[] | [.id,.name,.version] | @tsv'\n: "${"${TEAM_ID:?Set TEAM_ID to an active team ID from the list above}"}"\nTEAM_VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/teams" | jq -r --arg id "$TEAM_ID" '.data[] | select(.id==$id) | .version')\n: "${"${TEAM_VERSION:?Team not found}"}"${teamPolicy && endpoint.method === "PUT" ? `\nMODEL_ALIAS=${quote(tokens.shellModel)}` : ""}`
      : "",
  ]
    .filter(Boolean)
    .join("\n");
  return `${base}\n: "${"${GATEWAY_ADMIN_TOKEN:?Set GATEWAY_ADMIN_TOKEN}"}"\n${login}${control ? `\n${control}` : ""}\n${command}\nrm -f "$COOKIE_FILE"${priceReplace ? ' "$PRICE_BOOK_FILE"' : ""}`;
}
