import {
  consoleLogin,
  consoleWriteHeaders,
  endpointExampleOrigin,
  shellQuote as quote,
} from "./consoleCurl.ts";
import { federatedMFAExample } from "./federatedMFAExamples.ts";
import { nativeMFAExample, nativeMFAPath } from "./nativeMFAExamples.ts";
import { oidcProviderExample } from "./oidcProviderExamples.ts";
import { promptDelegationExample } from "./promptDelegationExamples.ts";
import { customRoleExampleFor } from "./customRoleExamples.ts";
import { keyPolicyExampleFor } from "./keyPolicyExamples.ts";
import { resilienceExampleFor } from "./resilienceExamples.ts";
import { ratePolicyExample } from "./ratePolicyExamples.ts";
import { samlExampleFor } from "./samlExamples.ts";
import { skillExampleFor } from "./skillExamples.ts";
import { quotaVideoExampleFor } from "./quotaVideoExamples.ts";
import { quotaControlExampleFor } from "./quotaControlExamples.ts";
import { quotaExampleFor } from "./quotaExamples.ts";
import { usageTagExampleFor } from "./usageTagExamples.ts";
import { promptPublicExampleFor, promptExampleFor } from "./promptExamples.ts";
import { entitlementExampleFor } from "./entitlementExamples.ts";
import { retentionExampleFor } from "./retentionExamples.ts";
import { keySourceExampleFor } from "./keySourceExamples.ts";
import { managedKeyCacheExampleFor } from "./managedKeyCacheExamples.ts";
import type { Endpoint } from "./endpointCatalog.ts";

// Resolve examples that need only the endpoint before staging the JSON asset.
export function staticEndpointExample(endpoint: Endpoint): string | undefined {
  const origin = endpointExampleOrigin;
  if (endpoint.path === "/api/v1/admin/playground/{version}/{route}") {
    const read = endpoint.method === "GET";
    const catalog = "/api/v1/admin/playground/catalog";
    const route = read
      ? "a2a/$AGENT_ID/.well-known/agent-card.json"
      : "v1/chat/completions";
    const args = [
      `curl --fail-with-body -sS -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H "X-Gateway-Playground-Team: $TEAM_ID" "$BASE_URL/api/v1/admin/playground/${route}"`,
    ];
    if (!read)
      args.push("-H 'Content-Type: application/json' --data-binary @-");
    return [
      `BASE_URL=${quote(origin)}`,
      "COOKIE_FILE=$(mktemp)",
      `trap 'rm -f "$COOKIE_FILE"' EXIT`,
      consoleLogin(),
      `CATALOG=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${catalog}")`,
      `TEAM_ID=$(printf "%s" "$CATALOG" | jq -er '.team | select(length > 0)')`,
      read
        ? `AGENT_ID=$(printf "%s" "$CATALOG" | jq -er '.agents[0].id')`
        : `MODEL_ALIAS=$(printf "%s" "$CATALOG" | jq -er '[.models[] | select(.capabilities | index("chat")) | .alias][0]')`,
      (read
        ? ""
        : `jq -nc --arg model "$MODEL_ALIAS" '{model:$model,messages:[{role:"user",content:"Hello"}]}' | `) +
        args.join(" "),
    ].join("\n");
  }
  if (
    endpoint.method === "PATCH" &&
    endpoint.path === "/api/v1/admin/keys/{id}/ownership"
  ) {
    return `set -eu
BASE_URL=${quote(origin)}
: "\${GATEWAY_ADMIN_TOKEN:?Set an authorized console token}"
: "\${KEY_ID:?Set the managed key ID}"
: "\${KEY_REASON:?Set the key reason}"
COOKIE_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE"' EXIT
${consoleLogin()}
KEY_UPDATED_AT=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/keys" | jq -ec --arg id "$KEY_ID" 'first(.data[] | select(.id == $id and .source == "console")) | [.updated_at]')
jq -nc --argjson stamp "$KEY_UPDATED_AT" --arg reason "$KEY_REASON" '{updated_at:$stamp[0],reason:$reason}' | curl --fail-with-body -sS -X PATCH ${consoleWriteHeaders} --data-binary @- "$BASE_URL/api/v1/admin/keys/$KEY_ID/ownership"`;
  }
  if (endpoint.feature === "event_webhooks") {
    const item = "/api/v1/admin/event-webhooks/$WEBHOOK_ID";
    const path = endpoint.path
      .replace("{id}", "$WEBHOOK_ID")
      .replace("{event_id}", "$EVENT_PATH");
    const setup = [];
    if (endpoint.path.includes("{id}"))
      setup.push(': "${WEBHOOK_ID:?Set the webhook endpoint ID}"');
    if (endpoint.path.includes("{event_id}"))
      setup.push(
        ': "${EVENT_ID:?Set an event ID from failed deliveries}"',
        `EVENT_PATH=$(printf '%s' "$EVENT_ID" | jq -sRr @uri)`,
      );
    let payload = "";
    if (endpoint.method === "PUT" && endpoint.body) {
      setup.push(': "${WEBHOOK_URL:?Set the destination HTTPS URL}"');
      payload = `printf '%s' ${quote(JSON.stringify(endpoint.body))} | jq --arg url "$WEBHOOK_URL" '.url=$url' | `;
    } else if (endpoint.body) {
      setup.push(
        `VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL${item}" | jq -er .version)`,
      );
      payload = `jq -nc --argjson version "$VERSION" '{version:$version}' | `;
    }
    const headers =
      endpoint.method === "GET" ? '-b "$COOKIE_FILE"' : consoleWriteHeaders;
    return `set -eu
BASE_URL=${quote(origin)}
: "\${GATEWAY_ADMIN_TOKEN:?Set an authorized console token}"
COOKIE_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE"' EXIT
${consoleLogin()}
${setup.length ? setup.join("\n") + "\n" : ""}${payload}curl --fail-with-body -sS -X ${endpoint.method} ${headers}${payload ? " --data-binary @-" : ""} "$BASE_URL${path}${endpoint.query ? "?" + endpoint.query : ""}"`;
  }
  if (endpoint.path.startsWith("/api/v1/admin/security/federated-mfa"))
    return federatedMFAExample(endpoint, origin);
  if (nativeMFAPath(endpoint.path)) return nativeMFAExample(endpoint, origin);
  if (
    endpoint.path.startsWith("/api/v1/admin/oidc-providers") ||
    endpoint.path.includes("/auth/oidc/{id}/")
  )
    return oidcProviderExample(endpoint, origin);
  if (endpoint.path.startsWith("/api/v1/admin/prompt-delegations"))
    return promptDelegationExample(endpoint, origin);
  if (
    endpoint.path.includes("/custom-roles") ||
    endpoint.path.endsWith("/custom-role")
  )
    return customRoleExampleFor(endpoint, origin);
  if (
    endpoint.path === "/api/v1/admin/security/key-policy" ||
    endpoint.path === "/api/v1/admin/keys/{id}/tags" ||
    endpoint.path.includes("/rotation-schedule")
  )
    return keyPolicyExampleFor(endpoint, origin);
  if (
    endpoint.path === "/api/v1/admin/resiliency" ||
    endpoint.path === "/api/v1/admin/resilience"
  )
    return resilienceExampleFor(endpoint, origin);
  if (endpoint.path === "/api/v1/admin/keys/{id}/source-cidrs")
    return keySourceExampleFor(endpoint, origin);
  if (endpoint.path === "/api/v1/admin/security/managed-key-cache")
    return managedKeyCacheExampleFor(endpoint, origin);
  if (endpoint.path.startsWith("/api/v1/admin/saml/"))
    return samlExampleFor(endpoint, origin);
  if (endpoint.path === "/v1/registry/compare")
    return `BASE_URL=${quote(origin)}
: "${"${REGISTRY_MODEL_IDS:?Set one to six unique comma-separated exact IDs from /v1/registry/models}"}"
INCLUDE_GENERAL_ECI="${"${INCLUDE_GENERAL_ECI:-false}"}"
curl --fail-with-body -sS --get "$BASE_URL/v1/registry/compare" --data-urlencode "models=$REGISTRY_MODEL_IDS" --data-urlencode "include_general_eci=$INCLUDE_GENERAL_ECI"`;
  if (endpoint.path === "/v1/registry/providers/{id}")
    return `BASE_URL=${quote(origin)}
: "${"${REGISTRY_PROVIDER_ID:?Set an exact provider ID returned by /v1/registry/providers}"}"
curl --fail-with-body -sS "$BASE_URL/v1/registry/providers/$REGISTRY_PROVIDER_ID?limit=50&offset=0"`;
  if (endpoint.path === "/v1/registry/models/{id}")
    return `BASE_URL=${quote(origin)}
: "${"${REGISTRY_MODEL_ID:?Set an exact family ID returned by /v1/registry/models}"}"
curl --fail-with-body -sS "$BASE_URL/v1/registry/models/$REGISTRY_MODEL_ID"`;
  if (
    endpoint.path === "/api/v1/admin/model-registry/settings" &&
    endpoint.method !== "GET"
  ) {
    return `set -eu
BASE_URL=${quote(origin)}
: "${"${GATEWAY_ADMIN_TOKEN:?Set an authorized console token}"}"
COOKIE_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE"' EXIT
${consoleLogin()}
VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/model-registry/settings" | jq -er .version)
jq -n --argjson version "$VERSION" ${endpoint.method === "DELETE" ? "'{version:$version}'" : '--argjson metadata "${MODELSDEV_METADATA:-false}" --arg fetch_timeout "${FETCH_TIMEOUT:-30s}" --arg cache_ttl "${CACHE_TTL:-15m}" \'{version:$version,model_registry:{fetch_timeout:$fetch_timeout,cache_ttl:$cache_ttl,sources:{cost_map:true,modelsdev:$metadata}}}\''} | curl --fail-with-body -sS -X ${endpoint.method} ${consoleWriteHeaders} --data-binary @- "$BASE_URL/api/v1/admin/model-registry/settings"`;
  }
  if (
    endpoint.path === "/api/v1/admin/model-rankings/settings" &&
    endpoint.method !== "GET"
  ) {
    return `set -eu
BASE_URL=${quote(origin)}
: "${"${GATEWAY_ADMIN_TOKEN:?Set an authorized console token}"}"
COOKIE_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE"' EXIT
${consoleLogin()}
VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/model-rankings/settings" | jq -er .version)
jq -n --argjson version "$VERSION" ${endpoint.method === "DELETE" ? "'{version:$version}'" : '--arg fetch_timeout "${FETCH_TIMEOUT:-30s}" --arg cache_ttl "${CACHE_TTL:-15m}" \'{version:$version,model_rankings:{fetch_timeout:$fetch_timeout,cache_ttl:$cache_ttl}}\''} | curl --fail-with-body -sS -X ${endpoint.method} ${consoleWriteHeaders} --data-binary @- "$BASE_URL/api/v1/admin/model-rankings/settings"`;
  }
  if (endpoint.path === "/api/v1/admin/pricing/estimate") {
    return `set -eu
BASE_URL=${quote(origin)}
: "${"${GATEWAY_ADMIN_TOKEN:?Set an authorized console token}"}"
: "${"${CATALOG_MODEL_ID:?Choose an exact published model ID}"}"
CATALOG_SOURCE="${"${CATALOG_SOURCE:-openrouter}"}"
COOKIE_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE"' EXIT
${consoleLogin()}
jq -n --arg source "$CATALOG_SOURCE" --arg model "$CATALOG_MODEL_ID" --arg input "${"${INPUT_TOKENS:-1000}"}" --arg output "${"${OUTPUT_TOKENS:-500}"}" --arg requests "${"${REQUESTS_PER_DAY:-1}"}" '{source:$source,model_id:$model,input_tokens:$input,output_tokens:$output,requests_per_day:$requests}' | curl --fail-with-body -sS -X POST ${consoleWriteHeaders} --data-binary @- "$BASE_URL/api/v1/admin/pricing/estimate"`;
  }
  if (endpoint.path === "/api/v1/admin/models/{id}/unpublish") {
    return `BASE_URL=${quote(origin)}
: "${"${GATEWAY_ADMIN_TOKEN:?Set GATEWAY_ADMIN_TOKEN}"}"
: "${"${MODEL_ALIAS:?Choose the exact published alias to unpublish}"}"
COOKIE_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE"' EXIT
${consoleLogin("GATEWAY_ADMIN_TOKEN", "-r")}
CONTROL_VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/config" | jq -r .version)
MODEL_PATH=$(printf '%s' "$MODEL_ALIAS" | jq -sRr @uri)
jq -nc --argjson version "$CONTROL_VERSION" '{version:$version}' | curl --fail-with-body -sS -X POST ${consoleWriteHeaders} --data-binary @- "$BASE_URL/api/v1/admin/models/$MODEL_PATH/unpublish"`;
  }
  if (endpoint.path === "/api/v1/admin/license") {
    const base = `BASE_URL=${quote(origin)}\n: "${"${GATEWAY_ADMIN_TOKEN:?Set GATEWAY_ADMIN_TOKEN}"}"\nCOOKIE_FILE=$(mktemp)\ntrap 'rm -f "$COOKIE_FILE"' EXIT\n${consoleLogin("GATEWAY_ADMIN_TOKEN", "-r")}`;
    const read = `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/license"`;
    if (endpoint.method === "GET") return `${base}\n${read}`;
    const current = `CONTROL_VERSION=$(${read} | jq -r .version)`;
    const payload =
      endpoint.method === "PUT"
        ? `: "${"${LICENSE_FILE:?Set LICENSE_FILE to the vendor-issued license file}"}"\njq -Rs --argjson version "$CONTROL_VERSION" '{version:$version,key:rtrimstr("\\n")}' "$LICENSE_FILE"`
        : `jq -nc --argjson version "$CONTROL_VERSION" '{version:$version}'`;
    return `${base}\n${current}\n${payload} | curl --fail-with-body -sS -X ${endpoint.method} ${consoleWriteHeaders} --data-binary @- "$BASE_URL/api/v1/admin/license"`;
  }
  if (endpoint.path.startsWith("/v1/video-jobs"))
    return quotaVideoExampleFor(endpoint, origin);
  const rates = ratePolicyExample(endpoint, origin);
  if (rates) return rates;
  const quotaControl = quotaControlExampleFor(endpoint, origin);
  if (quotaControl) return quotaControl;
  if (endpoint.path.startsWith("/api/v1/admin/quota-"))
    return quotaExampleFor(endpoint, origin);
  if (endpoint.path === "/api/v1/admin/usage-tags")
    return usageTagExampleFor(endpoint, origin);
  if (endpoint.path.startsWith("/api/v1/admin/skills"))
    return skillExampleFor(endpoint, origin);
  if (endpoint.path.startsWith("/v1/prompts/"))
    return promptPublicExampleFor(endpoint, origin);
  if (endpoint.path.startsWith("/api/v1/admin/prompts"))
    return promptExampleFor(endpoint, origin);
  if (endpoint.path.startsWith("/api/v1/admin/retention"))
    return retentionExampleFor(endpoint, origin);
  if (endpoint.path.startsWith("/api/v1/admin/entitlements"))
    return entitlementExampleFor(endpoint, origin);
  return undefined;
}
