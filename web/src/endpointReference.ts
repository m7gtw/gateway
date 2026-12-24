import { endpointExampleOrigin, shellQuote as quote } from "./consoleCurl.ts";
import { nativeMFAEndpointState, nativeMFAPath } from "./nativeMFAExamples.ts";
import {
  passthroughExampleFor,
  passthroughEndpointState,
} from "./passthroughExamples.ts";
import { quotaVideoExampleFor } from "./quotaVideoExamples.ts";
import type { Config } from "./api";
import type { Endpoint } from "./endpointCatalog.ts";
import { inferenceFlagEnabled } from "./keyRouteScopes.ts";
import {
  endpointExampleTokensPattern,
  type EndpointExampleToken,
} from "./endpointExampleTokens.ts";

export function exampleFor(
  endpoint: Endpoint,
  config: Config | null,
  origin: string,
): string {
  if (endpoint.example !== undefined)
    return endpoint.example.replaceAll(quote(endpointExampleOrigin), () =>
      quote(origin),
    );
  if (endpoint.path.startsWith("/v1/passthrough/"))
    return passthroughExampleFor(endpoint, config, origin);
  if (endpoint.path === "/v1/registry/benchmarks") {
    const profile =
      !config?.features.model_registry_coding_benchmarks &&
      config?.features.model_registry_value_benchmarks
        ? "value"
        : "coding";
    return `BASE_URL=${quote(origin)}\n# Original dataset cohort; profile flags are independent. No inference or token-price estimate.\ncurl --fail-with-body -sS --get "$BASE_URL/v1/registry/benchmarks" --data-urlencode 'profile=${profile}' --data-urlencode 'cohort=terminal_bench_4' --data-urlencode 'limit=50' --data-urlencode 'offset=0'`;
  }
  if (
    endpoint.path === "/v1/registry/models" &&
    config?.features.model_registry_filters
  )
    return `BASE_URL=${quote(origin)}
curl --fail-with-body -sS "$BASE_URL/v1/registry/models?limit=50&offset=0&input_modalities=text&tools=true&sort=input_price&direction=asc"`;
  if (
    endpoint.path === "/v1/videos/generations" &&
    config?.features.quota_video
  )
    return quotaVideoExampleFor(endpoint, origin);
  const model =
    config?.models.find(
      (m) =>
        !m.disabled &&
        (!endpoint.capability ||
          (m.capabilities?.length
            ? m.capabilities.includes(endpoint.capability)
            : endpoint.capability === "chat")),
    )?.id || "<model-alias>";
  if (endpoint.path === "/v1/images/edits") {
    return [
      `BASE_URL=${quote(origin)}`,
      `: "\${GATEWAY_API_KEY:?Set GATEWAY_API_KEY}"`,
      `: "\${IMAGE_FILE:?Set the path to a PNG, JPEG or WebP file}"`,
      `curl --fail-with-body -sS "$BASE_URL/v1/images/edits" -H "Authorization: Bearer $GATEWAY_API_KEY" --form-string ${quote("model=" + model)} --form-string 'prompt=Add a red kite to the sky' -F "image=@$IMAGE_FILE"`,
    ].join("\n");
  }
  const provider =
    config?.models.find((m) => m.id === model)?.targets[0]?.provider ||
    "<provider-id>";
  const shellText = (value: string) => quote(value).slice(1, -1);
  const jsonText = (value: string) =>
    shellText(JSON.stringify(value).slice(1, -1));
  const substitutions: Record<EndpointExampleToken, string> = {
    shellModel: shellText(model),
    jsonModel: jsonText(model),
    jsonProvider: jsonText(provider),
    routeModel: model === "<model-alias>" ? model : encodeURIComponent(model),
    pathModel: encodeURIComponent(model),
    version: shellText(
      JSON.stringify(config?.version ?? endpoint.body?.version ?? null),
    ),
  };

  return (endpoint.exampleTemplate ?? "").replace(
    endpointExampleTokensPattern,
    (_, name: EndpointExampleToken | undefined) =>
      name ? substitutions[name] : quote(origin),
  );
}

function operationalFeatureEnabled(config: Config | null, id: string): boolean {
  const explicit = config?.features[id];
  if (explicit !== undefined) return explicit;
  return [
    "emergency_stop",
    "model_test",
    "provider_presets",
    "wildcard_aliases",
    "docs_site",
  ].includes(id);
}

export function endpointState(
  endpoint: Endpoint,
  config: Config | null,
): string {
  if (endpoint.path === "/api/v1/admin/evaluation/settings") {
    if (
      !config?.features.evaluators &&
      !config?.features.evaluation_metrics &&
      !config?.features.evaluation_monitors
    )
      return "Disabled by flag";
    return config?.permissions?.includes("config:read")
      ? "Available"
      : "Unavailable for role";
  }
  if (endpoint.feature === "event_webhooks") {
    if (!config?.features.event_webhooks) return "Disabled by flag";
    return !config.admin_organization_id &&
      config.permissions.includes("event_webhooks:manage")
      ? "Available"
      : "Unavailable for role";
  }
  if (nativeMFAPath(endpoint.path))
    return nativeMFAEndpointState(endpoint, config);
  if (endpoint.path.startsWith("/api/v1/admin/security/federated-mfa")) {
    if (!config?.features.ui) return "Disabled by flag";
    return config.admin_role === "admin" &&
      config.permissions.includes("federated_mfa:manage")
      ? "Available"
      : "Unavailable for role";
  }
  if (endpoint.path.startsWith("/api/v1/admin/oidc-providers")) {
    if (
      !config?.features.ui ||
      (endpoint.method !== "GET" && !config.features.oidc_provider_management)
    )
      return "Disabled by flag";
    return config.admin_role === "admin" &&
      config.permissions.includes("oidc_providers:manage")
      ? "Available"
      : "Unavailable for role";
  }
  if (endpoint.path.startsWith("/api/v1/admin/prompt-delegations")) {
    if (
      !config?.features.ui ||
      (endpoint.method !== "GET" &&
        !config.features.prompt_delegation_management)
    )
      return "Disabled by flag";
    return config.admin_role === "admin" &&
      config.permissions.includes("prompts:manage")
      ? "Available"
      : "Unavailable for role";
  }
  if (
    endpoint.path.includes("/custom-roles") ||
    endpoint.path.endsWith("/custom-role")
  ) {
    if (
      !config?.features.console_users ||
      (endpoint.method !== "GET" && !config.features.custom_roles_management)
    )
      return "Disabled by flag";
    return config.admin_role === "admin" &&
      config.permissions.includes("roles:manage")
      ? "Available"
      : "Unavailable for role";
  }
  if (endpoint.path === "/api/v1/admin/resilience") {
    if (
      !config?.features.circuit_breaker &&
      !config?.features.active_health_checks &&
      !config?.features.shared_circuit_breaker
    )
      return "Disabled by flag";
    return config.permissions?.includes("providers:read")
      ? "Available"
      : "Unavailable for role";
  }

  if (endpoint.path.startsWith("/v1/passthrough/"))
    return passthroughEndpointState(endpoint, config);
  if (
    endpoint.path === "/api/v1/admin/keys/{id}/source-cidrs" ||
    endpoint.path === "/api/v1/admin/keys/{id}/stream-settle" ||
    endpoint.path === "/api/v1/admin/keys/{id}/cache-only" ||
    endpoint.path === "/api/v1/admin/keys/{id}/cache-group"
  ) {
    if (!config?.features.ui || !config.features.identity_management)
      return "Disabled by flag";
    return config.permissions?.includes(
      endpoint.method === "GET" ? "keys:read" : "keys:manage",
    ) &&
      (endpoint.method === "GET" ||
        ["admin", "team_admin"].includes(config.admin_role))
      ? "Available"
      : "Unavailable for role";
  }
  if (endpoint.path === "/api/v1/admin/security/managed-key-cache") {
    if (!config?.features.ui) return "Disabled by flag";
    const read = endpoint.method === "GET";
    return (read ? ["admin", "viewer", "operator"] : ["admin"]).includes(
      config.admin_role,
    ) &&
      config.permissions?.includes(read ? "features:read" : "features:manage")
      ? "Available"
      : "Unavailable for role";
  }
  if (endpoint.path === "/api/v1/admin/boot-settings") {
    if (!config?.features.boot_settings_management) return "Disabled by flag";
    const read = endpoint.method === "GET";
    if (
      !(read ? ["admin", "viewer"] : ["admin"]).includes(config.admin_role) ||
      !config.permissions?.includes(
        read ? "boot_settings:read" : "boot_settings:manage",
      )
    )
      return "Unavailable for role";
  }
  if (endpoint.path === "/api/v1/admin/database-settings") {
    const read = endpoint.method === "GET";
    if (
      !config?.features.boot_settings_management &&
      !(read && config?.features.boot_settings_view)
    )
      return "Disabled by flag";
    if (
      !(read ? ["admin", "viewer"] : ["admin"]).includes(config.admin_role) ||
      !config.permissions?.includes(
        read ? "boot_settings:read" : "boot_settings:manage",
      )
    )
      return "Unavailable for role";
  }
  if (endpoint.path === "/api/v1/admin/log-destination-policy") {
    if (!config?.features.log_destination_management) return "Disabled by flag";
    const read = endpoint.method === "GET";
    if (
      !(read ? ["admin", "viewer"] : ["admin"]).includes(config.admin_role) ||
      !config.permissions?.includes(
        read ? "destinations:read" : "destinations:manage",
      )
    )
      return "Unavailable for role";
  }
  if (endpoint.path === "/api/v1/admin/realtime-policy") {
    if (!config?.features.realtime_management) return "Disabled by flag";
    const read = endpoint.method === "GET";
    if (
      !(read ? ["admin", "viewer"] : ["admin"]).includes(config.admin_role) ||
      !config.permissions?.includes(read ? "realtime:read" : "realtime:manage")
    )
      return "Unavailable for role";
  }
  if (endpoint.path === "/api/v1/admin/ask/settings") {
    if (!config?.features.ask_ai) return "Disabled by flag";
    const read = endpoint.method === "GET";
    if (
      !(read ? ["admin", "viewer"] : ["admin"]).includes(config.admin_role) ||
      !config.permissions?.includes(read ? "models:read" : "models:manage")
    )
      return "Unavailable for role";
  }
  if (endpoint.path === "/api/v1/admin/logging") {
    if (!config?.features.logging_management) return "Disabled by flag";
    const read = endpoint.method === "GET";
    if (
      !(read ? ["admin", "viewer"] : ["admin"]).includes(config.admin_role) ||
      !config.permissions?.includes(read ? "logging:read" : "logging:manage")
    )
      return "Unavailable for role";
  }
  if (endpoint.path === "/api/v1/admin/license") {
    if (
      !config?.features.enterprise_license ||
      !config.features.license_management
    )
      return "Disabled by flag";
    if (
      config.admin_role !== "admin" ||
      !config.permissions?.includes("entitlements:manage")
    )
      return "Unavailable for role";
  }
  const inventories: Record<string, { permission: string; feature: string }> = {
    "/api/v1/admin/keys/page": {
      permission: "keys:read",
      feature: "identity_management",
    },
    "/api/v1/admin/teams/page": {
      permission: "teams:read",
      feature: "team_management",
    },
    "/api/v1/admin/users/page": {
      permission: "users:manage",
      feature: "console_users",
    },
  };
  const detail = /^\/api\/v1\/admin\/(keys|teams|users)\/\{id\}\/detail$/.exec(
    endpoint.path,
  );
  const inventory =
    inventories[detail ? `/api/v1/admin/${detail[1]}/page` : endpoint.path];
  if (detail && !config?.features.identity_details) return "Disabled by flag";
  if (inventory) {
    if (
      !config?.features.identity_inventory ||
      !config.features[inventory.feature]
    )
      return "Disabled by flag";
    if (!config.permissions?.includes(inventory.permission))
      return "Unavailable for role";
  }
  if (endpoint.path.startsWith("/api/v1/admin/skills")) {
    const write = endpoint.method !== "GET";
    if (
      !config?.features.skill_registry ||
      (write && !config.features.skill_management)
    )
      return "Disabled by flag";
    if (!config.permissions?.includes(write ? "skills:manage" : "skills:read"))
      return "Unavailable for role";
  }
  if (endpoint.path.startsWith("/api/v1/admin/quota-")) {
    if (
      !["admin", "viewer", "operator"].includes(config?.admin_role || "") ||
      (endpoint.method !== "GET" && config?.admin_role !== "admin")
    )
      return "Unavailable for role";
    const enabled =
      endpoint.method === "GET"
        ? config?.features.quota_management ||
          config?.features.budget_limits ||
          config?.features.tpm_limits
        : config?.features.quota_management;
    if (!enabled) return "Disabled by flag";
    const permission =
      endpoint.method === "GET" ? "quotas:read" : "quotas:manage";
    if (!config?.permissions?.includes(permission))
      return "Unavailable for role";
  }
  if (
    endpoint.path.startsWith("/api/v1/admin/retention") &&
    config?.features.metadata_retention &&
    (config.admin_role !== "admin" ||
      !config.permissions.includes("retention:manage"))
  )
    return "Unavailable for role";
  if (endpoint.path.startsWith("/api/v1/admin/entitlements")) {
    if (
      endpoint.path.endsWith("/organizations") &&
      !config?.features.organization_plan_entitlements
    )
      return "Disabled by flag";
    if (
      !config?.features.plan_entitlements ||
      !config.features.entitlement_management
    )
      return "Disabled by flag";
    if (
      config.admin_role !== "admin" ||
      !config.permissions.includes("entitlements:manage")
    )
      return "Unavailable for role";
  }
  if (
    endpoint.path === "/api/v1/admin/routing-status" &&
    !config?.features.weighted_routing &&
    !config?.features.destination_limits &&
    !config?.features.latency_routing
  )
    return "Disabled by flag";
  // Served while any of the three flags is on.
  if (
    endpoint.path === "/api/v1/admin/file-inputs" &&
    !config?.features.gemini_file_inputs &&
    !config?.features.gemini_file_defaults &&
    !config?.features.gemini_interactions
  )
    return "Disabled by flag";
  if (
    endpoint.path === "/v1/registry/benchmarks" &&
    !config?.features.model_registry_coding_benchmarks &&
    !config?.features.model_registry_value_benchmarks
  )
    return "Disabled by flag";
  // The agent registry is served by any agent protocol's flag.
  if (
    (endpoint.path === "/v1/agents" ||
      endpoint.path.startsWith("/api/v1/admin/agents")) &&
    !config?.features.a2a_agents &&
    !config?.features.ag_ui_agents
  )
    return "Disabled by flag";
  if (endpoint.feature && !operationalFeatureEnabled(config, endpoint.feature))
    return "Disabled by flag";
  if (!inferenceFlagEnabled(endpoint, config)) return "Disabled by flag";
  if (
    endpoint.capability &&
    !config?.models.some(
      (m) =>
        !m.disabled &&
        (m.capabilities?.length
          ? m.capabilities.includes(endpoint.capability!)
          : endpoint.capability === "chat"),
    )
  )
    return "No model configured";
  return "Available";
}
