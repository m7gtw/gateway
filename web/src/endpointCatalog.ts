import { staticEndpointExample } from "./endpointExampleTemplates.ts";
import { endpointCurlTemplate } from "./endpointCurlTemplate.ts";

export type Endpoint = {
  method: "GET" | "HEAD" | "POST" | "PUT" | "PATCH" | "DELETE";
  path: string;
  query?: string;
  title: string;
  category: "Inference" | "Control plane" | "System";
  scope?: string;
  capability?: string;
  feature?: string;
  publicAuth?: boolean;
  urlEncoded?: boolean;
  body?: Record<string, unknown>;
  multipart?: boolean;
  output?: string;
  example?: string;
  exampleTemplate?: string;
};

// Keep the path suffix and display text in each row. Neighboring endpoints
// share their common path prefix, category and feature.
type EndpointRow = [
  method: Endpoint["method"],
  path: string,
  title: string,
  details?: Omit<
    Endpoint,
    "method" | "path" | "title" | "category" | "feature"
  >,
];

function endpointGroup(
  category: Endpoint["category"],
  feature: string | null,
  prefix: string,
  rows: EndpointRow[],
  route?: string,
): Endpoint[] {
  return rows.map(([method, path, title, details]) => ({
    method,
    path: prefix + path,
    title,
    category,
    ...(feature === null ? {} : { feature }),
    ...(route ? { scope: `route:${route}`, capability: route } : {}),
    ...details,
  }));
}

function adminGroup(
  feature: string | null,
  path: string,
  rows: EndpointRow[],
): Endpoint[] {
  return endpointGroup("Control plane", feature, "/api/v1/admin" + path, rows);
}

function routeGroup(
  feature: string | null,
  path: string,
  capability: string,
  rows: EndpointRow[],
): Endpoint[] {
  return endpointGroup("Inference", feature, path, rows, capability);
}

const eventWebhookScope = { scope: "event_webhooks:manage" };

export const endpoints: Endpoint[] = [
  ...adminGroup("ui", "", [
    [
      "GET",
      "/security/federated-mfa",
      "Read configured federated MFA proof requirements",
    ],
    [
      "PUT",
      "/security/federated-mfa",
      "Replace federated MFA proof requirements",
    ],
    [
      "DELETE",
      "/security/federated-mfa",
      "Revert federated MFA requirements to YAML",
    ],
    [
      "POST",
      "/security/federated-mfa/adopt-base",
      "Adopt reviewed federated MFA YAML",
    ],
    [
      "GET",
      "/security/local-mfa",
      "Read the native console MFA policy and WebAuthn trust",
    ],
    ["PUT", "/security/local-mfa", "Replace the native console MFA policy"],
    [
      "DELETE",
      "/security/local-mfa",
      "Revert the native console MFA policy to YAML",
    ],
    ["GET", "/users/{id}/mfa", "Read a console user's MFA status"],
  ]),
  ...adminGroup("local_mfa", "", [
    [
      "POST",
      "/users/{id}/mfa/reset",
      "Reset a console user's MFA and issue an enrollment ticket",
    ],
  ]),
  ...adminGroup("ui", "", [
    ["GET", "/mfa", "Read the MFA factors of the current session identity"],
  ]),
  ...adminGroup("local_mfa", "/mfa", [
    ["POST", "/challenge", "Open a fresh-proof MFA challenge"],
    ["POST", "/verify", "Verify an MFA code for sign-in or a fresh proof"],
    ["POST", "/cancel", "Cancel a pending MFA sign-in"],
    [
      "POST",
      "/enrollment-ticket",
      "Redeem an MFA enrollment ticket during sign-in",
    ],
    ["POST", "/totp/begin", "Start authenticator app enrollment"],
    ["POST", "/totp/confirm", "Confirm authenticator app enrollment"],
    ["DELETE", "/totp", "Remove the authenticator app after a fresh proof"],
    ["POST", "/webauthn/register/options", "Start passkey registration"],
    ["POST", "/webauthn/register/finish", "Finish passkey registration"],
    ["POST", "/webauthn/authenticate/options", "Start passkey verification"],
    ["POST", "/webauthn/authenticate/finish", "Finish passkey verification"],
    ["DELETE", "/passkeys/{id}", "Remove a passkey after a fresh proof"],
    [
      "POST",
      "/recovery-codes",
      "Regenerate recovery codes after a fresh proof",
    ],
  ]),
  ...adminGroup("ui", "/oidc-providers", [
    ["GET", "", "List named OIDC access policies and configured trust"],
    ["GET", "/{id}", "Inspect a named OIDC provider"],
  ]),
  ...adminGroup("oidc_provider_management", "/oidc-providers", [
    ["PUT", "/{id}", "Replace a named OIDC access policy"],
    ["DELETE", "/{id}", "Revert named OIDC access policy to YAML"],
    ["POST", "/adopt-base", "Adopt reviewed named OIDC YAML"],
  ]),
  ...adminGroup("oidc_providers", "/auth/oidc/{id}", [
    [
      "GET",
      "/start",
      "Start named OIDC browser login",
      {
        publicAuth: true,
      },
    ],
    [
      "GET",
      "/callback",
      "Named OIDC identity-provider callback",
      {
        publicAuth: true,
      },
    ],
    [
      "POST",
      "/backchannel-logout",
      "Named OIDC signed backchannel logout",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...adminGroup("ui", "", [
    ["GET", "/prompt-delegations", "Read typed prompt authoring delegations"],
  ]),
  ...adminGroup("prompt_delegation_management", "/prompt-delegations", [
    ["PUT", "", "Replace explicit prompt team actions"],
    ["DELETE", "", "Revert prompt delegations to adopted YAML"],
    ["POST", "/adopt-base", "Adopt reviewed prompt delegation YAML"],
  ]),
  ...adminGroup("console_users", "", [
    ["GET", "/custom-roles", "Read bounded custom role catalog"],
    ["PUT", "/custom-roles/{id}", "Set custom role ceiling"],
    ["DELETE", "/custom-roles/{id}", "Revert custom role override"],
    [
      "PUT",
      "/users/{id}/custom-role",
      "Set or explicitly clear user role ceiling",
    ],
    ["DELETE", "/users/{id}/custom-role", "Revert declared user role ceiling"],
    ["POST", "/custom-roles/adopt-base", "Adopt reviewed declared role base"],
  ]),
  ...adminGroup("identity_management", "", [
    [
      "GET",
      "/security/key-policy",
      "Read prospective managed key policy and lifecycle",
    ],
    [
      "PUT",
      "/security/key-policy",
      "Set prospective managed key policy and lifecycle",
    ],
    [
      "DELETE",
      "/security/key-policy",
      "Revert managed key policy and lifecycle",
    ],
    ["GET", "/keys/{id}/tags", "Read static key metadata tags"],
    ["PUT", "/keys/{id}/tags", "Replace static key metadata tags"],
    ["GET", "/keys/{id}/rotation-schedule", "Read one-shot rotation schedule"],
    [
      "POST",
      "/keys/{id}/rotation-schedule",
      "Prepare one-shot scheduled rotation",
    ],
    [
      "POST",
      "/keys/{id}/rotation-schedule/confirm",
      "Confirm saved secret and arm rotation",
    ],
    [
      "DELETE",
      "/keys/{id}/rotation-schedule",
      "Cancel pending rotation without revoking current credential",
    ],
  ]),
  ...(["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"] as const).flatMap(
    (method) =>
      ["/v1/passthrough/{alias}", "/v1/passthrough/{alias}/{suffix}"].map(
        (path) => ({
          method,
          path,
          title: `Native provider passthrough${path.endsWith("{suffix}") ? " with bounded suffix" : ""}`,
          category: "Inference" as const,
          scope: "route:passthrough",
          capability: "passthrough",
          feature: "provider_passthrough",
        }),
      ),
  ),
  ...adminGroup(null, "", [
    [
      "GET",
      "/quota-policies/temporary-increases/history",
      "Read temporary budget change history",
      {
        query: "limit=25&offset=0",
      },
    ],
  ]),
  ...adminGroup("request_ceilings", "", [
    [
      "GET",
      "/organizations/{id}/request-ceiling",
      "Read an organization's request ceilings",
    ],
    [
      "PUT",
      "/organizations/{id}/request-ceiling",
      "Set an organization's request ceilings",
    ],
    [
      "DELETE",
      "/organizations/{id}/request-ceiling",
      "Remove an organization's request ceilings",
    ],
    ["GET", "/teams/{id}/request-ceiling", "Read a team's request ceilings"],
    ["PUT", "/teams/{id}/request-ceiling", "Set a team's request ceilings"],
    [
      "DELETE",
      "/teams/{id}/request-ceiling",
      "Remove a team's request ceilings",
    ],
    ["GET", "/keys/{id}/request-ceiling", "Read a key's request ceilings"],
    ["PUT", "/keys/{id}/request-ceiling", "Set a key's request ceilings"],
    ["DELETE", "/keys/{id}/request-ceiling", "Remove a key's request ceilings"],
    [
      "GET",
      "/teams/{id}/end-users/{user}/request-ceiling",
      "Read an end user's request ceilings",
    ],
    [
      "PUT",
      "/teams/{id}/end-users/{user}/request-ceiling",
      "Set an end user's request ceilings",
    ],
    [
      "DELETE",
      "/teams/{id}/end-users/{user}/request-ceiling",
      "Remove an end user's request ceilings",
    ],
  ]),
  ...adminGroup("identity_management", "/keys/{id}", [
    ["GET", "/source-cidrs", "Read a key's source CIDR policy"],
    ["PUT", "/source-cidrs", "Replace a managed key's source CIDR policy"],
    ["GET", "/stream-settle", "Read a key's settle-on-disconnect override"],
    [
      "PUT",
      "/stream-settle",
      "Set a managed key's settle-on-disconnect override",
    ],
    ["GET", "/cache-only", "Read a key's cache-only setting"],
    ["PUT", "/cache-only", "Set a managed key's cache-only setting"],
    ["GET", "/cache-group", "Read a key's cache group"],
    ["PUT", "/cache-group", "Set a key's cache group"],
  ]),
  ...adminGroup(null, "/security/managed-key-cache", [
    ["GET", "", "Read managed bearer cache policy and replica counters"],
    ["PUT", "", "Replace managed bearer cache policy"],
    ["DELETE", "", "Revert managed bearer cache policy to YAML"],
  ]),
  ...endpointGroup("Inference", "prompt_api", "/v1", [
    [
      "GET",
      "/prompts/{id}",
      "Read a published prompt of the key team",
      {
        scope: "prompts:read",
      },
    ],
  ]),
  ...endpointGroup("Inference", "prompt_api_render", "/v1", [
    [
      "POST",
      "/prompts/{id}/render",
      "Render a published prompt without a model call",
      {
        scope: "prompts:render",
      },
    ],
  ]),
  ...endpointGroup("Inference", "skill_marketplace", "/v1/skill-marketplace", [
    [
      "GET",
      "/marketplace.json",
      "Read the installable skills feed of the key team",
      {
        scope: "skills:install",
      },
    ],
    [
      "GET",
      "/plugins/{id}/{archive}",
      "Download the current archive of a granted skill",
      {
        scope: "skills:install",
      },
    ],
  ]),
  ...endpointGroup("System", "model_registry_general_benchmarks", "/v1", [
    [
      "GET",
      "/registry/quality",
      "Research full original general-capability ECI",
      {
        publicAuth: true,
        query: "limit=50&offset=0",
      },
    ],
  ]),
  ...endpointGroup("System", "model_registry_history", "/v1", [
    [
      "GET",
      "/registry/history",
      "Read original catalog commit history",
      {
        publicAuth: true,
        query: "kind=all&page=1&limit=50&offset=0",
      },
    ],
  ]),
  ...endpointGroup("System", "model_registry_lifecycle", "/v1", [
    [
      "GET",
      "/registry/lifecycle",
      "Read published lifecycle dates and replacements",
      {
        publicAuth: true,
        query: "state=all&limit=50&offset=0",
      },
    ],
  ]),
  ...endpointGroup("System", "model_registry_rss", "/v1", [
    [
      "GET",
      "/registry/history.rss",
      "Subscribe to original catalog history RSS",
      {
        publicAuth: true,
        query: "kind=all&page=1&limit=50&offset=0",
      },
    ],
  ]),
  ...endpointGroup("System", "model_registry", "/v1", [
    [
      "GET",
      "/registry/benchmarks",
      "Research original coding and same-run value benchmarks",
      {
        publicAuth: true,
        query: "profile=coding&cohort=terminal_bench_4&limit=50&offset=0",
      },
    ],
  ]),
  ...endpointGroup("System", "model_registry_cost_comparison", "/v1", [
    [
      "POST",
      "/registry/cost-comparison",
      "Compare public source costs for an explicit workload",
      {
        publicAuth: true,
        body: {
          all_models: true,
          input_tokens: "1000",
          output_tokens: "500",
          requests_per_day: "100",
          limit: 50,
          offset: 0,
        },
      },
    ],
  ]),
  ...endpointGroup("System", "model_registry_compare", "/v1", [
    [
      "GET",
      "/registry/compare",
      "Compare exact public source models",
      {
        publicAuth: true,
        query: "models=<exact-source-model-ids>",
      },
    ],
  ]),
  ...endpointGroup(
    "System",
    "model_registry_providers",
    "/v1/registry/providers",
    [
      [
        "GET",
        "",
        "Research original public providers",
        {
          publicAuth: true,
          query: "limit=50&offset=0&sort=provider&direction=asc",
        },
      ],
      [
        "GET",
        "/{id}",
        "Research original provider offers and rates",
        {
          publicAuth: true,
        },
      ],
    ],
  ),
  ...endpointGroup("System", "model_registry", "/v1/registry/models", [
    [
      "GET",
      "",
      "Research public model families",
      {
        publicAuth: true,
        query: "limit=50&offset=0",
      },
    ],
    [
      "GET",
      "/{id}",
      "Read original public model offers",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...adminGroup("model_registry_management", "/model-registry/settings", [
    ["GET", "", "Read public registry source policy"],
    [
      "PUT",
      "",
      "Update public registry source policy",
      {
        body: {
          version: 0,
          model_registry: {
            fetch_timeout: "30s",
            cache_ttl: "15m",
            sources: { cost_map: true, modelsdev: false },
          },
        },
      },
    ],
    [
      "DELETE",
      "",
      "Revert public registry source policy",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("model_rankings_management", "/model-rankings/settings", [
    ["GET", "", "Read ranking source settings"],
    [
      "PUT",
      "",
      "Update ranking source settings",
      {
        body: {
          version: 0,
          model_rankings: { fetch_timeout: "30s", cache_ttl: "15m" },
        },
      },
    ],
    [
      "DELETE",
      "",
      "Revert ranking source settings",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("model_rankings", "", [
    [
      "GET",
      "/model-rankings",
      "Read attributed general capability rankings",
      {
        query: "source=epoch_eci",
      },
    ],
  ]),
  ...adminGroup("public_model_hub", "", [
    [
      "POST",
      "/models/{id}/unpublish",
      "Unpublish model metadata without changing routing",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...endpointGroup("System", "public_model_hub", "/v1", [
    [
      "GET",
      "/hub/models",
      "List explicitly published model metadata",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...endpointGroup("System", "public_hub_mcp_servers", "/v1", [
    [
      "GET",
      "/hub/mcp-servers",
      "List explicitly published MCP servers",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...endpointGroup("System", "public_hub_agents", "/v1", [
    [
      "GET",
      "/hub/agents",
      "List explicitly published A2A agents",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...endpointGroup("System", "public_hub_skills", "/v1", [
    [
      "GET",
      "/hub/skills",
      "List explicitly published skills",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...adminGroup("public_model_hub", "/hub/listings", [
    ["GET", "", "Read public hub listings, sources and preview"],
    [
      "PUT",
      "",
      "Replace public hub listings for MCP servers, agents and skills",
      {
        body: {
          version: 0,
          listings: { mcp_servers: [], agents: [], skills: [] },
        },
      },
    ],
    [
      "DELETE",
      "",
      "Revert public hub listings to YAML",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("skill_registry", "/skills", [
    ["GET", "", "Search authorized skills"],
    ["GET", "/{id}", "Read authorized skill files"],
  ]),
  ...adminGroup("skill_management", "/skills/{id}", [
    ["PUT", "", "Save a skill draft"],
    ["DELETE", "", "Disable or revert a skill"],
    ["POST", "/publish", "Publish a reviewed skill revision"],
  ]),
  ...adminGroup("skill_submissions", "/skill-submissions", [
    ["GET", "", "List skill submissions (own, or the review queue)"],
    [
      "POST",
      "",
      "Submit a skill for scan and review",
      {
        body: {
          skill: {
            id: "review-request",
            team: "platform",
            name: "Review a request",
            disabled: false,
            published: false,
            allowed_teams: ["platform"],
            files: [{ path: "SKILL.md", content: "# Review a request\n" }],
          },
        },
      },
    ],
    ["GET", "/{id}", "Read a skill submission with its scan"],
    [
      "POST",
      "/{id}/approve",
      "Approve and publish a scanned submission",
      {
        body: { version: 1 },
      },
    ],
    [
      "POST",
      "/{id}/reject",
      "Reject a skill submission with a reason",
      {
        body: { version: 1, reason: "Explain what must change" },
      },
    ],
  ]),
  ...adminGroup("skill_marketplace", "", [
    ["GET", "/skill-marketplace", "Read the installable skills feed settings"],
  ]),
  ...adminGroup("skill_registry", "/skills/{id}", [
    ["GET", "/versions", "List visible skill revisions"],
    ["GET", "/versions/{revision}", "Read a visible skill revision"],
    ["GET", "/bundle", "Download authorized skill JSON bundle"],
  ]),
  ...routeGroup("quota_video", "/v1/video-jobs", "video", [
    ["GET", "", "List own asynchronous video jobs"],
    ["GET", "/{id}", "Read own persisted video job"],
    ["POST", "/{id}/refresh", "Refresh a video job from its captured provider"],
    ["DELETE", "/{id}", "Cancel or delete own video task"],
  ]),
  ...adminGroup("identity_management", "/projects", [
    ["GET", "", "List projects in accessible teams", { scope: "keys:read" }],
    ["POST", "", "Create a project under a team", { scope: "teams:manage" }],
    [
      "PUT",
      "/{team}/{id}",
      "Rename or disable a team project",
      { scope: "teams:manage" },
    ],
  ]),
  ...adminGroup(null, "", [
    ["GET", "/quota-alerts", "Read budget threshold alerts"],
  ]),
  ...adminGroup("quota_management", "", [
    ["POST", "/quota-alerts/{id}/ack", "Acknowledge budget alert"],
  ]),
  ...adminGroup("quota_finance", "/quota-finance", [
    ["GET", "/report", "Report imported provider costs and coverage"],
    ["GET", "/evidence", "Inspect reservation measurement evidence"],
    ["POST", "/imports", "Import normalized billing statement"],
    [
      "POST",
      "/import-native",
      "Import native OpenAI, Anthropic or Google cost export",
    ],
    ["POST", "/reconcile", "Recover reservation from validated measurement"],
    [
      "POST",
      "/reconcile-charge",
      "Attest matched provider charge for USD only",
    ],
    ["GET", "/retention", "Preview ledger archival"],
    ["POST", "/retention", "Archive known terminal reservations"],
    ["GET", "/archive", "Read archived ledger metadata"],
    ["GET", "/unknown-reservations", "List held unknown reservations"],
    ["POST", "/release-unknown", "Release unknown reservations by hand"],
    ["GET", "/manual-releases", "Read the trail of manual releases"],
  ]),
  ...adminGroup(null, "/quota-policies", [
    ["GET", "", "Read budget and TPM policies"],
    [
      "GET",
      "/status",
      "Read committed quotas and resets",
      {
        query: "status_version=5",
      },
    ],
    [
      "GET",
      "/ledger",
      "Read correlated quota reservations",
      {
        query: "limit=50&offset=0",
      },
    ],
  ]),
  ...adminGroup("hierarchical_quotas", "", [
    [
      "GET",
      "/quota-policies/{id}/children",
      "Read each child's use of a per-child quota template",
      {
        query: "limit=100",
      },
    ],
  ]),
  ...adminGroup("quota_management", "", [
    ["PUT", "/quota-policies/{id}", "Save a budget or TPM policy"],
    ["DELETE", "/quota-policies/{id}", "Delete or revert a quota policy"],
    ["PUT", "/quota-rates", "Approve exact connection and model rates"],
    ["DELETE", "/quota-rates", "Revert approved quota rates to YAML"],
    ["PUT", "/quota-settings", "Set quota limits and overrun alert settings"],
    ["DELETE", "/quota-settings", "Revert quota settings to YAML"],
    ["POST", "/quota-policies/adopt-base", "Adopt a reviewed quota YAML base"],
  ]),
  ...adminGroup("billing_connectors", "/quota-finance", [
    ["GET", "/connectors", "Provider cost connectors and runs"],
    ["POST", "/connectors/{id}/sync", "Synchronize a provider cost report"],
    ["GET", "/reconciliation", "Daily provider versus gateway reconciliation"],
  ]),
  ...adminGroup("optimization_insights", "/optimization", [
    [
      "GET",
      "",
      "Optimization effects, baseline comparison and recommendations",
    ],
    ["GET", "/baselines", "Optimization baselines"],
    ["POST", "/baselines", "Capture an immutable optimization baseline"],
  ]),
  ...adminGroup("external_usage_connectors", "/external-usage", [
    ["GET", "", "External usage by day, tool and model"],
    ["GET", "/connectors", "External usage connectors and runs"],
    ["POST", "/connectors/{id}/sync", "Synchronize an external usage report"],
  ]),
  ...adminGroup("attribution_groups", "/attribution-groups", [
    ["GET", "", "Read governed attribution rules"],
    ["PUT", "", "Publish governed attribution rules"],
    ["DELETE", "", "Revert attribution rules to YAML"],
    ["GET", "/versions", "Attribution rule set history"],
    ["GET", "/report", "Spend by attribution group with coverage"],
  ]),
  ...(
    [
      [
        "GET",
        "/api/v1/admin/customer-portal",
        "Customer portal trust and headers",
      ],
      [
        "PUT",
        "/api/v1/admin/customer-portal/trusted-keys/{key_id}",
        "Trust a key to assert customer identity",
      ],
      [
        "DELETE",
        "/api/v1/admin/customer-portal/trusted-keys/{key_id}",
        "Revoke customer identity trust",
      ],
      [
        "GET",
        "/api/v1/admin/customer-portal/organizations",
        "List customer organizations with spend",
      ],
      [
        "GET",
        "/api/v1/admin/customer-portal/organizations/{team}/{org}",
        "Customer organization with teams, members and profiles",
      ],
      [
        "PUT",
        "/api/v1/admin/customer-portal/organizations/{team}/{org}",
        "Create or replace a customer organization",
      ],
      [
        "DELETE",
        "/api/v1/admin/customer-portal/organizations/{team}/{org}",
        "Delete a customer organization",
      ],
      [
        "PUT",
        "/api/v1/admin/customer-portal/organizations/{team}/{org}/{kind}/{id}",
        "Create or replace a customer team, member or profile",
      ],
      [
        "DELETE",
        "/api/v1/admin/customer-portal/organizations/{team}/{org}/{kind}/{id}",
        "Delete a customer team, member or profile",
      ],
      [
        "PUT",
        "/api/v1/admin/customer-portal/organizations/{team}/{org}/members/{id}/override",
        "Set a member's expiring budget override",
      ],
      [
        "DELETE",
        "/api/v1/admin/customer-portal/organizations/{team}/{org}/members/{id}/override",
        "Clear a member's budget override",
      ],
      [
        "GET",
        "/api/v1/admin/customer-portal/usage",
        "Usage per customer and date range",
      ],
      [
        "GET",
        "/api/v1/admin/customer-portal/organizations/{team}/{org}/export",
        "Export a customer organization",
      ],
      [
        "POST",
        "/api/v1/admin/customer-portal/organizations/{team}/import",
        "Import a customer organization",
      ],
      [
        "POST",
        "/api/v1/admin/customer-portal/organizations/{team}/{org}/view-tokens",
        "Mint a self-service customer view link",
      ],
      [
        "POST",
        "/api/v1/admin/customer-portal/view-tokens/{team}/{id}/revoke",
        "Revoke a customer view link",
      ],
      [
        "GET",
        "/api/v1/admin/customer-portal/override-requests",
        "List member override approval requests",
      ],
      [
        "POST",
        "/api/v1/admin/customer-portal/organizations/{team}/{org}/members/{id}/override-requests",
        "Request a member override",
      ],
      [
        "POST",
        "/api/v1/admin/customer-portal/override-requests/{id}/approve",
        "Approve a member override request",
      ],
      [
        "POST",
        "/api/v1/admin/customer-portal/override-requests/{id}/deny",
        "Deny a member override request",
      ],
    ] as const
  ).map(([method, path, title]) => ({
    method,
    path,
    title,
    category: "Control plane" as const,
    feature: "customer_portal",
  })),
  ...endpointGroup("Control plane", "customer_self_service", "/v1", [
    ["GET", "/customer-view", "Self-service customer view (view token)"],
  ]),
  ...(
    [
      [
        "GET",
        "/api/v1/admin/customer-portal/credentials",
        "List scoped customer credentials",
      ],
      [
        "POST",
        "/api/v1/admin/customer-portal/credentials",
        "Issue a scoped customer credential",
      ],
      [
        "POST",
        "/api/v1/admin/customer-portal/credentials/{id}/revoke",
        "Revoke a scoped customer credential",
      ],
    ] as const
  ).map(([method, path, title]) => ({
    method,
    path,
    title,
    category: "Control plane" as const,
    feature: "customer_portal_credentials",
  })),
  ...adminGroup("usage_tags", "", [
    ["GET", "/usage-tags", "Read permitted usage tag taxonomy"],
  ]),
  ...adminGroup("usage_tag_management", "/usage-tags", [
    ["PUT", "", "Replace permitted usage tag taxonomy"],
    ["DELETE", "", "Revert usage tag taxonomy to YAML"],
  ]),
  ...adminGroup("prompt_registry", "/prompts", [
    ["GET", "", "Authorized prompt inventory"],
    ["GET", "/{id}", "Read private prompt definition"],
    ["GET", "/{id}/versions", "Prompt revision metadata"],
  ]),
  ...adminGroup("prompt_tracking", "", [
    [
      "GET",
      "/prompts/{id}/metrics",
      "Prompt traffic by revision: requests, latency, tokens, cost, pass rate",
    ],
  ]),
  ...adminGroup("playground_prompt_variants", "/prompts/{id}", [
    [
      "POST",
      "/versions/{revision}/render",
      "Render any readable revision for the Playground's variants",
    ],
    [
      "GET",
      "/requests/{request_id}/variables",
      "A request's prompt revision and variables, read back (audited)",
    ],
  ]),
  ...adminGroup("prompt_improve", "", [
    [
      "POST",
      "/prompts/{id}/versions/{revision}/improve",
      "Suggest an improvement through the team's chosen alias",
    ],
    ["GET", "/prompt-improve", "Improve alias of each readable team"],
    ["PUT", "/prompt-improve/{team}", "Choose a team's Improve alias"],
    ["DELETE", "/prompt-improve/{team}", "Remove a team's Improve alias"],
  ]),
  ...adminGroup("prompt_labels", "/prompts/{id}/labels", [
    ["GET", "", "Prompt labels and whether the session may move them"],
    [
      "PUT",
      "/{label}",
      "Deploy a revision, or another label's revision, to a label",
    ],
    ["DELETE", "/{label}", "Remove a prompt label"],
  ]),
  ...adminGroup("prompt_tracking", "", [
    [
      "GET",
      "/prompt-tracking",
      "Effective prompt tracking settings, headers and events",
    ],
  ]),
  ...adminGroup("prompt_registry", "", [
    [
      "GET",
      "/prompts/{id}/versions/{revision}",
      "Read immutable prompt revision",
    ],
  ]),
  ...adminGroup("prompt_management", "/prompts/{id}", [
    ["PUT", "", "Save an unpublished prompt draft"],
    ["POST", "/publish", "Explicitly publish a reviewed revision"],
  ]),
  ...adminGroup("prompt_render", "", [
    [
      "POST",
      "/prompts/{id}/render",
      "Render published text without provider calls",
    ],
  ]),
  ...adminGroup("prompt_management", "", [
    [
      "DELETE",
      "/prompts/{id}",
      "Unpublish and revert or retain prompt tombstone",
    ],
  ]),
  ...adminGroup("metadata_retention", "/retention", [
    ["GET", "", "Metadata retention policy and scheduler"],
    ["PUT", "", "Set explicitly confirmed metadata retention"],
    ["DELETE", "", "Revert metadata retention policy to YAML"],
    ["GET", "/preview", "Read-only bounded retention preview"],
  ]),
  ...adminGroup("audit_retention", "/audit-retention", [
    ["GET", "", "Contractual audit retention policy and last purge"],
    [
      "PUT",
      "",
      "Tighten audit retention (floor/ceiling kept)",
      {
        body: {
          base_fingerprint: "<from GET>",
          version: 0,
          policy: {
            retain_days: 400,
            minimum_days: 365,
            maximum_days: 0,
            batch_size: 500,
            interval: "1h",
          },
          confirm_delete_expired_audit: true,
        },
      },
    ],
    [
      "DELETE",
      "",
      "Revert audit retention to YAML",
      {
        body: { base_fingerprint: "<from GET>", version: 1 },
      },
    ],
    ["GET", "/preview", "Read-only bounded audit purge preview"],
  ]),
  ...adminGroup("audit_tamper_evidence", "/audit-chain", [
    ["GET", "", "Audit hash chain head, anchor and last verification"],
    ["POST", "/verify", "Verify the whole audit hash chain"],
  ]),
  ...adminGroup("legal_holds", "/legal-holds", [
    ["GET", "", "Legal holds (active first)"],
    [
      "POST",
      "",
      "Place a legal hold",
      {
        body: { reason: "Litigation hold", reference: "CASE-42" },
      },
    ],
    [
      "POST",
      "/{id}/release",
      "Release a legal hold with a reason",
      {
        body: { reason: "Case closed" },
      },
    ],
  ]),
  ...adminGroup("end_user_deletion", "/end-user-deletions", [
    [
      "POST",
      "",
      "Dry run or erase one end user's stored data in a team",
      {
        body: { team: "support", end_user: "customer-8841", dry_run: true },
      },
    ],
    ["GET", "", "Recent end-user deletion jobs"],
    ["GET", "/{id}", "One end-user deletion job"],
  ]),
  ...adminGroup("entitlement_management", "/entitlements", [
    ["GET", "", "Plan rights and team assignments"],
    ["PUT", "/plans", "Create or update an explicit feature plan"],
    ["DELETE", "/plans", "Revert a feature plan override"],
    ["PUT", "/teams", "Assign a team feature plan"],
    ["DELETE", "/teams", "Revert a team plan assignment"],
  ]),
  ...adminGroup(
    "organization_plan_entitlements",
    "/entitlements/organizations",
    [
      ["PUT", "", "Assign an organization plan ceiling"],
      ["DELETE", "", "Revert an organization plan ceiling"],
    ],
  ),
  ...adminGroup("durable_usage", "", [
    ["GET", "/durable-usage", "Durable usage receipt states"],
  ]),
  ...adminGroup("exact_cache", "/cache", [
    ["GET", "", "Process exact cache status"],
    ["DELETE", "", "Purge this process exact cache"],
  ]),
  ...adminGroup("semantic_cache", "/semantic-cache", [
    ["GET", "", "Semantic chat cache status"],
    ["DELETE", "", "Purge the semantic chat cache"],
  ]),
  ...adminGroup("resilience_management", "/resiliency", [
    [
      "GET",
      "",
      "Current resilience policy and effective defaults",
      {
        query: "version=2",
      },
    ],
    [
      "PUT",
      "",
      "Update resilience policy",
      {
        body: {
          version: 0,
          resiliency: {
            circuit_breaker: { failure_threshold: 3, open_duration: "30s" },
          },
        },
      },
    ],
    [
      "DELETE",
      "",
      "Revert resilience policy to YAML",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("boot_settings_management", "", [
    [
      "GET",
      "/boot-settings",
      "Inspect desired and applied HTTP restart settings",
    ],
    [
      "PUT",
      "/boot-settings",
      "Save HTTP settings for the next restart",
      {
        body: {
          version: 0,
          server: {
            read_timeout: "30s",
            read_header_timeout: "5s",
            idle_timeout: "1m",
            listen_backlog: 4096,
          },
        },
      },
    ],
    [
      "DELETE",
      "/boot-settings",
      "Revert HTTP restart settings to YAML",
      {
        body: { version: 0 },
      },
    ],
    [
      "GET",
      "/database-settings",
      "Inspect database step bounds and pool shares",
    ],
    [
      "PUT",
      "/database-settings",
      "Save database step bounds for the next restart",
      {
        body: {
          version: 0,
          database: {
            admission_timeout: "2s",
            admin_timeout: "5s",
            background_timeout: "5s",
          },
        },
      },
    ],
    [
      "DELETE",
      "/database-settings",
      "Revert database step bounds to YAML",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("log_destination_management", "/log-destination-policy", [
    ["GET", "", "Current metadata destination policy and operator templates"],
    [
      "PUT",
      "",
      "Replace metadata delivery policy from operator templates",
      {
        body: { version: 0, destinations: [] },
      },
    ],
    [
      "DELETE",
      "",
      "Revert metadata destination policy to YAML",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("realtime_management", "/realtime-policy", [
    ["GET", "", "Current Realtime policy for new sessions"],
    [
      "PUT",
      "",
      "Replace Realtime policy for new sessions",
      {
        body: {
          version: 0,
          realtime: {
            max_session: "30m",
            max_sessions_per_key: 100,
            key_session_limits: {},
            default_max_output_tokens: 4096,
          },
        },
      },
    ],
    [
      "DELETE",
      "",
      "Revert Realtime policy to YAML",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("logging_management", "/logging", [
    ["GET", "", "Current runtime logging minimum and applied source"],
    [
      "PUT",
      "",
      "Change the logging minimum without restart",
      {
        body: { version: 0, level: "warn" },
      },
    ],
    [
      "DELETE",
      "",
      "Revert the runtime logging minimum to YAML",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("stream_timeout_management", "/stream-timeouts", [
    ["GET", "", "Current stream timeouts and their source"],
    [
      "PUT",
      "",
      "Override stream timeouts for new streams",
      {
        body: { version: 0, stream_timeouts: { idle: "180s" } },
      },
    ],
    [
      "DELETE",
      "",
      "Revert stream timeouts to YAML",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("license_management", "/license", [
    ["GET", "", "Read safe enterprise license status"],
    ["PUT", "", "Activate a vendor-signed enterprise license"],
    ["DELETE", "", "Restore the YAML enterprise license"],
  ]),
  ...adminGroup("cost_adjustments", "/cost-adjustments", [
    ["GET", "", "Provider discounts and margins"],
    [
      "PUT",
      "",
      "Replace provider discounts and margins",
      {
        body: {
          version: 0,
          cost_adjustments: {
            discounts: { global: 0.05 },
            margins: { global: { percent: 0.1 } },
          },
        },
      },
    ],
    [
      "DELETE",
      "",
      "Revert discounts and margins to YAML",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("jwt_inference", "/jwt-bindings", [
    ["GET", "", "Inference JWT subject bindings"],
    [
      "PUT",
      "",
      "Bind JWT subject to managed identity",
      {
        body: {
          subject: "$JWT_SUBJECT",
          key_id: "$KEY_ID",
          disabled: false,
          version: 0,
          trust_fingerprint: "$JWT_TRUST_FINGERPRINT",
        },
      },
    ],
    [
      "DELETE",
      "",
      "Revert JWT subject binding to YAML",
      {
        body: {
          subject: "$JWT_SUBJECT",
          version: 0,
          trust_fingerprint: "$JWT_TRUST_FINGERPRINT",
        },
      },
    ],
  ]),
  ...endpointGroup("Control plane", "scim", "/scim/v2", [
    [
      "GET",
      "/ServiceProviderConfig",
      "SCIM service provider configuration",
      {
        publicAuth: true,
      },
    ],
    [
      "GET",
      "/Users",
      "SCIM list provisioned users",
      {
        publicAuth: true,
        query: "filter=userName%20eq%20%22ana%40example.com%22",
      },
    ],
    [
      "POST",
      "/Users",
      "SCIM provision console user (role user, no teams)",
      {
        publicAuth: true,
        body: {
          schemas: ["urn:ietf:params:scim:schemas:core:2.0:User"],
          userName: "ana@example.com",
          externalId: "$OIDC_SUBJECT",
        },
      },
    ],
    [
      "GET",
      "/Users/{id}",
      "SCIM read provisioned user",
      {
        publicAuth: true,
      },
    ],
    [
      "PATCH",
      "/Users/{id}",
      "SCIM disable user (active=false)",
      {
        publicAuth: true,
        body: {
          schemas: ["urn:ietf:params:scim:api:messages:2.0:PatchOp"],
          Operations: [{ op: "replace", path: "active", value: false }],
        },
      },
    ],
    [
      "PUT",
      "/Users/{id}",
      "SCIM replace user (only active applies)",
      {
        publicAuth: true,
        body: { userName: "ana@example.com", active: false },
      },
    ],
    [
      "DELETE",
      "/Users/{id}",
      "SCIM delete (disables) user",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...endpointGroup("Control plane", "scim_groups", "/scim/v2/Groups", [
    [
      "GET",
      "",
      "SCIM list groups",
      {
        publicAuth: true,
      },
    ],
    [
      "POST",
      "",
      "SCIM create group",
      {
        publicAuth: true,
      },
    ],
    [
      "GET",
      "/{id}",
      "SCIM read group",
      {
        publicAuth: true,
      },
    ],
    [
      "PUT",
      "/{id}",
      "SCIM replace group",
      {
        publicAuth: true,
      },
    ],
    [
      "PATCH",
      "/{id}",
      "SCIM change group members",
      {
        publicAuth: true,
      },
    ],
    [
      "DELETE",
      "/{id}",
      "SCIM delete group",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...endpointGroup("Control plane", "scim", "", [
    [
      "GET",
      "/scim/v2/ResourceTypes",
      "SCIM resource types",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...adminGroup("oidc_backchannel_logout", "", [
    [
      "POST",
      "/auth/oidc/backchannel-logout",
      "OIDC signed backchannel logout",
      {
        publicAuth: true,
        urlEncoded: true,
        body: { logout_token: "$OIDC_LOGOUT_TOKEN" },
      },
    ],
  ]),
  ...adminGroup("analytics_export", "", [
    [
      "GET",
      "/analytics/export",
      "Export analytics summary CSV",
      {
        query: "from=2026-10-01T00:00:00Z&to=2026-10-02T00:00:00Z",
        output: "analytics-summary.csv",
      },
    ],
  ]),
  ...adminGroup("usage_analytics", "", [
    [
      "GET",
      "/analytics/query",
      "Structured usage query (group by, bucket, metrics)",
      {
        query:
          "group_by=team,model&bucket=hour&timezone=America/Sao_Paulo&metrics=requests,errors&order_by=requests&limit=10",
      },
    ],
  ]),
  ...adminGroup("analytics_saved_views", "/analytics/views", [
    ["GET", "", "List your saved analytics views and team shares"],
    [
      "POST",
      "",
      "Save an analytics view (private or shared with one team)",
      {
        body: {
          name: "Weekly traffic",
          description: "Requests and top models",
          team: "platform",
          definition: {
            schema: 1,
            filters: { range: "7d" },
            widgets: [
              {
                title: "Requests over time",
                measure: "requests",
                group_by: "time",
                chart: "line",
              },
              {
                title: "Top models by tokens",
                measure: "tokens",
                group_by: "model",
                chart: "bar",
                limit: 10,
              },
            ],
          },
        },
      },
    ],
    ["GET", "/{id}", "Read a saved analytics view"],
    [
      "PUT",
      "/{id}",
      "Replace your saved analytics view (compare-and-set)",
      {
        body: {
          version: 1,
          name: "Weekly traffic",
          definition: {
            schema: 1,
            filters: { range: "7d" },
            widgets: [
              {
                title: "Requests over time",
                measure: "requests",
                group_by: "time",
                chart: "line",
              },
              {
                title: "Top models by tokens",
                measure: "tokens",
                group_by: "model",
                chart: "bar",
                limit: 10,
              },
            ],
          },
        },
      },
    ],
    [
      "DELETE",
      "/{id}",
      "Delete a saved analytics view at its version",
      {
        query: "version=1",
      },
    ],
  ]),
  ...adminGroup("usage_valuation", "", [
    [
      "GET",
      "/valuation",
      "Estimated usage valuation and coverage",
      {
        query: "offset=0",
      },
    ],
  ]),
  ...adminGroup("usage_revaluation", "/valuation/revalue", [
    [
      "POST",
      "/preview",
      "Preview recalculation of missing usage costs",
      {
        scope: "valuation:revalue",
        body: { from: "2026-12-01T00:00:00Z", to: "2026-12-02T00:00:00Z" },
      },
    ],
    [
      "POST",
      "",
      "Apply a preview of recalculated usage costs",
      {
        scope: "valuation:revalue",
        body: {
          from: "2026-12-01T00:00:00Z",
          to: "2026-12-02T00:00:00Z",
          fingerprint: "<preview fingerprint>",
        },
      },
    ],
  ]),
  ...adminGroup("budget_charge_reports", "", [
    [
      "GET",
      "/valuation/consistency",
      "Budget charge beside the estimate, per window",
    ],
  ]),
  ...endpointGroup("Inference", "mcp_execution", "/v1/mcp/servers/{id}/tools", [
    [
      "GET",
      "",
      "Discover authorized MCP tools",
      {
        scope: "mcp:read + mcp:execute",
      },
    ],
    [
      "POST",
      "/call",
      "Call an authorized MCP tool",
      {
        scope: "mcp:read + mcp:execute",
        body: { name: "example_tool", arguments: {} },
      },
    ],
  ]),
  ...endpointGroup("Inference", "mcp_ingress", "/v1/mcp/servers/{id}/mcp", [
    [
      "POST",
      "",
      "MCP protocol endpoint for one server (initialize, tools/list, tools/call)",
      {
        scope: "mcp:read + mcp:execute",
        body: { jsonrpc: "2.0", id: 1, method: "tools/list", params: {} },
      },
    ],
    [
      "GET",
      "",
      "MCP server stream for one server (answers 405: no server-initiated stream)",
      {
        scope: "mcp:read + mcp:execute",
      },
    ],
    [
      "DELETE",
      "",
      "End an MCP protocol session for one server",
      {
        scope: "mcp:read + mcp:execute",
      },
    ],
  ]),
  ...endpointGroup("Inference", "mcp_composition", "/v1/mcp", [
    [
      "POST",
      "",
      "Composed MCP endpoint over the approved servers",
      {
        scope: "mcp:read + mcp:execute",
        body: { jsonrpc: "2.0", id: 1, method: "tools/list", params: {} },
      },
    ],
    [
      "GET",
      "",
      "Composed MCP server stream (answers 405: no server-initiated stream)",
      {
        scope: "mcp:read + mcp:execute",
      },
    ],
    [
      "DELETE",
      "",
      "End a composed MCP protocol session",
      {
        scope: "mcp:read + mcp:execute",
      },
    ],
  ]),
  ...endpointGroup("System", "mcp_ingress", "", [
    [
      "GET",
      "/.well-known/oauth-protected-resource/v1/mcp/servers/{id}/mcp",
      "Protected resource metadata for one server's MCP endpoint (RFC 9728)",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...endpointGroup("System", "mcp_composition", "", [
    [
      "GET",
      "/.well-known/oauth-protected-resource/v1/mcp",
      "Protected resource metadata for the composed MCP endpoint (RFC 9728)",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...endpointGroup("Inference", "mcp_code_mode", "/v1/mcp/code", [
    [
      "POST",
      "/search",
      "Code mode: search authorized tools (no schemas)",
      {
        scope: "mcp:read + mcp:execute",
        body: { query: "open issues", limit: 5 },
      },
    ],
    [
      "POST",
      "/schema",
      "Code mode: one tool's live input schema",
      {
        scope: "mcp:read + mcp:execute",
        body: { server_id: "tracker", tool: "count_issues" },
      },
    ],
    [
      "POST",
      "/execute",
      "Code mode: run a sandboxed JavaScript program over authorized tools",
      {
        scope: "mcp:read + mcp:execute",
        body: {
          program:
            'let n = 0; for (const label of ["bug", "docs"]) { n += JSON.parse(tools.call("tracker", "count_issues", { label }).content[0].text).count; } return { n };',
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", "mcp_tool_search", "/v1", [
    [
      "POST",
      "/mcp/tools/search",
      "Search authorized MCP tools",
      {
        scope: "mcp:read + mcp:execute",
        body: { query: "weather forecast", limit: 5 },
      },
    ],
  ]),
  ...endpointGroup("Inference", "asset_discovery", "/v1", [
    [
      "GET",
      "/assets",
      "Discover the private assets a key may use",
      {
        query: "q=forecast&limit=20",
      },
    ],
  ]),
  ...adminGroup("price_book_management", "/price-book", [
    ["GET", "", "Current manual price book"],
    [
      "PUT",
      "",
      "Replace manual price book",
      {
        body: { version: 0, prices: [] },
      },
    ],
    [
      "DELETE",
      "",
      "Revert manual price book to YAML",
      {
        body: { version: 0 },
      },
    ],
    [
      "GET",
      "/history",
      "Manual price book revision history",
      {
        query: "limit=20",
      },
    ],
    ["GET", "/history/{version}", "Preserved manual price book revision"],
  ]),
  ...adminGroup("catalog_review", "/catalog", [
    [
      "GET",
      "/drafts",
      "Imported catalog drafts",
      {
        query: "limit=20",
      },
    ],
    [
      "POST",
      "/drafts",
      "Import a catalog as a reviewed draft",
      {
        body: { source: "modelsdev" },
      },
    ],
    ["GET", "/drafts/{id}", "Catalog draft with its diff"],
    [
      "POST",
      "/drafts/{id}/decisions",
      "Approve or reject catalog draft entries",
      {
        body: { approve: [1], reject: [], effective_from: null },
      },
    ],
    [
      "GET",
      "/archive",
      "Approved catalog archive with effective windows",
      {
        query: "limit=50",
      },
    ],
  ]),
  ...adminGroup("gitops_source_of_truth", "/source-of-truth", [
    [
      "GET",
      "",
      "GitOps dry run: what the file shadows and what exists only in the database",
    ],
    [
      "POST",
      "/apply",
      "Apply a reviewed GitOps dry run",
      {
        body: { digest: "" },
      },
    ],
  ]),
  ...adminGroup("fx_display", "/fx", [
    ["GET", "", "Display currency and the latest reference rates"],
    [
      "PUT",
      "/preference",
      "Set a user or organization display currency",
      {
        body: { scope: "user", currency: "EUR" },
      },
    ],
    [
      "GET",
      "/budget-conversions",
      "Budgets entered in another currency and the rate used",
      {
        query: "policy_id=team_budget",
      },
    ],
  ]),
  ...adminGroup("reversible_disable", "", [
    ["POST", "/keys/{id}/disable", "Disable a managed key (reversible)"],
    ["POST", "/keys/{id}/enable", "Enable a disabled managed key"],
    ["POST", "/teams/{id}/disable", "Disable a team (reversible)"],
    ["POST", "/teams/{id}/enable", "Enable a disabled team"],
    ["POST", "/users/{id}/enable", "Enable a disabled console user"],
  ]),
  ...adminGroup("trash_restore", "", [
    [
      "POST",
      "/recycle-bin/{kind}/{id}/restore",
      "Restore from the recycle bin",
    ],
  ]),
  ...adminGroup("key_rotation", "/keys/{id}", [
    [
      "POST",
      "/rotate",
      "Rotate key credential with overlap",
      {
        body: { version: 0, overlap_seconds: 300, expires_at: null },
      },
    ],
    [
      "GET",
      "/credentials",
      "Key credential history",
      {
        query: "limit=50",
      },
    ],
    [
      "POST",
      "/credentials/{credential_id}/retire",
      "Retire an old key credential",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup(null, "", [
    ["GET", "/routing-status", "Process routing and destination admission"],
  ]),
  ...endpointGroup(
    "Control plane",
    "image_input_translation",
    "/api/v1/admin",
    [["GET", "/image-inputs", "Image input translation and download bounds"]],
  ),
  ...adminGroup(null, "", [
    [
      "GET",
      "/file-inputs",
      "File inputs on Gemini targets and file defaults per alias",
    ],
  ]),
  ...endpointGroup("Inference", null, "/v1", [
    [
      "GET",
      "/models",
      "List accessible models",
      {
        scope: "route:models",
      },
    ],
    [
      "GET",
      "/models/{id}",
      "Retrieve a model",
      {
        scope: "route:models",
      },
    ],
    [
      "POST",
      "/chat/completions",
      "Chat completions",
      {
        scope: "route:chat",
        capability: "chat",
        body: {
          model: "$MODEL",
          messages: [{ role: "user", content: "Hello from the gateway" }],
          stream: false,
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", "openai_responses", "/v1", [
    [
      "POST",
      "/responses",
      "OpenAI Responses (native)",
      {
        scope: "route:responses",
        capability: "responses",
        body: {
          model: "$MODEL",
          input: "Hello from the gateway",
          store: false,
          stream: false,
        },
      },
    ],
  ]),
  ...routeGroup("responses_lifecycle", "/v1/responses/{id}", "responses", [
    ["GET", "", "Retrieve a stored response"],
    ["DELETE", "", "Delete a stored response"],
    ["POST", "/cancel", "Cancel a background response"],
    ["GET", "/input_items", "List response input items"],
  ]),
  ...routeGroup("conversations", "/v1/conversations", "responses", [
    [
      "POST",
      "",
      "Create a conversation",
      {
        body: {
          model: "$MODEL",
          items: [
            {
              type: "message",
              role: "user",
              content: "Hello from the gateway",
            },
          ],
          metadata: { topic: "demo" },
        },
      },
    ],
    ["GET", "/{id}", "Retrieve a conversation"],
    [
      "POST",
      "/{id}",
      "Update conversation metadata",
      {
        body: { metadata: { topic: "support" } },
      },
    ],
    ["DELETE", "/{id}", "Delete a conversation"],
    [
      "GET",
      "/{id}/items",
      "List conversation items",
      {
        query: "limit=20&order=asc",
      },
    ],
    [
      "POST",
      "/{id}/items",
      "Add conversation items",
      {
        body: {
          items: [{ type: "message", role: "user", content: "One more turn" }],
        },
      },
    ],
    ["GET", "/{id}/items/{item_id}", "Retrieve a conversation item"],
    ["DELETE", "/{id}/items/{item_id}", "Delete a conversation item"],
  ]),
  ...routeGroup("containers", "/v1/containers", "responses", [
    [
      "POST",
      "",
      "Create a code interpreter container",
      {
        body: {
          name: "analysis",
          model: "$MODEL",
          file_ids: ["$FILE_ID"],
          expires_after: { anchor: "last_active_at", minutes: 5 },
        },
      },
    ],
    [
      "GET",
      "",
      "List the team's containers",
      {
        query: "limit=20&order=desc",
      },
    ],
    ["GET", "/{id}", "Retrieve a container"],
    ["DELETE", "/{id}", "Delete a container"],
    [
      "POST",
      "/{id}/files",
      "Add a team file to a container",
      {
        body: { file_id: "$FILE_ID" },
      },
    ],
    [
      "GET",
      "/{id}/files",
      "List the files of a container",
      {
        query: "limit=20",
      },
    ],
    ["GET", "/{id}/files/{file_id}", "Retrieve a container file"],
    ["DELETE", "/{id}/files/{file_id}", "Delete a container file"],
    ["GET", "/{id}/files/{file_id}/content", "Download a container file"],
  ]),
  ...endpointGroup("Inference", "anthropic_messages", "/v1/messages", [
    [
      "POST",
      "",
      "Anthropic Messages (native)",
      {
        scope: "route:messages",
        capability: "messages",
        body: {
          model: "$MODEL",
          max_tokens: 256,
          messages: [{ role: "user", content: "Hello from the gateway" }],
          stream: false,
        },
      },
    ],
    [
      "POST",
      "/count_tokens",
      "Count Anthropic message tokens",
      {
        scope: "route:messages",
        capability: "messages",
      },
    ],
  ]),
  ...endpointGroup("Inference", "openai_responses", "/v1/responses", [
    [
      "POST",
      "/input_tokens",
      "Count Responses input tokens",
      {
        scope: "route:responses",
        capability: "responses",
      },
    ],
    [
      "POST",
      "/compact",
      "Compact a Responses context window",
      {
        scope: "route:responses",
        capability: "responses",
        body: {
          model: "$MODEL",
          input: [
            { role: "user", content: "Plan a three-day trip to Lisbon." },
            { role: "assistant", content: "Day 1: Alfama. Day 2: Belém." },
          ],
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", "gemini_generate_content", "/v1beta/models", [
    [
      "POST",
      "/{model}:generateContent",
      "Gemini GenerateContent (native)",
      {
        scope: "route:generate_content",
        capability: "generate_content",
        body: {
          contents: [{ parts: [{ text: "Hello from the gateway" }] }],
        },
      },
    ],
    [
      "POST",
      "/{model}:streamGenerateContent",
      "Gemini GenerateContent stream (native)",
      {
        query: "alt=sse",
        scope: "route:generate_content",
        capability: "generate_content",
        body: {
          contents: [{ parts: [{ text: "Hello from the gateway" }] }],
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", "google_code_assist", "/code-assist", [
    [
      "POST",
      "/{call}",
      "Google Code Assist call (Antigravity plan, through the local forwarder)",
      {
        scope: "route:code_assist",
        capability: "code_assist",
      },
    ],
    [
      "GET",
      "/v1internal/operations/{operation}",
      "Google Code Assist operation poll (Antigravity plan)",
      {
        scope: "route:code_assist",
        capability: "code_assist",
      },
    ],
  ]),
  ...endpointGroup("Inference", null, "/v1", [
    [
      "POST",
      "/embeddings",
      "Embeddings",
      {
        scope: "route:embeddings",
        capability: "embeddings",
        body: { model: "$MODEL", input: "Search this sentence" },
      },
    ],
    [
      "POST",
      "/images/generations",
      "Image generation",
      {
        scope: "route:images",
        capability: "images",
        body: {
          model: "$MODEL",
          prompt: "A landscape at sunrise",
          size: "1024x1024",
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", null, "", [
    [
      "POST",
      "/v1beta/decisions",
      "Gemini decisions (noul, choice and score questions)",
      {
        scope: "route:gemini_decisions",
        capability: "gemini_decisions",
        body: {
          model: "$MODEL",
          input:
            "The blue mug I ordered on Monday arrived cracked on Wednesday.",
          questions: {
            is_damaged: {
              type: "noul",
              instructions: "Did the item arrive damaged?",
            },
            tone: {
              type: "choice",
              instructions: "What is the customer's tone?",
              criteria: {
                calm: "neutral or polite",
                angry: "upset or hostile",
              },
            },
          },
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", "gemini_interactions", "", [
    [
      "POST",
      "/v1beta/interactions",
      "Gemini Interactions (native)",
      {
        scope: "route:interactions",
        capability: "interactions",
        body: {
          model: "$MODEL",
          input: "Hello from the gateway",
          store: false,
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", "gemini_interactions", "/v1", [
    [
      "POST",
      "/interactions",
      "Gemini Interactions (native, stable path)",
      {
        scope: "route:interactions",
        capability: "interactions",
        body: {
          model: "$MODEL",
          input: "Hello from the gateway",
          store: false,
        },
      },
    ],
  ]),
  ...routeGroup(
    "gemini_interactions",
    "/v1beta/interactions/{id}",
    "interactions",
    [
      ["GET", "", "Retrieve a stored interaction"],
      ["DELETE", "", "Delete a stored interaction"],
      ["POST", "/cancel", "Cancel a running interaction"],
    ],
  ),
  ...routeGroup(
    "gemini_interactions",
    "/v1/interactions/{id}",
    "interactions",
    [
      ["GET", "", "Retrieve a stored interaction (stable path)"],
      ["DELETE", "", "Delete a stored interaction (stable path)"],
      ["POST", "/cancel", "Cancel a running interaction (stable path)"],
    ],
  ),
  ...endpointGroup("Inference", null, "/v1", [
    [
      "POST",
      "/images/edits",
      "Image edit (JSON or multipart image files)",
      {
        scope: "route:image_edits",
        capability: "image_edits",
        body: {
          model: "$MODEL",
          prompt: "Add a red kite to the sky",
          images: [{ image_url: "data:image/png;base64,$IMAGE_BASE64" }],
          size: "1024x1024",
        },
      },
    ],
    [
      "POST",
      "/audio/speech",
      "Speech synthesis",
      {
        scope: "route:audio_speech",
        capability: "audio_speech",
        body: { model: "$MODEL", input: "Hello world", voice: "alloy" },
        output: "speech.mp3",
      },
    ],
  ]),
  ...endpointGroup("Inference", "speech_voices", "/v1", [
    [
      "GET",
      "/audio/voices",
      "List speech voices",
      {
        scope: "route:audio_speech",
        capability: "audio_speech",
      },
    ],
  ]),
  ...endpointGroup("Inference", null, "/v1", [
    [
      "POST",
      "/audio/transcriptions",
      "Audio transcription",
      {
        scope: "route:audio_transcriptions",
        capability: "audio_transcriptions",
        multipart: true,
      },
    ],
    [
      "POST",
      "/videos/generations",
      "Video generation",
      {
        scope: "route:video",
        capability: "video",
        body: { model: "$MODEL", prompt: "A city at dusk" },
      },
    ],
    [
      "POST",
      "/rerank",
      "Rerank",
      {
        scope: "route:rerank",
        capability: "rerank",
        body: {
          model: "$MODEL",
          query: "What is a gateway?",
          documents: ["An API gateway routes requests.", "The sky is blue."],
        },
      },
    ],
    [
      "POST",
      "/decisions",
      "Decision",
      {
        scope: "route:decisions",
        capability: "decisions",
        body: {
          model: "$MODEL",
          input: "I love this product",
          questions: [
            {
              type: "choice",
              name: "sentiment",
              instructions: "Classify the sentiment of the input",
              choices: [{ value: "positive" }, { value: "negative" }],
            },
          ],
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", "systemone_decisions", "/v1", [
    [
      "POST",
      "/systemone",
      "System One decisions (Jev / Clef)",
      {
        scope: "route:systemone",
        capability: "systemone",
        body: {
          model: "$MODEL",
          state: "Customer requests a refund today.",
          questions: {
            refund: { type: "noul", instructions: "Is this a refund request?" },
            urgency: {
              type: "choice",
              instructions: "How urgent is this?",
              criteria: { low: "Can wait", high: "Needs action today" },
            },
          },
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", null, "/v1", [
    [
      "POST",
      "/moderations",
      "Moderation",
      {
        scope: "route:moderations",
        capability: "moderations",
        body: { model: "$MODEL", input: "A sample message" },
      },
    ],
  ]),
  ...endpointGroup("Inference", "vector_stores", "/v1/vector_stores", [
    [
      "POST",
      "/{id}/search",
      "Vector stores: list and search (owned or shared)",
      {
        scope: "vector_store:read",
        body: { query: "How are pods scheduled?", max_num_results: 5 },
      },
    ],
    [
      "GET",
      "",
      "List vector stores of my team",
      {
        scope: "vector_store:read",
      },
    ],
    [
      "GET",
      "/{id}",
      "Get vector store",
      {
        scope: "vector_store:read",
      },
    ],
    [
      "POST",
      "/{id}/files",
      "Attach an uploaded file to a vector store",
      {
        scope: "vector_store:write",
        body: {
          file_id: "file-...",
          chunking_strategy: {
            type: "static",
            static: { max_chunk_size_tokens: 400, chunk_overlap_tokens: 100 },
          },
        },
      },
    ],
    [
      "POST",
      "/{id}/file_batches",
      "Index up to 20 files at once",
      {
        scope: "vector_store:write",
        body: { file_ids: ["file-...", "file-..."] },
      },
    ],
    [
      "GET",
      "/{id}/file_batches/{batch_id}",
      "Get a file batch",
      {
        scope: "vector_store:read",
      },
    ],
    [
      "POST",
      "/{id}/file_batches/{batch_id}/cancel",
      "Cancel a file batch (returns the finished batch)",
      {
        scope: "vector_store:write",
      },
    ],
    [
      "GET",
      "/{id}/file_batches/{batch_id}/files",
      "List the files of a batch",
      {
        scope: "vector_store:read",
      },
    ],
    [
      "GET",
      "/{id}/files",
      "List vector store files",
      {
        scope: "vector_store:read",
      },
    ],
    [
      "GET",
      "/{id}/files/{file_id}",
      "Get a vector store file",
      {
        scope: "vector_store:read",
      },
    ],
    [
      "DELETE",
      "/{id}/files/{file_id}",
      "Remove a file from a vector store",
      {
        scope: "vector_store:write",
      },
    ],
    [
      "GET",
      "/{id}/documents",
      "List documents",
      {
        scope: "vector_store:read",
      },
    ],
    [
      "POST",
      "/{id}/documents",
      "Vector stores: create, ingest and delete (owner team)",
      {
        scope: "vector_store:write",
        body: {
          title: "Scheduling runbook",
          text: "Kubernetes schedules pods on nodes with free resources.",
          attributes: { kind: "runbook" },
        },
      },
    ],
    [
      "POST",
      "",
      "Create vector store",
      {
        scope: "vector_store:write",
        body: { name: "Runbooks", embedding_model: "$MODEL" },
      },
    ],
    [
      "DELETE",
      "/{id}/documents/{doc_id}",
      "Delete document",
      {
        scope: "vector_store:write",
      },
    ],
    [
      "DELETE",
      "/{id}",
      "Delete vector store",
      {
        scope: "vector_store:write",
      },
    ],
  ]),
  ...endpointGroup("Inference", "batches", "/v1", [
    [
      "POST",
      "/batches",
      "Batches: upload JSONL files and run batches",
      {
        scope: "batches:write",
        body: {
          input_file_id: "$FILE_ID",
          endpoint: "/v1/chat/completions",
          completion_window: "24h",
        },
      },
    ],
    [
      "POST",
      "/files",
      "Upload a file (multipart: file, purpose=batch)",
      {
        scope: "batches:write",
      },
    ],
    [
      "GET",
      "/files",
      "List files",
      {
        scope: "batches:write",
      },
    ],
    [
      "GET",
      "/files/{id}",
      "Get a file",
      {
        scope: "batches:write",
      },
    ],
    [
      "DELETE",
      "/files/{id}",
      "Delete a file",
      {
        scope: "batches:write",
      },
    ],
    [
      "GET",
      "/files/{id}/content",
      "Download file content",
      {
        scope: "batches:write",
      },
    ],
    [
      "GET",
      "/batches",
      "List batches",
      {
        scope: "batches:write",
      },
    ],
    [
      "GET",
      "/batches/{id}",
      "Get a batch",
      {
        scope: "batches:write",
      },
    ],
    [
      "POST",
      "/batches/{id}/cancel",
      "Cancel a batch",
      {
        scope: "batches:write",
      },
    ],
  ]),
  ...endpointGroup("Inference", "message_batches", "/v1/messages/batches", [
    [
      "POST",
      "",
      "Message batches: create (Anthropic shape)",
      {
        scope: "batches:write",
        body: {
          requests: [
            {
              custom_id: "first",
              params: {
                model: "$MODEL",
                max_tokens: 64,
                messages: [{ role: "user", content: "Hello" }],
              },
            },
          ],
        },
      },
    ],
    [
      "GET",
      "",
      "List message batches",
      {
        scope: "batches:write",
      },
    ],
    [
      "GET",
      "/{id}",
      "Get a message batch",
      {
        scope: "batches:write",
      },
    ],
    [
      "POST",
      "/{id}/cancel",
      "Cancel a message batch",
      {
        scope: "batches:write",
      },
    ],
    [
      "GET",
      "/{id}/results",
      "Message batch results (JSONL)",
      {
        scope: "batches:write",
      },
    ],
    [
      "DELETE",
      "/{id}",
      "Delete an ended message batch",
      {
        scope: "batches:write",
      },
    ],
  ]),
  ...routeGroup(null, "/v1/fine_tuning/jobs", "fine_tuning", [
    [
      "POST",
      "",
      "Fine-tuning: create a job from a team training file",
      {
        body: {
          model: "$MODEL",
          training_file: "$FILE_ID",
        },
      },
    ],
    ["GET", "", "List the team's fine-tuning jobs"],
    ["GET", "/{id}", "Get a fine-tuning job"],
    ["POST", "/{id}/cancel", "Cancel a fine-tuning job"],
    ["POST", "/{id}/pause", "Pause a fine-tuning job"],
    ["POST", "/{id}/resume", "Resume a paused fine-tuning job"],
    ["GET", "/{id}/events", "List fine-tuning job events"],
    ["GET", "/{id}/checkpoints", "List fine-tuning job checkpoints"],
  ]),
  ...endpointGroup("Inference", "session_explorer", "/v1", [
    [
      "POST",
      "/sessions/{id}/close",
      "Sessions: end a session's idle wait for its session evaluators",
      {
        scope: "scores:write",
      },
    ],
  ]),
  ...endpointGroup("Inference", "evals", "/v1", [
    [
      "POST",
      "/scores",
      "Scores: send feedback on a request or session",
      {
        scope: "scores:write",
        body: {
          name: "thumbs",
          data_type: "boolean",
          value: 1,
          comment: "helpful",
          target: { type: "request", id: "$REQUEST_ID" },
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", "evals_public_api", "/v1/datasets", [
    [
      "GET",
      "",
      "Evals read: list the key team's datasets",
      {
        query: "page=1&limit=50",
        scope: "evals:read",
      },
    ],
    [
      "GET",
      "/{name}",
      "Datasets: read one dataset by name",
      {
        scope: "evals:read",
      },
    ],
    [
      "GET",
      "/{name}/items",
      "Datasets: page the items at one instant",
      {
        query: "page=1&limit=50",
        scope: "evals:read",
      },
    ],
    [
      "GET",
      "/{name}/runs",
      "Experiments: list the runs of a dataset",
      {
        scope: "evals:read",
      },
    ],
    [
      "GET",
      "/{name}/runs/{run}",
      "Experiments: read a run with items and scores",
      {
        scope: "evals:read",
      },
    ],
  ]),
  ...endpointGroup("Inference", "regression_suites", "/v1/eval-suites", [
    [
      "POST",
      "/{id}/runs",
      "Evals write: start a regression suite run from CI",
      {
        scope: "evals:write",
      },
    ],
    [
      "GET",
      "/runs/{run}",
      "Evals read: the verdict and exit code of a suite run",
      {
        scope: "evals:read",
      },
    ],
  ]),
  ...endpointGroup("Inference", "agent_evaluations", "/v1/agent-evals", [
    [
      "POST",
      "",
      "Agent evaluations: plan tasks x targets x trials",
      {
        scope: "evals:write",
        body: {
          name: "nightly",
          dataset_name: "agent-tasks",
          trials: 3,
          tasks: [
            {
              id: "capital",
              input: "What is the capital of France?",
              expected_output: "Paris",
            },
          ],
          targets: [{ label: "small", kind: "model", model: "public" }],
        },
      },
    ],
    [
      "GET",
      "/{id}",
      "Agent evaluations: read the scorecard",
      {
        scope: "evals:read",
      },
    ],
    [
      "POST",
      "/{id}/results",
      "Agent evaluations: record trial outcomes",
      {
        scope: "evals:write",
        body: {
          results: [
            {
              target: "small",
              task_id: "capital",
              trial: 1,
              outcome: "pass",
              latency_ms: 1200,
              trace_id: "4bf92f3577b34da6a3ce929d0e0e4736",
            },
          ],
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", "remote_experiments", "/v1", [
    [
      "POST",
      "/eval-remote/runs/{run}/items",
      "Remote experiments: post back item outputs with the run token",
    ],
  ]),
  ...endpointGroup("Inference", "evals_public_api", "/v1", [
    [
      "POST",
      "/dataset-runs",
      "Evals write: open a run from code or CI",
      {
        scope: "evals:write",
        body: {
          dataset_name: "capitals",
          name: "prompt-v2",
          description: "CI run",
          metadata: { commit: "abc123" },
        },
      },
    ],
    [
      "POST",
      "/dataset-run-items",
      "Experiments: link an item's output to a run",
      {
        scope: "evals:write",
        body: {
          dataset_name: "capitals",
          run_name: "prompt-v2",
          item_id: "fr",
          output: "Paris",
          request_id: "$REQUEST_ID",
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", "mcp_registry", "/v1", [
    [
      "GET",
      "/mcp/servers",
      "MCP server registry",
      {
        scope: "mcp:read",
      },
    ],
  ]),
  ...endpointGroup("System", null, "/health", [
    ["GET", "/live", "Liveness"],
    ["GET", "/ready", "Readiness"],
  ]),
  ...endpointGroup("System", "metrics_endpoint", "", [
    ["GET", "/metrics", "Prometheus metrics"],
  ]),
  ...endpointGroup("System", "ui", "", [["GET", "/ui", "Management console"]]),
  ...endpointGroup("System", null, "", [
    ["GET", "/openapi.yaml", "OpenAPI contract"],
  ]),
  ...adminGroup(null, "", [
    [
      "POST",
      "/login",
      "Admin login",
      {
        body: { token: "$GATEWAY_ADMIN_TOKEN" },
      },
    ],
  ]),
  ...adminGroup("setup_token", "/setup", [
    [
      "GET",
      "",
      "First-administrator setup state",
      {
        publicAuth: true,
      },
    ],
    [
      "POST",
      "",
      "Create the first administrator with the setup token",
      {
        publicAuth: true,
        body: { setup_token: "$GATEWAY_SETUP_TOKEN", name: "Ann Admin" },
      },
    ],
  ]),
  ...adminGroup(null, "", [
    [
      "GET",
      "/auth/providers",
      "Available console login methods",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...adminGroup("saml_login", "/saml", [
    [
      "GET",
      "/start",
      "Start browser SAML login",
      {
        publicAuth: true,
      },
    ],
    [
      "GET",
      "/metadata",
      "Download SAML service-provider metadata",
      {
        publicAuth: true,
      },
    ],
    [
      "POST",
      "/callback",
      "SAML assertion consumer (IdP browser POST)",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...adminGroup("saml_single_logout", "/saml/slo", [
    [
      "GET",
      "",
      "SAML logout response (IdP browser redirect)",
      {
        publicAuth: true,
      },
    ],
    [
      "POST",
      "",
      "SAML logout response (IdP browser POST)",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...adminGroup("saml_management", "/saml/settings", [
    ["GET", "", "Read SAML login policy"],
    [
      "PUT",
      "",
      "Update SAML login policy",
      {
        body: { version: 0, saml: "<complete-policy-from-SAML_POLICY_FILE>" },
      },
    ],
    [
      "DELETE",
      "",
      "Revert SAML login policy to YAML",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("oidc_login", "/auth/oidc", [
    [
      "GET",
      "/start",
      "Start browser SSO login",
      {
        publicAuth: true,
      },
    ],
    [
      "GET",
      "/callback",
      "OIDC callback (identity provider redirect)",
      {
        publicAuth: true,
        query: "code=<one-time-code>&state=<browser-state>",
      },
    ],
  ]),
  ...adminGroup("advisory_cost_calculator", "", [
    [
      "POST",
      "/pricing/estimate",
      "Calculate an exact advisory cost quote",
      {
        body: {
          source: "openrouter",
          model_id: "<published-model-id>",
          input_tokens: "1000000",
          output_tokens: "500000",
        },
      },
    ],
  ]),
  ...endpointGroup(
    "Control plane",
    "automatic_price_catalog",
    "/api/v1/admin",
    [["GET", "/pricing", "Automatically resolved model prices"]],
  ),
  ...adminGroup(null, "", [
    [
      "GET",
      "/resilience",
      "Active endpoint health and process or shared circuit state",
      {
        query: "version=2",
      },
    ],
    ["GET", "/session", "Admin session"],
    ["POST", "/logout", "Admin logout"],
    ["GET", "/config", "Sanitized configuration"],
  ]),
  ...adminGroup("identity_details", "", [
    ["GET", "/keys/{id}/detail", "Inspect keys access, usage and history"],
  ]),
  ...adminGroup("exact_cache", "", [
    ["POST", "/cache/ping", "Cache health check, step by step"],
  ]),
  ...adminGroup("log_destinations", "/log-destinations", [
    ["GET", "", "Log destinations and their delivery"],
    ["POST", "/{id}/test", "Send a test record to a log destination"],
  ]),
  ...adminGroup("durable_queues", "/queues", [
    ["GET", "", "Durable queues with their profile and counts"],
    ["GET", "/{queue}/dead-letters", "Dead letters of a queue (metadata only)"],
    [
      "GET",
      "/{queue}/dead-letters/{id}",
      "Inspect a dead letter with a payload preview (audited)",
    ],
    ["DELETE", "/{queue}/dead-letters/{id}", "Purge one dead letter (audited)"],
    [
      "POST",
      "/{queue}/dead-letters/{id}/reprocess",
      "Reprocess one dead letter (audited)",
      {
        body: {},
      },
    ],
    [
      "POST",
      "/{queue}/dead-letters/reprocess",
      "Reprocess dead letters in bulk (audited)",
      {
        body: { all: true, error_class: "timeout", limit: 100 },
      },
    ],
    [
      "POST",
      "/{queue}/dead-letters/purge",
      "Purge dead letters in bulk (audited)",
      {
        body: { ids: ["qj_00000000000000000000000000000000"] },
      },
    ],
  ]),
  ...adminGroup("extensions", "/extensions", [
    [
      "GET",
      "",
      "Extension inventory: versions, signature verdicts, load status (never executes)",
    ],
    [
      "POST",
      "",
      "Upload a signed extension version",
      {
        body: {
          manifest: {
            id: "ticket-guard",
            version: "1.0.0",
            name: "Ticket guard",
            kind: "guardrail",
            abi: "m7gtw-ext-v1",
            host_functions: [],
            egress: [],
            secrets: [],
            limits: {
              memory_pages: 512,
              timeout_ms: 200,
              max_output_bytes: 65536,
            },
          },
          module_base64: "AGFzbQEAAAA=",
          signature: { key_id: "release", value: "BASE64_ED25519_SIGNATURE" },
          activate: true,
        },
      },
    ],
  ]),
  ...adminGroup("extension_submissions", "", [
    [
      "POST",
      "/extensions/submissions",
      "Submit an unsigned extension version for review (team administrator)",
      {
        body: {
          manifest: {
            id: "team-guard",
            version: "1.0.0",
            name: "Team guard",
            kind: "guardrail",
            abi: "m7gtw-ext-v1",
            host_functions: [],
            egress: [],
            secrets: [],
            limits: {
              memory_pages: 512,
              timeout_ms: 200,
              max_output_bytes: 65536,
            },
          },
          module_base64: "AGFzbQEAAAA=",
          team_id: "TEAM_ID",
          notes: "Redacts ticket references",
        },
      },
    ],
  ]),
  ...adminGroup("extensions", "/extensions", [
    ["GET", "/executions", "Extension execution audit (metadata only)"],
    [
      "POST",
      "/{id}/versions/{version}/approve",
      "Approve a submitted extension version with a trusted signature",
      {
        body: {
          signature: { key_id: "release", value: "BASE64_ED25519_SIGNATURE" },
          notes: "Reviewed",
        },
      },
    ],
    [
      "POST",
      "/{id}/versions/{version}/reject",
      "Reject a submitted extension version",
      {
        body: { notes: "Needs a smaller memory limit" },
      },
    ],
    [
      "POST",
      "/{id}/activate",
      "Activate an approved extension version (install, upgrade or rollback)",
      {
        body: { version: "1.0.0" },
      },
    ],
    [
      "POST",
      "/{id}/rollback",
      "Reactivate the previous extension version",
      {
        body: {},
      },
    ],
    [
      "PUT",
      "/{id}/bindings/{team}",
      "Bind an extension to a team with its egress",
      {
        body: { enabled: true, egress: ["https://api.example.com"] },
      },
    ],
    [
      "DELETE",
      "/{id}/bindings/{team}",
      "Remove a team's extension binding and secrets",
    ],
    [
      "PUT",
      "/{id}/bindings/{team}/secrets/{name}",
      "Set a team's write-only extension secret",
      {
        body: { value: "SECRET_VALUE" },
      },
    ],
    [
      "DELETE",
      "/{id}/bindings/{team}/secrets/{name}",
      "Delete a team's extension secret",
    ],
  ]),
  ...adminGroup("cost_optimization", "", [
    ["GET", "/savings", "What caching and the auto-router saved, across keys"],
    [
      "GET",
      "/prompt-cache",
      "Prompt-cache hit rate per alias, key or team, with low and falling caches",
    ],
  ]),
  ...adminGroup("secret_manager", "", [
    ["GET", "/secret-manager", "Secret manager status (names, never values)"],
  ]),
  ...adminGroup("proxy_pools", "", [
    ["GET", "/proxy-pools", "Proxy pools and member health (no proxy URLs)"],
  ]),
  ...adminGroup("secret_manager", "", [
    ["POST", "/secret-manager/refresh", "Read every secret manager name now"],
  ]),
  ...adminGroup("ask_ai", "", [
    [
      "POST",
      "/ask",
      "Ask m7 ai about this gateway's usage",
      {
        body: {
          question: "Which model had the most errors today?",
          model: "$MODEL",
        },
      },
    ],
  ]),
  ...adminGroup("playground", "", [
    [
      "GET",
      "/playground/catalog",
      "List authorized teams and callable Playground targets. A team_policy_required response still lists authorized teams.",
    ],
    [
      "GET",
      "/playground/{version}/{route}",
      "Read a Playground agent card, MCP tools or Gemini interaction",
    ],
    [
      "POST",
      "/playground/{version}/{route}",
      "Send a Playground request with the console session",
      {
        body: {
          model: "$MODEL",
          messages: [{ role: "user", content: "Hello" }],
        },
      },
    ],
  ]),
  ...adminGroup("ask_ai", "/ask/settings", [
    ["GET", "", "m7 ai's default and allowed models"],
    [
      "PUT",
      "",
      "Set m7 ai's default and allowed models",
      {
        body: { version: 0, ask_ai: { model: "$MODEL", models: ["$MODEL"] } },
      },
    ],
    [
      "DELETE",
      "",
      "Revert m7 ai's models to YAML",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("ask_ai_actions", "/ask/proposals/{id}", [
    ["POST", "/confirm", "Confirm a change m7 ai proposed"],
    ["POST", "/cancel", "Cancel a change m7 ai proposed"],
  ]),
  ...adminGroup("model_test", "", [
    [
      "POST",
      "/models/{id}/test",
      "Test a model's connection or a specific target",
      {
        query: "target_index=0",
      },
    ],
  ]),
  ...adminGroup("team_management", "/teams/{id}/member-permissions", [
    ["GET", "", "Key actions a team delegates to members"],
    [
      "PUT",
      "",
      "Delegate key actions to team members",
      {
        body: { member_permissions: ["keys:create", "keys:revoke"] },
      },
    ],
  ]),
  ...adminGroup("identity_details", "/keys/{id}", [
    [
      "GET",
      "/savings",
      "What a key saved (cache, prompt caching, auto router)",
      {
        query: "from=$FROM&to=$TO",
      },
    ],
    [
      "GET",
      "/auto-route-usage",
      "Auto-routed traffic of a key",
      {
        query: "from=$FROM&to=$TO",
      },
    ],
  ]),
  ...adminGroup("identity_management", "", [
    [
      "GET",
      "/client-connect",
      "What a coding client needs to use a plan through the gateway",
      {
        query: "key_id=$KEY_ID",
      },
    ],
  ]),
  ...adminGroup("identity_details", "", [
    ["GET", "/teams/{id}/detail", "Inspect teams access, usage and history"],
    ["GET", "/users/{id}/detail", "Inspect users access, usage and history"],
  ]),
  ...adminGroup("identity_inventory", "", [
    [
      "GET",
      "/keys/page",
      "Search managed keys with ownership filters",
      {
        query:
          "team_id=platform&organization_id=example-org&project_id=example-project&owner_id=example-owner&created_by=example-creator",
        scope: "keys:read",
      },
    ],
    ["GET", "/teams/page", "Search teams with SQL pagination"],
    ["GET", "/users/page", "Search named users with SQL pagination"],
  ]),
  ...adminGroup("console_users", "", [
    ["GET", "/users", "List named console users"],
  ]),
  ...adminGroup("scim_groups", "/scim-groups", [
    ["GET", "", "List SCIM groups and their team binding"],
    ["PUT", "/{id}/team", "Bind a SCIM group to a team"],
  ]),
  ...adminGroup("console_users", "/users", [
    [
      "POST",
      "",
      "Create named console user",
      {
        body: { name: "Alice Example", role: "viewer" },
      },
    ],
    [
      "PUT",
      "/{id}",
      "Update named console user",
      {
        body: { version: 0, name: "Alice Example", role: "viewer" },
      },
    ],
    ["DELETE", "/{id}", "Disable named console user"],
  ]),
  ...adminGroup("federated_jit", "/users/{id}", [
    ["POST", "/approve", "Approve pending JIT user"],
    ["POST", "/reject", "Reject pending JIT user"],
  ]),
  ...adminGroup("usage_analytics", "", [
    ["GET", "/analytics", "Usage analytics"],
  ]),
  ...adminGroup("request_logs", "", [
    [
      "GET",
      "/logs",
      "Request logs with identities, valuations, and organization and project filters",
    ],
  ]),
  ...adminGroup("request_log_export", "", [
    [
      "GET",
      "/logs/export",
      "Export filtered request metadata, identities and valuations as CSV or JSON",
      { query: "format=json" },
    ],
  ]),
  ...adminGroup("audit_explorer", "", [
    ["GET", "/audit", "Administrative audit"],
  ]),
  ...adminGroup("audit_export", "", [
    ["GET", "/audit/export", "Export filtered administrative audit"],
  ]),
  ...adminGroup("rate_limits", "", [
    [
      "GET",
      "/rate-policies/status",
      "Current request-window and replica concurrency usage",
      {
        query: "status_version=2",
      },
    ],
  ]),
  ...adminGroup("request_logs", "", [
    ["GET", "/requests/{id}", "Request by ID"],
  ]),
  ...adminGroup("request_journey", "", [
    [
      "GET",
      "/requests/{id}/journey",
      "Request journey: stages, same trace and recording gaps",
    ],
  ]),
  ...adminGroup("span_store", "", [
    [
      "GET",
      "/requests/{id}/trace",
      "Request trace: the stored trace and span of a request",
    ],
  ]),
  ...adminGroup("trace_explorer", "/traces", [
    [
      "GET",
      "",
      "Trace explorer: traces or spans of a time range that match a query",
    ],
    ["GET", "/facets", "Trace explorer: total and facet counts of a query"],
    [
      "GET",
      "/chart",
      "Trace explorer: one metric of a query over time, by one breakdown",
    ],
  ]),
  ...adminGroup("agent_insights", "/agent-usage", [
    ["GET", "", "Agents page: agents of a range, series and rankings"],
    ["GET", "/{agent}", "Agents page: one agent's versions"],
    [
      "GET",
      "/{agent}/compare",
      "Agents page: compare two versions of an agent",
    ],
  ]),
  ...adminGroup("session_explorer", "/sessions", [
    [
      "GET",
      "",
      "Sessions: the sessions of a time range, over the sessions query scope",
    ],
    [
      "GET",
      "/{id}/overview",
      "Session page: the session per team, child sessions and results",
    ],
    ["GET", "/{id}/transcript", "Session transcript: one turn per trace"],
  ]),
  ...adminGroup("end_user_pages", "/end-users", [
    [
      "GET",
      "",
      "End users: the end users of a time range, over the users query scope",
    ],
    ["GET", "/{end_user}", "End user page: totals over a time range"],
  ]),
  ...adminGroup("tool_call_analytics", "", [
    [
      "GET",
      "/traces/tools",
      "Tool calls view: calls, errors, rates and latency per tool",
    ],
  ]),
  ...adminGroup("trace_explorer", "", [
    [
      "GET",
      "/traces/{trace_id}/configuration",
      "Trace explorer: the configuration a span ran with, against now",
    ],
  ]),
  ...adminGroup("request_replay", "", [
    [
      "POST",
      "/requests/{id}/replay",
      "Replay a captured request as a new request of the operator",
    ],
  ]),
  ...adminGroup("trace_explorer", "", [
    ["GET", "/traces/fields", "Trace explorer: the fields of the query"],
  ]),
  ...adminGroup("custom_dashboards", "", [
    ["GET", "/dashboards", "Dashboards: the dashboards this session sees"],
    ["POST", "/dashboards", "Dashboards: create a dashboard"],
    [
      "GET",
      "/dashboards/settings",
      "Dashboards: the limits in effect and the names a widget may use",
    ],
    [
      "POST",
      "/dashboards/preview",
      "Dashboards: the data of a widget that is not saved",
    ],
    ["GET", "/dashboards/{id}", "Dashboards: one dashboard with its widgets"],
    [
      "PUT",
      "/dashboards/{id}",
      "Dashboards: save a dashboard as a new version",
    ],
    [
      "DELETE",
      "/dashboards/{id}",
      "Dashboards: remove a dashboard and its versions",
    ],
    [
      "GET",
      "/dashboards/{id}/versions",
      "Dashboards: the kept versions of a dashboard",
    ],
    [
      "GET",
      "/dashboards/{id}/versions/{version}",
      "Dashboards: one kept version",
    ],
    [
      "POST",
      "/dashboards/{id}/versions/{version}/restore",
      "Dashboards: restore a kept version",
    ],
    [
      "GET",
      "/dashboards/{id}/widgets/{widget}/data",
      "Dashboards: the data of one widget",
    ],
    [
      "POST",
      "/dashboards/{id}/copy",
      "Dashboards: copy a dashboard, a built-in one included",
    ],
    [
      "GET",
      "/dashboard-widgets",
      "Dashboards: the widget library this session sees",
    ],
    ["POST", "/dashboard-widgets", "Dashboards: keep a widget in the library"],
    ["GET", "/dashboard-widgets/{widget}", "Dashboards: one library widget"],
    [
      "PUT",
      "/dashboard-widgets/{widget}",
      "Dashboards: change a library widget for every dashboard that links it",
    ],
    [
      "DELETE",
      "/dashboard-widgets/{widget}",
      "Dashboards: remove a library widget",
    ],
  ]),
  ...adminGroup("trace_query", "/query", [
    [
      "GET",
      "/fields",
      "Query language: the fields of a scope this session may use",
    ],
    [
      "GET",
      "/settings",
      "Query language: the effective bounds of text search and saved views",
    ],
  ]),
  ...adminGroup(null, "", [
    [
      "GET",
      "/evaluation/settings",
      "Read effective evaluator, metrics and monitor settings",
      { scope: "config:read" },
    ],
  ]),
  ...adminGroup("evaluators", "", [
    [
      "POST",
      "/evals/evaluators/preview",
      "Evaluators: what an unsaved definition would match and cost",
    ],
    [
      "POST",
      "/evals/evaluators/fold-rules",
      "Evaluators: convert the live rules of before evaluators now",
    ],
    [
      "GET",
      "/evals/evaluators/{id}",
      "Evaluators: one evaluator with its live configuration and status",
    ],
    [
      "GET",
      "/evals/evaluators/{id}/versions",
      "Evaluators: the versions of an evaluator",
    ],
    [
      "GET",
      "/evals/evaluators/{id}/versions/{version}",
      "Evaluators: one version with its readable spec",
    ],
    [
      "GET",
      "/evals/evaluators/{id}/compare",
      "Evaluators: two versions compared, spec and figures",
    ],
    [
      "POST",
      "/evals/evaluators/{id}/publish",
      "Evaluators: publish a version to live traffic",
    ],
    [
      "POST",
      "/evals/evaluators/{id}/restore/{version}",
      "Evaluators: restore an older version as a new one",
    ],
    [
      "POST",
      "/evals/evaluators/{id}/status",
      "Evaluators: pause, resume or disable",
    ],
    [
      "GET",
      "/evals/evaluators/{id}/preview",
      "Evaluators: what the filter matches and the weekly cost",
    ],
    [
      "POST",
      "/evals/evaluators/{id}/test",
      "Evaluators: test on real traffic, automatic or manual",
    ],
    [
      "GET",
      "/evals/evaluators/{id}/results",
      "Evaluators: results, pass rate and categories",
    ],
    [
      "GET",
      "/evals/evaluators/{id}/health",
      "Evaluators: health, skips by reason and history",
    ],
    ["GET", "/evals/evaluators/{id}/jobs", "Evaluators: the execution log"],
    [
      "POST",
      "/evals/evaluators/{id}/backfill",
      "Evaluators: run the published version over past traffic",
    ],
  ]),
  ...adminGroup("code_evaluators", "/evals", [
    [
      "POST",
      "/evaluators/{id}/run",
      "Evaluators: run on chosen traces, spans, sessions or a query",
    ],
    [
      "GET",
      "/evaluators/{id}/runs",
      "Evaluators: the on-demand runs and their progress",
    ],
    [
      "GET",
      "/evaluators/{id}/runs/{run}",
      "Evaluators: one on-demand run, for polling",
    ],
    [
      "POST",
      "/evaluators/{id}/runs/{run}/cancel",
      "Evaluators: cancel the targets of a run that have not started",
    ],
    [
      "GET",
      "/code-builtins",
      "Code evaluators: signature, built-ins, data fields and limits",
    ],
  ]),
  ...adminGroup("trace_query", "", [
    [
      "POST",
      "/query/validate",
      "Query language: whether a query would be read, and its canonical form",
    ],
    [
      "GET",
      "/logs/facets",
      "Request log: facet counts within the selected filters, including organization and project",
    ],
    ["GET", "/views", "Saved views: the views this session sees"],
    [
      "POST",
      "/views",
      "Saved views: keep a view, private or for a team or organization",
    ],
    [
      "PUT",
      "/views/default",
      "Saved views: set or clear your default view of a screen",
    ],
    ["GET", "/views/{id}", "Saved views: one view"],
    ["PUT", "/views/{id}", "Saved views: replace a view at its version"],
    ["DELETE", "/views/{id}", "Saved views: remove a view at its version"],
  ]),
  ...adminGroup("trace_explorer", "", [
    [
      "GET",
      "/traces/{trace_id}/records",
      "Trace explorer: the gateway's records of a span or trace",
    ],
  ]),
  ...adminGroup("span_store", "", [
    [
      "GET",
      "/traces/{trace_id}",
      "Trace: the gateway's stored spans of one trace",
    ],
    [
      "GET",
      "/traces/{trace_id}/spans/{span_id}",
      "Span: one stored span with its capture state",
    ],
    [
      "POST",
      "/traces/summaries/rebuild",
      "Rebuild trace and session summaries from the stored spans",
    ],
    [
      "GET",
      "/span-store",
      "Span store status: writer counters, partitions and copy",
    ],
    [
      "GET",
      "/span-store/settings",
      "Span store settings: effective policy and sources",
    ],
    ["PUT", "/span-store/settings", "Override the span store's runtime policy"],
    [
      "DELETE",
      "/span-store/settings",
      "Revert the span store's policy to the YAML",
    ],
  ]),
  ...adminGroup("agent_sessions", "", [
    [
      "GET",
      "/sessions/{id}/graph",
      "Agent session graph: steps, observed and asserted links",
    ],
  ]),
  ...endpointGroup("Inference", "agent_transcript_ingest", "/v1", [
    [
      "POST",
      "/traces",
      "OTLP ingest: application spans (otlp_ingest) or an agent transcript",
      {
        scope: "traces:write",
        body: {
          resourceSpans: [
            {
              scopeSpans: [
                {
                  spans: [
                    {
                      traceId: "5b8efff798038103d269b633813fc60c",
                      spanId: "eee19b7ec3c1b174",
                      name: "invoke_agent",
                      startTimeUnixNano: "1764064800000000000",
                      endTimeUnixNano: "1764064804000000000",
                      attributes: [
                        {
                          key: "gen_ai.operation.name",
                          value: { stringValue: "invoke_agent" },
                        },
                        {
                          key: "gen_ai.conversation.id",
                          value: { stringValue: "run-1" },
                        },
                      ],
                    },
                  ],
                },
              ],
            },
          ],
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", "public_trace_api", "/v1", [
    [
      "GET",
      "/traces",
      "Public trace read: the key's team's traces or spans by query",
      {
        scope: "traces:read",
      },
    ],
    [
      "GET",
      "/traces/{trace_id}",
      "Public trace read: one trace of the key's team",
      {
        scope: "traces:read",
      },
    ],
    [
      "GET",
      "/evaluations",
      "Public evaluation results of the key's team",
      {
        scope: "evaluations:read",
      },
    ],
    [
      "GET",
      "/evaluators",
      "Evaluators of the key's team",
      {
        scope: "evaluators:read",
      },
    ],
    [
      "POST",
      "/evaluators",
      "Create an evaluator from CI",
      {
        scope: "evaluators:write",
        body: {
          name: "has-order",
          rule: { type: "contains", value: "order" },
          output: { data_type: "boolean", pass: { op: "eq", value: 1 } },
          scope: "span",
          filter: "span.kind:request",
        },
      },
    ],
    [
      "GET",
      "/evaluators/{name}",
      "One evaluator of the key's team by name",
      {
        scope: "evaluators:read",
      },
    ],
    [
      "PUT",
      "/evaluators/{name}",
      "Evaluators as code: a new draft version",
      {
        scope: "evaluators:write",
        body: {
          rule: { type: "contains", value: "order" },
          output: { data_type: "boolean", pass: { op: "eq", value: 1 } },
          scope: "span",
          filter: "span.kind:request",
        },
      },
    ],
    [
      "POST",
      "/evaluators/{name}/publish",
      "Publish an evaluator version",
      {
        scope: "evaluators:write",
      },
    ],
    [
      "GET",
      "/review-queues",
      "Review queues of the key's team",
      {
        scope: "reviews:read",
      },
    ],
    [
      "GET",
      "/review-queues/{id}",
      "One review queue of the key's team",
      {
        scope: "reviews:read",
      },
    ],
    [
      "GET",
      "/review-queues/{id}/items",
      "Items of a review queue",
      {
        scope: "reviews:read",
      },
    ],
    [
      "POST",
      "/review-queues/{id}/items",
      "Add targets to a review queue",
      {
        scope: "reviews:write",
        body: { targets: [{ type: "request", id: "req_123" }] },
      },
    ],
    [
      "POST",
      "/review-queues/{id}/next",
      "Take a seat on the next review item",
      {
        scope: "reviews:write",
      },
    ],
    [
      "POST",
      "/review-queues/{id}/annotations",
      "Annotate a review item as the key",
      {
        scope: "reviews:write",
        body: {
          target_type: "request",
          target_id: "req_123",
          scores: [{ name: "helpful", value: 1 }],
        },
      },
    ],
    [
      "GET",
      "/comments",
      "Comment thread on a target of the key's team",
      {
        scope: "reviews:read",
      },
    ],
    [
      "POST",
      "/comments",
      "Comment on a target as the key",
      {
        scope: "reviews:write",
        body: {
          target_type: "request",
          target_id: "req_123",
          content: "Checked by CI",
        },
      },
    ],
  ]),
  ...adminGroup("otlp_ingest", "/otlp-ingest/settings", [
    ["GET", "", "OTLP ingest: effective settings, sources and issue codes"],
    [
      "PUT",
      "",
      "OTLP ingest: replace the runtime policy",
      {
        body: {
          version: 0,
          otlp_ingest: {
            max_request_bytes: 4194304,
            max_spans_per_request: 1000,
            max_traces_per_request: 64,
            max_concurrent_uploads: 8,
            keep: "genai_and_ancestors",
          },
        },
      },
    ],
    [
      "DELETE",
      "",
      "OTLP ingest: revert to the YAML block",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("evaluation_result_retention", "", [
    [
      "GET",
      "/evaluations/retention",
      "Evaluation result retention: window and last pass",
    ],
  ]),
  ...adminGroup("agent_recognition", "/agent-runs", [
    ["GET", "", "Agent runs: recognized coding-agent runs of a time range"],
    [
      "GET",
      "/settings",
      "Agent runs: effective recognition settings and rules",
    ],
    ["GET", "/{id}", "Agent runs: one run as a thread with its branches"],
  ]),
  ...adminGroup("topics", "/topics", [
    [
      "GET",
      "/settings",
      "Topics: effective settings, their source and the embedding lock",
    ],
    [
      "PUT",
      "/settings",
      "Topics: replace the whole settings block",
      {
        body: {
          version: 0,
          topics: {
            summary_model: "chat-default",
            embedding_model: "embed-default",
          },
        },
      },
    ],
    [
      "DELETE",
      "/settings",
      "Topics: revert the settings to the YAML block",
      {
        body: {
          version: 0,
        },
      },
    ],
    [
      "POST",
      "/reset",
      "Topics: delete every stored summary, topic and assignment",
      {
        body: {
          confirm: "delete summaries",
        },
      },
    ],
    ["POST", "/run", "Topics: one worker pass now"],
  ]),
  ...adminGroup("topics_findings", "", [
    ["POST", "/topics/findings/run", "Topics: one findings pass now"],
  ]),
  ...adminGroup("topics", "", [
    ["GET", "/topics/facets", "Topics: built-in facets and the teams' own"],
  ]),
  ...adminGroup("topics_custom_facets", "/topics/facets/{key}", [
    [
      "PUT",
      "",
      "Topics: create or change a team's own facet",
      {
        body: {
          team_id: "team-a",
          name: "Product area",
          prompt: "Name the product area the request is about.",
          labels: [],
        },
      },
    ],
    ["DELETE", "", "Topics: delete a team's own facet"],
  ]),
  ...adminGroup("topics", "/topics", [
    ["GET", "/maps", "Topics: the maps the session reads"],
    [
      "POST",
      "/maps",
      "Topics: create a live map or a snapshot",
      {
        body: {
          scope: "team",
          team_id: "team-a",
          name: "Support traffic",
          kind: "live",
          unit: "trace",
          filter: "",
          sample_rate: 1,
          facets: ["intent"],
        },
      },
    ],
    [
      "POST",
      "/maps/estimate",
      "Topics: what a map would read and cost, with no model call",
      {
        body: {
          scope: "team",
          team_id: "team-a",
          name: "Support traffic",
          kind: "live",
          unit: "trace",
          filter: "",
          sample_rate: 1,
          facets: ["intent"],
        },
      },
    ],
    ["GET", "/maps/{id}", "Topics: one map with its unit counts and spend"],
    [
      "PATCH",
      "/maps/{id}",
      "Topics: change, pause or resume a map",
      {
        body: {
          status: "paused",
        },
      },
    ],
    ["DELETE", "/maps/{id}", "Topics: delete a map"],
    [
      "POST",
      "/maps/{id}/refresh",
      "Topics: ask for a fit of a live map now",
      {
        body: {},
      },
    ],
    [
      "GET",
      "/maps/{id}/runs",
      "Topics: the fits of a map with their per-facet detail",
    ],
    [
      "GET",
      "/maps/{id}/topics",
      "Topics: the topics of a map's facet with their figures",
    ],
    ["GET", "/maps/{id}/points", "Topics: the scatter of a facet's last fit"],
    ["GET", "/summaries", "Topics: the summaries of a map's units for a facet"],
    ["GET", "/assignments", "Topics: the topic of each unit of a map"],
    ["GET", "/units", "Topics: the topics of one trace, session or run"],
    ["GET", "/findings", "Topics: the kinds of findings and their thresholds"],
    [
      "GET",
      "/{id}",
      "Topics: one topic with its trend, representatives and deployments",
    ],
    [
      "PATCH",
      "/{id}",
      "Topics: rename, describe, pin or mute a topic",
      {
        body: {
          name: "Refund requests",
          name_pinned: true,
        },
      },
    ],
    [
      "POST",
      "/{id}/merge",
      "Topics: merge a topic into another",
      {
        body: {
          into: "topic_id",
        },
      },
    ],
    [
      "POST",
      "/{id}/dataset",
      "Topics: add a topic's captured units to a dataset",
      {
        body: {
          dataset_id: "dataset_id",
          limit: 25,
        },
      },
    ],
    [
      "POST",
      "/{id}/evaluator",
      "Topics: draft an evaluator and a rule filter from a topic",
      {
        body: {},
      },
    ],
    [
      "POST",
      "/mcp",
      "Topics: the admin MCP server (JSON-RPC)",
      {
        body: {
          jsonrpc: "2.0",
          id: 1,
          method: "tools/list",
        },
      },
    ],
  ]),
  ...adminGroup(null, "", [
    [
      "POST",
      "/client-sources/erase",
      "Erase stored client addresses (request ID or CIDR)",
      {
        body: { client_ip: "198.51.100.0/24" },
      },
    ],
  ]),
  ...adminGroup("admin_model_editor", "", [
    [
      "PUT",
      "/models/{id}",
      "Update model",
      {
        body: {
          version: 0,
          model: {
            id: "$MODEL",
            targets: [{ provider: "$PROVIDER", model: "$UPSTREAM_MODEL" }],
            capabilities: ["chat"],
          },
        },
      },
    ],
  ]),
  ...adminGroup("alias_evaluator_usage", "", [
    [
      "GET",
      "/models/{id}/evaluators",
      "List the evaluators that judge through an alias",
    ],
  ]),
  ...adminGroup("route_experiments", "/route-experiments", [
    ["GET", "", "Route experiments: list a team's experiments"],
    ["POST", "", "Route experiments: start an experiment on a canary alias"],
    [
      "GET",
      "/{id}",
      "Route experiments: one experiment with its per-side readout",
    ],
    ["PUT", "/{id}", "Route experiments: change a running experiment"],
    ["DELETE", "/{id}", "Route experiments: delete an experiment"],
    ["POST", "/{id}/stop", "Route experiments: stop a running experiment"],
  ]),
  ...adminGroup("failure_insights", "/insights", [
    [
      "GET",
      "/wasted-spend",
      "Wasted spend: what a range paid for nothing, with evidence traces",
    ],
    [
      "GET",
      "/failures",
      "Failure insights: failure groups with their triage status",
    ],
    [
      "PUT",
      "/failures/{fingerprint}",
      "Failure insights: triage one failure group",
    ],
  ]),
  ...adminGroup("judge_guardrails", "", [
    [
      "POST",
      "/evals/datasets/from-guardrail-cases",
      "Copy the labeled guardrail cases into an evaluation dataset",
    ],
  ]),
  ...adminGroup("routing_versions", "/models/{id}/routing-versions", [
    ["GET", "", "List an alias's routing versions"],
    [
      "POST",
      "/{version}/rollback",
      "Roll an alias back to a routing version",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("admin_model_editor", "", [
    [
      "DELETE",
      "/models/{id}",
      "Remove or revert model alias",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("provider_management", "/providers/{id}", [
    [
      "PUT",
      "",
      "Create or update provider",
      {
        body: {
          version: 0,
          provider: {
            id: "deepinfra",
            protocol: "openai",
            base_url: "https://api.deepinfra.com/v1/openai",
          },
          secret: "<provider-api-key>",
        },
      },
    ],
    [
      "DELETE",
      "",
      "Remove or revert provider",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("mcp_management", "/mcp/servers/{id}", [
    [
      "PUT",
      "",
      "Create or update MCP server",
      {
        body: {
          version: 0,
          server: {
            id: "knowledge-base",
            name: "Knowledge base",
            transport: "streamable_http",
            url: "https://mcp.example.com/mcp",
            scopes: [],
            disabled: false,
          },
        },
      },
    ],
    [
      "DELETE",
      "",
      "Remove or revert MCP server",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("evals", "/evals", [
    ["GET", "/runs", "List experiment runs"],
    [
      "POST",
      "/runs",
      "Start an experiment run",
      {
        body: {
          name: "baseline",
          dataset_id: "$DATASET_ID",
          model: "$MODEL",
          prompt_id: "capital",
          evaluator_ids: ["$EVALUATOR_ID"],
        },
      },
    ],
    ["GET", "/runs/{id}", "Run with items and scores"],
    ["GET", "/runs/{id}/compare/{base}", "Compare a run with a baseline"],
    ["GET", "/datasets", "List datasets"],
    [
      "POST",
      "/datasets",
      "Create a dataset",
      {
        body: { team_id: "platform", name: "capitals" },
      },
    ],
    [
      "PUT",
      "/datasets/{id}/items/{item}",
      "Create or version a dataset item",
      {
        body: { input: { country: "France" }, expected_output: "Paris" },
      },
    ],
    ["POST", "/datasets/{id}/items/import", "Import dataset items from CSV"],
  ]),
  ...adminGroup("experiment_traces", "", [
    ["GET", "/evals/datasets/{id}/versions", "List a dataset's versions"],
    [
      "POST",
      "/evals/datasets/{id}/version-notes",
      "Name a dataset version",
      {
        body: { at: "$VERSION_AT", note: "golden-2026-11" },
      },
    ],
    ["GET", "/evals/datasets/{id}/diff", "Compare two dataset versions"],
    [
      "GET",
      "/evals/datasets/{id}/items/{item}/history",
      "Read a dataset item's history and the runs that used it",
    ],
    [
      "POST",
      "/evals/datasets/{id}/items/{item}/restore",
      "Restore an earlier version of a dataset item",
      {
        body: { valid_from: "$VERSION_AT" },
      },
    ],
    [
      "POST",
      "/evals/datasets/{id}/items/from-spans",
      "Add the captured requests of spans to a dataset",
      {
        body: {
          spans: [{ trace_id: "$TRACE_ID", span_id: "$SPAN_ID" }],
          input: "messages",
          include_output: true,
          dry_run: true,
        },
      },
    ],
    ["GET", "/evals/runs/{id}/traces", "List the traces of a run's items"],
    ["GET", "/evals/runs/{id}/evaluations", "List a run's evaluations again"],
    [
      "POST",
      "/evals/runs/{id}/evaluations",
      "Judge a past run again with evaluators",
      {
        body: { evaluator_ids: ["$EVALUATOR_ID"], dry_run: true },
      },
    ],
    [
      "POST",
      "/evals/runs/{id}/evaluations/{evaluation}/cancel",
      "Stop a run evaluation",
    ],
    [
      "GET",
      "/models/{id}/experiments",
      "List the experiments that use an alias",
    ],
  ]),
  ...adminGroup("regression_suites", "/evals", [
    ["GET", "/suites", "List regression suites"],
    [
      "POST",
      "/suites",
      "Create a regression suite",
      {
        body: {
          team_id: "$TEAM_ID",
          name: "release gate",
          dataset_id: "$DATASET_ID",
          model: "chat-default",
          judge_model: "chat-default",
          runs_per_item: 3,
          pass_threshold: 2,
          min_pass_rate: 0.9,
          assertions: [{ name: "polite", text: "The answer is polite" }],
        },
      },
    ],
    ["GET", "/suites/{id}", "Read a regression suite and its runs"],
    ["PUT", "/suites/{id}", "Change a regression suite"],
    ["DELETE", "/suites/{id}", "Remove a regression suite"],
    ["POST", "/suites/{id}/runs", "Run a regression suite"],
    ["GET", "/suite-runs/{run}", "Read a suite run's verdict"],
  ]),
  ...adminGroup("remote_experiments", "/evals/remote-endpoints", [
    ["GET", "", "List remote endpoints"],
    [
      "POST",
      "",
      "Create a remote endpoint",
      {
        body: {
          team_id: "$TEAM_ID",
          name: "app",
          url: "https://app.example.com/eval",
          mode: "sync",
          batch_size: 10,
        },
      },
    ],
    ["PUT", "/{id}", "Change a remote endpoint"],
    ["DELETE", "/{id}", "Remove a remote endpoint"],
    [
      "POST",
      "/{id}/rotate-secret",
      "Rotate a remote endpoint's signing secret",
    ],
  ]),
  ...adminGroup("agent_evaluations", "", [
    ["GET", "/evals/agent-evals/{id}", "Read an agent evaluation's scorecard"],
  ]),
  ...adminGroup("experiment_traces", "/evals/runs/{id}", [
    ["GET", "/trials", "Read a run's trials"],
    ["GET", "/sessions", "Read a run's sessions"],
  ]),
  ...adminGroup("experiment_summaries", "/evals", [
    ["GET", "/summary-settings", "List the summary alias of each team"],
    [
      "PUT",
      "/summary-settings/{team}",
      "Choose a team's summary alias",
      {
        body: { model: "chat-default" },
      },
    ],
    ["DELETE", "/summary-settings/{team}", "Remove a team's summary alias"],
    [
      "POST",
      "/compare-summary",
      "Summarize compared runs",
      {
        body: { runs: ["$RUN_A", "$RUN_B"], dry_run: true },
      },
    ],
  ]),
  ...adminGroup("evals", "/evals", [
    [
      "POST",
      "/datasets/{id}/items/from-captures",
      "Add captured requests to a dataset",
      {
        body: { request_ids: ["$REQUEST_ID"], include_output: true },
      },
    ],
    ["GET", "/evaluators", "List evaluators"],
    [
      "POST",
      "/evaluators",
      "Create an LLM-as-judge evaluator",
      {
        body: {
          team_id: "platform",
          name: "correct",
          judge_model: "$MODEL",
          prompt:
            "Expected city {{city}}. Question {{question}}. Answer {{output}}. Same city?",
          output: { data_type: "boolean" },
          variables: {
            city: { from: "metadata", path: "$.city" },
            question: { from: "input", path: "$.messages[-1].content" },
          },
        },
      },
    ],
    ["POST", "/evaluators/test", "Test a judge on one sample"],
    ["GET", "/scores", "List scores"],
  ]),
  ...adminGroup("evaluation_results", "/evaluations", [
    [
      "GET",
      "",
      "List evaluation results",
      {
        query: "limit=50&scope=span",
      },
    ],
    [
      "POST",
      "",
      "Record a reviewer's evaluation result",
      {
        body: {
          team_id: "platform",
          name: "tone",
          string_value: "good",
          request_id: "$REQUEST_ID",
        },
      },
    ],
    ["GET", "/backfill", "Migration of older scores to evaluation results"],
    ["POST", "/backfill", "Migrate one batch of older scores now"],
  ]),
  ...adminGroup("evaluation_tracing", "", [
    ["GET", "/usage/origin-backfill", "Backfill of the request log's origin"],
  ]),
  ...adminGroup("evaluation_results", "/evaluations/{id}", [
    ["GET", "", "Read one evaluation result"],
    [
      "PATCH",
      "",
      "Edit an evaluation result (keeps a revision)",
      {
        body: { value: 0.5, assessment: "fail", reason: "too generous" },
      },
    ],
    ["GET", "/revisions", "Earlier values of an evaluation result"],
  ]),
  ...adminGroup("evals", "/evals", [
    [
      "POST",
      "/score-configs",
      "Create a score config",
      {
        body: {
          team_id: "platform",
          name: "helpfulness",
          data_type: "numeric",
          min: 0,
          max: 5,
        },
      },
    ],
    ["DELETE", "/datasets/{id}/items/{item}", "Archive a dataset item"],
    [
      "GET",
      "/datasets/{id}",
      "Dataset items, optionally at an instant (as_of)",
    ],
    [
      "PUT",
      "/evaluators/{id}",
      "Update an evaluator (new version)",
      {
        body: {
          team_id: "platform",
          name: "correct",
          judge_model: "$MODEL",
          prompt: "Reference {{expected}}. Answer {{output}}. Same city?",
          output: { data_type: "boolean" },
        },
      },
    ],
    ["DELETE", "/evaluators/{id}", "Delete an evaluator"],
    ["GET", "/score-configs", "List score configs"],
    ["DELETE", "/score-configs/{id}", "Archive a score config"],
    [
      "PATCH",
      "/score-configs/{id}",
      "Edit the description or unarchive a score config",
      {
        body: {
          description: "How useful the answer was, 0 to 5",
          archived: false,
        },
      },
    ],
    [
      "POST",
      "/scores",
      "Annotate a request or session",
      {
        body: {
          team_id: "platform",
          name: "helpfulness",
          value: 4,
          target: { type: "request", id: "$REQUEST_ID" },
        },
      },
    ],
    ["DELETE", "/scores/{id}", "Delete a score"],
    ["GET", "/comments", "List the comments of a target"],
    [
      "POST",
      "/comments",
      "Comment on a request, session, run item or prompt",
      {
        body: {
          team_id: "platform",
          target_type: "request",
          target_id: "$REQUEST_ID",
          content: "The answer is right; the tone is curt.",
        },
      },
    ],
    ["DELETE", "/comments/{id}", "Delete your comment"],
    ["GET", "/mentionable", "List who can be mentioned on a team's comments"],
    ["GET", "/mentions", "List the comments that mention you"],
    [
      "POST",
      "/mentions/read",
      "Mark your mentions read",
      {
        body: { comment_ids: [] },
      },
    ],
    ["POST", "/runs/{id}/cancel", "Cancel a run"],
  ]),
  ...adminGroup("content_capture", "", [
    [
      "GET",
      "/content-capture",
      "Content capture policies, reader grants and key status",
    ],
    [
      "PUT",
      "/content-capture/policies/{team}",
      "Set a team content capture policy",
      {
        body: { capture: "both", sample_rate: 1, retention_days: 30 },
      },
    ],
    [
      "DELETE",
      "/content-capture/policies/{team}",
      "Remove a team console capture policy",
    ],
    [
      "PUT",
      "/content-capture/readers/{user}",
      "Grant content:read to a console user",
      {
        body: { all_teams: false, teams: ["team-id"] },
      },
    ],
    [
      "DELETE",
      "/content-capture/readers/{user}",
      "Revoke a content:read grant",
    ],
    [
      "GET",
      "/content-captures",
      "Captured records of a request (metadata only)",
      {
        query: "request_id=REQUEST_ID",
      },
    ],
    [
      "POST",
      "/content-captures/{id}/reveal",
      "Reveal captured content, as far as your permissions cover it (audited)",
    ],
  ]),
  ...adminGroup("content_capture_media", "", [
    [
      "POST",
      "/content-captures/{id}/media/{media}",
      "Read one captured image or audio (audited)",
    ],
  ]),
  ...adminGroup("content_capture", "", [
    ["GET", "/content-access", "What this session reads of captured content"],
    ["DELETE", "/content-captures/{id}", "Delete one captured record"],
    [
      "POST",
      "/content-captures/delete",
      "Delete a team's captured records",
      {
        body: { team: "team-id", before: "2026-01-01T00:00:00Z" },
      },
    ],
  ]),
  ...adminGroup("eval_capture", "/evals", [
    ["GET", "/capture-policies", "List capture policies"],
    [
      "PUT",
      "/capture-policies/{team}",
      "Set a team capture policy",
      {
        body: { enabled: true, sample_rate: 0.1, retention_days: 14 },
      },
    ],
    ["GET", "/captures", "List captured requests"],
    ["GET", "/captures/{request}", "Read a captured request"],
  ]),
  ...adminGroup("evals", "/evals/queues", [
    ["GET", "", "List annotation queues"],
    [
      "POST",
      "",
      "Create an annotation queue",
      {
        body: {
          team_id: "platform",
          name: "review",
          description: "Check tone and facts",
          score_names: ["helpfulness"],
          assignees: ["$USER_ID"],
        },
      },
    ],
    [
      "PUT",
      "/{id}",
      "Edit an annotation queue",
      {
        body: {
          name: "review",
          description: "Check tone and facts",
          score_names: ["helpfulness"],
          assignees: [],
        },
      },
    ],
    ["DELETE", "/{id}", "Delete an annotation queue"],
    [
      "GET",
      "/{id}/items",
      "List queue items",
      {
        query: "status=pending",
      },
    ],
    [
      "POST",
      "/{id}/items",
      "Add targets to a queue",
      {
        body: {
          targets: [
            { type: "request", id: "$REQUEST_ID" },
            { type: "session", id: "$SESSION_ID" },
          ],
        },
      },
    ],
    [
      "DELETE",
      "/{id}/items",
      "Remove a pending queue item",
      {
        query: "target_type=request&target_id=$REQUEST_ID",
      },
    ],
    ["POST", "/{id}/next", "Lock the next item to review"],
    [
      "POST",
      "/{id}/complete",
      "Score and complete an item",
      {
        body: {
          target_type: "request",
          target_id: "$REQUEST_ID",
          scores: [{ name: "helpfulness", value: 4 }],
        },
      },
    ],
    [
      "POST",
      "/{id}/open",
      "Open a named item to review",
      {
        body: { target_type: "trace", target_id: "$TRACE_ID" },
      },
    ],
  ]),
  ...adminGroup("review_multi_annotator", "/evals/queues/{id}", [
    [
      "POST",
      "/skip",
      "Skip an item",
      {
        body: { target_type: "request", target_id: "$REQUEST_ID" },
      },
    ],
    [
      "POST",
      "/draft",
      "Save the draft of a review",
      {
        body: {
          target_type: "request",
          target_id: "$REQUEST_ID",
          answers: [{ name: "helpfulness", value: 4 }],
        },
      },
    ],
    [
      "POST",
      "/assign",
      "Assign items to reviewers",
      {
        body: {
          targets: [{ type: "request", id: "$REQUEST_ID" }],
          assignees: ["$USER_ID"],
        },
      },
    ],
    [
      "POST",
      "/final",
      "Settle the final value of a field",
      {
        body: {
          target_type: "request",
          target_id: "$REQUEST_ID",
          name: "helpfulness",
          value: 4,
        },
      },
    ],
    [
      "GET",
      "/export",
      "Export a queue with its reviews",
      {
        query: "format=csv",
      },
    ],
  ]),
  ...adminGroup("evals", "/evals/review", [
    ["GET", "/my-items", "Items assigned to me"],
    ["GET", "/settings", "Effective review settings"],
  ]),
  ...adminGroup("review_multi_annotator", "", [
    [
      "GET",
      "/evals/calibration",
      "Calibrate judges against reviewers",
      {
        query: "team_id=$TEAM_ID&label=helpfulness",
      },
    ],
  ]),
  ...adminGroup("review_automations", "/automations", [
    ["GET", "", "List review automations"],
    [
      "POST",
      "",
      "Create a review automation",
      {
        body: {
          team_id: "$TEAM_ID",
          name: "failed helpfulness",
          query: "evaluation.helpfulness.assessment:fail",
          destination: "queue",
          destination_id: "$QUEUE_ID",
          sample_rate: 0.05,
          max_items: 1000,
        },
      },
    ],
    ["GET", "/{id}", "Read a review automation"],
    [
      "PUT",
      "/{id}",
      "Change a review automation",
      {
        body: {
          name: "failed helpfulness",
          query: "evaluation.helpfulness.assessment:fail",
          max_items: 2000,
        },
      },
    ],
    ["DELETE", "/{id}", "Delete a review automation"],
    ["POST", "/{id}/pause", "Pause a review automation"],
    ["POST", "/{id}/resume", "Resume a review automation"],
    ["POST", "/{id}/run", "Sweep a review automation now"],
  ]),
  ...adminGroup("evals", "/evals", [
    ["GET", "/agreement", "Agreement between two scores"],
    [
      "GET",
      "/compare",
      "Compare experiment runs",
      {
        query: "runs=$RUN_A,$RUN_B&filter=regressed",
      },
    ],
    [
      "GET",
      "/score-analytics",
      "Score analytics",
      {
        query: "team_id=$TEAM_ID&name=helpfulness",
      },
    ],
    ["GET", "/evaluator-templates", "Evaluator templates"],
  ]),
  ...adminGroup("batches", "/batches", [
    ["GET", "", "List batches of all visible teams"],
    ["POST", "/{id}/cancel", "Cancel a batch"],
  ]),
  ...adminGroup("fine_tuning", "/fine-tuning/jobs", [
    ["GET", "", "List fine-tuning jobs of all visible teams"],
    ["POST", "/{id}/cancel", "Cancel a fine-tuning job"],
  ]),
  ...adminGroup("containers", "/containers", [
    ["GET", "", "List containers of all visible teams"],
    ["DELETE", "/{id}", "Delete a container"],
  ]),
  ...adminGroup(null, "/agents", [
    ["GET", "", "List agents"],
    ["PUT", "/{agent_id}", "Create or override an agent"],
    ["DELETE", "/{agent_id}", "Remove an agent or revert it to YAML"],
    ["POST", "/{agent_id}/kill_switch", "Disable or re-enable an agent"],
    ["POST", "/{agent_id}/test", "Test an agent connection now"],
  ]),
  ...endpointGroup("Inference", null, "/v1", [
    [
      "POST",
      "/ocr",
      "OCR a document or image",
      {
        scope: "route:ocr",
        capability: "ocr",
        body: {
          model: "$MODEL",
          document: {
            type: "document_url",
            document_url: "data:application/pdf;base64,...",
          },
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", "model_info", "/v1", [
    [
      "GET",
      "/model/info",
      "Model info with prices and context",
      {
        scope: "route:models",
      },
    ],
  ]),
  ...endpointGroup("Inference", "realtime", "/v1", [
    [
      "GET",
      "/realtime",
      "Realtime session (WebSocket upgrade)",
      {
        scope: "route:realtime",
      },
    ],
  ]),
  ...endpointGroup("Inference", "realtime_client_secrets", "/v1", [
    [
      "POST",
      "/realtime/client_secrets",
      "Issue an ephemeral realtime token for a browser",
      {
        scope: "route:realtime",
        body: {
          expires_after: { anchor: "created_at", seconds: 600 },
          session: { type: "realtime", model: "$MODEL" },
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", null, "/v1", [
    [
      "GET",
      "/agents",
      "List agents this key may invoke",
      {
        scope: "agents:invoke",
      },
    ],
  ]),
  ...endpointGroup("Inference", "a2a_agents", "", [
    [
      "POST",
      "/a2a/{agent_id}",
      "Invoke an A2A agent (JSON-RPC)",
      {
        scope: "agents:invoke",
        body: {
          jsonrpc: "2.0",
          id: 1,
          method: "SendMessage",
          params: {
            message: {
              role: "ROLE_USER",
              messageId: "m1",
              parts: [{ text: "hello" }],
            },
          },
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", "ag_ui_agents", "", [
    [
      "POST",
      "/ag-ui/{agent_id}",
      "Run an AG-UI agent (event stream)",
      {
        scope: "agents:invoke",
        body: {
          threadId: "thread-1",
          runId: "run-1",
          state: {},
          messages: [{ id: "m1", role: "user", content: "hello" }],
          tools: [],
          context: [],
          forwardedProps: {},
        },
      },
    ],
  ]),
  ...endpointGroup("Inference", "a2a_agents", "/a2a/{agent_id}/.well-known", [
    [
      "GET",
      "/agent-card.json",
      "Agent card through the gateway",
      {
        scope: "agents:invoke",
      },
    ],
    [
      "GET",
      "/agent.json",
      "Agent card (legacy path)",
      {
        scope: "agents:invoke",
      },
    ],
  ]),
  ...adminGroup(null, "", [["GET", "/panic", "Emergency stop state"]]),
  ...adminGroup("emergency_stop", "", [
    [
      "POST",
      "/panic",
      "Engage the emergency stop",
      {
        body: { reason: "Provider incident" },
      },
    ],
  ]),
  ...adminGroup(null, "", [["DELETE", "/panic", "Release the emergency stop"]]),
  ...adminGroup("provider_presets", "", [
    ["GET", "/provider-presets", "List provider presets"],
  ]),
  ...adminGroup("auto_routing", "", [
    [
      "POST",
      "/auto-routes/test",
      "Test a prompt against an auto-routed alias",
      {
        body: {
          model: "auto",
          text: "Write a Python function that sorts a list",
        },
      },
    ],
  ]),
  ...adminGroup("auto_route_tuning", "/auto-routes/tuning", [
    [
      "POST",
      "/suggest",
      "Suggest tuning for an auto-routed alias from its logged prompts",
      {
        body: { model: "auto", limit: 200 },
      },
    ],
    [
      "POST",
      "/replay",
      "Replay logged prompts of an auto-routed alias under a draft",
      {
        body: {
          model: "auto",
          limit: 200,
          draft: {
            strategy: "complexity",
            default: "small",
            tiers: { simple: "small", complex: "big" },
          },
        },
      },
    ],
  ]),
  ...adminGroup("vector_stores", "/vector-stores", [
    ["GET", "", "List vector stores and limits"],
    [
      "POST",
      "",
      "Create vector store for a team",
      {
        body: {
          team: "platform",
          name: "Runbooks",
          embedding_model: "$MODEL",
        },
      },
    ],
    [
      "PUT",
      "/{id}/sharing",
      "Share vector store with teams (read-only)",
      {
        body: { shared_with: ["support"], version: 0 },
      },
    ],
    [
      "DELETE",
      "/{id}",
      "Delete vector store",
      {
        body: { version: 0 },
      },
    ],
    ["GET", "/{id}/documents", "List vector store documents"],
    ["DELETE", "/{id}/documents/{doc_id}", "Delete vector store document"],
  ]),
  ...adminGroup("mcp_connect", "/mcp/managed-servers", [
    ["GET", "", "List console-managed MCP servers"],
    [
      "POST",
      "",
      "Add a remote MCP server (draft)",
      {
        body: {
          id: "docs",
          name: "Docs",
          endpoint_url: "https://mcp.example.com/mcp",
          auth: "none",
        },
      },
    ],
    [
      "POST",
      "/import",
      "Import mcp.json as drafts",
      {
        body: {
          mcpServers: { docs: { url: "https://mcp.example.com/mcp" } },
        },
      },
    ],
    [
      "PUT",
      "/{id}",
      "Edit managed MCP server (new endpoint returns to draft)",
      {
        body: {
          id: "docs",
          name: "Docs",
          endpoint_url: "https://mcp.example.com/mcp",
          auth: "none",
          version: 0,
        },
      },
    ],
    [
      "DELETE",
      "/{id}",
      "Delete managed MCP server (not while active)",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("mcp_execution_audit", "", [
    [
      "GET",
      "/mcp/executions",
      "List MCP execution audit records (metadata only)",
    ],
  ]),
  ...adminGroup("mcp_discovery_history", "/mcp/managed-servers/{id}", [
    [
      "GET",
      "/snapshots",
      "List a server's discovery snapshots with provenance",
    ],
    ["GET", "/snapshots/diff", "Compare two discovery snapshots tool by tool"],
    ["GET", "/grant-revisions", "List a server's immutable grant revisions"],
  ]),
  ...adminGroup("mcp_submissions", "/mcp/submissions", [
    ["GET", "", "List team MCP server submissions"],
    [
      "POST",
      "",
      "Submit an MCP server for review for your team",
      {
        body: {
          id: "team-tools",
          name: "Team tools",
          endpoint_url: "https://mcp.example.com/mcp",
          team_id: "platform",
          notes: "Read-only ticket search for the platform team",
        },
      },
    ],
    ["DELETE", "/{id}", "Withdraw a pending MCP server submission"],
  ]),
  ...adminGroup("mcp_session_management", "/mcp/sessions", [
    ["GET", "", "List MCP protocol sessions in your scope"],
    ["POST", "/{id}/terminate", "Terminate an MCP protocol session"],
  ]),
  ...adminGroup("mcp_credential_reuse", "/mcp", [
    ["GET", "/oauth/reuse", "List consented MCP credential reuse bindings"],
    [
      "POST",
      "/servers/{id}/oauth/reuse",
      "Consent to reuse a credential grant for this server",
    ],
    [
      "DELETE",
      "/servers/{id}/oauth/reuse",
      "Revoke a credential reuse binding for this server",
    ],
  ]),
  ...adminGroup("mcp_openapi_tools", "/mcp/openapi-sources", [
    [
      "POST",
      "",
      "Import an OpenAPI document as reviewed tools (draft)",
      {
        body: {
          id: "catalog-api",
          name: "Catalog API",
          base_url: "https://api.example.com",
          auth: "none",
          spec: 'openapi: 3.1.0\ninfo: {title: Catalog, version: "1"}\npaths: {}\n',
        },
      },
    ],
    [
      "PUT",
      "/{id}",
      "Edit an OpenAPI source (a new origin or auth returns it to draft)",
      {
        body: {
          id: "catalog-api",
          name: "Catalog API",
          base_url: "https://api.example.com",
          auth: "none",
          spec: 'openapi: 3.1.0\ninfo: {title: Catalog, version: "1"}\npaths: {}\n',
          version: 0,
        },
      },
    ],
    [
      "GET",
      "/{id}/snapshots/{snapshot}",
      "Read a generated tool snapshot for review",
    ],
  ]),
  ...adminGroup("mcp_connect", "", [
    [
      "POST",
      "/mcp/managed-servers/{id}/test",
      "Test and record a tool snapshot",
    ],
  ]),
  ...adminGroup("mcp_apps", "/mcp/apps/settings", [
    ["GET", "", "MCP Apps: effective content policy and sources"],
    [
      "PUT",
      "",
      "MCP Apps: replace the content policy",
      {
        body: {
          version: 0,
          apps: {
            max_resource_bytes: 1048576,
            allowed_domains: [],
            permissions: "strip",
            composed_app_only_tools: "refuse",
          },
        },
      },
    ],
    [
      "DELETE",
      "",
      "MCP Apps: revert to the YAML block",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("artifacts", "/artifacts", [
    [
      "GET",
      "",
      "Artifacts: the pages I may open",
      {
        query: "view=mine",
      },
    ],
    ["GET", "/{id}", "Artifacts: one page's metadata"],
    ["DELETE", "/{id}", "Artifacts: delete a page"],
    [
      "PUT",
      "/{id}/sharing",
      "Artifacts: share a page",
      {
        body: { visibility: "team", add_users: ["ana@example.com"] },
      },
    ],
    ["GET", "/settings", "Artifacts: effective policy, storage and sources"],
    [
      "PUT",
      "/settings",
      "Artifacts: replace the policy",
      {
        body: {
          version: 0,
          artifacts: {
            public_links: false,
            max_content_bytes: 3145728,
            max_title_chars: 200,
            max_per_user: 200,
            max_invites: 100,
            max_audience: "organization",
            audience_caps: { organizations: {}, teams: {} },
            calls_per_minute: 60,
            public_views_per_minute: 60,
            max_concurrent_large_publishes: 4,
            max_large_publishes_per_key: 2,
          },
        },
      },
    ],
    [
      "DELETE",
      "/settings",
      "Artifacts: revert to the YAML block",
      {
        body: { version: 0 },
      },
    ],
    [
      "GET",
      "/objects",
      "Artifacts: objects waiting for deletion, of every store",
    ],
    [
      "DELETE",
      "/objects",
      "Artifacts: delete one object of the store configured now",
      {
        query: "name=pages/artifacts/art_0123456789abcdef01234567/0a1b2c",
      },
    ],
    [
      "POST",
      "/objects/adopt",
      "Artifacts: adopt another store's objects once copied",
      {
        body: { store: "0123456789abcdef0123456789abcdef" },
      },
    ],
  ]),
  ...endpointGroup("Control plane", "artifacts", "/artifacts", [
    ["GET", "/view/{id}", "Artifacts: open a page in the sandboxed viewer"],
    [
      "GET",
      "/public/{token}",
      "Artifacts: open a public link",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...adminGroup(null, "/response-headers/settings", [
    ["GET", "", "Response headers: the block in force and its sources"],
    [
      "PUT",
      "",
      "Response headers: replace the block",
      {
        body: {
          version: 0,
          response_headers: {
            provider_rate_limits: false,
            attempts: false,
            served_target: false,
            cost: false,
            stream_cost: false,
            body_cost: false,
            quota_remaining: true,
          },
        },
      },
    ],
    [
      "DELETE",
      "",
      "Response headers: revert to the YAML block",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("management_mcp", "/management-mcp", [
    ["GET", "/settings", "Management MCP: effective policy, tools and sources"],
    [
      "PUT",
      "/settings",
      "Management MCP: replace the policy",
      {
        body: {
          version: 0,
          management_mcp: {
            tools: ["read", "propose"],
            writes: "off",
            max_result_bytes: 65536,
            calls_per_minute: 60,
            proposal_ttl_seconds: 900,
          },
        },
      },
    ],
    [
      "DELETE",
      "/settings",
      "Management MCP: revert to the YAML block",
      {
        body: { version: 0 },
      },
    ],
    ["GET", "/proposals", "Management MCP: my pending proposals"],
    [
      "POST",
      "/proposals/{id}/confirm",
      "Confirm a change my management MCP key proposed",
    ],
    [
      "POST",
      "/proposals/{id}/cancel",
      "Cancel a change my management MCP key proposed",
    ],
  ]),
  ...adminGroup("mcp_connect", "/mcp/managed-servers/{id}", [
    [
      "POST",
      "/approve",
      "Approve snapshot tools for explicit teams",
      {
        body: {
          snapshot_id: 1,
          version: 0,
          notes: "schema reviewed",
          tools: [
            {
              name: "lookup",
              schema_sha256: "$SCHEMA_SHA256",
              allowed_team_ids: ["platform"],
            },
          ],
        },
      },
    ],
    [
      "POST",
      "/reject",
      "Reject managed MCP server",
      {
        body: { version: 0, notes: "reason" },
      },
    ],
    [
      "POST",
      "/disable",
      "Disable managed MCP server",
      {
        body: { version: 0, notes: "reason" },
      },
    ],
  ]),
  ...adminGroup("mcp_user_oauth", "", [
    ["GET", "/mcp/oauth/connections", "My per-user MCP OAuth connections"],
  ]),
  ...adminGroup("mcp_user_static_credentials", "/mcp", [
    ["GET", "/user-credentials", "My static MCP credentials (metadata only)"],
    [
      "PUT",
      "/servers/{id}/user-credential",
      "Store or rotate my static MCP credential",
    ],
    [
      "DELETE",
      "/servers/{id}/user-credential",
      "Delete my static MCP credential",
    ],
  ]),
  ...adminGroup("mcp_user_oauth", "/mcp", [
    [
      "POST",
      "/servers/{id}/oauth/connect",
      "Start connecting my account (returns authorize_url)",
    ],
    [
      "GET",
      "/oauth/callback",
      "OAuth callback (browser redirect from the provider)",
      {
        publicAuth: true,
        query: "state=$STATE&code=$CODE",
      },
    ],
  ]),
  ...endpointGroup("Control plane", "mcp_user_oauth", "", [
    [
      "GET",
      "/mcp/oauth/client-metadata.json",
      "OAuth client metadata document (fetched by authorization servers)",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...adminGroup("mcp_user_oauth", "", [
    [
      "DELETE",
      "/mcp/servers/{id}/oauth",
      "Disconnect my account (revokes at the provider)",
    ],
  ]),
  ...adminGroup("mcp_team_credentials", "/mcp/servers/{id}/credentials", [
    ["GET", "", "Teams with their own MCP credential (BYOK)"],
    [
      "PUT",
      "/{team}",
      "Set a team's MCP credential",
      {
        body: { credential: "$MCP_TEAM_CREDENTIAL" },
      },
    ],
    ["DELETE", "/{team}", "Remove a team's MCP credential"],
  ]),
  ...adminGroup("mcp_catalog", "", [
    ["GET", "/mcp/catalog", "Browse the official MCP Registry"],
  ]),
  ...adminGroup("mcp_health_checks", "/mcp", [
    ["GET", "/health", "List cached MCP health check results"],
    [
      "POST",
      "/servers/{id}/health",
      "Run an MCP reachability and tool discovery check",
    ],
  ]),
  ...adminGroup(
    "mcp_boot_discovery_history",
    "/mcp/boot-servers/{id}/snapshots",
    [
      ["GET", "", "List discovery snapshots of a YAML MCP server"],
      ["GET", "/diff", "Compare two discovery snapshots of a YAML MCP server"],
    ],
  ),
  ...adminGroup("mcp_scheduled_health", "/mcp", [
    [
      "GET",
      "/scheduled-health",
      "List scheduled MCP health checks and their last results",
    ],
    [
      "PUT",
      "/servers/{id}/scheduled-health",
      "Opt an MCP server in or out of scheduled health checks",
    ],
  ]),
  ...adminGroup("team_management", "", [["GET", "/teams", "List teams"]]),
  ...adminGroup("external_model_catalog", "", [
    [
      "GET",
      "/catalog/models",
      "Discover provider models",
      {
        query: "source=openrouter",
      },
    ],
  ]),
  ...adminGroup("provider_model_discovery", "", [
    [
      "POST",
      "/catalog/models",
      "Discover models from a new provider draft",
      {
        query: "source=connection&provider_id=local-models",
        body: {
          version: 0,
          provider: {
            id: "local-models",
            protocol: "openai",
            base_url: "http://localhost:8000/v1",
            auth: { type: "none" },
          },
        },
      },
    ],
  ]),
  ...adminGroup("team_management", "/teams", [
    [
      "POST",
      "",
      "Create team",
      {
        body: { name: "Example team" },
      },
    ],
    [
      "PUT",
      "/{id}",
      "Rename team without changing its ID",
      {
        body: { name: "Platform engineering", version: 0 },
      },
    ],
  ]),
  ...adminGroup("team_deletion", "", [
    ["DELETE", "/teams/{id}", "Delete team and revoke its keys"],
  ]),
  ...adminGroup("organizations", "", [
    ["GET", "/organizations", "List organizations and their model ceilings"],
  ]),
  ...adminGroup("organization_admins", "", [
    [
      "GET",
      "/organization",
      "Read own organization, tenant ceilings and teams (organization admin)",
    ],
  ]),
  ...adminGroup(
    "organization_model_aliases",
    "/organizations/{id}/model-aliases",
    [
      ["GET", "", "List an organization's model aliases"],
      [
        "PUT",
        "/{alias}",
        "Create or replace an organization model alias",
        {
          body: { alias_of: "$MODEL" },
        },
      ],
      [
        "DELETE",
        "/{alias}",
        "Delete an organization model alias",
        {
          body: { version: 1 },
        },
      ],
    ],
  ),
  ...adminGroup("organization_management", "", [
    [
      "POST",
      "/organizations",
      "Create organization (omit allowed_models for no ceiling)",
      {
        body: { name: "Acme", allowed_models: ["$MODEL"] },
      },
    ],
    [
      "PUT",
      "/organizations/{id}",
      "Rename organization and set its model ceiling",
      {
        body: { name: "Acme", allowed_models: ["$MODEL"], version: 0 },
      },
    ],
    [
      "DELETE",
      "/organizations/{id}",
      "Delete empty organization",
      {
        body: { version: 0 },
      },
    ],
    [
      "PUT",
      "/teams/{id}/organization",
      "Move team to another organization",
      {
        body: { organization_id: "org_default", version: 0 },
      },
    ],
  ]),
  ...adminGroup("team_policy_management", "/teams/{id}/policy", [
    [
      "PUT",
      "",
      "Set team model and route policy",
      {
        body: {
          version: 0,
          allowed_models: ["$MODEL"],
          scopes: ["route:models", "route:chat"],
        },
      },
    ],
    [
      "DELETE",
      "",
      "Revert team policy to YAML or default deny",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("identity_management", "", [["GET", "/keys", "List API keys"]]),
  ...adminGroup("feature_management", "", [
    [
      "PUT",
      "/features/{id}",
      "Set runtime feature override",
      {
        body: { version: 0, enabled: false },
      },
    ],
  ]),
  ...adminGroup("rate_policy_management", "/rate-policies/{id}", [
    [
      "PUT",
      "",
      "Create or update a request admission policy",
      {
        body: {
          version: 0,
          policy: {
            id: "team-rpm",
            subject: "team",
            subject_id: "$TEAM_ID",
            rpm: 60,
            disabled: false,
          },
        },
      },
    ],
    [
      "DELETE",
      "",
      "Delete or revert a request admission policy",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("feature_management", "", [
    [
      "DELETE",
      "/features/{id}",
      "Revert feature to YAML",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("identity_management", "/keys", [
    [
      "POST",
      "",
      "Create API key",
      {
        body: {
          alias: "example-chat",
          allowed_source_cidrs: [],
          kind: "virtual",
          principal: "example-app",
          team: "example-team",
          allowed_models: ["$MODEL"],
          scopes: ["route:models", "route:chat"],
        },
      },
    ],
    [
      "PATCH",
      "/{id}/ownership",
      "Update a managed key's ownership metadata",
      { scope: "keys:manage" },
    ],
    ["POST", "/{id}/revoke", "Revoke API key"],
  ]),
  ...adminGroup("access_groups", "", [
    ["GET", "/access-groups", "List reusable model access groups"],
  ]),
  ...adminGroup("access_group_management", "/access-groups/{id}", [
    [
      "PUT",
      "",
      "Create or edit an access group",
      {
        body: {
          version: 0,
          group: {
            id: "chat-models",
            name: "Chat models",
            models: ["$MODEL"],
          },
        },
      },
    ],
    [
      "DELETE",
      "",
      "Revert or remove an access group",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("user_invitations", "/invitations", [
    [
      "GET",
      "",
      "List console user invitations",
      {
        query: "status=pending",
      },
    ],
    [
      "POST",
      "",
      "Invite a console user (single-use link)",
      {
        body: {
          name: "Alice Example",
          role: "team_viewer",
          team_ids: ["$TEAM_ID"],
          expires_in_hours: 72,
        },
      },
    ],
    ["DELETE", "/{id}", "Revoke a pending invitation"],
  ]),
  ...adminGroup("idp_team_sync", "/idp-team-sync", [
    ["GET", "", "Read the IdP group to team mapping"],
    [
      "PUT",
      "",
      "Save the IdP group to team mapping",
      {
        body: {
          version: 0,
          source: "login",
          oidc_groups_claim: "groups",
          saml_groups_attribute: "groups",
          mappings: [{ group: "gateway-engineering", team: "$TEAM_ID" }],
        },
      },
    ],
    [
      "DELETE",
      "",
      "Revert the IdP group to team mapping to YAML",
      {
        body: { version: 1 },
      },
    ],
  ]),
  ...adminGroup("invitation_email", "/invitation-email", [
    ["GET", "", "Read the invitation e-mail settings"],
    [
      "PUT",
      "",
      "Save the invitation e-mail (SMTP) settings",
      {
        body: {
          version: 0,
          host: "smtp.example.com",
          port: 587,
          tls: "starttls",
          username: "gateway",
          password: "$SMTP_PASSWORD",
          from: "m7gtw <gateway@example.com>",
          console_url: "https://gateway.example.com",
          default_expiry_hours: 72,
        },
      },
    ],
    [
      "DELETE",
      "",
      "Revert the invitation e-mail settings to YAML",
      {
        body: { version: 1 },
      },
    ],
    [
      "POST",
      "/test",
      "Send a test invitation e-mail",
      {
        body: { to: "ops@example.com" },
      },
    ],
  ]),
  ...adminGroup("user_invitations", "", [
    [
      "POST",
      "/invitations/accept",
      "Accept an invitation (invitee)",
      {
        publicAuth: true,
        body: { token: "$INVITATION_TOKEN" },
      },
    ],
  ]),
  ...adminGroup("user_bulk_management", "", [
    [
      "POST",
      "/users/bulk",
      "Preview or apply a bulk user import as invitations",
      {
        body: {
          dry_run: true,
          expires_in_hours: 72,
          rows: [
            {
              name: "Alice Example",
              role: "team_viewer",
              team_ids: ["$TEAM_ID"],
            },
          ],
        },
      },
    ],
  ]),
  ...adminGroup("cache_backend_management", "/cache-backend", [
    ["GET", "", "Effective response cache backend"],
    [
      "PUT",
      "",
      "Switch the response cache backend at runtime",
      {
        body: {
          version: 0,
          backend: "redis",
          namespace: "gateway_production",
          url: "$CACHE_REDIS_URL",
          tls_enabled: true,
        },
      },
    ],
    [
      "DELETE",
      "",
      "Revert the cache backend to the YAML base",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("session_tracking", "", [
    ["GET", "/sessions/{id}", "Summary of one client-declared session"],
  ]),
  ...adminGroup("analytics_rollups", "", [
    [
      "GET",
      "/analytics/rollups",
      "Daily usage rollups with missing days",
      {
        query: "from=2026-10-01&to=2026-10-25",
      },
    ],
  ]),
  ...adminGroup("usage_analytics", "", [
    [
      "GET",
      "/analytics-store",
      "Analytics store engine, state, purposes and copy lag",
    ],
  ]),
  ...adminGroup("stage_denominators", "", [
    [
      "GET",
      "/analytics/stages",
      "Request counts and coverage per stage",
      {
        query: "from=2026-11-16T00:00:00Z&to=2026-11-17T00:00:00Z",
      },
    ],
  ]),
  ...adminGroup("analytics_rollups", "", [
    [
      "POST",
      "/analytics/rollups/rebuild",
      "Rebuild daily rollups for a range",
      {
        query: "from=2026-10-01&to=2026-10-25",
      },
    ],
  ]),
  ...adminGroup("recycle_bin", "", [
    [
      "GET",
      "/recycle-bin",
      "Deleted keys, teams and workloads (read-only)",
      {
        query: "kind=key&limit=50",
      },
    ],
  ]),
  ...adminGroup("guardrails", "", [
    ["GET", "/guardrails", "Guardrails and built-in detectors"],
  ]),
  ...adminGroup("guardrail_management", "/guardrails/{id}", [
    [
      "PUT",
      "",
      "Create or update a guardrail",
      {
        body: {
          version: 0,
          guardrail: {
            id: "pii-mask",
            name: "PII mask",
            mode: "mask",
            detectors: ["email", "cpf", "secret_key"],
            disabled: false,
          },
        },
      },
    ],
    [
      "DELETE",
      "",
      "Remove or revert a guardrail",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("guardrail_policies", "/guardrail-policies", [
    ["GET", "", "Guardrail policies and templates"],
    [
      "PUT",
      "/{id}",
      "Create or replace a guardrail policy",
      {
        body: {
          version: 0,
          policy: {
            id: "strict",
            name: "Strict",
            guardrails: [],
            teams: ["*"],
          },
        },
      },
    ],
    [
      "DELETE",
      "/{id}",
      "Remove a guardrail policy",
      {
        body: { version: 0 },
      },
    ],
    [
      "POST",
      "/simulate",
      "Simulate which guardrails a request meets",
      {
        body: { team: "platform", model: "gpt-4o-mini" },
      },
    ],
    [
      "POST",
      "/templates/{id}/apply",
      "Apply a guardrail policy template",
      {
        body: { version: 0, teams: ["*"] },
      },
    ],
  ]),
  ...adminGroup("guardrails", "/guardrails", [
    ["GET", "/catalog", "Guardrail catalog with measured precision and recall"],
    ["GET", "/datasets", "Labeled guardrail test cases"],
    [
      "POST",
      "/{id}/evaluate",
      "Evaluate a configured guardrail against the datasets",
      {
        body: { frameworks: ["Prompt injection"] },
      },
    ],
  ]),
  ...adminGroup("guardrail_compliance", "", [
    [
      "POST",
      "/guardrails/test",
      "Run configured guardrails over a text (compliance)",
      {
        body: { guardrail_ids: ["pii"], text: "Contact ana@example.com" },
      },
    ],
  ]),
  ...adminGroup("guardrail_management", "", [
    [
      "POST",
      "/guardrails/simulate",
      "Simulate a draft guardrail on sample text",
      {
        body: {
          guardrail: {
            id: "draft",
            name: "Draft",
            mode: "mask",
            detectors: ["email"],
            disabled: false,
          },
          text: "Contact ana@example.com",
        },
      },
    ],
  ]),
  ...adminGroup("alert_rules", "", [
    [
      "GET",
      "/alerts",
      "Alerts of the alert rules, newest first, within the session's teams and organization",
    ],
    ["GET", "/alerts/{id}", "One alert with what matched"],
    [
      "POST",
      "/alerts/{id}/{action}",
      "Acknowledge, resolve, mute or unmute an alert",
      {
        body: { duration: "1h" },
      },
    ],
    [
      "GET",
      "/alert-rules",
      "Alert rules with their last scan, the catalog of fields and built-in rules, and the channels the session may attach",
    ],
    [
      "POST",
      "/alert-rules",
      "Create an alert rule",
      {
        body: {
          name: "5xx burst",
          scope: "team",
          team_id: "payments",
          disabled: false,
          mode: "scheduled",
          signal: "requests",
          filters: [{ field: "status", op: "gte", values: ["500"] }],
          metric: "count",
          operator: "gte",
          threshold: 10,
          window: "5m",
          every: "1m",
          severity: "critical",
          cooldown: "15m",
        },
      },
    ],
    [
      "POST",
      "/alert-rules/preview",
      "Backtest an unsaved alert rule over the last 24 hours",
      {
        body: {
          name: "Guardrail blocks",
          scope: "team",
          team_id: "payments",
          disabled: false,
          mode: "realtime",
          signal: "requests",
          filters: [{ field: "error_code", values: ["guardrail_blocked"] }],
        },
      },
    ],
    [
      "PUT",
      "/alert-rules/{id}",
      "Update a stored alert rule",
      {
        body: {
          version: 1,
          rule: {
            name: "Daily spend spike",
            scope: "global",
            disabled: false,
            builtin: "spend_spike",
            multiplier: 3,
          },
        },
      },
    ],
    [
      "DELETE",
      "/alert-rules/{id}",
      "Delete a stored alert rule and resolve its active alerts (?version=)",
    ],
    [
      "POST",
      "/alert-rules/{id}/mute",
      "Mute an alert rule's notifications for a duration, or unmute it",
      {
        body: { duration: "24h" },
      },
    ],
  ]),
  ...adminGroup("evaluation_monitors", "", [
    ["GET", "/monitors", "List evaluation monitors with their state"],
    [
      "POST",
      "/monitors",
      "Create an evaluation monitor",
      {
        body: {
          name: "Helpfulness pass rate",
          team_id: "payments",
          type: "evaluation_pass_rate",
          evaluation: "helpfulness",
          comparison: "lt",
          threshold: 0.8,
          window: "1h",
          every: "5m",
          min_count: 20,
          channels: [],
        },
      },
    ],
    [
      "POST",
      "/monitors/backtest",
      "Replay a monitor over the last days",
      {
        body: {
          name: "Helpfulness pass rate",
          team_id: "payments",
          type: "evaluation_pass_rate",
          evaluation: "helpfulness",
          comparison: "lt",
          threshold: 0.8,
          window: "1h",
          every: "5m",
          min_count: 20,
          channels: [],
        },
      },
    ],
    ["GET", "/monitors/channels", "Alert channels open to a team's monitors"],
    [
      "GET",
      "/monitors/{id}",
      "One monitor with its history, YAML and example payload",
    ],
    [
      "PUT",
      "/monitors/{id}",
      "Replace a stored monitor at its version",
      {
        body: {
          version: 1,
          name: "Helpfulness pass rate",
          team_id: "payments",
          type: "evaluation_pass_rate",
          evaluation: "helpfulness",
          comparison: "lt",
          threshold: 0.8,
          window: "1h",
          every: "5m",
          min_count: 20,
          channels: [],
        },
      },
    ],
    ["DELETE", "/monitors/{id}", "Delete a stored monitor"],
    [
      "POST",
      "/monitors/{id}/mute",
      "Mute or unmute a monitor's notifications",
      {
        body: { duration: "1h" },
      },
    ],
    ["POST", "/monitors/{id}/test", "Queue a test notification of a monitor"],
  ]),
  ...adminGroup("alert_channels", "", [
    [
      "GET",
      "/alert-channels",
      "Alert channels with delivery counts (URLs never shown)",
    ],
  ]),
  ...adminGroup("alert_channel_management", "/alert-channels/{id}", [
    [
      "PUT",
      "",
      "Create or update a console alert channel",
      {
        body: {
          version: 0,
          channel: {
            id: "finance-slack",
            name: "Finance Slack",
            kind: "slack",
            events: ["quota_budget_threshold"],
            disabled: false,
          },
          url: "$ALERT_WEBHOOK_URL",
        },
      },
    ],
    [
      "DELETE",
      "",
      "Remove a console alert channel (history kept)",
      {
        body: { version: 0 },
      },
    ],
    ["POST", "/test", "Send a test message to an alert channel"],
  ]),
  ...adminGroup("alert_channels", "", [
    [
      "GET",
      "/alert-deliveries",
      "Alert delivery outbox",
      {
        query: "status=failed&limit=50",
      },
    ],
  ]),
  ...adminGroup("alert_channel_management", "", [
    [
      "POST",
      "/alert-deliveries/{channel}/{alert}/retry",
      "Re-queue a failed alert delivery",
    ],
  ]),
  ...adminGroup("event_webhooks", "", [
    [
      "GET",
      "/event-webhooks",
      "List event webhook endpoints",
      eventWebhookScope,
    ],
    [
      "GET",
      "/event-webhook-deliveries",
      "List event webhook deliveries",
      { ...eventWebhookScope, query: "status=failed&limit=50" },
    ],
  ]),
  ...adminGroup("event_webhooks", "/event-webhooks/{id}", [
    ["GET", "", "Read an event webhook endpoint", eventWebhookScope],
    [
      "PUT",
      "",
      "Create or replace an event webhook endpoint",
      {
        ...eventWebhookScope,
        body: {
          version: 0,
          url: "https://receiver.example/events",
          events: ["alert.fired"],
          enabled: true,
        },
      },
    ],
    [
      "DELETE",
      "",
      "Retire a webhook endpoint",
      { ...eventWebhookScope, body: { version: 1 } },
    ],
    [
      "POST",
      "/rotate",
      "Rotate the webhook signing secret",
      { ...eventWebhookScope, body: { version: 1 } },
    ],
    ["POST", "/test", "Queue a test webhook delivery", eventWebhookScope],
    [
      "POST",
      "/deliveries/{event_id}/retry",
      "Retry a failed delivery",
      eventWebhookScope,
    ],
  ]),
  ...adminGroup("local_inference", "/local-inference", [
    ["GET", "", "Local inference pools and replica state"],
    [
      "PUT",
      "",
      "Set the local inference pool list",
      {
        body: {
          version: 0,
          pools: [
            {
              id: "qwen",
              backend: "vllm",
              model: "qwen05",
              alias: "local-qwen",
              endpoints: [{ url: "http://10.0.0.5:8000/v1", device: "MIG-1" }],
            },
          ],
        },
      },
    ],
    [
      "DELETE",
      "",
      "Revert the local inference pools to the gateway YAML",
      {
        body: { version: 0 },
      },
    ],
    [
      "POST",
      "/pools/{id}/replicas/{replica}/{action}",
      "Start, stop or restart one local inference replica",
      {
        body: {},
      },
    ],
  ]),
  ...adminGroup("console_branding", "", [
    [
      "GET",
      "/branding/public",
      "Public console branding (pre-login)",
      {
        publicAuth: true,
      },
    ],
  ]),
  ...adminGroup("branding_management", "/branding", [
    ["GET", "", "Effective console branding and its source"],
    [
      "PUT",
      "",
      "Set console branding",
      {
        body: {
          version: 0,
          branding: {
            product_name: "Acme AI",
            accent_color: "#9ca8ff",
            support_url: "https://help.example.com",
          },
        },
      },
    ],
    [
      "DELETE",
      "",
      "Revert console branding to the declared base",
      {
        body: { version: 0 },
      },
    ],
  ]),
  ...adminGroup("identity_ownership", "", [
    [
      "PUT",
      "/keys/{id}/owner",
      "Bind or clear a key's attribution owner",
      {
        body: { owner: { kind: "user", id: "$USER_ID" }, version: 0 },
      },
    ],
  ]),
  ...adminGroup("attribution_requirements", "", [
    [
      "PUT",
      "/keys/{id}/require",
      "Set the attribution a key's requests must declare",
      {
        body: { require: { end_user: true, tags: ["project"] }, version: 0 },
      },
    ],
    [
      "PUT",
      "/teams/{id}/require",
      "Set the attribution every key of a team must declare",
      {
        body: { require: { end_user: true, tags: [] }, version: 0 },
      },
    ],
  ]),
  ...adminGroup("identity_ownership", "/workloads", [
    [
      "GET",
      "",
      "List team workloads (non-human owners)",
      {
        query: "status=active&limit=50",
      },
    ],
    [
      "POST",
      "",
      "Create a team workload",
      {
        body: { team: "$TEAM_ID", name: "Invoice agent", description: "" },
      },
    ],
    ["GET", "/{id}", "Inspect a workload and the keys it owns"],
    [
      "PUT",
      "/{id}",
      "Edit or disable a workload",
      {
        body: {
          name: "Invoice agent",
          description: "",
          disabled: false,
          version: 0,
        },
      },
    ],
    ["DELETE", "/{id}", "Delete a workload without active keys"],
    [
      "POST",
      "/{id}/revoke-keys",
      "Kill switch: revoke every managed key a workload owns",
    ],
  ]),
  ...adminGroup("key_deletion", "", [
    ["DELETE", "/keys/{id}", "Delete managed API key"],
  ]),
];

for (const endpoint of endpoints) {
  const example = staticEndpointExample(endpoint);
  if (example !== undefined) endpoint.example = example;
  else endpoint.exampleTemplate = endpointCurlTemplate(endpoint);
}
