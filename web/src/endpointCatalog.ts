import { federatedMFAExample } from "./federatedMFAExamples.ts";
import {
  nativeMFAEndpointState,
  nativeMFAExample,
} from "./nativeMFAExamples.ts";
import { oidcProviderExample } from "./oidcProviderExamples.ts";
import { promptDelegationExample } from "./promptDelegationExamples.ts";
import { customRoleExampleFor } from "./customRoleExamples.ts";
import { keyPolicyExampleFor } from "./keyPolicyExamples.ts";
import { resilienceExampleFor } from "./resilienceExamples.ts";
import {
  passthroughExampleFor,
  passthroughEndpointState,
} from "./passthroughExamples.ts";
import { ratePolicyExample } from "./ratePolicyExamples.ts";
import { samlExampleFor } from "./samlExamples.ts";
import { skillExampleFor } from "./skillExamples.ts";
import { quotaVideoExampleFor } from "./quotaVideoExamples.ts";
import { quotaControlExampleFor } from "./quotaControlExamples.ts";
import { quotaExampleFor } from "./quotaExamples.ts";
import { usageTagExampleFor } from "./usageTagExamples.ts";
import type { Config } from "./api";
import { promptPublicExampleFor, promptExampleFor } from "./promptExamples.ts";
import { entitlementExampleFor } from "./entitlementExamples.ts";
import { retentionExampleFor } from "./retentionExamples.ts";
import { keySourceExampleFor } from "./keySourceExamples.ts";
import { managedKeyCacheExampleFor } from "./managedKeyCacheExamples.ts";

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
};

export const endpoints: Endpoint[] = [
  {
    method: "GET",
    path: "/api/v1/admin/security/federated-mfa",
    title: "Read configured federated MFA proof requirements",
    category: "Control plane",
    feature: "ui",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/security/federated-mfa",
    title: "Replace federated MFA proof requirements",
    category: "Control plane",
    feature: "ui",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/security/federated-mfa",
    title: "Revert federated MFA requirements to YAML",
    category: "Control plane",
    feature: "ui",
  },
  {
    method: "POST",
    path: "/api/v1/admin/security/federated-mfa/adopt-base",
    title: "Adopt reviewed federated MFA YAML",
    category: "Control plane",
    feature: "ui",
  },
  {
    method: "GET",
    path: "/api/v1/admin/security/local-mfa",
    title: "Read the native console MFA policy and WebAuthn trust",
    category: "Control plane",
    feature: "ui",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/security/local-mfa",
    title: "Replace the native console MFA policy",
    category: "Control plane",
    feature: "ui",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/security/local-mfa",
    title: "Revert the native console MFA policy to YAML",
    category: "Control plane",
    feature: "ui",
  },
  {
    method: "GET",
    path: "/api/v1/admin/users/{id}/mfa",
    title: "Read a console user's MFA status",
    category: "Control plane",
    feature: "ui",
  },
  {
    method: "POST",
    path: "/api/v1/admin/users/{id}/mfa/reset",
    title: "Reset a console user's MFA and issue an enrollment ticket",
    category: "Control plane",
    feature: "local_mfa",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mfa",
    title: "Read the MFA factors of the current session identity",
    category: "Control plane",
    feature: "ui",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mfa/challenge",
    title: "Open a fresh-proof MFA challenge",
    category: "Control plane",
    feature: "local_mfa",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mfa/verify",
    title: "Verify an MFA code for sign-in or a fresh proof",
    category: "Control plane",
    feature: "local_mfa",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mfa/cancel",
    title: "Cancel a pending MFA sign-in",
    category: "Control plane",
    feature: "local_mfa",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mfa/enrollment-ticket",
    title: "Redeem an MFA enrollment ticket during sign-in",
    category: "Control plane",
    feature: "local_mfa",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mfa/totp/begin",
    title: "Start authenticator app enrollment",
    category: "Control plane",
    feature: "local_mfa",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mfa/totp/confirm",
    title: "Confirm authenticator app enrollment",
    category: "Control plane",
    feature: "local_mfa",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/mfa/totp",
    title: "Remove the authenticator app after a fresh proof",
    category: "Control plane",
    feature: "local_mfa",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mfa/webauthn/register/options",
    title: "Start passkey registration",
    category: "Control plane",
    feature: "local_mfa",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mfa/webauthn/register/finish",
    title: "Finish passkey registration",
    category: "Control plane",
    feature: "local_mfa",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mfa/webauthn/authenticate/options",
    title: "Start passkey verification",
    category: "Control plane",
    feature: "local_mfa",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mfa/webauthn/authenticate/finish",
    title: "Finish passkey verification",
    category: "Control plane",
    feature: "local_mfa",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/mfa/passkeys/{id}",
    title: "Remove a passkey after a fresh proof",
    category: "Control plane",
    feature: "local_mfa",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mfa/recovery-codes",
    title: "Regenerate recovery codes after a fresh proof",
    category: "Control plane",
    feature: "local_mfa",
  },
  {
    method: "GET",
    path: "/api/v1/admin/oidc-providers",
    title: "List named OIDC access policies and configured trust",
    category: "Control plane",
    feature: "ui",
  },
  {
    method: "GET",
    path: "/api/v1/admin/oidc-providers/{id}",
    title: "Inspect a named OIDC provider",
    category: "Control plane",
    feature: "ui",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/oidc-providers/{id}",
    title: "Replace a named OIDC access policy",
    category: "Control plane",
    feature: "oidc_provider_management",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/oidc-providers/{id}",
    title: "Revert named OIDC access policy to YAML",
    category: "Control plane",
    feature: "oidc_provider_management",
  },
  {
    method: "POST",
    path: "/api/v1/admin/oidc-providers/adopt-base",
    title: "Adopt reviewed named OIDC YAML",
    category: "Control plane",
    feature: "oidc_provider_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/auth/oidc/{id}/start",
    title: "Start named OIDC browser login",
    category: "Control plane",
    feature: "oidc_providers",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/api/v1/admin/auth/oidc/{id}/callback",
    title: "Named OIDC identity-provider callback",
    category: "Control plane",
    feature: "oidc_providers",
    publicAuth: true,
  },
  {
    method: "POST",
    path: "/api/v1/admin/auth/oidc/{id}/backchannel-logout",
    title: "Named OIDC signed backchannel logout",
    category: "Control plane",
    feature: "oidc_providers",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/api/v1/admin/prompt-delegations",
    title: "Read typed prompt authoring delegations",
    category: "Control plane",
    feature: "ui",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/prompt-delegations",
    title: "Replace explicit prompt team actions",
    category: "Control plane",
    feature: "prompt_delegation_management",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/prompt-delegations",
    title: "Revert prompt delegations to adopted YAML",
    category: "Control plane",
    feature: "prompt_delegation_management",
  },
  {
    method: "POST",
    path: "/api/v1/admin/prompt-delegations/adopt-base",
    title: "Adopt reviewed prompt delegation YAML",
    category: "Control plane",
    feature: "prompt_delegation_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/custom-roles",
    title: "Read bounded custom role catalog",
    category: "Control plane",
    feature: "console_users",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/custom-roles/{id}",
    title: "Set custom role ceiling",
    category: "Control plane",
    feature: "console_users",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/custom-roles/{id}",
    title: "Revert custom role override",
    category: "Control plane",
    feature: "console_users",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/users/{id}/custom-role",
    title: "Set or explicitly clear user role ceiling",
    category: "Control plane",
    feature: "console_users",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/users/{id}/custom-role",
    title: "Revert declared user role ceiling",
    category: "Control plane",
    feature: "console_users",
  },
  {
    method: "POST",
    path: "/api/v1/admin/custom-roles/adopt-base",
    title: "Adopt reviewed declared role base",
    category: "Control plane",
    feature: "console_users",
  },
  {
    method: "GET",
    path: "/api/v1/admin/security/key-policy",
    title: "Read prospective managed key policy and lifecycle",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/security/key-policy",
    title: "Set prospective managed key policy and lifecycle",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/security/key-policy",
    title: "Revert managed key policy and lifecycle",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/keys/{id}/tags",
    title: "Read static key metadata tags",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/keys/{id}/tags",
    title: "Replace static key metadata tags",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/keys/{id}/rotation-schedule",
    title: "Read one-shot rotation schedule",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "POST",
    path: "/api/v1/admin/keys/{id}/rotation-schedule",
    title: "Prepare one-shot scheduled rotation",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "POST",
    path: "/api/v1/admin/keys/{id}/rotation-schedule/confirm",
    title: "Confirm saved secret and arm rotation",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/keys/{id}/rotation-schedule",
    title: "Cancel pending rotation without revoking current credential",
    category: "Control plane",
    feature: "identity_management",
  },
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
  {
    method: "GET",
    path: "/api/v1/admin/quota-policies/temporary-increases/history",
    title: "Read temporary budget change history",
    category: "Control plane",
    query: "limit=25&offset=0",
  },
  {
    method: "GET",
    path: "/api/v1/admin/organizations/{id}/request-ceiling",
    title: "Read an organization's request ceilings",
    category: "Control plane",
    feature: "request_ceilings",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/organizations/{id}/request-ceiling",
    title: "Set an organization's request ceilings",
    category: "Control plane",
    feature: "request_ceilings",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/organizations/{id}/request-ceiling",
    title: "Remove an organization's request ceilings",
    category: "Control plane",
    feature: "request_ceilings",
  },
  {
    method: "GET",
    path: "/api/v1/admin/teams/{id}/request-ceiling",
    title: "Read a team's request ceilings",
    category: "Control plane",
    feature: "request_ceilings",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/teams/{id}/request-ceiling",
    title: "Set a team's request ceilings",
    category: "Control plane",
    feature: "request_ceilings",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/teams/{id}/request-ceiling",
    title: "Remove a team's request ceilings",
    category: "Control plane",
    feature: "request_ceilings",
  },
  {
    method: "GET",
    path: "/api/v1/admin/keys/{id}/request-ceiling",
    title: "Read a key's request ceilings",
    category: "Control plane",
    feature: "request_ceilings",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/keys/{id}/request-ceiling",
    title: "Set a key's request ceilings",
    category: "Control plane",
    feature: "request_ceilings",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/keys/{id}/request-ceiling",
    title: "Remove a key's request ceilings",
    category: "Control plane",
    feature: "request_ceilings",
  },
  {
    method: "GET",
    path: "/api/v1/admin/teams/{id}/end-users/{user}/request-ceiling",
    title: "Read an end user's request ceilings",
    category: "Control plane",
    feature: "request_ceilings",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/teams/{id}/end-users/{user}/request-ceiling",
    title: "Set an end user's request ceilings",
    category: "Control plane",
    feature: "request_ceilings",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/teams/{id}/end-users/{user}/request-ceiling",
    title: "Remove an end user's request ceilings",
    category: "Control plane",
    feature: "request_ceilings",
  },
  {
    method: "GET",
    path: "/api/v1/admin/keys/{id}/source-cidrs",
    title: "Read a key's source CIDR policy",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/keys/{id}/source-cidrs",
    title: "Replace a managed key's source CIDR policy",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/keys/{id}/stream-settle",
    title: "Read a key's settle-on-disconnect override",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/keys/{id}/stream-settle",
    title: "Set a managed key's settle-on-disconnect override",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/keys/{id}/cache-only",
    title: "Read a key's cache-only setting",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/keys/{id}/cache-only",
    title: "Set a managed key's cache-only setting",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/keys/{id}/cache-group",
    title: "Read a key's cache group",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/keys/{id}/cache-group",
    title: "Set a key's cache group",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/security/managed-key-cache",
    title: "Read managed bearer cache policy and replica counters",
    category: "Control plane",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/security/managed-key-cache",
    title: "Replace managed bearer cache policy",
    category: "Control plane",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/security/managed-key-cache",
    title: "Revert managed bearer cache policy to YAML",
    category: "Control plane",
  },
  {
    method: "GET",
    path: "/v1/prompts/{id}",
    title: "Read a published prompt of the key team",
    category: "Inference",
    scope: "prompts:read",
    feature: "prompt_api",
  },
  {
    method: "POST",
    path: "/v1/prompts/{id}/render",
    title: "Render a published prompt without a model call",
    category: "Inference",
    scope: "prompts:render",
    feature: "prompt_api_render",
  },
  {
    method: "GET",
    path: "/v1/skill-marketplace/marketplace.json",
    title: "Read the installable skills feed of the key team",
    category: "Inference",
    scope: "skills:install",
    feature: "skill_marketplace",
  },
  {
    method: "GET",
    path: "/v1/skill-marketplace/plugins/{id}/{archive}",
    title: "Download the current archive of a granted skill",
    category: "Inference",
    scope: "skills:install",
    feature: "skill_marketplace",
  },
  {
    method: "GET",
    path: "/v1/registry/quality",
    title: "Research full original general-capability ECI",
    category: "System",
    feature: "model_registry_general_benchmarks",
    publicAuth: true,
    query: "limit=50&offset=0",
  },
  {
    method: "GET",
    path: "/v1/registry/history",
    title: "Read original catalog commit history",
    category: "System",
    feature: "model_registry_history",
    publicAuth: true,
    query: "kind=all&page=1&limit=50&offset=0",
  },
  {
    method: "GET",
    path: "/v1/registry/lifecycle",
    title: "Read published lifecycle dates and replacements",
    category: "System",
    feature: "model_registry_lifecycle",
    publicAuth: true,
    query: "state=all&limit=50&offset=0",
  },
  {
    method: "GET",
    path: "/v1/registry/history.rss",
    title: "Subscribe to original catalog history RSS",
    category: "System",
    feature: "model_registry_rss",
    publicAuth: true,
    query: "kind=all&page=1&limit=50&offset=0",
  },
  {
    method: "GET",
    path: "/v1/registry/benchmarks",
    title: "Research original coding and same-run value benchmarks",
    category: "System",
    feature: "model_registry",
    publicAuth: true,
    query: "profile=coding&cohort=terminal_bench_4&limit=50&offset=0",
  },
  {
    method: "POST",
    path: "/v1/registry/cost-comparison",
    title: "Compare public source costs for an explicit workload",
    category: "System",
    feature: "model_registry_cost_comparison",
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
  {
    method: "GET",
    path: "/v1/registry/compare",
    title: "Compare exact public source models",
    category: "System",
    feature: "model_registry_compare",
    publicAuth: true,
    query: "models=<exact-source-model-ids>",
  },
  {
    method: "GET",
    path: "/v1/registry/providers",
    title: "Research original public providers",
    category: "System",
    feature: "model_registry_providers",
    publicAuth: true,
    query: "limit=50&offset=0&sort=provider&direction=asc",
  },
  {
    method: "GET",
    path: "/v1/registry/providers/{id}",
    title: "Research original provider offers and rates",
    category: "System",
    feature: "model_registry_providers",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/v1/registry/models",
    title: "Research public model families",
    category: "System",
    feature: "model_registry",
    publicAuth: true,
    query: "limit=50&offset=0",
  },
  {
    method: "GET",
    path: "/v1/registry/models/{id}",
    title: "Read original public model offers",
    category: "System",
    feature: "model_registry",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/api/v1/admin/model-registry/settings",
    title: "Read public registry source policy",
    category: "Control plane",
    feature: "model_registry_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/model-registry/settings",
    title: "Update public registry source policy",
    category: "Control plane",
    feature: "model_registry_management",
    body: {
      version: 0,
      model_registry: {
        fetch_timeout: "30s",
        cache_ttl: "15m",
        sources: { cost_map: true, modelsdev: false },
      },
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/model-registry/settings",
    title: "Revert public registry source policy",
    category: "Control plane",
    feature: "model_registry_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/model-rankings/settings",
    title: "Read ranking source settings",
    category: "Control plane",
    feature: "model_rankings_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/model-rankings/settings",
    title: "Update ranking source settings",
    category: "Control plane",
    feature: "model_rankings_management",
    body: {
      version: 0,
      model_rankings: { fetch_timeout: "30s", cache_ttl: "15m" },
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/model-rankings/settings",
    title: "Revert ranking source settings",
    category: "Control plane",
    feature: "model_rankings_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/model-rankings",
    title: "Read attributed general capability rankings",
    category: "Control plane",
    feature: "model_rankings",
    query: "source=epoch_eci",
  },
  {
    method: "POST",
    path: "/api/v1/admin/models/{id}/unpublish",
    title: "Unpublish model metadata without changing routing",
    category: "Control plane",
    feature: "public_model_hub",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/v1/hub/models",
    title: "List explicitly published model metadata",
    category: "System",
    feature: "public_model_hub",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/v1/hub/mcp-servers",
    title: "List explicitly published MCP servers",
    category: "System",
    feature: "public_hub_mcp_servers",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/v1/hub/agents",
    title: "List explicitly published A2A agents",
    category: "System",
    feature: "public_hub_agents",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/v1/hub/skills",
    title: "List explicitly published skills",
    category: "System",
    feature: "public_hub_skills",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/api/v1/admin/hub/listings",
    title: "Read public hub listings, sources and preview",
    category: "Control plane",
    feature: "public_model_hub",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/hub/listings",
    title: "Replace public hub listings for MCP servers, agents and skills",
    category: "Control plane",
    feature: "public_model_hub",
    body: { version: 0, listings: { mcp_servers: [], agents: [], skills: [] } },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/hub/listings",
    title: "Revert public hub listings to YAML",
    category: "Control plane",
    feature: "public_model_hub",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/skills",
    title: "Search authorized skills",
    category: "Control plane",
    feature: "skill_registry",
  },
  {
    method: "GET",
    path: "/api/v1/admin/skills/{id}",
    title: "Read authorized skill files",
    category: "Control plane",
    feature: "skill_registry",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/skills/{id}",
    title: "Save a skill draft",
    category: "Control plane",
    feature: "skill_management",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/skills/{id}",
    title: "Disable or revert a skill",
    category: "Control plane",
    feature: "skill_management",
  },
  {
    method: "POST",
    path: "/api/v1/admin/skills/{id}/publish",
    title: "Publish a reviewed skill revision",
    category: "Control plane",
    feature: "skill_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/skill-submissions",
    title: "List skill submissions (own, or the review queue)",
    category: "Control plane",
    feature: "skill_submissions",
  },
  {
    method: "POST",
    path: "/api/v1/admin/skill-submissions",
    title: "Submit a skill for scan and review",
    category: "Control plane",
    feature: "skill_submissions",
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
  {
    method: "GET",
    path: "/api/v1/admin/skill-submissions/{id}",
    title: "Read a skill submission with its scan",
    category: "Control plane",
    feature: "skill_submissions",
  },
  {
    method: "POST",
    path: "/api/v1/admin/skill-submissions/{id}/approve",
    title: "Approve and publish a scanned submission",
    category: "Control plane",
    feature: "skill_submissions",
    body: { version: 1 },
  },
  {
    method: "POST",
    path: "/api/v1/admin/skill-submissions/{id}/reject",
    title: "Reject a skill submission with a reason",
    category: "Control plane",
    feature: "skill_submissions",
    body: { version: 1, reason: "Explain what must change" },
  },
  {
    method: "GET",
    path: "/api/v1/admin/skill-marketplace",
    title: "Read the installable skills feed settings",
    category: "Control plane",
    feature: "skill_marketplace",
  },
  {
    method: "GET",
    path: "/api/v1/admin/skills/{id}/versions",
    title: "List visible skill revisions",
    category: "Control plane",
    feature: "skill_registry",
  },
  {
    method: "GET",
    path: "/api/v1/admin/skills/{id}/versions/{revision}",
    title: "Read a visible skill revision",
    category: "Control plane",
    feature: "skill_registry",
  },
  {
    method: "GET",
    path: "/api/v1/admin/skills/{id}/bundle",
    title: "Download authorized skill JSON bundle",
    category: "Control plane",
    feature: "skill_registry",
  },
  {
    method: "GET",
    path: "/v1/video-jobs",
    title: "List own asynchronous video jobs",
    category: "Inference",
    scope: "route:video",
    capability: "video",
    feature: "quota_video",
  },
  {
    method: "GET",
    path: "/v1/video-jobs/{id}",
    title: "Read own persisted video job",
    category: "Inference",
    scope: "route:video",
    capability: "video",
    feature: "quota_video",
  },
  {
    method: "POST",
    path: "/v1/video-jobs/{id}/refresh",
    title: "Refresh a video job from its captured provider",
    category: "Inference",
    scope: "route:video",
    capability: "video",
    feature: "quota_video",
  },
  {
    method: "DELETE",
    path: "/v1/video-jobs/{id}",
    title: "Cancel or delete own video task",
    category: "Inference",
    scope: "route:video",
    capability: "video",
    feature: "quota_video",
  },
  {
    method: "GET",
    path: "/api/v1/admin/quota-accounts",
    title: "List financial accounts",
    category: "Control plane",
  },
  {
    method: "POST",
    path: "/api/v1/admin/quota-accounts",
    title: "Create financial project or organization",
    category: "Control plane",
    feature: "quota_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/quota-accounts/{id}",
    title: "Rename or disable financial account",
    category: "Control plane",
    feature: "quota_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/quota-attributions",
    title: "Read explicit financial key bindings",
    category: "Control plane",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/quota-attributions/{key_id}",
    title: "Bind managed key to user and financial accounts",
    category: "Control plane",
    feature: "quota_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/quota-alerts",
    title: "Read budget threshold alerts",
    category: "Control plane",
  },
  {
    method: "POST",
    path: "/api/v1/admin/quota-alerts/{id}/ack",
    title: "Acknowledge budget alert",
    category: "Control plane",
    feature: "quota_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/quota-finance/report",
    title: "Report imported provider costs and coverage",
    category: "Control plane",
    feature: "quota_finance",
  },
  {
    method: "GET",
    path: "/api/v1/admin/quota-finance/evidence",
    title: "Inspect reservation measurement evidence",
    category: "Control plane",
    feature: "quota_finance",
  },
  {
    method: "POST",
    path: "/api/v1/admin/quota-finance/imports",
    title: "Import normalized billing statement",
    category: "Control plane",
    feature: "quota_finance",
  },
  {
    method: "POST",
    path: "/api/v1/admin/quota-finance/import-native",
    title: "Import native OpenAI, Anthropic or Google cost export",
    category: "Control plane",
    feature: "quota_finance",
  },
  {
    method: "POST",
    path: "/api/v1/admin/quota-finance/reconcile",
    title: "Recover reservation from validated measurement",
    category: "Control plane",
    feature: "quota_finance",
  },
  {
    method: "POST",
    path: "/api/v1/admin/quota-finance/reconcile-charge",
    title: "Attest matched provider charge for USD only",
    category: "Control plane",
    feature: "quota_finance",
  },
  {
    method: "GET",
    path: "/api/v1/admin/quota-finance/retention",
    title: "Preview ledger archival",
    category: "Control plane",
    feature: "quota_finance",
  },
  {
    method: "POST",
    path: "/api/v1/admin/quota-finance/retention",
    title: "Archive known terminal reservations",
    category: "Control plane",
    feature: "quota_finance",
  },
  {
    method: "GET",
    path: "/api/v1/admin/quota-finance/archive",
    title: "Read archived ledger metadata",
    category: "Control plane",
    feature: "quota_finance",
  },
  {
    method: "GET",
    path: "/api/v1/admin/quota-finance/unknown-reservations",
    title: "List held unknown reservations",
    category: "Control plane",
    feature: "quota_finance",
  },
  {
    method: "POST",
    path: "/api/v1/admin/quota-finance/release-unknown",
    title: "Release unknown reservations by hand",
    category: "Control plane",
    feature: "quota_finance",
  },
  {
    method: "GET",
    path: "/api/v1/admin/quota-finance/manual-releases",
    title: "Read the trail of manual releases",
    category: "Control plane",
    feature: "quota_finance",
  },
  {
    method: "GET",
    path: "/api/v1/admin/quota-policies",
    title: "Read budget and TPM policies",
    category: "Control plane",
  },
  {
    method: "GET",
    path: "/api/v1/admin/quota-policies/status",
    query: "status_version=5",
    title: "Read committed quotas and resets",
    category: "Control plane",
  },
  {
    method: "GET",
    path: "/api/v1/admin/quota-policies/ledger",
    title: "Read correlated quota reservations",
    category: "Control plane",
    query: "limit=50&offset=0",
  },
  {
    method: "GET",
    path: "/api/v1/admin/quota-policies/{id}/children",
    title: "Read each child's use of a per-child quota template",
    category: "Control plane",
    feature: "hierarchical_quotas",
    query: "limit=100",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/quota-policies/{id}",
    title: "Save a budget or TPM policy",
    category: "Control plane",
    feature: "quota_management",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/quota-policies/{id}",
    title: "Delete or revert a quota policy",
    category: "Control plane",
    feature: "quota_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/quota-rates",
    title: "Approve exact connection and model rates",
    category: "Control plane",
    feature: "quota_management",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/quota-rates",
    title: "Revert approved quota rates to YAML",
    category: "Control plane",
    feature: "quota_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/quota-settings",
    title: "Set quota limits and overrun alert settings",
    category: "Control plane",
    feature: "quota_management",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/quota-settings",
    title: "Revert quota settings to YAML",
    category: "Control plane",
    feature: "quota_management",
  },
  {
    method: "POST",
    path: "/api/v1/admin/quota-policies/adopt-base",
    title: "Adopt a reviewed quota YAML base",
    category: "Control plane",
    feature: "quota_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/quota-finance/connectors",
    title: "Provider cost connectors and runs",
    category: "Control plane",
    feature: "billing_connectors",
  },
  {
    method: "POST",
    path: "/api/v1/admin/quota-finance/connectors/{id}/sync",
    title: "Synchronize a provider cost report",
    category: "Control plane",
    feature: "billing_connectors",
  },
  {
    method: "GET",
    path: "/api/v1/admin/quota-finance/reconciliation",
    title: "Daily provider versus gateway reconciliation",
    category: "Control plane",
    feature: "billing_connectors",
  },
  {
    method: "GET",
    path: "/api/v1/admin/optimization",
    title: "Optimization effects, baseline comparison and recommendations",
    category: "Control plane",
    feature: "optimization_insights",
  },
  {
    method: "GET",
    path: "/api/v1/admin/optimization/baselines",
    title: "Optimization baselines",
    category: "Control plane",
    feature: "optimization_insights",
  },
  {
    method: "POST",
    path: "/api/v1/admin/optimization/baselines",
    title: "Capture an immutable optimization baseline",
    category: "Control plane",
    feature: "optimization_insights",
  },
  {
    method: "GET",
    path: "/api/v1/admin/external-usage",
    title: "External usage by day, tool and model",
    category: "Control plane",
    feature: "external_usage_connectors",
  },
  {
    method: "GET",
    path: "/api/v1/admin/external-usage/connectors",
    title: "External usage connectors and runs",
    category: "Control plane",
    feature: "external_usage_connectors",
  },
  {
    method: "POST",
    path: "/api/v1/admin/external-usage/connectors/{id}/sync",
    title: "Synchronize an external usage report",
    category: "Control plane",
    feature: "external_usage_connectors",
  },
  {
    method: "GET",
    path: "/api/v1/admin/attribution-groups",
    title: "Read governed attribution rules",
    category: "Control plane",
    feature: "attribution_groups",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/attribution-groups",
    title: "Publish governed attribution rules",
    category: "Control plane",
    feature: "attribution_groups",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/attribution-groups",
    title: "Revert attribution rules to YAML",
    category: "Control plane",
    feature: "attribution_groups",
  },
  {
    method: "GET",
    path: "/api/v1/admin/attribution-groups/versions",
    title: "Attribution rule set history",
    category: "Control plane",
    feature: "attribution_groups",
  },
  {
    method: "GET",
    path: "/api/v1/admin/attribution-groups/report",
    title: "Spend by attribution group with coverage",
    category: "Control plane",
    feature: "attribution_groups",
  },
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
  {
    method: "GET",
    path: "/v1/customer-view",
    title: "Self-service customer view (view token)",
    category: "Control plane",
    feature: "customer_self_service",
  },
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
  {
    method: "GET",
    path: "/api/v1/admin/usage-tags",
    title: "Read permitted usage tag taxonomy",
    category: "Control plane",
    feature: "usage_tags",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/usage-tags",
    title: "Replace permitted usage tag taxonomy",
    category: "Control plane",
    feature: "usage_tag_management",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/usage-tags",
    title: "Revert usage tag taxonomy to YAML",
    category: "Control plane",
    feature: "usage_tag_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/prompts",
    title: "Authorized prompt inventory",
    category: "Control plane",
    feature: "prompt_registry",
  },
  {
    method: "GET",
    path: "/api/v1/admin/prompts/{id}",
    title: "Read private prompt definition",
    category: "Control plane",
    feature: "prompt_registry",
  },
  {
    method: "GET",
    path: "/api/v1/admin/prompts/{id}/versions",
    title: "Prompt revision metadata",
    category: "Control plane",
    feature: "prompt_registry",
  },
  {
    method: "GET",
    path: "/api/v1/admin/prompts/{id}/metrics",
    title:
      "Prompt traffic by revision: requests, latency, tokens, cost, pass rate",
    category: "Control plane",
    feature: "prompt_tracking",
  },
  {
    method: "POST",
    path: "/api/v1/admin/prompts/{id}/versions/{revision}/render",
    title: "Render any readable revision for the Playground's variants",
    category: "Control plane",
    feature: "playground_prompt_variants",
  },
  {
    method: "GET",
    path: "/api/v1/admin/prompts/{id}/requests/{request_id}/variables",
    title: "A request's prompt revision and variables, read back (audited)",
    category: "Control plane",
    feature: "playground_prompt_variants",
  },
  {
    method: "POST",
    path: "/api/v1/admin/prompts/{id}/versions/{revision}/improve",
    title: "Suggest an improvement through the team's chosen alias",
    category: "Control plane",
    feature: "prompt_improve",
  },
  {
    method: "GET",
    path: "/api/v1/admin/prompt-improve",
    title: "Improve alias of each readable team",
    category: "Control plane",
    feature: "prompt_improve",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/prompt-improve/{team}",
    title: "Choose a team's Improve alias",
    category: "Control plane",
    feature: "prompt_improve",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/prompt-improve/{team}",
    title: "Remove a team's Improve alias",
    category: "Control plane",
    feature: "prompt_improve",
  },
  {
    method: "GET",
    path: "/api/v1/admin/prompts/{id}/labels",
    title: "Prompt labels and whether the session may move them",
    category: "Control plane",
    feature: "prompt_labels",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/prompts/{id}/labels/{label}",
    title: "Deploy a revision, or another label's revision, to a label",
    category: "Control plane",
    feature: "prompt_labels",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/prompts/{id}/labels/{label}",
    title: "Remove a prompt label",
    category: "Control plane",
    feature: "prompt_labels",
  },
  {
    method: "GET",
    path: "/api/v1/admin/prompt-tracking",
    title: "Effective prompt tracking settings, headers and events",
    category: "Control plane",
    feature: "prompt_tracking",
  },
  {
    method: "GET",
    path: "/api/v1/admin/prompts/{id}/versions/{revision}",
    title: "Read immutable prompt revision",
    category: "Control plane",
    feature: "prompt_registry",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/prompts/{id}",
    title: "Save an unpublished prompt draft",
    category: "Control plane",
    feature: "prompt_management",
  },
  {
    method: "POST",
    path: "/api/v1/admin/prompts/{id}/publish",
    title: "Explicitly publish a reviewed revision",
    category: "Control plane",
    feature: "prompt_management",
  },
  {
    method: "POST",
    path: "/api/v1/admin/prompts/{id}/render",
    title: "Render published text without provider calls",
    category: "Control plane",
    feature: "prompt_render",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/prompts/{id}",
    title: "Unpublish and revert or retain prompt tombstone",
    category: "Control plane",
    feature: "prompt_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/retention",
    title: "Metadata retention policy and scheduler",
    category: "Control plane",
    feature: "metadata_retention",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/retention",
    title: "Set explicitly confirmed metadata retention",
    category: "Control plane",
    feature: "metadata_retention",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/retention",
    title: "Revert metadata retention policy to YAML",
    category: "Control plane",
    feature: "metadata_retention",
  },
  {
    method: "GET",
    path: "/api/v1/admin/retention/preview",
    title: "Read-only bounded retention preview",
    category: "Control plane",
    feature: "metadata_retention",
  },
  {
    method: "GET",
    path: "/api/v1/admin/audit-retention",
    title: "Contractual audit retention policy and last purge",
    category: "Control plane",
    feature: "audit_retention",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/audit-retention",
    title: "Tighten audit retention (floor/ceiling kept)",
    category: "Control plane",
    feature: "audit_retention",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/audit-retention",
    title: "Revert audit retention to YAML",
    category: "Control plane",
    feature: "audit_retention",
    body: { base_fingerprint: "<from GET>", version: 1 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/audit-retention/preview",
    title: "Read-only bounded audit purge preview",
    category: "Control plane",
    feature: "audit_retention",
  },
  {
    method: "GET",
    path: "/api/v1/admin/audit-chain",
    title: "Audit hash chain head, anchor and last verification",
    category: "Control plane",
    feature: "audit_tamper_evidence",
  },
  {
    method: "POST",
    path: "/api/v1/admin/audit-chain/verify",
    title: "Verify the whole audit hash chain",
    category: "Control plane",
    feature: "audit_tamper_evidence",
  },
  {
    method: "GET",
    path: "/api/v1/admin/legal-holds",
    title: "Legal holds (active first)",
    category: "Control plane",
    feature: "legal_holds",
  },
  {
    method: "POST",
    path: "/api/v1/admin/legal-holds",
    title: "Place a legal hold",
    category: "Control plane",
    feature: "legal_holds",
    body: { reason: "Litigation hold", reference: "CASE-42" },
  },
  {
    method: "POST",
    path: "/api/v1/admin/legal-holds/{id}/release",
    title: "Release a legal hold with a reason",
    category: "Control plane",
    feature: "legal_holds",
    body: { reason: "Case closed" },
  },
  {
    method: "POST",
    path: "/api/v1/admin/end-user-deletions",
    title: "Dry run or erase one end user's stored data in a team",
    category: "Control plane",
    feature: "end_user_deletion",
    body: { team: "support", end_user: "customer-8841", dry_run: true },
  },
  {
    method: "GET",
    path: "/api/v1/admin/end-user-deletions",
    title: "Recent end-user deletion jobs",
    category: "Control plane",
    feature: "end_user_deletion",
  },
  {
    method: "GET",
    path: "/api/v1/admin/end-user-deletions/{id}",
    title: "One end-user deletion job",
    category: "Control plane",
    feature: "end_user_deletion",
  },

  {
    method: "GET",
    path: "/api/v1/admin/entitlements",
    title: "Plan rights and team assignments",
    category: "Control plane",
    feature: "entitlement_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/entitlements/plans",
    title: "Create or update an explicit feature plan",
    category: "Control plane",
    feature: "entitlement_management",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/entitlements/plans",
    title: "Revert a feature plan override",
    category: "Control plane",
    feature: "entitlement_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/entitlements/teams",
    title: "Assign a team feature plan",
    category: "Control plane",
    feature: "entitlement_management",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/entitlements/teams",
    title: "Revert a team plan assignment",
    category: "Control plane",
    feature: "entitlement_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/entitlements/organizations",
    title: "Assign an organization plan ceiling",
    category: "Control plane",
    feature: "organization_plan_entitlements",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/entitlements/organizations",
    title: "Revert an organization plan ceiling",
    category: "Control plane",
    feature: "organization_plan_entitlements",
  },
  {
    method: "GET",
    path: "/api/v1/admin/durable-usage",
    title: "Durable usage receipt states",
    category: "Control plane",
    feature: "durable_usage",
  },

  {
    method: "GET",
    path: "/api/v1/admin/cache",
    title: "Process exact cache status",
    category: "Control plane",
    feature: "exact_cache",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/cache",
    title: "Purge this process exact cache",
    category: "Control plane",
    feature: "exact_cache",
  },
  {
    method: "GET",
    path: "/api/v1/admin/semantic-cache",
    title: "Semantic chat cache status",
    category: "Control plane",
    feature: "semantic_cache",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/semantic-cache",
    title: "Purge the semantic chat cache",
    category: "Control plane",
    feature: "semantic_cache",
  },
  {
    method: "GET",
    path: "/api/v1/admin/resiliency",
    title: "Current resilience policy and effective defaults",
    query: "version=2",
    category: "Control plane",
    feature: "resilience_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/resiliency",
    title: "Update resilience policy",
    category: "Control plane",
    feature: "resilience_management",
    body: {
      version: 0,
      resiliency: {
        circuit_breaker: { failure_threshold: 3, open_duration: "30s" },
      },
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/resiliency",
    title: "Revert resilience policy to YAML",
    category: "Control plane",
    feature: "resilience_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/boot-settings",
    title: "Inspect desired and applied HTTP restart settings",
    category: "Control plane",
    feature: "boot_settings_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/boot-settings",
    title: "Save HTTP settings for the next restart",
    category: "Control plane",
    feature: "boot_settings_management",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/boot-settings",
    title: "Revert HTTP restart settings to YAML",
    category: "Control plane",
    feature: "boot_settings_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/database-settings",
    title: "Inspect database step bounds and pool shares",
    category: "Control plane",
    feature: "boot_settings_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/database-settings",
    title: "Save database step bounds for the next restart",
    category: "Control plane",
    feature: "boot_settings_management",
    body: {
      version: 0,
      database: {
        admission_timeout: "2s",
        admin_timeout: "5s",
        background_timeout: "5s",
      },
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/database-settings",
    title: "Revert database step bounds to YAML",
    category: "Control plane",
    feature: "boot_settings_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/log-destination-policy",
    title: "Current metadata destination policy and operator templates",
    category: "Control plane",
    feature: "log_destination_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/log-destination-policy",
    title: "Replace metadata delivery policy from operator templates",
    category: "Control plane",
    feature: "log_destination_management",
    body: { version: 0, destinations: [] },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/log-destination-policy",
    title: "Revert metadata destination policy to YAML",
    category: "Control plane",
    feature: "log_destination_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/realtime-policy",
    title: "Current Realtime policy for new sessions",
    category: "Control plane",
    feature: "realtime_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/realtime-policy",
    title: "Replace Realtime policy for new sessions",
    category: "Control plane",
    feature: "realtime_management",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/realtime-policy",
    title: "Revert Realtime policy to YAML",
    category: "Control plane",
    feature: "realtime_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/logging",
    title: "Current runtime logging minimum and applied source",
    category: "Control plane",
    feature: "logging_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/logging",
    title: "Change the logging minimum without restart",
    category: "Control plane",
    feature: "logging_management",
    body: { version: 0, level: "warn" },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/logging",
    title: "Revert the runtime logging minimum to YAML",
    category: "Control plane",
    feature: "logging_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/stream-timeouts",
    title: "Current stream timeouts and their source",
    category: "Control plane",
    feature: "stream_timeout_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/stream-timeouts",
    title: "Override stream timeouts for new streams",
    category: "Control plane",
    feature: "stream_timeout_management",
    body: { version: 0, stream_timeouts: { idle: "180s" } },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/stream-timeouts",
    title: "Revert stream timeouts to YAML",
    category: "Control plane",
    feature: "stream_timeout_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/license",
    title: "Read safe enterprise license status",
    category: "Control plane",
    feature: "license_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/license",
    title: "Activate a vendor-signed enterprise license",
    category: "Control plane",
    feature: "license_management",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/license",
    title: "Restore the YAML enterprise license",
    category: "Control plane",
    feature: "license_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/cost-adjustments",
    title: "Provider discounts and margins",
    category: "Control plane",
    feature: "cost_adjustments",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/cost-adjustments",
    title: "Replace provider discounts and margins",
    category: "Control plane",
    feature: "cost_adjustments",
    body: {
      version: 0,
      cost_adjustments: {
        discounts: { global: 0.05 },
        margins: { global: { percent: 0.1 } },
      },
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/cost-adjustments",
    title: "Revert discounts and margins to YAML",
    category: "Control plane",
    feature: "cost_adjustments",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/jwt-bindings",
    title: "Inference JWT subject bindings",
    category: "Control plane",
    feature: "jwt_inference",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/jwt-bindings",
    title: "Bind JWT subject to managed identity",
    category: "Control plane",
    feature: "jwt_inference",
    body: {
      subject: "$JWT_SUBJECT",
      key_id: "$KEY_ID",
      disabled: false,
      version: 0,
      trust_fingerprint: "$JWT_TRUST_FINGERPRINT",
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/jwt-bindings",
    title: "Revert JWT subject binding to YAML",
    category: "Control plane",
    feature: "jwt_inference",
    body: {
      subject: "$JWT_SUBJECT",
      version: 0,
      trust_fingerprint: "$JWT_TRUST_FINGERPRINT",
    },
  },
  {
    method: "GET",
    path: "/scim/v2/ServiceProviderConfig",
    title: "SCIM service provider configuration",
    category: "Control plane",
    feature: "scim",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/scim/v2/Users",
    title: "SCIM list provisioned users",
    category: "Control plane",
    feature: "scim",
    publicAuth: true,
    query: "filter=userName%20eq%20%22ana%40example.com%22",
  },
  {
    method: "POST",
    path: "/scim/v2/Users",
    title: "SCIM provision console user (role user, no teams)",
    category: "Control plane",
    feature: "scim",
    publicAuth: true,
    body: {
      schemas: ["urn:ietf:params:scim:schemas:core:2.0:User"],
      userName: "ana@example.com",
      externalId: "$OIDC_SUBJECT",
    },
  },
  {
    method: "GET",
    path: "/scim/v2/Users/{id}",
    title: "SCIM read provisioned user",
    category: "Control plane",
    feature: "scim",
    publicAuth: true,
  },
  {
    method: "PATCH",
    path: "/scim/v2/Users/{id}",
    title: "SCIM disable user (active=false)",
    category: "Control plane",
    feature: "scim",
    publicAuth: true,
    body: {
      schemas: ["urn:ietf:params:scim:api:messages:2.0:PatchOp"],
      Operations: [{ op: "replace", path: "active", value: false }],
    },
  },
  {
    method: "PUT",
    path: "/scim/v2/Users/{id}",
    title: "SCIM replace user (only active applies)",
    category: "Control plane",
    feature: "scim",
    publicAuth: true,
    body: { userName: "ana@example.com", active: false },
  },
  {
    method: "DELETE",
    path: "/scim/v2/Users/{id}",
    title: "SCIM delete (disables) user",
    category: "Control plane",
    feature: "scim",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/scim/v2/Groups",
    title: "SCIM list groups",
    category: "Control plane",
    feature: "scim_groups",
    publicAuth: true,
  },
  {
    method: "POST",
    path: "/scim/v2/Groups",
    title: "SCIM create group",
    category: "Control plane",
    feature: "scim_groups",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/scim/v2/Groups/{id}",
    title: "SCIM read group",
    category: "Control plane",
    feature: "scim_groups",
    publicAuth: true,
  },
  {
    method: "PUT",
    path: "/scim/v2/Groups/{id}",
    title: "SCIM replace group",
    category: "Control plane",
    feature: "scim_groups",
    publicAuth: true,
  },
  {
    method: "PATCH",
    path: "/scim/v2/Groups/{id}",
    title: "SCIM change group members",
    category: "Control plane",
    feature: "scim_groups",
    publicAuth: true,
  },
  {
    method: "DELETE",
    path: "/scim/v2/Groups/{id}",
    title: "SCIM delete group",
    category: "Control plane",
    feature: "scim_groups",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/scim/v2/ResourceTypes",
    title: "SCIM resource types",
    category: "Control plane",
    feature: "scim",
    publicAuth: true,
  },
  {
    method: "POST",
    path: "/api/v1/admin/auth/oidc/backchannel-logout",
    title: "OIDC signed backchannel logout",
    category: "Control plane",
    feature: "oidc_backchannel_logout",
    publicAuth: true,
    urlEncoded: true,
    body: { logout_token: "$OIDC_LOGOUT_TOKEN" },
  },
  {
    method: "GET",
    path: "/api/v1/admin/analytics/export",
    title: "Export analytics summary CSV",
    category: "Control plane",
    feature: "analytics_export",
    query: "from=2026-10-01T00:00:00Z&to=2026-10-02T00:00:00Z",
    output: "analytics-summary.csv",
  },
  {
    method: "GET",
    path: "/api/v1/admin/analytics/query",
    title: "Structured usage query (group by, bucket, metrics)",
    category: "Control plane",
    feature: "usage_analytics",
    query:
      "group_by=team,model&bucket=hour&timezone=America/Sao_Paulo&metrics=requests,errors&order_by=requests&limit=10",
  },
  {
    method: "GET",
    path: "/api/v1/admin/analytics/views",
    title: "List your saved analytics views and team shares",
    category: "Control plane",
    feature: "analytics_saved_views",
  },
  {
    method: "POST",
    path: "/api/v1/admin/analytics/views",
    title: "Save an analytics view (private or shared with one team)",
    category: "Control plane",
    feature: "analytics_saved_views",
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
  {
    method: "GET",
    path: "/api/v1/admin/analytics/views/{id}",
    title: "Read a saved analytics view",
    category: "Control plane",
    feature: "analytics_saved_views",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/analytics/views/{id}",
    title: "Replace your saved analytics view (compare-and-set)",
    category: "Control plane",
    feature: "analytics_saved_views",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/analytics/views/{id}",
    query: "version=1",
    title: "Delete a saved analytics view at its version",
    category: "Control plane",
    feature: "analytics_saved_views",
  },
  {
    method: "GET",
    path: "/api/v1/admin/valuation",
    title: "Estimated usage valuation and coverage",
    category: "Control plane",
    feature: "usage_valuation",
    query: "offset=0",
  },
  {
    method: "GET",
    path: "/api/v1/admin/valuation/consistency",
    title: "Budget charge beside the estimate, per window",
    category: "Control plane",
    feature: "budget_charge_reports",
  },
  {
    method: "GET",
    path: "/v1/mcp/servers/{id}/tools",
    title: "Discover authorized MCP tools",
    category: "Inference",
    scope: "mcp:read + mcp:execute",
    feature: "mcp_execution",
  },
  {
    method: "POST",
    path: "/v1/mcp/servers/{id}/tools/call",
    title: "Call an authorized MCP tool",
    category: "Inference",
    scope: "mcp:read + mcp:execute",
    feature: "mcp_execution",
    body: { name: "example_tool", arguments: {} },
  },
  {
    method: "POST",
    path: "/v1/mcp/servers/{id}/mcp",
    title:
      "MCP protocol endpoint for one server (initialize, tools/list, tools/call)",
    category: "Inference",
    scope: "mcp:read + mcp:execute",
    feature: "mcp_ingress",
    body: { jsonrpc: "2.0", id: 1, method: "tools/list", params: {} },
  },
  {
    method: "GET",
    path: "/v1/mcp/servers/{id}/mcp",
    title:
      "MCP server stream for one server (answers 405: no server-initiated stream)",
    category: "Inference",
    scope: "mcp:read + mcp:execute",
    feature: "mcp_ingress",
  },
  {
    method: "DELETE",
    path: "/v1/mcp/servers/{id}/mcp",
    title: "End an MCP protocol session for one server",
    category: "Inference",
    scope: "mcp:read + mcp:execute",
    feature: "mcp_ingress",
  },
  {
    method: "POST",
    path: "/v1/mcp",
    title: "Composed MCP endpoint over the approved servers",
    category: "Inference",
    scope: "mcp:read + mcp:execute",
    feature: "mcp_composition",
    body: { jsonrpc: "2.0", id: 1, method: "tools/list", params: {} },
  },
  {
    method: "GET",
    path: "/v1/mcp",
    title:
      "Composed MCP server stream (answers 405: no server-initiated stream)",
    category: "Inference",
    scope: "mcp:read + mcp:execute",
    feature: "mcp_composition",
  },
  {
    method: "DELETE",
    path: "/v1/mcp",
    title: "End a composed MCP protocol session",
    category: "Inference",
    scope: "mcp:read + mcp:execute",
    feature: "mcp_composition",
  },
  {
    method: "GET",
    path: "/.well-known/oauth-protected-resource/v1/mcp/servers/{id}/mcp",
    title:
      "Protected resource metadata for one server's MCP endpoint (RFC 9728)",
    category: "System",
    feature: "mcp_ingress",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/.well-known/oauth-protected-resource/v1/mcp",
    title:
      "Protected resource metadata for the composed MCP endpoint (RFC 9728)",
    category: "System",
    feature: "mcp_composition",
    publicAuth: true,
  },
  {
    method: "POST",
    path: "/v1/mcp/code/search",
    title: "Code mode: search authorized tools (no schemas)",
    category: "Inference",
    scope: "mcp:read + mcp:execute",
    feature: "mcp_code_mode",
    body: { query: "open issues", limit: 5 },
  },
  {
    method: "POST",
    path: "/v1/mcp/code/schema",
    title: "Code mode: one tool's live input schema",
    category: "Inference",
    scope: "mcp:read + mcp:execute",
    feature: "mcp_code_mode",
    body: { server_id: "tracker", tool: "count_issues" },
  },
  {
    method: "POST",
    path: "/v1/mcp/code/execute",
    title:
      "Code mode: run a sandboxed JavaScript program over authorized tools",
    category: "Inference",
    scope: "mcp:read + mcp:execute",
    feature: "mcp_code_mode",
    body: {
      program:
        'let n = 0; for (const label of ["bug", "docs"]) { n += JSON.parse(tools.call("tracker", "count_issues", { label }).content[0].text).count; } return { n };',
    },
  },
  {
    method: "POST",
    path: "/v1/mcp/tools/search",
    title: "Search authorized MCP tools",
    category: "Inference",
    scope: "mcp:read + mcp:execute",
    feature: "mcp_tool_search",
    body: { query: "weather forecast", limit: 5 },
  },
  {
    method: "GET",
    path: "/v1/assets",
    title: "Discover the private assets a key may use",
    category: "Inference",
    feature: "asset_discovery",
    query: "q=forecast&limit=20",
  },
  {
    method: "GET",
    path: "/api/v1/admin/price-book",
    title: "Current manual price book",
    category: "Control plane",
    feature: "price_book_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/price-book",
    title: "Replace manual price book",
    category: "Control plane",
    feature: "price_book_management",
    body: { version: 0, prices: [] },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/price-book",
    title: "Revert manual price book to YAML",
    category: "Control plane",
    feature: "price_book_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/price-book/history",
    query: "limit=20",
    title: "Manual price book revision history",
    category: "Control plane",
    feature: "price_book_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/price-book/history/{version}",
    title: "Preserved manual price book revision",
    category: "Control plane",
    feature: "price_book_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/catalog/drafts",
    query: "limit=20",
    title: "Imported catalog drafts",
    category: "Control plane",
    feature: "catalog_review",
  },
  {
    method: "POST",
    path: "/api/v1/admin/catalog/drafts",
    title: "Import a catalog as a reviewed draft",
    category: "Control plane",
    feature: "catalog_review",
    body: { source: "modelsdev" },
  },
  {
    method: "GET",
    path: "/api/v1/admin/catalog/drafts/{id}",
    title: "Catalog draft with its diff",
    category: "Control plane",
    feature: "catalog_review",
  },
  {
    method: "POST",
    path: "/api/v1/admin/catalog/drafts/{id}/decisions",
    title: "Approve or reject catalog draft entries",
    category: "Control plane",
    feature: "catalog_review",
    body: { approve: [1], reject: [], effective_from: null },
  },
  {
    method: "GET",
    path: "/api/v1/admin/catalog/archive",
    query: "limit=50",
    title: "Approved catalog archive with effective windows",
    category: "Control plane",
    feature: "catalog_review",
  },
  {
    method: "GET",
    path: "/api/v1/admin/source-of-truth",
    title:
      "GitOps dry run: what the file shadows and what exists only in the database",
    category: "Control plane",
    feature: "gitops_source_of_truth",
  },
  {
    method: "POST",
    path: "/api/v1/admin/source-of-truth/apply",
    title: "Apply a reviewed GitOps dry run",
    category: "Control plane",
    feature: "gitops_source_of_truth",
    body: { digest: "" },
  },
  {
    method: "GET",
    path: "/api/v1/admin/fx",
    title: "Display currency and the latest reference rates",
    category: "Control plane",
    feature: "fx_display",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/fx/preference",
    title: "Set a user or organization display currency",
    category: "Control plane",
    feature: "fx_display",
    body: { scope: "user", currency: "EUR" },
  },
  {
    method: "GET",
    path: "/api/v1/admin/fx/budget-conversions",
    query: "policy_id=team_budget",
    title: "Budgets entered in another currency and the rate used",
    category: "Control plane",
    feature: "fx_display",
  },
  {
    method: "POST",
    path: "/api/v1/admin/keys/{id}/disable",
    title: "Disable a managed key (reversible)",
    category: "Control plane",
    feature: "reversible_disable",
  },
  {
    method: "POST",
    path: "/api/v1/admin/keys/{id}/enable",
    title: "Enable a disabled managed key",
    category: "Control plane",
    feature: "reversible_disable",
  },
  {
    method: "POST",
    path: "/api/v1/admin/teams/{id}/disable",
    title: "Disable a team (reversible)",
    category: "Control plane",
    feature: "reversible_disable",
  },
  {
    method: "POST",
    path: "/api/v1/admin/teams/{id}/enable",
    title: "Enable a disabled team",
    category: "Control plane",
    feature: "reversible_disable",
  },
  {
    method: "POST",
    path: "/api/v1/admin/users/{id}/enable",
    title: "Enable a disabled console user",
    category: "Control plane",
    feature: "reversible_disable",
  },
  {
    method: "POST",
    path: "/api/v1/admin/recycle-bin/{kind}/{id}/restore",
    title: "Restore from the recycle bin",
    category: "Control plane",
    feature: "trash_restore",
  },
  {
    method: "POST",
    path: "/api/v1/admin/keys/{id}/rotate",
    title: "Rotate key credential with overlap",
    category: "Control plane",
    feature: "key_rotation",
    body: { version: 0, overlap_seconds: 300, expires_at: null },
  },
  {
    method: "GET",
    path: "/api/v1/admin/keys/{id}/credentials",
    query: "limit=50",
    title: "Key credential history",
    category: "Control plane",
    feature: "key_rotation",
  },
  {
    method: "POST",
    path: "/api/v1/admin/keys/{id}/credentials/{credential_id}/retire",
    title: "Retire an old key credential",
    category: "Control plane",
    feature: "key_rotation",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/routing-status",
    title: "Process routing and destination admission",
    category: "Control plane",
  },
  {
    method: "GET",
    path: "/api/v1/admin/image-inputs",
    title: "Image input translation and download bounds",
    category: "Control plane",
    feature: "image_input_translation",
  },
  {
    method: "GET",
    path: "/api/v1/admin/file-inputs",
    title: "File inputs on Gemini targets and file defaults per alias",
    category: "Control plane",
  },

  {
    method: "GET",
    path: "/v1/models",
    title: "List accessible models",
    category: "Inference",
    scope: "route:models",
  },
  {
    method: "GET",
    path: "/v1/models/{id}",
    title: "Retrieve a model",
    category: "Inference",
    scope: "route:models",
  },
  {
    method: "POST",
    path: "/v1/chat/completions",
    title: "Chat completions",
    category: "Inference",
    scope: "route:chat",
    capability: "chat",
    body: {
      model: "$MODEL",
      messages: [{ role: "user", content: "Hello from the gateway" }],
      stream: false,
    },
  },
  {
    method: "POST",
    path: "/v1/responses",
    title: "OpenAI Responses (native)",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "openai_responses",
    body: {
      model: "$MODEL",
      input: "Hello from the gateway",
      store: false,
      stream: false,
    },
  },
  {
    method: "GET",
    path: "/v1/responses/{id}",
    title: "Retrieve a stored response",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "responses_lifecycle",
  },
  {
    method: "DELETE",
    path: "/v1/responses/{id}",
    title: "Delete a stored response",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "responses_lifecycle",
  },
  {
    method: "POST",
    path: "/v1/responses/{id}/cancel",
    title: "Cancel a background response",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "responses_lifecycle",
  },
  {
    method: "GET",
    path: "/v1/responses/{id}/input_items",
    title: "List response input items",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "responses_lifecycle",
  },
  {
    method: "POST",
    path: "/v1/conversations",
    title: "Create a conversation",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "conversations",
    body: {
      model: "$MODEL",
      items: [
        { type: "message", role: "user", content: "Hello from the gateway" },
      ],
      metadata: { topic: "demo" },
    },
  },
  {
    method: "GET",
    path: "/v1/conversations/{id}",
    title: "Retrieve a conversation",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "conversations",
  },
  {
    method: "POST",
    path: "/v1/conversations/{id}",
    title: "Update conversation metadata",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "conversations",
    body: { metadata: { topic: "support" } },
  },
  {
    method: "DELETE",
    path: "/v1/conversations/{id}",
    title: "Delete a conversation",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "conversations",
  },
  {
    method: "GET",
    path: "/v1/conversations/{id}/items",
    query: "limit=20&order=asc",
    title: "List conversation items",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "conversations",
  },
  {
    method: "POST",
    path: "/v1/conversations/{id}/items",
    title: "Add conversation items",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "conversations",
    body: {
      items: [{ type: "message", role: "user", content: "One more turn" }],
    },
  },
  {
    method: "GET",
    path: "/v1/conversations/{id}/items/{item_id}",
    title: "Retrieve a conversation item",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "conversations",
  },
  {
    method: "DELETE",
    path: "/v1/conversations/{id}/items/{item_id}",
    title: "Delete a conversation item",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "conversations",
  },
  {
    method: "POST",
    path: "/v1/containers",
    title: "Create a code interpreter container",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "containers",
    body: {
      name: "analysis",
      model: "$MODEL",
      file_ids: ["$FILE_ID"],
      expires_after: { anchor: "last_active_at", minutes: 5 },
    },
  },
  {
    method: "GET",
    path: "/v1/containers",
    query: "limit=20&order=desc",
    title: "List the team's containers",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "containers",
  },
  {
    method: "GET",
    path: "/v1/containers/{id}",
    title: "Retrieve a container",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "containers",
  },
  {
    method: "DELETE",
    path: "/v1/containers/{id}",
    title: "Delete a container",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "containers",
  },
  {
    method: "POST",
    path: "/v1/containers/{id}/files",
    title: "Add a team file to a container",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "containers",
    body: { file_id: "$FILE_ID" },
  },
  {
    method: "GET",
    path: "/v1/containers/{id}/files",
    query: "limit=20",
    title: "List the files of a container",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "containers",
  },
  {
    method: "GET",
    path: "/v1/containers/{id}/files/{file_id}",
    title: "Retrieve a container file",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "containers",
  },
  {
    method: "DELETE",
    path: "/v1/containers/{id}/files/{file_id}",
    title: "Delete a container file",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "containers",
  },
  {
    method: "GET",
    path: "/v1/containers/{id}/files/{file_id}/content",
    title: "Download a container file",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "containers",
  },
  {
    method: "POST",
    path: "/v1/messages",
    title: "Anthropic Messages (native)",
    category: "Inference",
    scope: "route:messages",
    capability: "messages",
    feature: "anthropic_messages",
    body: {
      model: "$MODEL",
      max_tokens: 256,
      messages: [{ role: "user", content: "Hello from the gateway" }],
      stream: false,
    },
  },
  {
    method: "POST",
    path: "/v1/messages/count_tokens",
    title: "Count Anthropic message tokens",
    category: "Inference",
    scope: "route:messages",
    capability: "messages",
    feature: "anthropic_messages",
  },
  {
    method: "POST",
    path: "/v1/responses/input_tokens",
    title: "Count Responses input tokens",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "openai_responses",
  },
  {
    method: "POST",
    path: "/v1/responses/compact",
    title: "Compact a Responses context window",
    category: "Inference",
    scope: "route:responses",
    capability: "responses",
    feature: "openai_responses",
    body: {
      model: "$MODEL",
      input: [
        { role: "user", content: "Plan a three-day trip to Lisbon." },
        { role: "assistant", content: "Day 1: Alfama. Day 2: Belém." },
      ],
    },
  },
  {
    method: "POST",
    path: "/v1beta/models/{model}:generateContent",
    title: "Gemini GenerateContent (native)",
    category: "Inference",
    scope: "route:generate_content",
    capability: "generate_content",
    feature: "gemini_generate_content",
    body: {
      contents: [{ parts: [{ text: "Hello from the gateway" }] }],
    },
  },
  {
    method: "POST",
    path: "/v1beta/models/{model}:streamGenerateContent",
    query: "alt=sse",
    title: "Gemini GenerateContent stream (native)",
    category: "Inference",
    scope: "route:generate_content",
    capability: "generate_content",
    feature: "gemini_generate_content",
    body: {
      contents: [{ parts: [{ text: "Hello from the gateway" }] }],
    },
  },
  {
    method: "POST",
    path: "/code-assist/{call}",
    title:
      "Google Code Assist call (Antigravity plan, through the local forwarder)",
    category: "Inference",
    scope: "route:code_assist",
    capability: "code_assist",
    feature: "google_code_assist",
  },
  {
    method: "GET",
    path: "/code-assist/v1internal/operations/{operation}",
    title: "Google Code Assist operation poll (Antigravity plan)",
    category: "Inference",
    scope: "route:code_assist",
    capability: "code_assist",
    feature: "google_code_assist",
  },
  {
    method: "POST",
    path: "/v1/embeddings",
    title: "Embeddings",
    category: "Inference",
    scope: "route:embeddings",
    capability: "embeddings",
    body: { model: "$MODEL", input: "Search this sentence" },
  },
  {
    method: "POST",
    path: "/v1/images/generations",
    title: "Image generation",
    category: "Inference",
    scope: "route:images",
    capability: "images",
    body: {
      model: "$MODEL",
      prompt: "A landscape at sunrise",
      size: "1024x1024",
    },
  },
  {
    method: "POST",
    path: "/v1beta/decisions",
    title: "Gemini decisions (noul, choice and score questions)",
    category: "Inference",
    scope: "route:gemini_decisions",
    capability: "gemini_decisions",
    body: {
      model: "$MODEL",
      input: "The blue mug I ordered on Monday arrived cracked on Wednesday.",
      questions: {
        is_damaged: {
          type: "noul",
          instructions: "Did the item arrive damaged?",
        },
        tone: {
          type: "choice",
          instructions: "What is the customer's tone?",
          criteria: { calm: "neutral or polite", angry: "upset or hostile" },
        },
      },
    },
  },
  {
    method: "POST",
    path: "/v1beta/interactions",
    title: "Gemini Interactions (native)",
    category: "Inference",
    scope: "route:interactions",
    capability: "interactions",
    feature: "gemini_interactions",
    body: { model: "$MODEL", input: "Hello from the gateway", store: false },
  },
  {
    method: "POST",
    path: "/v1/interactions",
    title: "Gemini Interactions (native, stable path)",
    category: "Inference",
    scope: "route:interactions",
    capability: "interactions",
    feature: "gemini_interactions",
    body: { model: "$MODEL", input: "Hello from the gateway", store: false },
  },
  {
    method: "GET",
    path: "/v1beta/interactions/{id}",
    title: "Retrieve a stored interaction",
    category: "Inference",
    scope: "route:interactions",
    capability: "interactions",
    feature: "gemini_interactions",
  },
  {
    method: "DELETE",
    path: "/v1beta/interactions/{id}",
    title: "Delete a stored interaction",
    category: "Inference",
    scope: "route:interactions",
    capability: "interactions",
    feature: "gemini_interactions",
  },
  {
    method: "POST",
    path: "/v1beta/interactions/{id}/cancel",
    title: "Cancel a running interaction",
    category: "Inference",
    scope: "route:interactions",
    capability: "interactions",
    feature: "gemini_interactions",
  },
  {
    method: "GET",
    path: "/v1/interactions/{id}",
    title: "Retrieve a stored interaction (stable path)",
    category: "Inference",
    scope: "route:interactions",
    capability: "interactions",
    feature: "gemini_interactions",
  },
  {
    method: "DELETE",
    path: "/v1/interactions/{id}",
    title: "Delete a stored interaction (stable path)",
    category: "Inference",
    scope: "route:interactions",
    capability: "interactions",
    feature: "gemini_interactions",
  },
  {
    method: "POST",
    path: "/v1/interactions/{id}/cancel",
    title: "Cancel a running interaction (stable path)",
    category: "Inference",
    scope: "route:interactions",
    capability: "interactions",
    feature: "gemini_interactions",
  },
  {
    method: "POST",
    path: "/v1/images/edits",
    title: "Image edit (JSON or multipart image files)",
    category: "Inference",
    scope: "route:image_edits",
    capability: "image_edits",
    body: {
      model: "$MODEL",
      prompt: "Add a red kite to the sky",
      images: [{ image_url: "data:image/png;base64,$IMAGE_BASE64" }],
      size: "1024x1024",
    },
  },
  {
    method: "POST",
    path: "/v1/audio/speech",
    title: "Speech synthesis",
    category: "Inference",
    scope: "route:audio_speech",
    capability: "audio_speech",
    body: { model: "$MODEL", input: "Hello world", voice: "alloy" },
    output: "speech.mp3",
  },
  {
    method: "GET",
    path: "/v1/audio/voices",
    title: "List speech voices",
    category: "Inference",
    scope: "route:audio_speech",
    capability: "audio_speech",
    feature: "speech_voices",
  },
  {
    method: "POST",
    path: "/v1/audio/transcriptions",
    title: "Audio transcription",
    category: "Inference",
    scope: "route:audio_transcriptions",
    capability: "audio_transcriptions",
    multipart: true,
  },
  {
    method: "POST",
    path: "/v1/videos/generations",
    title: "Video generation",
    category: "Inference",
    scope: "route:video",
    capability: "video",
    body: { model: "$MODEL", prompt: "A city at dusk" },
  },
  {
    method: "POST",
    path: "/v1/rerank",
    title: "Rerank",
    category: "Inference",
    scope: "route:rerank",
    capability: "rerank",
    body: {
      model: "$MODEL",
      query: "What is a gateway?",
      documents: ["An API gateway routes requests.", "The sky is blue."],
    },
  },
  {
    method: "POST",
    path: "/v1/decisions",
    title: "Decision",
    category: "Inference",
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
  {
    method: "POST",
    path: "/v1/systemone",
    title: "System One decisions (Jev / Clef)",
    category: "Inference",
    scope: "route:systemone",
    capability: "systemone",
    feature: "systemone_decisions",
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
  {
    method: "POST",
    path: "/v1/moderations",
    title: "Moderation",
    category: "Inference",
    scope: "route:moderations",
    capability: "moderations",
    body: { model: "$MODEL", input: "A sample message" },
  },
  {
    method: "POST",
    path: "/v1/vector_stores/{id}/search",
    title: "Vector stores: list and search (owned or shared)",
    category: "Inference",
    scope: "vector_store:read",
    feature: "vector_stores",
    body: { query: "How are pods scheduled?", max_num_results: 5 },
  },
  {
    method: "GET",
    path: "/v1/vector_stores",
    title: "List vector stores of my team",
    category: "Inference",
    scope: "vector_store:read",
    feature: "vector_stores",
  },
  {
    method: "GET",
    path: "/v1/vector_stores/{id}",
    title: "Get vector store",
    category: "Inference",
    scope: "vector_store:read",
    feature: "vector_stores",
  },
  {
    method: "POST",
    path: "/v1/vector_stores/{id}/files",
    title: "Attach an uploaded file to a vector store",
    category: "Inference",
    scope: "vector_store:write",
    feature: "vector_stores",
    body: {
      file_id: "file-...",
      chunking_strategy: {
        type: "static",
        static: { max_chunk_size_tokens: 400, chunk_overlap_tokens: 100 },
      },
    },
  },
  {
    method: "POST",
    path: "/v1/vector_stores/{id}/file_batches",
    title: "Index up to 20 files at once",
    category: "Inference",
    scope: "vector_store:write",
    feature: "vector_stores",
    body: { file_ids: ["file-...", "file-..."] },
  },
  {
    method: "GET",
    path: "/v1/vector_stores/{id}/file_batches/{batch_id}",
    title: "Get a file batch",
    category: "Inference",
    scope: "vector_store:read",
    feature: "vector_stores",
  },
  {
    method: "POST",
    path: "/v1/vector_stores/{id}/file_batches/{batch_id}/cancel",
    title: "Cancel a file batch (returns the finished batch)",
    category: "Inference",
    scope: "vector_store:write",
    feature: "vector_stores",
  },
  {
    method: "GET",
    path: "/v1/vector_stores/{id}/file_batches/{batch_id}/files",
    title: "List the files of a batch",
    category: "Inference",
    scope: "vector_store:read",
    feature: "vector_stores",
  },
  {
    method: "GET",
    path: "/v1/vector_stores/{id}/files",
    title: "List vector store files",
    category: "Inference",
    scope: "vector_store:read",
    feature: "vector_stores",
  },
  {
    method: "GET",
    path: "/v1/vector_stores/{id}/files/{file_id}",
    title: "Get a vector store file",
    category: "Inference",
    scope: "vector_store:read",
    feature: "vector_stores",
  },
  {
    method: "DELETE",
    path: "/v1/vector_stores/{id}/files/{file_id}",
    title: "Remove a file from a vector store",
    category: "Inference",
    scope: "vector_store:write",
    feature: "vector_stores",
  },
  {
    method: "GET",
    path: "/v1/vector_stores/{id}/documents",
    title: "List documents",
    category: "Inference",
    scope: "vector_store:read",
    feature: "vector_stores",
  },
  {
    method: "POST",
    path: "/v1/vector_stores/{id}/documents",
    title: "Vector stores: create, ingest and delete (owner team)",
    category: "Inference",
    scope: "vector_store:write",
    feature: "vector_stores",
    body: {
      title: "Scheduling runbook",
      text: "Kubernetes schedules pods on nodes with free resources.",
      attributes: { kind: "runbook" },
    },
  },
  {
    method: "POST",
    path: "/v1/vector_stores",
    title: "Create vector store",
    category: "Inference",
    scope: "vector_store:write",
    feature: "vector_stores",
    body: { name: "Runbooks", embedding_model: "$MODEL" },
  },
  {
    method: "DELETE",
    path: "/v1/vector_stores/{id}/documents/{doc_id}",
    title: "Delete document",
    category: "Inference",
    scope: "vector_store:write",
    feature: "vector_stores",
  },
  {
    method: "DELETE",
    path: "/v1/vector_stores/{id}",
    title: "Delete vector store",
    category: "Inference",
    scope: "vector_store:write",
    feature: "vector_stores",
  },
  {
    method: "POST",
    path: "/v1/batches",
    title: "Batches: upload JSONL files and run batches",
    category: "Inference",
    scope: "batches:write",
    feature: "batches",
    body: {
      input_file_id: "$FILE_ID",
      endpoint: "/v1/chat/completions",
      completion_window: "24h",
    },
  },
  {
    method: "POST",
    path: "/v1/files",
    title: "Upload a file (multipart: file, purpose=batch)",
    category: "Inference",
    scope: "batches:write",
    feature: "batches",
  },
  {
    method: "GET",
    path: "/v1/files",
    title: "List files",
    category: "Inference",
    scope: "batches:write",
    feature: "batches",
  },
  {
    method: "GET",
    path: "/v1/files/{id}",
    title: "Get a file",
    category: "Inference",
    scope: "batches:write",
    feature: "batches",
  },
  {
    method: "DELETE",
    path: "/v1/files/{id}",
    title: "Delete a file",
    category: "Inference",
    scope: "batches:write",
    feature: "batches",
  },
  {
    method: "GET",
    path: "/v1/files/{id}/content",
    title: "Download file content",
    category: "Inference",
    scope: "batches:write",
    feature: "batches",
  },
  {
    method: "GET",
    path: "/v1/batches",
    title: "List batches",
    category: "Inference",
    scope: "batches:write",
    feature: "batches",
  },
  {
    method: "GET",
    path: "/v1/batches/{id}",
    title: "Get a batch",
    category: "Inference",
    scope: "batches:write",
    feature: "batches",
  },
  {
    method: "POST",
    path: "/v1/batches/{id}/cancel",
    title: "Cancel a batch",
    category: "Inference",
    scope: "batches:write",
    feature: "batches",
  },
  {
    method: "POST",
    path: "/v1/messages/batches",
    title: "Message batches: create (Anthropic shape)",
    category: "Inference",
    scope: "batches:write",
    feature: "message_batches",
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
  {
    method: "GET",
    path: "/v1/messages/batches",
    title: "List message batches",
    category: "Inference",
    scope: "batches:write",
    feature: "message_batches",
  },
  {
    method: "GET",
    path: "/v1/messages/batches/{id}",
    title: "Get a message batch",
    category: "Inference",
    scope: "batches:write",
    feature: "message_batches",
  },
  {
    method: "POST",
    path: "/v1/messages/batches/{id}/cancel",
    title: "Cancel a message batch",
    category: "Inference",
    scope: "batches:write",
    feature: "message_batches",
  },
  {
    method: "GET",
    path: "/v1/messages/batches/{id}/results",
    title: "Message batch results (JSONL)",
    category: "Inference",
    scope: "batches:write",
    feature: "message_batches",
  },
  {
    method: "DELETE",
    path: "/v1/messages/batches/{id}",
    title: "Delete an ended message batch",
    category: "Inference",
    scope: "batches:write",
    feature: "message_batches",
  },
  {
    method: "POST",
    path: "/v1/fine_tuning/jobs",
    title: "Fine-tuning: create a job from a team training file",
    category: "Inference",
    scope: "route:fine_tuning",
    capability: "fine_tuning",
    body: {
      model: "$MODEL",
      training_file: "$FILE_ID",
    },
  },
  {
    method: "GET",
    path: "/v1/fine_tuning/jobs",
    title: "List the team's fine-tuning jobs",
    category: "Inference",
    scope: "route:fine_tuning",
    capability: "fine_tuning",
  },
  {
    method: "GET",
    path: "/v1/fine_tuning/jobs/{id}",
    title: "Get a fine-tuning job",
    category: "Inference",
    scope: "route:fine_tuning",
    capability: "fine_tuning",
  },
  {
    method: "POST",
    path: "/v1/fine_tuning/jobs/{id}/cancel",
    title: "Cancel a fine-tuning job",
    category: "Inference",
    scope: "route:fine_tuning",
    capability: "fine_tuning",
  },
  {
    method: "POST",
    path: "/v1/fine_tuning/jobs/{id}/pause",
    title: "Pause a fine-tuning job",
    category: "Inference",
    scope: "route:fine_tuning",
    capability: "fine_tuning",
  },
  {
    method: "POST",
    path: "/v1/fine_tuning/jobs/{id}/resume",
    title: "Resume a paused fine-tuning job",
    category: "Inference",
    scope: "route:fine_tuning",
    capability: "fine_tuning",
  },
  {
    method: "GET",
    path: "/v1/fine_tuning/jobs/{id}/events",
    title: "List fine-tuning job events",
    category: "Inference",
    scope: "route:fine_tuning",
    capability: "fine_tuning",
  },
  {
    method: "GET",
    path: "/v1/fine_tuning/jobs/{id}/checkpoints",
    title: "List fine-tuning job checkpoints",
    category: "Inference",
    scope: "route:fine_tuning",
    capability: "fine_tuning",
  },
  {
    method: "POST",
    path: "/v1/sessions/{id}/close",
    title: "Sessions: end a session's idle wait for its session evaluators",
    category: "Inference",
    scope: "scores:write",
    feature: "session_explorer",
  },
  {
    method: "POST",
    path: "/v1/scores",
    title: "Scores: send feedback on a request or session",
    category: "Inference",
    scope: "scores:write",
    feature: "evals",
    body: {
      name: "thumbs",
      data_type: "boolean",
      value: 1,
      comment: "helpful",
      target: { type: "request", id: "$REQUEST_ID" },
    },
  },
  {
    method: "GET",
    path: "/v1/datasets",
    query: "page=1&limit=50",
    title: "Evals read: list the key team's datasets",
    category: "Inference",
    scope: "evals:read",
    feature: "evals_public_api",
  },
  {
    method: "GET",
    path: "/v1/datasets/{name}",
    title: "Datasets: read one dataset by name",
    category: "Inference",
    scope: "evals:read",
    feature: "evals_public_api",
  },
  {
    method: "GET",
    path: "/v1/datasets/{name}/items",
    query: "page=1&limit=50",
    title: "Datasets: page the items at one instant",
    category: "Inference",
    scope: "evals:read",
    feature: "evals_public_api",
  },
  {
    method: "GET",
    path: "/v1/datasets/{name}/runs",
    title: "Experiments: list the runs of a dataset",
    category: "Inference",
    scope: "evals:read",
    feature: "evals_public_api",
  },
  {
    method: "GET",
    path: "/v1/datasets/{name}/runs/{run}",
    title: "Experiments: read a run with items and scores",
    category: "Inference",
    scope: "evals:read",
    feature: "evals_public_api",
  },
  {
    method: "POST",
    path: "/v1/eval-suites/{id}/runs",
    title: "Evals write: start a regression suite run from CI",
    category: "Inference",
    scope: "evals:write",
    feature: "regression_suites",
  },
  {
    method: "GET",
    path: "/v1/eval-suites/runs/{run}",
    title: "Evals read: the verdict and exit code of a suite run",
    category: "Inference",
    scope: "evals:read",
    feature: "regression_suites",
  },
  {
    method: "POST",
    path: "/v1/agent-evals",
    title: "Agent evaluations: plan tasks x targets x trials",
    category: "Inference",
    scope: "evals:write",
    feature: "agent_evaluations",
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
  {
    method: "GET",
    path: "/v1/agent-evals/{id}",
    title: "Agent evaluations: read the scorecard",
    category: "Inference",
    scope: "evals:read",
    feature: "agent_evaluations",
  },
  {
    method: "POST",
    path: "/v1/agent-evals/{id}/results",
    title: "Agent evaluations: record trial outcomes",
    category: "Inference",
    scope: "evals:write",
    feature: "agent_evaluations",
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
  {
    method: "POST",
    path: "/v1/eval-remote/runs/{run}/items",
    title: "Remote experiments: post back item outputs with the run token",
    category: "Inference",
    feature: "remote_experiments",
  },
  {
    method: "POST",
    path: "/v1/dataset-runs",
    title: "Evals write: open a run from code or CI",
    category: "Inference",
    scope: "evals:write",
    feature: "evals_public_api",
    body: {
      dataset_name: "capitals",
      name: "prompt-v2",
      description: "CI run",
      metadata: { commit: "abc123" },
    },
  },
  {
    method: "POST",
    path: "/v1/dataset-run-items",
    title: "Experiments: link an item's output to a run",
    category: "Inference",
    scope: "evals:write",
    feature: "evals_public_api",
    body: {
      dataset_name: "capitals",
      run_name: "prompt-v2",
      item_id: "fr",
      output: "Paris",
      request_id: "$REQUEST_ID",
    },
  },
  {
    method: "GET",
    path: "/v1/mcp/servers",
    title: "MCP server registry",
    category: "Inference",
    scope: "mcp:read",
    feature: "mcp_registry",
  },
  {
    method: "GET",
    path: "/health/live",
    title: "Liveness",
    category: "System",
  },
  {
    method: "GET",
    path: "/health/ready",
    title: "Readiness",
    category: "System",
  },
  {
    method: "GET",
    path: "/metrics",
    title: "Prometheus metrics",
    category: "System",
    feature: "metrics_endpoint",
  },
  {
    method: "GET",
    path: "/ui",
    title: "Management console",
    category: "System",
    feature: "ui",
  },
  {
    method: "GET",
    path: "/openapi.yaml",
    title: "OpenAPI contract",
    category: "System",
  },
  {
    method: "POST",
    path: "/api/v1/admin/login",
    title: "Admin login",
    category: "Control plane",
    body: { token: "$GATEWAY_ADMIN_TOKEN" },
  },
  {
    method: "GET",
    path: "/api/v1/admin/setup",
    title: "First-administrator setup state",
    category: "Control plane",
    feature: "setup_token",
    publicAuth: true,
  },
  {
    method: "POST",
    path: "/api/v1/admin/setup",
    title: "Create the first administrator with the setup token",
    category: "Control plane",
    feature: "setup_token",
    publicAuth: true,
    body: { setup_token: "$GATEWAY_SETUP_TOKEN", name: "Ann Admin" },
  },
  {
    method: "GET",
    path: "/api/v1/admin/auth/providers",
    title: "Available console login methods",
    category: "Control plane",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/api/v1/admin/saml/start",
    title: "Start browser SAML login",
    category: "Control plane",
    feature: "saml_login",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/api/v1/admin/saml/metadata",
    title: "Download SAML service-provider metadata",
    category: "Control plane",
    feature: "saml_login",
    publicAuth: true,
  },
  {
    method: "POST",
    path: "/api/v1/admin/saml/callback",
    title: "SAML assertion consumer (IdP browser POST)",
    category: "Control plane",
    feature: "saml_login",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/api/v1/admin/saml/slo",
    title: "SAML logout response (IdP browser redirect)",
    category: "Control plane",
    feature: "saml_single_logout",
    publicAuth: true,
  },
  {
    method: "POST",
    path: "/api/v1/admin/saml/slo",
    title: "SAML logout response (IdP browser POST)",
    category: "Control plane",
    feature: "saml_single_logout",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/api/v1/admin/saml/settings",
    title: "Read SAML login policy",
    category: "Control plane",
    feature: "saml_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/saml/settings",
    title: "Update SAML login policy",
    category: "Control plane",
    feature: "saml_management",
    body: { version: 0, saml: "<complete-policy-from-SAML_POLICY_FILE>" },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/saml/settings",
    title: "Revert SAML login policy to YAML",
    category: "Control plane",
    feature: "saml_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/auth/oidc/start",
    title: "Start browser SSO login",
    category: "Control plane",
    feature: "oidc_login",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/api/v1/admin/auth/oidc/callback",
    title: "OIDC callback (identity provider redirect)",
    category: "Control plane",
    feature: "oidc_login",
    publicAuth: true,
    query: "code=<one-time-code>&state=<browser-state>",
  },
  {
    method: "POST",
    path: "/api/v1/admin/pricing/estimate",
    title: "Calculate an exact advisory cost quote",
    category: "Control plane",
    feature: "advisory_cost_calculator",
    body: {
      source: "openrouter",
      model_id: "<published-model-id>",
      input_tokens: "1000000",
      output_tokens: "500000",
    },
  },
  {
    method: "GET",
    path: "/api/v1/admin/pricing",
    title: "Automatically resolved model prices",
    category: "Control plane",
    feature: "automatic_price_catalog",
  },
  {
    method: "GET",
    path: "/api/v1/admin/resilience",
    title: "Active endpoint health and process or shared circuit state",
    category: "Control plane",
    query: "version=2",
  },
  {
    method: "GET",
    path: "/api/v1/admin/session",
    title: "Admin session",
    category: "Control plane",
  },
  {
    method: "POST",
    path: "/api/v1/admin/logout",
    title: "Admin logout",
    category: "Control plane",
  },
  {
    method: "GET",
    path: "/api/v1/admin/config",
    title: "Sanitized configuration",
    category: "Control plane",
  },
  {
    method: "GET",
    path: "/api/v1/admin/keys/{id}/detail",
    title: "Inspect keys access, usage and history",
    category: "Control plane",
    feature: "identity_details",
  },
  {
    method: "POST",
    path: "/api/v1/admin/cache/ping",
    title: "Cache health check, step by step",
    category: "Control plane",
    feature: "exact_cache",
  },
  {
    method: "GET",
    path: "/api/v1/admin/log-destinations",
    title: "Log destinations and their delivery",
    category: "Control plane",
    feature: "log_destinations",
  },
  {
    method: "POST",
    path: "/api/v1/admin/log-destinations/{id}/test",
    title: "Send a test record to a log destination",
    category: "Control plane",
    feature: "log_destinations",
  },
  {
    method: "GET",
    path: "/api/v1/admin/queues",
    title: "Durable queues with their profile and counts",
    category: "Control plane",
    feature: "durable_queues",
  },
  {
    method: "GET",
    path: "/api/v1/admin/queues/{queue}/dead-letters",
    title: "Dead letters of a queue (metadata only)",
    category: "Control plane",
    feature: "durable_queues",
  },
  {
    method: "GET",
    path: "/api/v1/admin/queues/{queue}/dead-letters/{id}",
    title: "Inspect a dead letter with a payload preview (audited)",
    category: "Control plane",
    feature: "durable_queues",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/queues/{queue}/dead-letters/{id}",
    title: "Purge one dead letter (audited)",
    category: "Control plane",
    feature: "durable_queues",
  },
  {
    method: "POST",
    path: "/api/v1/admin/queues/{queue}/dead-letters/{id}/reprocess",
    title: "Reprocess one dead letter (audited)",
    category: "Control plane",
    feature: "durable_queues",
    body: {},
  },
  {
    method: "POST",
    path: "/api/v1/admin/queues/{queue}/dead-letters/reprocess",
    title: "Reprocess dead letters in bulk (audited)",
    category: "Control plane",
    feature: "durable_queues",
    body: { all: true, error_class: "timeout", limit: 100 },
  },
  {
    method: "POST",
    path: "/api/v1/admin/queues/{queue}/dead-letters/purge",
    title: "Purge dead letters in bulk (audited)",
    category: "Control plane",
    feature: "durable_queues",
    body: { ids: ["qj_00000000000000000000000000000000"] },
  },
  {
    method: "GET",
    path: "/api/v1/admin/extensions",
    title:
      "Extension inventory: versions, signature verdicts, load status (never executes)",
    category: "Control plane",
    feature: "extensions",
  },
  {
    method: "POST",
    path: "/api/v1/admin/extensions",
    title: "Upload a signed extension version",
    category: "Control plane",
    feature: "extensions",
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
        limits: { memory_pages: 512, timeout_ms: 200, max_output_bytes: 65536 },
      },
      module_base64: "AGFzbQEAAAA=",
      signature: { key_id: "release", value: "BASE64_ED25519_SIGNATURE" },
      activate: true,
    },
  },
  {
    method: "POST",
    path: "/api/v1/admin/extensions/submissions",
    title:
      "Submit an unsigned extension version for review (team administrator)",
    category: "Control plane",
    feature: "extension_submissions",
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
        limits: { memory_pages: 512, timeout_ms: 200, max_output_bytes: 65536 },
      },
      module_base64: "AGFzbQEAAAA=",
      team_id: "TEAM_ID",
      notes: "Redacts ticket references",
    },
  },
  {
    method: "GET",
    path: "/api/v1/admin/extensions/executions",
    title: "Extension execution audit (metadata only)",
    category: "Control plane",
    feature: "extensions",
  },
  {
    method: "POST",
    path: "/api/v1/admin/extensions/{id}/versions/{version}/approve",
    title: "Approve a submitted extension version with a trusted signature",
    category: "Control plane",
    feature: "extensions",
    body: {
      signature: { key_id: "release", value: "BASE64_ED25519_SIGNATURE" },
      notes: "Reviewed",
    },
  },
  {
    method: "POST",
    path: "/api/v1/admin/extensions/{id}/versions/{version}/reject",
    title: "Reject a submitted extension version",
    category: "Control plane",
    feature: "extensions",
    body: { notes: "Needs a smaller memory limit" },
  },
  {
    method: "POST",
    path: "/api/v1/admin/extensions/{id}/activate",
    title:
      "Activate an approved extension version (install, upgrade or rollback)",
    category: "Control plane",
    feature: "extensions",
    body: { version: "1.0.0" },
  },
  {
    method: "POST",
    path: "/api/v1/admin/extensions/{id}/rollback",
    title: "Reactivate the previous extension version",
    category: "Control plane",
    feature: "extensions",
    body: {},
  },
  {
    method: "PUT",
    path: "/api/v1/admin/extensions/{id}/bindings/{team}",
    title: "Bind an extension to a team with its egress",
    category: "Control plane",
    feature: "extensions",
    body: { enabled: true, egress: ["https://api.example.com"] },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/extensions/{id}/bindings/{team}",
    title: "Remove a team's extension binding and secrets",
    category: "Control plane",
    feature: "extensions",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/extensions/{id}/bindings/{team}/secrets/{name}",
    title: "Set a team's write-only extension secret",
    category: "Control plane",
    feature: "extensions",
    body: { value: "SECRET_VALUE" },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/extensions/{id}/bindings/{team}/secrets/{name}",
    title: "Delete a team's extension secret",
    category: "Control plane",
    feature: "extensions",
  },
  {
    method: "GET",
    path: "/api/v1/admin/savings",
    title: "What caching and the auto-router saved, across keys",
    category: "Control plane",
    feature: "cost_optimization",
  },
  {
    method: "GET",
    path: "/api/v1/admin/prompt-cache",
    title:
      "Prompt-cache hit rate per alias, key or team, with low and falling caches",
    category: "Control plane",
    feature: "cost_optimization",
  },
  {
    method: "GET",
    path: "/api/v1/admin/secret-manager",
    title: "Secret manager status (names, never values)",
    category: "Control plane",
    feature: "secret_manager",
  },
  {
    method: "GET",
    path: "/api/v1/admin/proxy-pools",
    title: "Proxy pools and member health (no proxy URLs)",
    category: "Control plane",
    feature: "proxy_pools",
  },
  {
    method: "POST",
    path: "/api/v1/admin/secret-manager/refresh",
    title: "Read every secret manager name now",
    category: "Control plane",
    feature: "secret_manager",
  },
  {
    method: "POST",
    path: "/api/v1/admin/ask",
    title: "Ask m7 ai about this gateway's usage",
    category: "Control plane",
    feature: "ask_ai",
    body: {
      question: "Which model had the most errors today?",
      model: "$MODEL",
    },
  },
  {
    method: "POST",
    path: "/api/v1/admin/playground/{version}/{route}",
    title: "Send a Playground request with the console session",
    category: "Control plane",
    feature: "playground",
    body: {
      model: "$MODEL",
      messages: [{ role: "user", content: "Hello" }],
    },
  },
  {
    method: "GET",
    path: "/api/v1/admin/ask/settings",
    title: "m7 ai's default and allowed models",
    category: "Control plane",
    feature: "ask_ai",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/ask/settings",
    title: "Set m7 ai's default and allowed models",
    category: "Control plane",
    feature: "ask_ai",
    body: { version: 0, ask_ai: { model: "$MODEL", models: ["$MODEL"] } },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/ask/settings",
    title: "Revert m7 ai's models to YAML",
    category: "Control plane",
    feature: "ask_ai",
    body: { version: 0 },
  },
  {
    method: "POST",
    path: "/api/v1/admin/ask/proposals/{id}/confirm",
    title: "Confirm a change m7 ai proposed",
    category: "Control plane",
    feature: "ask_ai_actions",
  },
  {
    method: "POST",
    path: "/api/v1/admin/ask/proposals/{id}/cancel",
    title: "Cancel a change m7 ai proposed",
    category: "Control plane",
    feature: "ask_ai_actions",
  },
  {
    method: "POST",
    path: "/api/v1/admin/models/{id}/test",
    title: "Test a model's connection",
    category: "Control plane",
    feature: "model_test",
  },
  {
    method: "GET",
    path: "/api/v1/admin/teams/{id}/member-permissions",
    title: "Key actions a team delegates to members",
    category: "Control plane",
    feature: "team_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/teams/{id}/member-permissions",
    title: "Delegate key actions to team members",
    category: "Control plane",
    feature: "team_management",
    body: { member_permissions: ["keys:create", "keys:revoke"] },
  },
  {
    method: "GET",
    path: "/api/v1/admin/keys/{id}/savings",
    title: "What a key saved (cache, prompt caching, auto router)",
    category: "Control plane",
    feature: "identity_details",
    query: "from=$FROM&to=$TO",
  },
  {
    method: "GET",
    path: "/api/v1/admin/keys/{id}/auto-route-usage",
    title: "Auto-routed traffic of a key",
    category: "Control plane",
    feature: "identity_details",
    query: "from=$FROM&to=$TO",
  },
  {
    method: "GET",
    path: "/api/v1/admin/client-connect",
    title: "What a coding client needs to use a plan through the gateway",
    category: "Control plane",
    feature: "identity_management",
    query: "key_id=$KEY_ID",
  },
  {
    method: "GET",
    path: "/api/v1/admin/teams/{id}/detail",
    title: "Inspect teams access, usage and history",
    category: "Control plane",
    feature: "identity_details",
  },
  {
    method: "GET",
    path: "/api/v1/admin/users/{id}/detail",
    title: "Inspect users access, usage and history",
    category: "Control plane",
    feature: "identity_details",
  },
  {
    method: "GET",
    path: "/api/v1/admin/keys/page",
    title: "Search managed keys with SQL pagination",
    category: "Control plane",
    feature: "identity_inventory",
  },
  {
    method: "GET",
    path: "/api/v1/admin/teams/page",
    title: "Search teams with SQL pagination",
    category: "Control plane",
    feature: "identity_inventory",
  },
  {
    method: "GET",
    path: "/api/v1/admin/users/page",
    title: "Search named users with SQL pagination",
    category: "Control plane",
    feature: "identity_inventory",
  },
  {
    method: "GET",
    path: "/api/v1/admin/users",
    title: "List named console users",
    category: "Control plane",
    feature: "console_users",
  },
  {
    method: "GET",
    path: "/api/v1/admin/scim-groups",
    title: "List SCIM groups and their team binding",
    category: "Control plane",
    feature: "scim_groups",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/scim-groups/{id}/team",
    title: "Bind a SCIM group to a team",
    category: "Control plane",
    feature: "scim_groups",
  },
  {
    method: "POST",
    path: "/api/v1/admin/users",
    title: "Create named console user",
    category: "Control plane",
    feature: "console_users",
    body: { name: "Alice Example", role: "viewer" },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/users/{id}",
    title: "Update named console user",
    category: "Control plane",
    feature: "console_users",
    body: { version: 0, name: "Alice Example", role: "viewer" },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/users/{id}",
    title: "Disable named console user",
    category: "Control plane",
    feature: "console_users",
  },
  {
    method: "POST",
    path: "/api/v1/admin/users/{id}/approve",
    title: "Approve pending JIT user",
    category: "Control plane",
    feature: "federated_jit",
  },
  {
    method: "POST",
    path: "/api/v1/admin/users/{id}/reject",
    title: "Reject pending JIT user",
    category: "Control plane",
    feature: "federated_jit",
  },
  {
    method: "GET",
    path: "/api/v1/admin/analytics",
    title: "Usage analytics",
    category: "Control plane",
    feature: "usage_analytics",
  },
  {
    method: "GET",
    path: "/api/v1/admin/logs",
    title: "Request logs",
    category: "Control plane",
    feature: "request_logs",
  },
  {
    method: "GET",
    path: "/api/v1/admin/logs/export",
    title: "Export filtered request metadata",
    category: "Control plane",
    feature: "request_log_export",
  },
  {
    method: "GET",
    path: "/api/v1/admin/audit",
    title: "Administrative audit",
    category: "Control plane",
    feature: "audit_explorer",
  },
  {
    method: "GET",
    path: "/api/v1/admin/audit/export",
    title: "Export filtered administrative audit",
    category: "Control plane",
    feature: "audit_export",
  },
  {
    method: "GET",
    path: "/api/v1/admin/rate-policies/status",
    title: "Current request-window and replica concurrency usage",
    query: "status_version=2",
    category: "Control plane",
    feature: "rate_limits",
  },
  {
    method: "GET",
    path: "/api/v1/admin/requests/{id}",
    title: "Request by ID",
    category: "Control plane",
    feature: "request_logs",
  },
  {
    method: "GET",
    path: "/api/v1/admin/requests/{id}/journey",
    title: "Request journey: stages, same trace and recording gaps",
    category: "Control plane",
    feature: "request_journey",
  },
  {
    method: "GET",
    path: "/api/v1/admin/requests/{id}/trace",
    title: "Request trace: the stored trace and span of a request",
    category: "Control plane",
    feature: "span_store",
  },
  {
    method: "GET",
    path: "/api/v1/admin/traces",
    title: "Trace explorer: traces or spans of a time range that match a query",
    category: "Control plane",
    feature: "trace_explorer",
  },
  {
    method: "GET",
    path: "/api/v1/admin/traces/facets",
    title: "Trace explorer: total and facet counts of a query",
    category: "Control plane",
    feature: "trace_explorer",
  },
  {
    method: "GET",
    path: "/api/v1/admin/traces/chart",
    title: "Trace explorer: one metric of a query over time, by one breakdown",
    category: "Control plane",
    feature: "trace_explorer",
  },
  {
    method: "GET",
    path: "/api/v1/admin/agent-usage",
    title: "Agents page: agents of a range, series and rankings",
    category: "Control plane",
    feature: "agent_insights",
  },
  {
    method: "GET",
    path: "/api/v1/admin/agent-usage/{agent}",
    title: "Agents page: one agent's versions",
    category: "Control plane",
    feature: "agent_insights",
  },
  {
    method: "GET",
    path: "/api/v1/admin/agent-usage/{agent}/compare",
    title: "Agents page: compare two versions of an agent",
    category: "Control plane",
    feature: "agent_insights",
  },
  {
    method: "GET",
    path: "/api/v1/admin/sessions",
    title:
      "Sessions: the sessions of a time range, over the sessions query scope",
    category: "Control plane",
    feature: "session_explorer",
  },
  {
    method: "GET",
    path: "/api/v1/admin/sessions/{id}/overview",
    title: "Session page: the session per team, child sessions and results",
    category: "Control plane",
    feature: "session_explorer",
  },
  {
    method: "GET",
    path: "/api/v1/admin/sessions/{id}/transcript",
    title: "Session transcript: one turn per trace",
    category: "Control plane",
    feature: "session_explorer",
  },
  {
    method: "GET",
    path: "/api/v1/admin/end-users",
    title:
      "End users: the end users of a time range, over the users query scope",
    category: "Control plane",
    feature: "end_user_pages",
  },
  {
    method: "GET",
    path: "/api/v1/admin/end-users/{end_user}",
    title: "End user page: totals over a time range",
    category: "Control plane",
    feature: "end_user_pages",
  },
  {
    method: "GET",
    path: "/api/v1/admin/traces/tools",
    title: "Tool calls view: calls, errors, rates and latency per tool",
    category: "Control plane",
    feature: "tool_call_analytics",
  },
  {
    method: "GET",
    path: "/api/v1/admin/traces/{trace_id}/configuration",
    title: "Trace explorer: the configuration a span ran with, against now",
    category: "Control plane",
    feature: "trace_explorer",
  },
  {
    method: "POST",
    path: "/api/v1/admin/requests/{id}/replay",
    title: "Replay a captured request as a new request of the operator",
    category: "Control plane",
    feature: "request_replay",
  },
  {
    method: "GET",
    path: "/api/v1/admin/traces/fields",
    title: "Trace explorer: the fields of the query",
    category: "Control plane",
    feature: "trace_explorer",
  },
  {
    method: "GET",
    path: "/api/v1/admin/dashboards",
    title: "Dashboards: the dashboards this session sees",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "POST",
    path: "/api/v1/admin/dashboards",
    title: "Dashboards: create a dashboard",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "GET",
    path: "/api/v1/admin/dashboards/settings",
    title: "Dashboards: the limits in effect and the names a widget may use",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "POST",
    path: "/api/v1/admin/dashboards/preview",
    title: "Dashboards: the data of a widget that is not saved",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "GET",
    path: "/api/v1/admin/dashboards/{id}",
    title: "Dashboards: one dashboard with its widgets",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/dashboards/{id}",
    title: "Dashboards: save a dashboard as a new version",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/dashboards/{id}",
    title: "Dashboards: remove a dashboard and its versions",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "GET",
    path: "/api/v1/admin/dashboards/{id}/versions",
    title: "Dashboards: the kept versions of a dashboard",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "GET",
    path: "/api/v1/admin/dashboards/{id}/versions/{version}",
    title: "Dashboards: one kept version",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "POST",
    path: "/api/v1/admin/dashboards/{id}/versions/{version}/restore",
    title: "Dashboards: restore a kept version",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "GET",
    path: "/api/v1/admin/dashboards/{id}/widgets/{widget}/data",
    title: "Dashboards: the data of one widget",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "POST",
    path: "/api/v1/admin/dashboards/{id}/copy",
    title: "Dashboards: copy a dashboard, a built-in one included",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "GET",
    path: "/api/v1/admin/dashboard-widgets",
    title: "Dashboards: the widget library this session sees",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "POST",
    path: "/api/v1/admin/dashboard-widgets",
    title: "Dashboards: keep a widget in the library",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "GET",
    path: "/api/v1/admin/dashboard-widgets/{widget}",
    title: "Dashboards: one library widget",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/dashboard-widgets/{widget}",
    title:
      "Dashboards: change a library widget for every dashboard that links it",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/dashboard-widgets/{widget}",
    title: "Dashboards: remove a library widget",
    category: "Control plane",
    feature: "custom_dashboards",
  },
  {
    method: "GET",
    path: "/api/v1/admin/query/fields",
    title: "Query language: the fields of a scope this session may use",
    category: "Control plane",
    feature: "trace_query",
  },
  {
    method: "GET",
    path: "/api/v1/admin/query/settings",
    title:
      "Query language: the effective bounds of text search and saved views",
    category: "Control plane",
    feature: "trace_query",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evaluation/settings",
    title: "Evaluators: the effective idle windows, worker and test bounds",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/evaluators/preview",
    title: "Evaluators: what an unsaved definition would match and cost",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/evaluators/fold-rules",
    title: "Evaluators: convert the live rules of before evaluators now",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/evaluators/{id}",
    title: "Evaluators: one evaluator with its live configuration and status",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/evaluators/{id}/versions",
    title: "Evaluators: the versions of an evaluator",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/evaluators/{id}/versions/{version}",
    title: "Evaluators: one version with its readable spec",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/evaluators/{id}/compare",
    title: "Evaluators: two versions compared, spec and figures",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/evaluators/{id}/publish",
    title: "Evaluators: publish a version to live traffic",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/evaluators/{id}/restore/{version}",
    title: "Evaluators: restore an older version as a new one",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/evaluators/{id}/status",
    title: "Evaluators: pause, resume or disable",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/evaluators/{id}/preview",
    title: "Evaluators: what the filter matches and the weekly cost",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/evaluators/{id}/test",
    title: "Evaluators: test on real traffic, automatic or manual",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/evaluators/{id}/results",
    title: "Evaluators: results, pass rate and categories",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/evaluators/{id}/health",
    title: "Evaluators: health, skips by reason and history",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/evaluators/{id}/jobs",
    title: "Evaluators: the execution log",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/evaluators/{id}/backfill",
    title: "Evaluators: run the published version over past traffic",
    category: "Control plane",
    feature: "evaluators",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/evaluators/{id}/run",
    title: "Evaluators: run on chosen traces, spans, sessions or a query",
    category: "Control plane",
    feature: "code_evaluators",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/evaluators/{id}/runs",
    title: "Evaluators: the on-demand runs and their progress",
    category: "Control plane",
    feature: "code_evaluators",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/evaluators/{id}/runs/{run}",
    title: "Evaluators: one on-demand run, for polling",
    category: "Control plane",
    feature: "code_evaluators",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/evaluators/{id}/runs/{run}/cancel",
    title: "Evaluators: cancel the targets of a run that have not started",
    category: "Control plane",
    feature: "code_evaluators",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/code-builtins",
    title: "Code evaluators: signature, built-ins, data fields and limits",
    category: "Control plane",
    feature: "code_evaluators",
  },
  {
    method: "POST",
    path: "/api/v1/admin/query/validate",
    title:
      "Query language: whether a query would be read, and its canonical form",
    category: "Control plane",
    feature: "trace_query",
  },
  {
    method: "GET",
    path: "/api/v1/admin/logs/facets",
    title: "Request log: the counts of one field's values for a filter",
    category: "Control plane",
    feature: "trace_query",
  },
  {
    method: "GET",
    path: "/api/v1/admin/views",
    title: "Saved views: the views this session sees",
    category: "Control plane",
    feature: "trace_query",
  },
  {
    method: "POST",
    path: "/api/v1/admin/views",
    title: "Saved views: keep a view, private or for a team or organization",
    category: "Control plane",
    feature: "trace_query",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/views/default",
    title: "Saved views: set or clear your default view of a screen",
    category: "Control plane",
    feature: "trace_query",
  },
  {
    method: "GET",
    path: "/api/v1/admin/views/{id}",
    title: "Saved views: one view",
    category: "Control plane",
    feature: "trace_query",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/views/{id}",
    title: "Saved views: replace a view at its version",
    category: "Control plane",
    feature: "trace_query",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/views/{id}",
    title: "Saved views: remove a view at its version",
    category: "Control plane",
    feature: "trace_query",
  },
  {
    method: "GET",
    path: "/api/v1/admin/traces/{trace_id}/records",
    title: "Trace explorer: the gateway's records of a span or trace",
    category: "Control plane",
    feature: "trace_explorer",
  },
  {
    method: "GET",
    path: "/api/v1/admin/traces/{trace_id}",
    title: "Trace: the gateway's stored spans of one trace",
    category: "Control plane",
    feature: "span_store",
  },
  {
    method: "GET",
    path: "/api/v1/admin/traces/{trace_id}/spans/{span_id}",
    title: "Span: one stored span with its capture state",
    category: "Control plane",
    feature: "span_store",
  },
  {
    method: "POST",
    path: "/api/v1/admin/traces/summaries/rebuild",
    title: "Rebuild trace and session summaries from the stored spans",
    category: "Control plane",
    feature: "span_store",
  },
  {
    method: "GET",
    path: "/api/v1/admin/span-store",
    title: "Span store status: writer counters, partitions and copy",
    category: "Control plane",
    feature: "span_store",
  },
  {
    method: "GET",
    path: "/api/v1/admin/span-store/settings",
    title: "Span store settings: effective policy and sources",
    category: "Control plane",
    feature: "span_store",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/span-store/settings",
    title: "Override the span store's runtime policy",
    category: "Control plane",
    feature: "span_store",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/span-store/settings",
    title: "Revert the span store's policy to the YAML",
    category: "Control plane",
    feature: "span_store",
  },
  {
    method: "GET",
    path: "/api/v1/admin/sessions/{id}/graph",
    title: "Agent session graph: steps, observed and asserted links",
    category: "Control plane",
    feature: "agent_sessions",
  },
  {
    method: "POST",
    path: "/v1/traces",
    title:
      "OTLP ingest: application spans (otlp_ingest) or an agent transcript",
    category: "Inference",
    scope: "traces:write",
    feature: "agent_transcript_ingest",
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
  {
    method: "GET",
    path: "/v1/traces",
    title: "Public trace read: the key's team's traces or spans by query",
    category: "Inference",
    scope: "traces:read",
    feature: "public_trace_api",
  },
  {
    method: "GET",
    path: "/v1/traces/{trace_id}",
    title: "Public trace read: one trace of the key's team",
    category: "Inference",
    scope: "traces:read",
    feature: "public_trace_api",
  },
  {
    method: "GET",
    path: "/v1/evaluations",
    title: "Public evaluation results of the key's team",
    category: "Inference",
    scope: "evaluations:read",
    feature: "public_trace_api",
  },
  {
    method: "GET",
    path: "/v1/evaluators",
    title: "Evaluators of the key's team",
    category: "Inference",
    scope: "evaluators:read",
    feature: "public_trace_api",
  },
  {
    method: "POST",
    path: "/v1/evaluators",
    title: "Create an evaluator from CI",
    category: "Inference",
    scope: "evaluators:write",
    feature: "public_trace_api",
    body: {
      name: "has-order",
      rule: { type: "contains", value: "order" },
      output: { data_type: "boolean", pass: { op: "eq", value: 1 } },
      scope: "span",
      filter: "span.kind:request",
    },
  },
  {
    method: "GET",
    path: "/v1/evaluators/{name}",
    title: "One evaluator of the key's team by name",
    category: "Inference",
    scope: "evaluators:read",
    feature: "public_trace_api",
  },
  {
    method: "PUT",
    path: "/v1/evaluators/{name}",
    title: "Evaluators as code: a new draft version",
    category: "Inference",
    scope: "evaluators:write",
    feature: "public_trace_api",
    body: {
      rule: { type: "contains", value: "order" },
      output: { data_type: "boolean", pass: { op: "eq", value: 1 } },
      scope: "span",
      filter: "span.kind:request",
    },
  },
  {
    method: "POST",
    path: "/v1/evaluators/{name}/publish",
    title: "Publish an evaluator version",
    category: "Inference",
    scope: "evaluators:write",
    feature: "public_trace_api",
  },
  {
    method: "GET",
    path: "/v1/review-queues",
    title: "Review queues of the key's team",
    category: "Inference",
    scope: "reviews:read",
    feature: "public_trace_api",
  },
  {
    method: "GET",
    path: "/v1/review-queues/{id}",
    title: "One review queue of the key's team",
    category: "Inference",
    scope: "reviews:read",
    feature: "public_trace_api",
  },
  {
    method: "GET",
    path: "/v1/review-queues/{id}/items",
    title: "Items of a review queue",
    category: "Inference",
    scope: "reviews:read",
    feature: "public_trace_api",
  },
  {
    method: "POST",
    path: "/v1/review-queues/{id}/items",
    title: "Add targets to a review queue",
    category: "Inference",
    scope: "reviews:write",
    feature: "public_trace_api",
    body: { targets: [{ type: "request", id: "req_123" }] },
  },
  {
    method: "POST",
    path: "/v1/review-queues/{id}/next",
    title: "Take a seat on the next review item",
    category: "Inference",
    scope: "reviews:write",
    feature: "public_trace_api",
  },
  {
    method: "POST",
    path: "/v1/review-queues/{id}/annotations",
    title: "Annotate a review item as the key",
    category: "Inference",
    scope: "reviews:write",
    feature: "public_trace_api",
    body: {
      target_type: "request",
      target_id: "req_123",
      scores: [{ name: "helpful", value: 1 }],
    },
  },
  {
    method: "GET",
    path: "/v1/comments",
    title: "Comment thread on a target of the key's team",
    category: "Inference",
    scope: "reviews:read",
    feature: "public_trace_api",
  },
  {
    method: "POST",
    path: "/v1/comments",
    title: "Comment on a target as the key",
    category: "Inference",
    scope: "reviews:write",
    feature: "public_trace_api",
    body: {
      target_type: "request",
      target_id: "req_123",
      content: "Checked by CI",
    },
  },
  {
    method: "GET",
    path: "/api/v1/admin/otlp-ingest/settings",
    title: "OTLP ingest: effective settings, sources and issue codes",
    category: "Control plane",
    feature: "otlp_ingest",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/otlp-ingest/settings",
    title: "OTLP ingest: replace the runtime policy",
    category: "Control plane",
    feature: "otlp_ingest",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/otlp-ingest/settings",
    title: "OTLP ingest: revert to the YAML block",
    category: "Control plane",
    feature: "otlp_ingest",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/evaluations/retention",
    title: "Evaluation result retention: window and last pass",
    category: "Control plane",
    feature: "evaluation_result_retention",
  },
  {
    method: "GET",
    path: "/api/v1/admin/agent-runs",
    title: "Agent runs: recognized coding-agent runs of a time range",
    category: "Control plane",
    feature: "agent_recognition",
  },
  {
    method: "GET",
    path: "/api/v1/admin/agent-runs/settings",
    title: "Agent runs: effective recognition settings and rules",
    category: "Control plane",
    feature: "agent_recognition",
  },
  {
    method: "GET",
    path: "/api/v1/admin/agent-runs/{id}",
    title: "Agent runs: one run as a thread with its branches",
    category: "Control plane",
    feature: "agent_recognition",
  },
  {
    method: "GET",
    path: "/api/v1/admin/topics/settings",
    title: "Topics: effective settings, their source and the embedding lock",
    category: "Control plane",
    feature: "topics",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/topics/settings",
    title: "Topics: replace the whole settings block",
    category: "Control plane",
    feature: "topics",
    body: {
      version: 0,
      topics: {
        summary_model: "chat-default",
        embedding_model: "embed-default",
      },
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/topics/settings",
    title: "Topics: revert the settings to the YAML block",
    category: "Control plane",
    feature: "topics",
    body: {
      version: 0,
    },
  },
  {
    method: "POST",
    path: "/api/v1/admin/topics/reset",
    title: "Topics: delete every stored summary, topic and assignment",
    category: "Control plane",
    feature: "topics",
    body: {
      confirm: "delete summaries",
    },
  },
  {
    method: "POST",
    path: "/api/v1/admin/topics/run",
    title: "Topics: one worker pass now",
    category: "Control plane",
    feature: "topics",
  },
  {
    method: "POST",
    path: "/api/v1/admin/topics/findings/run",
    title: "Topics: one findings pass now",
    category: "Control plane",
    feature: "topics_findings",
  },
  {
    method: "GET",
    path: "/api/v1/admin/topics/facets",
    title: "Topics: built-in facets and the teams' own",
    category: "Control plane",
    feature: "topics",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/topics/facets/{key}",
    title: "Topics: create or change a team's own facet",
    category: "Control plane",
    feature: "topics_custom_facets",
    body: {
      team_id: "team-a",
      name: "Product area",
      prompt: "Name the product area the request is about.",
      labels: [],
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/topics/facets/{key}",
    title: "Topics: delete a team's own facet",
    category: "Control plane",
    feature: "topics_custom_facets",
  },
  {
    method: "GET",
    path: "/api/v1/admin/topics/maps",
    title: "Topics: the maps the session reads",
    category: "Control plane",
    feature: "topics",
  },
  {
    method: "POST",
    path: "/api/v1/admin/topics/maps",
    title: "Topics: create a live map or a snapshot",
    category: "Control plane",
    feature: "topics",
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
  {
    method: "POST",
    path: "/api/v1/admin/topics/maps/estimate",
    title: "Topics: what a map would read and cost, with no model call",
    category: "Control plane",
    feature: "topics",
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
  {
    method: "GET",
    path: "/api/v1/admin/topics/maps/{id}",
    title: "Topics: one map with its unit counts and spend",
    category: "Control plane",
    feature: "topics",
  },
  {
    method: "PATCH",
    path: "/api/v1/admin/topics/maps/{id}",
    title: "Topics: change, pause or resume a map",
    category: "Control plane",
    feature: "topics",
    body: {
      status: "paused",
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/topics/maps/{id}",
    title: "Topics: delete a map",
    category: "Control plane",
    feature: "topics",
  },
  {
    method: "POST",
    path: "/api/v1/admin/topics/maps/{id}/refresh",
    title: "Topics: ask for a fit of a live map now",
    category: "Control plane",
    feature: "topics",
    body: {},
  },
  {
    method: "GET",
    path: "/api/v1/admin/topics/maps/{id}/runs",
    title: "Topics: the fits of a map with their per-facet detail",
    category: "Control plane",
    feature: "topics",
  },
  {
    method: "GET",
    path: "/api/v1/admin/topics/maps/{id}/topics",
    title: "Topics: the topics of a map's facet with their figures",
    category: "Control plane",
    feature: "topics",
  },
  {
    method: "GET",
    path: "/api/v1/admin/topics/maps/{id}/points",
    title: "Topics: the scatter of a facet's last fit",
    category: "Control plane",
    feature: "topics",
  },
  {
    method: "GET",
    path: "/api/v1/admin/topics/summaries",
    title: "Topics: the summaries of a map's units for a facet",
    category: "Control plane",
    feature: "topics",
  },
  {
    method: "GET",
    path: "/api/v1/admin/topics/assignments",
    title: "Topics: the topic of each unit of a map",
    category: "Control plane",
    feature: "topics",
  },
  {
    method: "GET",
    path: "/api/v1/admin/topics/units",
    title: "Topics: the topics of one trace, session or run",
    category: "Control plane",
    feature: "topics",
  },
  {
    method: "GET",
    path: "/api/v1/admin/topics/findings",
    title: "Topics: the kinds of findings and their thresholds",
    category: "Control plane",
    feature: "topics",
  },
  {
    method: "GET",
    path: "/api/v1/admin/topics/{id}",
    title: "Topics: one topic with its trend, representatives and deployments",
    category: "Control plane",
    feature: "topics",
  },
  {
    method: "PATCH",
    path: "/api/v1/admin/topics/{id}",
    title: "Topics: rename, describe, pin or mute a topic",
    category: "Control plane",
    feature: "topics",
    body: {
      name: "Refund requests",
      name_pinned: true,
    },
  },
  {
    method: "POST",
    path: "/api/v1/admin/topics/{id}/merge",
    title: "Topics: merge a topic into another",
    category: "Control plane",
    feature: "topics",
    body: {
      into: "topic_id",
    },
  },
  {
    method: "POST",
    path: "/api/v1/admin/topics/{id}/dataset",
    title: "Topics: add a topic's captured units to a dataset",
    category: "Control plane",
    feature: "topics",
    body: {
      dataset_id: "dataset_id",
      limit: 25,
    },
  },
  {
    method: "POST",
    path: "/api/v1/admin/topics/{id}/evaluator",
    title: "Topics: draft an evaluator and a rule filter from a topic",
    category: "Control plane",
    feature: "topics",
    body: {},
  },
  {
    method: "POST",
    path: "/api/v1/admin/topics/mcp",
    title: "Topics: the admin MCP server (JSON-RPC)",
    category: "Control plane",
    feature: "topics",
    body: {
      jsonrpc: "2.0",
      id: 1,
      method: "tools/list",
    },
  },
  {
    method: "POST",
    path: "/api/v1/admin/client-sources/erase",
    title: "Erase stored client addresses (request ID or CIDR)",
    category: "Control plane",
    body: { client_ip: "198.51.100.0/24" },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/models/{id}",
    title: "Update model",
    category: "Control plane",
    feature: "admin_model_editor",
    body: {
      version: 0,
      model: {
        id: "$MODEL",
        targets: [{ provider: "$PROVIDER", model: "$UPSTREAM_MODEL" }],
        capabilities: ["chat"],
      },
    },
  },
  {
    method: "GET",
    path: "/api/v1/admin/models/{id}/evaluators",
    title: "List the evaluators that judge through an alias",
    category: "Control plane",
    feature: "alias_evaluator_usage",
  },
  {
    method: "GET",
    path: "/api/v1/admin/route-experiments",
    title: "Route experiments: list a team's experiments",
    category: "Control plane",
    feature: "route_experiments",
  },
  {
    method: "POST",
    path: "/api/v1/admin/route-experiments",
    title: "Route experiments: start an experiment on a canary alias",
    category: "Control plane",
    feature: "route_experiments",
  },
  {
    method: "GET",
    path: "/api/v1/admin/route-experiments/{id}",
    title: "Route experiments: one experiment with its per-side readout",
    category: "Control plane",
    feature: "route_experiments",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/route-experiments/{id}",
    title: "Route experiments: change a running experiment",
    category: "Control plane",
    feature: "route_experiments",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/route-experiments/{id}",
    title: "Route experiments: delete an experiment",
    category: "Control plane",
    feature: "route_experiments",
  },
  {
    method: "POST",
    path: "/api/v1/admin/route-experiments/{id}/stop",
    title: "Route experiments: stop a running experiment",
    category: "Control plane",
    feature: "route_experiments",
  },
  {
    method: "GET",
    path: "/api/v1/admin/insights/wasted-spend",
    title: "Wasted spend: what a range paid for nothing, with evidence traces",
    category: "Control plane",
    feature: "failure_insights",
  },
  {
    method: "GET",
    path: "/api/v1/admin/insights/failures",
    title: "Failure insights: failure groups with their triage status",
    category: "Control plane",
    feature: "failure_insights",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/insights/failures/{fingerprint}",
    title: "Failure insights: triage one failure group",
    category: "Control plane",
    feature: "failure_insights",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/datasets/from-guardrail-cases",
    title: "Copy the labeled guardrail cases into an evaluation dataset",
    category: "Control plane",
    feature: "judge_guardrails",
  },
  {
    method: "GET",
    path: "/api/v1/admin/models/{id}/routing-versions",
    title: "List an alias's routing versions",
    category: "Control plane",
    feature: "routing_versions",
  },
  {
    method: "POST",
    path: "/api/v1/admin/models/{id}/routing-versions/{version}/rollback",
    title: "Roll an alias back to a routing version",
    category: "Control plane",
    feature: "routing_versions",
    body: { version: 0 },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/models/{id}",
    title: "Remove or revert model alias",
    category: "Control plane",
    feature: "admin_model_editor",
    body: { version: 0 },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/providers/{id}",
    title: "Create or update provider",
    category: "Control plane",
    feature: "provider_management",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/providers/{id}",
    title: "Remove or revert provider",
    category: "Control plane",
    feature: "provider_management",
    body: { version: 0 },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/mcp/servers/{id}",
    title: "Create or update MCP server",
    category: "Control plane",
    feature: "mcp_management",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/mcp/servers/{id}",
    title: "Remove or revert MCP server",
    category: "Control plane",
    feature: "mcp_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/runs",
    title: "List experiment runs",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/runs",
    title: "Start an experiment run",
    category: "Control plane",
    feature: "evals",
    body: {
      name: "baseline",
      dataset_id: "$DATASET_ID",
      model: "$MODEL",
      prompt_id: "capital",
      evaluator_ids: ["$EVALUATOR_ID"],
    },
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/runs/{id}",
    title: "Run with items and scores",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/runs/{id}/compare/{base}",
    title: "Compare a run with a baseline",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/datasets",
    title: "List datasets",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/datasets",
    title: "Create a dataset",
    category: "Control plane",
    feature: "evals",
    body: { team_id: "platform", name: "capitals" },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/evals/datasets/{id}/items/{item}",
    title: "Create or version a dataset item",
    category: "Control plane",
    feature: "evals",
    body: { input: { country: "France" }, expected_output: "Paris" },
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/datasets/{id}/items/import",
    title: "Import dataset items from CSV",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/datasets/{id}/versions",
    title: "List a dataset's versions",
    category: "Control plane",
    feature: "experiment_traces",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/datasets/{id}/version-notes",
    title: "Name a dataset version",
    category: "Control plane",
    feature: "experiment_traces",
    body: { at: "$VERSION_AT", note: "golden-2026-11" },
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/datasets/{id}/diff",
    title: "Compare two dataset versions",
    category: "Control plane",
    feature: "experiment_traces",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/datasets/{id}/items/{item}/history",
    title: "Read a dataset item's history and the runs that used it",
    category: "Control plane",
    feature: "experiment_traces",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/datasets/{id}/items/{item}/restore",
    title: "Restore an earlier version of a dataset item",
    category: "Control plane",
    feature: "experiment_traces",
    body: { valid_from: "$VERSION_AT" },
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/datasets/{id}/items/from-spans",
    title: "Add the captured requests of spans to a dataset",
    category: "Control plane",
    feature: "experiment_traces",
    body: {
      spans: [{ trace_id: "$TRACE_ID", span_id: "$SPAN_ID" }],
      input: "messages",
      include_output: true,
      dry_run: true,
    },
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/runs/{id}/traces",
    title: "List the traces of a run's items",
    category: "Control plane",
    feature: "experiment_traces",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/runs/{id}/evaluations",
    title: "List a run's evaluations again",
    category: "Control plane",
    feature: "experiment_traces",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/runs/{id}/evaluations",
    title: "Judge a past run again with evaluators",
    category: "Control plane",
    feature: "experiment_traces",
    body: { evaluator_ids: ["$EVALUATOR_ID"], dry_run: true },
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/runs/{id}/evaluations/{evaluation}/cancel",
    title: "Stop a run evaluation",
    category: "Control plane",
    feature: "experiment_traces",
  },
  {
    method: "GET",
    path: "/api/v1/admin/models/{id}/experiments",
    title: "List the experiments that use an alias",
    category: "Control plane",
    feature: "experiment_traces",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/suites",
    title: "List regression suites",
    category: "Control plane",
    feature: "regression_suites",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/suites",
    title: "Create a regression suite",
    category: "Control plane",
    feature: "regression_suites",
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
  {
    method: "GET",
    path: "/api/v1/admin/evals/suites/{id}",
    title: "Read a regression suite and its runs",
    category: "Control plane",
    feature: "regression_suites",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/evals/suites/{id}",
    title: "Change a regression suite",
    category: "Control plane",
    feature: "regression_suites",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/evals/suites/{id}",
    title: "Remove a regression suite",
    category: "Control plane",
    feature: "regression_suites",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/suites/{id}/runs",
    title: "Run a regression suite",
    category: "Control plane",
    feature: "regression_suites",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/suite-runs/{run}",
    title: "Read a suite run's verdict",
    category: "Control plane",
    feature: "regression_suites",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/remote-endpoints",
    title: "List remote endpoints",
    category: "Control plane",
    feature: "remote_experiments",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/remote-endpoints",
    title: "Create a remote endpoint",
    category: "Control plane",
    feature: "remote_experiments",
    body: {
      team_id: "$TEAM_ID",
      name: "app",
      url: "https://app.example.com/eval",
      mode: "sync",
      batch_size: 10,
    },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/evals/remote-endpoints/{id}",
    title: "Change a remote endpoint",
    category: "Control plane",
    feature: "remote_experiments",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/evals/remote-endpoints/{id}",
    title: "Remove a remote endpoint",
    category: "Control plane",
    feature: "remote_experiments",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/remote-endpoints/{id}/rotate-secret",
    title: "Rotate a remote endpoint's signing secret",
    category: "Control plane",
    feature: "remote_experiments",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/agent-evals/{id}",
    title: "Read an agent evaluation's scorecard",
    category: "Control plane",
    feature: "agent_evaluations",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/runs/{id}/trials",
    title: "Read a run's trials",
    category: "Control plane",
    feature: "experiment_traces",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/runs/{id}/sessions",
    title: "Read a run's sessions",
    category: "Control plane",
    feature: "experiment_traces",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/summary-settings",
    title: "List the summary alias of each team",
    category: "Control plane",
    feature: "experiment_summaries",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/evals/summary-settings/{team}",
    title: "Choose a team's summary alias",
    category: "Control plane",
    feature: "experiment_summaries",
    body: { model: "chat-default" },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/evals/summary-settings/{team}",
    title: "Remove a team's summary alias",
    category: "Control plane",
    feature: "experiment_summaries",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/compare-summary",
    title: "Summarize compared runs",
    category: "Control plane",
    feature: "experiment_summaries",
    body: { runs: ["$RUN_A", "$RUN_B"], dry_run: true },
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/datasets/{id}/items/from-captures",
    title: "Add captured requests to a dataset",
    category: "Control plane",
    feature: "evals",
    body: { request_ids: ["$REQUEST_ID"], include_output: true },
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/evaluators",
    title: "List evaluators",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/evaluators",
    title: "Create an LLM-as-judge evaluator",
    category: "Control plane",
    feature: "evals",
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
  {
    method: "POST",
    path: "/api/v1/admin/evals/evaluators/test",
    title: "Test a judge on one sample",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/scores",
    title: "List scores",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evaluations",
    query: "limit=50&scope=span",
    title: "List evaluation results",
    category: "Control plane",
    feature: "evaluation_results",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evaluations",
    title: "Record a reviewer's evaluation result",
    category: "Control plane",
    feature: "evaluation_results",
    body: {
      team_id: "platform",
      name: "tone",
      string_value: "good",
      request_id: "$REQUEST_ID",
    },
  },
  {
    method: "GET",
    path: "/api/v1/admin/evaluations/backfill",
    title: "Migration of older scores to evaluation results",
    category: "Control plane",
    feature: "evaluation_results",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evaluations/backfill",
    title: "Migrate one batch of older scores now",
    category: "Control plane",
    feature: "evaluation_results",
  },
  {
    method: "GET",
    path: "/api/v1/admin/usage/origin-backfill",
    title: "Backfill of the request log's origin",
    category: "Control plane",
    feature: "evaluation_tracing",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evaluations/{id}",
    title: "Read one evaluation result",
    category: "Control plane",
    feature: "evaluation_results",
  },
  {
    method: "PATCH",
    path: "/api/v1/admin/evaluations/{id}",
    title: "Edit an evaluation result (keeps a revision)",
    category: "Control plane",
    feature: "evaluation_results",
    body: { value: 0.5, assessment: "fail", reason: "too generous" },
  },
  {
    method: "GET",
    path: "/api/v1/admin/evaluations/{id}/revisions",
    title: "Earlier values of an evaluation result",
    category: "Control plane",
    feature: "evaluation_results",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/score-configs",
    title: "Create a score config",
    category: "Control plane",
    feature: "evals",
    body: {
      team_id: "platform",
      name: "helpfulness",
      data_type: "numeric",
      min: 0,
      max: 5,
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/evals/datasets/{id}/items/{item}",
    title: "Archive a dataset item",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/datasets/{id}",
    title: "Dataset items, optionally at an instant (as_of)",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/evals/evaluators/{id}",
    title: "Update an evaluator (new version)",
    category: "Control plane",
    feature: "evals",
    body: {
      team_id: "platform",
      name: "correct",
      judge_model: "$MODEL",
      prompt: "Reference {{expected}}. Answer {{output}}. Same city?",
      output: { data_type: "boolean" },
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/evals/evaluators/{id}",
    title: "Delete an evaluator",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/score-configs",
    title: "List score configs",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/evals/score-configs/{id}",
    title: "Archive a score config",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "PATCH",
    path: "/api/v1/admin/evals/score-configs/{id}",
    title: "Edit the description or unarchive a score config",
    category: "Control plane",
    feature: "evals",
    body: { description: "How useful the answer was, 0 to 5", archived: false },
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/scores",
    title: "Annotate a request or session",
    category: "Control plane",
    feature: "evals",
    body: {
      team_id: "platform",
      name: "helpfulness",
      value: 4,
      target: { type: "request", id: "$REQUEST_ID" },
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/evals/scores/{id}",
    title: "Delete a score",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/comments",
    title: "List the comments of a target",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/comments",
    title: "Comment on a request, session, run item or prompt",
    category: "Control plane",
    feature: "evals",
    body: {
      team_id: "platform",
      target_type: "request",
      target_id: "$REQUEST_ID",
      content: "The answer is right; the tone is curt.",
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/evals/comments/{id}",
    title: "Delete your comment",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/mentionable",
    title: "List who can be mentioned on a team's comments",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/mentions",
    title: "List the comments that mention you",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/mentions/read",
    title: "Mark your mentions read",
    category: "Control plane",
    feature: "evals",
    body: { comment_ids: [] },
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/runs/{id}/cancel",
    title: "Cancel a run",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/content-capture",
    title: "Content capture policies, reader grants and key status",
    category: "Control plane",
    feature: "content_capture",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/content-capture/policies/{team}",
    title: "Set a team content capture policy",
    category: "Control plane",
    feature: "content_capture",
    body: { capture: "both", sample_rate: 1, retention_days: 30 },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/content-capture/policies/{team}",
    title: "Remove a team console capture policy",
    category: "Control plane",
    feature: "content_capture",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/content-capture/readers/{user}",
    title: "Grant content:read to a console user",
    category: "Control plane",
    feature: "content_capture",
    body: { all_teams: false, teams: ["team-id"] },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/content-capture/readers/{user}",
    title: "Revoke a content:read grant",
    category: "Control plane",
    feature: "content_capture",
  },
  {
    method: "GET",
    path: "/api/v1/admin/content-captures",
    query: "request_id=REQUEST_ID",
    title: "Captured records of a request (metadata only)",
    category: "Control plane",
    feature: "content_capture",
  },
  {
    method: "POST",
    path: "/api/v1/admin/content-captures/{id}/reveal",
    title:
      "Reveal captured content, as far as your permissions cover it (audited)",
    category: "Control plane",
    feature: "content_capture",
  },
  {
    method: "POST",
    path: "/api/v1/admin/content-captures/{id}/media/{media}",
    title: "Read one captured image or audio (audited)",
    category: "Control plane",
    feature: "content_capture_media",
  },
  {
    method: "GET",
    path: "/api/v1/admin/content-access",
    title: "What this session reads of captured content",
    category: "Control plane",
    feature: "content_capture",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/content-captures/{id}",
    title: "Delete one captured record",
    category: "Control plane",
    feature: "content_capture",
  },
  {
    method: "POST",
    path: "/api/v1/admin/content-captures/delete",
    title: "Delete a team's captured records",
    category: "Control plane",
    feature: "content_capture",
    body: { team: "team-id", before: "2026-01-01T00:00:00Z" },
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/capture-policies",
    title: "List capture policies",
    category: "Control plane",
    feature: "eval_capture",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/evals/capture-policies/{team}",
    title: "Set a team capture policy",
    category: "Control plane",
    feature: "eval_capture",
    body: { enabled: true, sample_rate: 0.1, retention_days: 14 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/captures",
    title: "List captured requests",
    category: "Control plane",
    feature: "eval_capture",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/captures/{request}",
    title: "Read a captured request",
    category: "Control plane",
    feature: "eval_capture",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/queues",
    title: "List annotation queues",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/queues",
    title: "Create an annotation queue",
    category: "Control plane",
    feature: "evals",
    body: {
      team_id: "platform",
      name: "review",
      description: "Check tone and facts",
      score_names: ["helpfulness"],
      assignees: ["$USER_ID"],
    },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/evals/queues/{id}",
    title: "Edit an annotation queue",
    category: "Control plane",
    feature: "evals",
    body: {
      name: "review",
      description: "Check tone and facts",
      score_names: ["helpfulness"],
      assignees: [],
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/evals/queues/{id}",
    title: "Delete an annotation queue",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/queues/{id}/items",
    title: "List queue items",
    category: "Control plane",
    feature: "evals",
    query: "status=pending",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/queues/{id}/items",
    title: "Add targets to a queue",
    category: "Control plane",
    feature: "evals",
    body: {
      targets: [
        { type: "request", id: "$REQUEST_ID" },
        { type: "session", id: "$SESSION_ID" },
      ],
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/evals/queues/{id}/items",
    title: "Remove a pending queue item",
    category: "Control plane",
    feature: "evals",
    query: "target_type=request&target_id=$REQUEST_ID",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/queues/{id}/next",
    title: "Lock the next item to review",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/queues/{id}/complete",
    title: "Score and complete an item",
    category: "Control plane",
    feature: "evals",
    body: {
      target_type: "request",
      target_id: "$REQUEST_ID",
      scores: [{ name: "helpfulness", value: 4 }],
    },
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/queues/{id}/open",
    title: "Open a named item to review",
    category: "Control plane",
    feature: "evals",
    body: { target_type: "trace", target_id: "$TRACE_ID" },
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/queues/{id}/skip",
    title: "Skip an item",
    category: "Control plane",
    feature: "review_multi_annotator",
    body: { target_type: "request", target_id: "$REQUEST_ID" },
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/queues/{id}/draft",
    title: "Save the draft of a review",
    category: "Control plane",
    feature: "review_multi_annotator",
    body: {
      target_type: "request",
      target_id: "$REQUEST_ID",
      answers: [{ name: "helpfulness", value: 4 }],
    },
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/queues/{id}/assign",
    title: "Assign items to reviewers",
    category: "Control plane",
    feature: "review_multi_annotator",
    body: {
      targets: [{ type: "request", id: "$REQUEST_ID" }],
      assignees: ["$USER_ID"],
    },
  },
  {
    method: "POST",
    path: "/api/v1/admin/evals/queues/{id}/final",
    title: "Settle the final value of a field",
    category: "Control plane",
    feature: "review_multi_annotator",
    body: {
      target_type: "request",
      target_id: "$REQUEST_ID",
      name: "helpfulness",
      value: 4,
    },
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/queues/{id}/export",
    title: "Export a queue with its reviews",
    category: "Control plane",
    feature: "review_multi_annotator",
    query: "format=csv",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/review/my-items",
    title: "Items assigned to me",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/review/settings",
    title: "Effective review settings",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/calibration",
    title: "Calibrate judges against reviewers",
    category: "Control plane",
    feature: "review_multi_annotator",
    query: "team_id=$TEAM_ID&label=helpfulness",
  },
  {
    method: "GET",
    path: "/api/v1/admin/automations",
    title: "List review automations",
    category: "Control plane",
    feature: "review_automations",
  },
  {
    method: "POST",
    path: "/api/v1/admin/automations",
    title: "Create a review automation",
    category: "Control plane",
    feature: "review_automations",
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
  {
    method: "GET",
    path: "/api/v1/admin/automations/{id}",
    title: "Read a review automation",
    category: "Control plane",
    feature: "review_automations",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/automations/{id}",
    title: "Change a review automation",
    category: "Control plane",
    feature: "review_automations",
    body: {
      name: "failed helpfulness",
      query: "evaluation.helpfulness.assessment:fail",
      max_items: 2000,
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/automations/{id}",
    title: "Delete a review automation",
    category: "Control plane",
    feature: "review_automations",
  },
  {
    method: "POST",
    path: "/api/v1/admin/automations/{id}/pause",
    title: "Pause a review automation",
    category: "Control plane",
    feature: "review_automations",
  },
  {
    method: "POST",
    path: "/api/v1/admin/automations/{id}/resume",
    title: "Resume a review automation",
    category: "Control plane",
    feature: "review_automations",
  },
  {
    method: "POST",
    path: "/api/v1/admin/automations/{id}/run",
    title: "Sweep a review automation now",
    category: "Control plane",
    feature: "review_automations",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/agreement",
    title: "Agreement between two scores",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/compare",
    title: "Compare experiment runs",
    category: "Control plane",
    feature: "evals",
    query: "runs=$RUN_A,$RUN_B&filter=regressed",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/score-analytics",
    title: "Score analytics",
    category: "Control plane",
    feature: "evals",
    query: "team_id=$TEAM_ID&name=helpfulness",
  },
  {
    method: "GET",
    path: "/api/v1/admin/evals/evaluator-templates",
    title: "Evaluator templates",
    category: "Control plane",
    feature: "evals",
  },
  {
    method: "GET",
    path: "/api/v1/admin/batches",
    title: "List batches of all visible teams",
    category: "Control plane",
    feature: "batches",
  },
  {
    method: "POST",
    path: "/api/v1/admin/batches/{id}/cancel",
    title: "Cancel a batch",
    category: "Control plane",
    feature: "batches",
  },
  {
    method: "GET",
    path: "/api/v1/admin/fine-tuning/jobs",
    title: "List fine-tuning jobs of all visible teams",
    category: "Control plane",
    feature: "fine_tuning",
  },
  {
    method: "POST",
    path: "/api/v1/admin/fine-tuning/jobs/{id}/cancel",
    title: "Cancel a fine-tuning job",
    category: "Control plane",
    feature: "fine_tuning",
  },
  {
    method: "GET",
    path: "/api/v1/admin/containers",
    title: "List containers of all visible teams",
    category: "Control plane",
    feature: "containers",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/containers/{id}",
    title: "Delete a container",
    category: "Control plane",
    feature: "containers",
  },
  {
    method: "GET",
    path: "/api/v1/admin/agents",
    title: "List agents",
    category: "Control plane",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/agents/{agent_id}",
    title: "Create or override an agent",
    category: "Control plane",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/agents/{agent_id}",
    title: "Remove an agent or revert it to YAML",
    category: "Control plane",
  },
  {
    method: "POST",
    path: "/api/v1/admin/agents/{agent_id}/kill_switch",
    title: "Disable or re-enable an agent",
    category: "Control plane",
  },
  {
    method: "POST",
    path: "/api/v1/admin/agents/{agent_id}/test",
    title: "Test an agent connection now",
    category: "Control plane",
  },
  {
    method: "POST",
    path: "/v1/ocr",
    title: "OCR a document or image",
    category: "Inference",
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
  {
    method: "GET",
    path: "/v1/model/info",
    title: "Model info with prices and context",
    category: "Inference",
    scope: "route:models",
    feature: "model_info",
  },
  {
    method: "GET",
    path: "/v1/realtime",
    title: "Realtime session (WebSocket upgrade)",
    category: "Inference",
    scope: "route:realtime",
    feature: "realtime",
  },
  {
    method: "POST",
    path: "/v1/realtime/client_secrets",
    title: "Issue an ephemeral realtime token for a browser",
    category: "Inference",
    scope: "route:realtime",
    feature: "realtime_client_secrets",
    body: {
      expires_after: { anchor: "created_at", seconds: 600 },
      session: { type: "realtime", model: "$MODEL" },
    },
  },
  {
    method: "GET",
    path: "/v1/agents",
    title: "List agents this key may invoke",
    category: "Inference",
    scope: "agents:invoke",
  },
  {
    method: "POST",
    path: "/a2a/{agent_id}",
    title: "Invoke an A2A agent (JSON-RPC)",
    category: "Inference",
    scope: "agents:invoke",
    feature: "a2a_agents",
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
  {
    method: "POST",
    path: "/ag-ui/{agent_id}",
    title: "Run an AG-UI agent (event stream)",
    category: "Inference",
    scope: "agents:invoke",
    feature: "ag_ui_agents",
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
  {
    method: "GET",
    path: "/a2a/{agent_id}/.well-known/agent-card.json",
    title: "Agent card through the gateway",
    category: "Inference",
    scope: "agents:invoke",
    feature: "a2a_agents",
  },
  {
    method: "GET",
    path: "/a2a/{agent_id}/.well-known/agent.json",
    title: "Agent card (legacy path)",
    category: "Inference",
    scope: "agents:invoke",
    feature: "a2a_agents",
  },
  {
    method: "GET",
    path: "/api/v1/admin/panic",
    title: "Emergency stop state",
    category: "Control plane",
  },
  {
    method: "POST",
    path: "/api/v1/admin/panic",
    title: "Engage the emergency stop",
    category: "Control plane",
    feature: "emergency_stop",
    body: { reason: "Provider incident" },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/panic",
    title: "Release the emergency stop",
    category: "Control plane",
  },
  {
    method: "GET",
    path: "/api/v1/admin/provider-presets",
    title: "List provider presets",
    category: "Control plane",
    feature: "provider_presets",
  },
  {
    method: "POST",
    path: "/api/v1/admin/auto-routes/test",
    title: "Test a prompt against an auto-routed alias",
    category: "Control plane",
    feature: "auto_routing",
    body: { model: "auto", text: "Write a Python function that sorts a list" },
  },
  {
    method: "POST",
    path: "/api/v1/admin/auto-routes/tuning/suggest",
    title: "Suggest tuning for an auto-routed alias from its logged prompts",
    category: "Control plane",
    feature: "auto_route_tuning",
    body: { model: "auto", limit: 200 },
  },
  {
    method: "POST",
    path: "/api/v1/admin/auto-routes/tuning/replay",
    title: "Replay logged prompts of an auto-routed alias under a draft",
    category: "Control plane",
    feature: "auto_route_tuning",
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
  {
    method: "GET",
    path: "/api/v1/admin/vector-stores",
    title: "List vector stores and limits",
    category: "Control plane",
    feature: "vector_stores",
  },
  {
    method: "POST",
    path: "/api/v1/admin/vector-stores",
    title: "Create vector store for a team",
    category: "Control plane",
    feature: "vector_stores",
    body: { team: "platform", name: "Runbooks", embedding_model: "$MODEL" },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/vector-stores/{id}/sharing",
    title: "Share vector store with teams (read-only)",
    category: "Control plane",
    feature: "vector_stores",
    body: { shared_with: ["support"], version: 0 },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/vector-stores/{id}",
    title: "Delete vector store",
    category: "Control plane",
    feature: "vector_stores",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/vector-stores/{id}/documents",
    title: "List vector store documents",
    category: "Control plane",
    feature: "vector_stores",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/vector-stores/{id}/documents/{doc_id}",
    title: "Delete vector store document",
    category: "Control plane",
    feature: "vector_stores",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/managed-servers",
    title: "List console-managed MCP servers",
    category: "Control plane",
    feature: "mcp_connect",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mcp/managed-servers",
    title: "Add a remote MCP server (draft)",
    category: "Control plane",
    feature: "mcp_connect",
    body: {
      id: "docs",
      name: "Docs",
      endpoint_url: "https://mcp.example.com/mcp",
      auth: "none",
    },
  },
  {
    method: "POST",
    path: "/api/v1/admin/mcp/managed-servers/import",
    title: "Import mcp.json as drafts",
    category: "Control plane",
    feature: "mcp_connect",
    body: {
      mcpServers: { docs: { url: "https://mcp.example.com/mcp" } },
    },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/mcp/managed-servers/{id}",
    title: "Edit managed MCP server (new endpoint returns to draft)",
    category: "Control plane",
    feature: "mcp_connect",
    body: {
      id: "docs",
      name: "Docs",
      endpoint_url: "https://mcp.example.com/mcp",
      auth: "none",
      version: 0,
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/mcp/managed-servers/{id}",
    title: "Delete managed MCP server (not while active)",
    category: "Control plane",
    feature: "mcp_connect",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/executions",
    title: "List MCP execution audit records (metadata only)",
    category: "Control plane",
    feature: "mcp_execution_audit",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/managed-servers/{id}/snapshots",
    title: "List a server's discovery snapshots with provenance",
    category: "Control plane",
    feature: "mcp_discovery_history",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/managed-servers/{id}/snapshots/diff",
    title: "Compare two discovery snapshots tool by tool",
    category: "Control plane",
    feature: "mcp_discovery_history",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/managed-servers/{id}/grant-revisions",
    title: "List a server's immutable grant revisions",
    category: "Control plane",
    feature: "mcp_discovery_history",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/submissions",
    title: "List team MCP server submissions",
    category: "Control plane",
    feature: "mcp_submissions",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mcp/submissions",
    title: "Submit an MCP server for review for your team",
    category: "Control plane",
    feature: "mcp_submissions",
    body: {
      id: "team-tools",
      name: "Team tools",
      endpoint_url: "https://mcp.example.com/mcp",
      team_id: "platform",
      notes: "Read-only ticket search for the platform team",
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/mcp/submissions/{id}",
    title: "Withdraw a pending MCP server submission",
    category: "Control plane",
    feature: "mcp_submissions",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/sessions",
    title: "List MCP protocol sessions in your scope",
    category: "Control plane",
    feature: "mcp_session_management",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mcp/sessions/{id}/terminate",
    title: "Terminate an MCP protocol session",
    category: "Control plane",
    feature: "mcp_session_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/oauth/reuse",
    title: "List consented MCP credential reuse bindings",
    category: "Control plane",
    feature: "mcp_credential_reuse",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mcp/servers/{id}/oauth/reuse",
    title: "Consent to reuse a credential grant for this server",
    category: "Control plane",
    feature: "mcp_credential_reuse",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/mcp/servers/{id}/oauth/reuse",
    title: "Revoke a credential reuse binding for this server",
    category: "Control plane",
    feature: "mcp_credential_reuse",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mcp/openapi-sources",
    title: "Import an OpenAPI document as reviewed tools (draft)",
    category: "Control plane",
    feature: "mcp_openapi_tools",
    body: {
      id: "catalog-api",
      name: "Catalog API",
      base_url: "https://api.example.com",
      auth: "none",
      spec: 'openapi: 3.1.0\ninfo: {title: Catalog, version: "1"}\npaths: {}\n',
    },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/mcp/openapi-sources/{id}",
    title: "Edit an OpenAPI source (a new origin or auth returns it to draft)",
    category: "Control plane",
    feature: "mcp_openapi_tools",
    body: {
      id: "catalog-api",
      name: "Catalog API",
      base_url: "https://api.example.com",
      auth: "none",
      spec: 'openapi: 3.1.0\ninfo: {title: Catalog, version: "1"}\npaths: {}\n',
      version: 0,
    },
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/openapi-sources/{id}/snapshots/{snapshot}",
    title: "Read a generated tool snapshot for review",
    category: "Control plane",
    feature: "mcp_openapi_tools",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mcp/managed-servers/{id}/test",
    title: "Test and record a tool snapshot",
    category: "Control plane",
    feature: "mcp_connect",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/apps/settings",
    title: "MCP Apps: effective content policy and sources",
    category: "Control plane",
    feature: "mcp_apps",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/mcp/apps/settings",
    title: "MCP Apps: replace the content policy",
    category: "Control plane",
    feature: "mcp_apps",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/mcp/apps/settings",
    title: "MCP Apps: revert to the YAML block",
    category: "Control plane",
    feature: "mcp_apps",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/artifacts",
    query: "view=mine",
    title: "Artifacts: the pages I may open",
    category: "Control plane",
    feature: "artifacts",
  },
  {
    method: "GET",
    path: "/api/v1/admin/artifacts/{id}",
    title: "Artifacts: one page's metadata",
    category: "Control plane",
    feature: "artifacts",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/artifacts/{id}",
    title: "Artifacts: delete a page",
    category: "Control plane",
    feature: "artifacts",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/artifacts/{id}/sharing",
    title: "Artifacts: share a page",
    category: "Control plane",
    feature: "artifacts",
    body: { visibility: "team", add_users: ["ana@example.com"] },
  },
  {
    method: "GET",
    path: "/api/v1/admin/artifacts/settings",
    title: "Artifacts: effective policy, storage and sources",
    category: "Control plane",
    feature: "artifacts",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/artifacts/settings",
    title: "Artifacts: replace the policy",
    category: "Control plane",
    feature: "artifacts",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/artifacts/settings",
    title: "Artifacts: revert to the YAML block",
    category: "Control plane",
    feature: "artifacts",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/artifacts/objects",
    title: "Artifacts: objects waiting for deletion, of every store",
    category: "Control plane",
    feature: "artifacts",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/artifacts/objects",
    query: "name=pages/artifacts/art_0123456789abcdef01234567/0a1b2c",
    title: "Artifacts: delete one object of the store configured now",
    category: "Control plane",
    feature: "artifacts",
  },
  {
    method: "POST",
    path: "/api/v1/admin/artifacts/objects/adopt",
    title: "Artifacts: adopt another store's objects once copied",
    category: "Control plane",
    feature: "artifacts",
    body: { store: "0123456789abcdef0123456789abcdef" },
  },
  {
    method: "GET",
    path: "/artifacts/view/{id}",
    title: "Artifacts: open a page in the sandboxed viewer",
    category: "Control plane",
    feature: "artifacts",
  },
  {
    method: "GET",
    path: "/artifacts/public/{token}",
    title: "Artifacts: open a public link",
    category: "Control plane",
    feature: "artifacts",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/api/v1/admin/response-headers/settings",
    title: "Response headers: the block in force and its sources",
    category: "Control plane",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/response-headers/settings",
    title: "Response headers: replace the block",
    category: "Control plane",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/response-headers/settings",
    title: "Response headers: revert to the YAML block",
    category: "Control plane",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/management-mcp/settings",
    title: "Management MCP: effective policy, tools and sources",
    category: "Control plane",
    feature: "management_mcp",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/management-mcp/settings",
    title: "Management MCP: replace the policy",
    category: "Control plane",
    feature: "management_mcp",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/management-mcp/settings",
    title: "Management MCP: revert to the YAML block",
    category: "Control plane",
    feature: "management_mcp",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/management-mcp/proposals",
    title: "Management MCP: my pending proposals",
    category: "Control plane",
    feature: "management_mcp",
  },
  {
    method: "POST",
    path: "/api/v1/admin/management-mcp/proposals/{id}/confirm",
    title: "Confirm a change my management MCP key proposed",
    category: "Control plane",
    feature: "management_mcp",
  },
  {
    method: "POST",
    path: "/api/v1/admin/management-mcp/proposals/{id}/cancel",
    title: "Cancel a change my management MCP key proposed",
    category: "Control plane",
    feature: "management_mcp",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mcp/managed-servers/{id}/approve",
    title: "Approve snapshot tools for explicit teams",
    category: "Control plane",
    feature: "mcp_connect",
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
  {
    method: "POST",
    path: "/api/v1/admin/mcp/managed-servers/{id}/reject",
    title: "Reject managed MCP server",
    category: "Control plane",
    feature: "mcp_connect",
    body: { version: 0, notes: "reason" },
  },
  {
    method: "POST",
    path: "/api/v1/admin/mcp/managed-servers/{id}/disable",
    title: "Disable managed MCP server",
    category: "Control plane",
    feature: "mcp_connect",
    body: { version: 0, notes: "reason" },
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/oauth/connections",
    title: "My per-user MCP OAuth connections",
    category: "Control plane",
    feature: "mcp_user_oauth",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/user-credentials",
    title: "My static MCP credentials (metadata only)",
    category: "Control plane",
    feature: "mcp_user_static_credentials",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/mcp/servers/{id}/user-credential",
    title: "Store or rotate my static MCP credential",
    category: "Control plane",
    feature: "mcp_user_static_credentials",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/mcp/servers/{id}/user-credential",
    title: "Delete my static MCP credential",
    category: "Control plane",
    feature: "mcp_user_static_credentials",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mcp/servers/{id}/oauth/connect",
    title: "Start connecting my account (returns authorize_url)",
    category: "Control plane",
    feature: "mcp_user_oauth",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/oauth/callback",
    title: "OAuth callback (browser redirect from the provider)",
    category: "Control plane",
    feature: "mcp_user_oauth",
    publicAuth: true,
    query: "state=$STATE&code=$CODE",
  },
  {
    method: "GET",
    path: "/mcp/oauth/client-metadata.json",
    title: "OAuth client metadata document (fetched by authorization servers)",
    category: "Control plane",
    feature: "mcp_user_oauth",
    publicAuth: true,
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/mcp/servers/{id}/oauth",
    title: "Disconnect my account (revokes at the provider)",
    category: "Control plane",
    feature: "mcp_user_oauth",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/servers/{id}/credentials",
    title: "Teams with their own MCP credential (BYOK)",
    category: "Control plane",
    feature: "mcp_team_credentials",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/mcp/servers/{id}/credentials/{team}",
    title: "Set a team's MCP credential",
    category: "Control plane",
    feature: "mcp_team_credentials",
    body: { credential: "$MCP_TEAM_CREDENTIAL" },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/mcp/servers/{id}/credentials/{team}",
    title: "Remove a team's MCP credential",
    category: "Control plane",
    feature: "mcp_team_credentials",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/catalog",
    title: "Browse the official MCP Registry",
    category: "Control plane",
    feature: "mcp_catalog",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/health",
    title: "List cached MCP health check results",
    category: "Control plane",
    feature: "mcp_health_checks",
  },
  {
    method: "POST",
    path: "/api/v1/admin/mcp/servers/{id}/health",
    title: "Run an MCP reachability and tool discovery check",
    category: "Control plane",
    feature: "mcp_health_checks",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/boot-servers/{id}/snapshots",
    title: "List discovery snapshots of a YAML MCP server",
    category: "Control plane",
    feature: "mcp_boot_discovery_history",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/boot-servers/{id}/snapshots/diff",
    title: "Compare two discovery snapshots of a YAML MCP server",
    category: "Control plane",
    feature: "mcp_boot_discovery_history",
  },
  {
    method: "GET",
    path: "/api/v1/admin/mcp/scheduled-health",
    title: "List scheduled MCP health checks and their last results",
    category: "Control plane",
    feature: "mcp_scheduled_health",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/mcp/servers/{id}/scheduled-health",
    title: "Opt an MCP server in or out of scheduled health checks",
    category: "Control plane",
    feature: "mcp_scheduled_health",
  },
  {
    method: "GET",
    path: "/api/v1/admin/teams",
    title: "List teams",
    category: "Control plane",
    feature: "team_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/catalog/models",
    query: "source=openrouter",
    title: "Discover provider models",
    category: "Control plane",
    feature: "external_model_catalog",
  },
  {
    method: "POST",
    path: "/api/v1/admin/teams",
    title: "Create team",
    category: "Control plane",
    feature: "team_management",
    body: { name: "Example team" },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/teams/{id}",
    title: "Rename team without changing its ID",
    category: "Control plane",
    feature: "team_management",
    body: { name: "Platform engineering", version: 0 },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/teams/{id}",
    title: "Delete team and revoke its keys",
    category: "Control plane",
    feature: "team_deletion",
  },
  {
    method: "GET",
    path: "/api/v1/admin/organizations",
    title: "List organizations and their model ceilings",
    category: "Control plane",
    feature: "organizations",
  },
  {
    method: "GET",
    path: "/api/v1/admin/organization",
    title:
      "Read own organization, tenant ceilings and teams (organization admin)",
    category: "Control plane",
    feature: "organization_admins",
  },
  {
    method: "GET",
    path: "/api/v1/admin/organizations/{id}/model-aliases",
    title: "List an organization's model aliases",
    category: "Control plane",
    feature: "organization_model_aliases",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/organizations/{id}/model-aliases/{alias}",
    title: "Create or replace an organization model alias",
    category: "Control plane",
    feature: "organization_model_aliases",
    body: { alias_of: "$MODEL" },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/organizations/{id}/model-aliases/{alias}",
    title: "Delete an organization model alias",
    category: "Control plane",
    feature: "organization_model_aliases",
    body: { version: 1 },
  },
  {
    method: "POST",
    path: "/api/v1/admin/organizations",
    title: "Create organization (omit allowed_models for no ceiling)",
    category: "Control plane",
    feature: "organization_management",
    body: { name: "Acme", allowed_models: ["$MODEL"] },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/organizations/{id}",
    title: "Rename organization and set its model ceiling",
    category: "Control plane",
    feature: "organization_management",
    body: { name: "Acme", allowed_models: ["$MODEL"], version: 0 },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/organizations/{id}",
    title: "Delete empty organization",
    category: "Control plane",
    feature: "organization_management",
    body: { version: 0 },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/teams/{id}/organization",
    title: "Move team to another organization",
    category: "Control plane",
    feature: "organization_management",
    body: { organization_id: "org_default", version: 0 },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/teams/{id}/policy",
    title: "Set team model and route policy",
    category: "Control plane",
    feature: "team_policy_management",
    body: {
      version: 0,
      allowed_models: ["$MODEL"],
      scopes: ["route:models", "route:chat"],
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/teams/{id}/policy",
    title: "Revert team policy to YAML or default deny",
    category: "Control plane",
    feature: "team_policy_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/keys",
    title: "List API keys",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/features/{id}",
    title: "Set runtime feature override",
    category: "Control plane",
    feature: "feature_management",
    body: { version: 0, enabled: false },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/rate-policies/{id}",
    title: "Create or update a request admission policy",
    category: "Control plane",
    feature: "rate_policy_management",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/rate-policies/{id}",
    title: "Delete or revert a request admission policy",
    category: "Control plane",
    feature: "rate_policy_management",
    body: { version: 0 },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/features/{id}",
    title: "Revert feature to YAML",
    category: "Control plane",
    feature: "feature_management",
    body: { version: 0 },
  },
  {
    method: "POST",
    path: "/api/v1/admin/keys",
    title: "Create API key",
    category: "Control plane",
    feature: "identity_management",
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
  {
    method: "POST",
    path: "/api/v1/admin/keys/{id}/revoke",
    title: "Revoke API key",
    category: "Control plane",
    feature: "identity_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/access-groups",
    title: "List reusable model access groups",
    category: "Control plane",
    feature: "access_groups",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/access-groups/{id}",
    title: "Create or edit an access group",
    category: "Control plane",
    feature: "access_group_management",
    body: {
      version: 0,
      group: { id: "chat-models", name: "Chat models", models: ["$MODEL"] },
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/access-groups/{id}",
    title: "Revert or remove an access group",
    category: "Control plane",
    feature: "access_group_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/invitations",
    query: "status=pending",
    title: "List console user invitations",
    category: "Control plane",
    feature: "user_invitations",
  },
  {
    method: "POST",
    path: "/api/v1/admin/invitations",
    title: "Invite a console user (single-use link)",
    category: "Control plane",
    feature: "user_invitations",
    body: {
      name: "Alice Example",
      role: "team_viewer",
      team_ids: ["$TEAM_ID"],
      expires_in_hours: 72,
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/invitations/{id}",
    title: "Revoke a pending invitation",
    category: "Control plane",
    feature: "user_invitations",
  },
  {
    method: "GET",
    path: "/api/v1/admin/idp-team-sync",
    title: "Read the IdP group to team mapping",
    category: "Control plane",
    feature: "idp_team_sync",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/idp-team-sync",
    title: "Save the IdP group to team mapping",
    category: "Control plane",
    feature: "idp_team_sync",
    body: {
      version: 0,
      source: "login",
      oidc_groups_claim: "groups",
      saml_groups_attribute: "groups",
      mappings: [{ group: "gateway-engineering", team: "$TEAM_ID" }],
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/idp-team-sync",
    title: "Revert the IdP group to team mapping to YAML",
    category: "Control plane",
    feature: "idp_team_sync",
    body: { version: 1 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/invitation-email",
    title: "Read the invitation e-mail settings",
    category: "Control plane",
    feature: "invitation_email",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/invitation-email",
    title: "Save the invitation e-mail (SMTP) settings",
    category: "Control plane",
    feature: "invitation_email",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/invitation-email",
    title: "Revert the invitation e-mail settings to YAML",
    category: "Control plane",
    feature: "invitation_email",
    body: { version: 1 },
  },
  {
    method: "POST",
    path: "/api/v1/admin/invitation-email/test",
    title: "Send a test invitation e-mail",
    category: "Control plane",
    feature: "invitation_email",
    body: { to: "ops@example.com" },
  },
  {
    method: "POST",
    path: "/api/v1/admin/invitations/accept",
    title: "Accept an invitation (invitee)",
    category: "Control plane",
    feature: "user_invitations",
    publicAuth: true,
    body: { token: "$INVITATION_TOKEN" },
  },
  {
    method: "POST",
    path: "/api/v1/admin/users/bulk",
    title: "Preview or apply a bulk user import as invitations",
    category: "Control plane",
    feature: "user_bulk_management",
    body: {
      dry_run: true,
      expires_in_hours: 72,
      rows: [
        { name: "Alice Example", role: "team_viewer", team_ids: ["$TEAM_ID"] },
      ],
    },
  },
  {
    method: "GET",
    path: "/api/v1/admin/cache-backend",
    title: "Effective response cache backend",
    category: "Control plane",
    feature: "cache_backend_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/cache-backend",
    title: "Switch the response cache backend at runtime",
    category: "Control plane",
    feature: "cache_backend_management",
    body: {
      version: 0,
      backend: "redis",
      namespace: "gateway_production",
      url: "$CACHE_REDIS_URL",
      tls_enabled: true,
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/cache-backend",
    title: "Revert the cache backend to the YAML base",
    category: "Control plane",
    feature: "cache_backend_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/sessions/{id}",
    title: "Summary of one client-declared session",
    category: "Control plane",
    feature: "session_tracking",
  },
  {
    method: "GET",
    path: "/api/v1/admin/analytics/rollups",
    query: "from=2026-10-01&to=2026-10-25",
    title: "Daily usage rollups with missing days",
    category: "Control plane",
    feature: "analytics_rollups",
  },
  {
    method: "GET",
    path: "/api/v1/admin/analytics-store",
    title: "Analytics store engine, state, purposes and copy lag",
    category: "Control plane",
    feature: "usage_analytics",
  },
  {
    method: "GET",
    path: "/api/v1/admin/analytics/stages",
    query: "from=2026-11-16T00:00:00Z&to=2026-11-17T00:00:00Z",
    title: "Request counts and coverage per stage",
    category: "Control plane",
    feature: "stage_denominators",
  },
  {
    method: "POST",
    path: "/api/v1/admin/analytics/rollups/rebuild",
    query: "from=2026-10-01&to=2026-10-25",
    title: "Rebuild daily rollups for a range",
    category: "Control plane",
    feature: "analytics_rollups",
  },
  {
    method: "GET",
    path: "/api/v1/admin/recycle-bin",
    query: "kind=key&limit=50",
    title: "Deleted keys, teams and workloads (read-only)",
    category: "Control plane",
    feature: "recycle_bin",
  },
  {
    method: "GET",
    path: "/api/v1/admin/guardrails",
    title: "Guardrails and built-in detectors",
    category: "Control plane",
    feature: "guardrails",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/guardrails/{id}",
    title: "Create or update a guardrail",
    category: "Control plane",
    feature: "guardrail_management",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/guardrails/{id}",
    title: "Remove or revert a guardrail",
    category: "Control plane",
    feature: "guardrail_management",
    body: { version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/guardrail-policies",
    title: "Guardrail policies and templates",
    category: "Control plane",
    feature: "guardrail_policies",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/guardrail-policies/{id}",
    title: "Create or replace a guardrail policy",
    category: "Control plane",
    feature: "guardrail_policies",
    body: {
      version: 0,
      policy: { id: "strict", name: "Strict", guardrails: [], teams: ["*"] },
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/guardrail-policies/{id}",
    title: "Remove a guardrail policy",
    category: "Control plane",
    feature: "guardrail_policies",
    body: { version: 0 },
  },
  {
    method: "POST",
    path: "/api/v1/admin/guardrail-policies/simulate",
    title: "Simulate which guardrails a request meets",
    category: "Control plane",
    feature: "guardrail_policies",
    body: { team: "platform", model: "gpt-4o-mini" },
  },
  {
    method: "POST",
    path: "/api/v1/admin/guardrail-policies/templates/{id}/apply",
    title: "Apply a guardrail policy template",
    category: "Control plane",
    feature: "guardrail_policies",
    body: { version: 0, teams: ["*"] },
  },
  {
    method: "GET",
    path: "/api/v1/admin/guardrails/catalog",
    title: "Guardrail catalog with measured precision and recall",
    category: "Control plane",
    feature: "guardrails",
  },
  {
    method: "GET",
    path: "/api/v1/admin/guardrails/datasets",
    title: "Labeled guardrail test cases",
    category: "Control plane",
    feature: "guardrails",
  },
  {
    method: "POST",
    path: "/api/v1/admin/guardrails/{id}/evaluate",
    title: "Evaluate a configured guardrail against the datasets",
    category: "Control plane",
    feature: "guardrails",
    body: { frameworks: ["Prompt injection"] },
  },
  {
    method: "POST",
    path: "/api/v1/admin/guardrails/test",
    title: "Run configured guardrails over a text (compliance)",
    category: "Control plane",
    feature: "guardrail_compliance",
    body: { guardrail_ids: ["pii"], text: "Contact ana@example.com" },
  },
  {
    method: "POST",
    path: "/api/v1/admin/guardrails/simulate",
    title: "Simulate a draft guardrail on sample text",
    category: "Control plane",
    feature: "guardrail_management",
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
  {
    method: "GET",
    path: "/api/v1/admin/alerts",
    title:
      "Alerts of the alert rules, newest first, within the session's teams and organization",
    category: "Control plane",
    feature: "alert_rules",
  },
  {
    method: "GET",
    path: "/api/v1/admin/alerts/{id}",
    title: "One alert with what matched",
    category: "Control plane",
    feature: "alert_rules",
  },
  {
    method: "POST",
    path: "/api/v1/admin/alerts/{id}/{action}",
    title: "Acknowledge, resolve, mute or unmute an alert",
    category: "Control plane",
    feature: "alert_rules",
    body: { duration: "1h" },
  },
  {
    method: "GET",
    path: "/api/v1/admin/alert-rules",
    title:
      "Alert rules with their last scan, the catalog of fields and built-in rules, and the channels the session may attach",
    category: "Control plane",
    feature: "alert_rules",
  },
  {
    method: "POST",
    path: "/api/v1/admin/alert-rules",
    title: "Create an alert rule",
    category: "Control plane",
    feature: "alert_rules",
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
  {
    method: "POST",
    path: "/api/v1/admin/alert-rules/preview",
    title: "Backtest an unsaved alert rule over the last 24 hours",
    category: "Control plane",
    feature: "alert_rules",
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
  {
    method: "PUT",
    path: "/api/v1/admin/alert-rules/{id}",
    title: "Update a stored alert rule",
    category: "Control plane",
    feature: "alert_rules",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/alert-rules/{id}",
    title:
      "Delete a stored alert rule and resolve its active alerts (?version=)",
    category: "Control plane",
    feature: "alert_rules",
  },
  {
    method: "POST",
    path: "/api/v1/admin/alert-rules/{id}/mute",
    title: "Mute an alert rule's notifications for a duration, or unmute it",
    category: "Control plane",
    feature: "alert_rules",
    body: { duration: "24h" },
  },
  {
    method: "GET",
    path: "/api/v1/admin/evaluation/settings",
    title: "Effective evaluation metrics and monitor settings",
    category: "Control plane",
    feature: "evaluation_monitors",
  },
  {
    method: "GET",
    path: "/api/v1/admin/monitors",
    title: "List evaluation monitors with their state",
    category: "Control plane",
    feature: "evaluation_monitors",
  },
  {
    method: "POST",
    path: "/api/v1/admin/monitors",
    title: "Create an evaluation monitor",
    category: "Control plane",
    feature: "evaluation_monitors",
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
  {
    method: "POST",
    path: "/api/v1/admin/monitors/backtest",
    title: "Replay a monitor over the last days",
    category: "Control plane",
    feature: "evaluation_monitors",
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
  {
    method: "GET",
    path: "/api/v1/admin/monitors/channels",
    title: "Alert channels open to a team's monitors",
    category: "Control plane",
    feature: "evaluation_monitors",
  },
  {
    method: "GET",
    path: "/api/v1/admin/monitors/{id}",
    title: "One monitor with its history, YAML and example payload",
    category: "Control plane",
    feature: "evaluation_monitors",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/monitors/{id}",
    title: "Replace a stored monitor at its version",
    category: "Control plane",
    feature: "evaluation_monitors",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/monitors/{id}",
    title: "Delete a stored monitor",
    category: "Control plane",
    feature: "evaluation_monitors",
  },
  {
    method: "POST",
    path: "/api/v1/admin/monitors/{id}/mute",
    title: "Mute or unmute a monitor's notifications",
    category: "Control plane",
    feature: "evaluation_monitors",
    body: { duration: "1h" },
  },
  {
    method: "POST",
    path: "/api/v1/admin/monitors/{id}/test",
    title: "Queue a test notification of a monitor",
    category: "Control plane",
    feature: "evaluation_monitors",
  },
  {
    method: "GET",
    path: "/api/v1/admin/alert-channels",
    title: "Alert channels with delivery counts (URLs never shown)",
    category: "Control plane",
    feature: "alert_channels",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/alert-channels/{id}",
    title: "Create or update a console alert channel",
    category: "Control plane",
    feature: "alert_channel_management",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/alert-channels/{id}",
    title: "Remove a console alert channel (history kept)",
    category: "Control plane",
    feature: "alert_channel_management",
    body: { version: 0 },
  },
  {
    method: "POST",
    path: "/api/v1/admin/alert-channels/{id}/test",
    title: "Send a test message to an alert channel",
    category: "Control plane",
    feature: "alert_channel_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/alert-deliveries",
    query: "status=failed&limit=50",
    title: "Alert delivery outbox",
    category: "Control plane",
    feature: "alert_channels",
  },
  {
    method: "POST",
    path: "/api/v1/admin/alert-deliveries/{channel}/{alert}/retry",
    title: "Re-queue a failed alert delivery",
    category: "Control plane",
    feature: "alert_channel_management",
  },
  {
    method: "GET",
    path: "/api/v1/admin/local-inference",
    title: "Local inference pools and replica state",
    category: "Control plane",
    feature: "local_inference",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/local-inference",
    title: "Set the local inference pool list",
    category: "Control plane",
    feature: "local_inference",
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
  {
    method: "DELETE",
    path: "/api/v1/admin/local-inference",
    title: "Revert the local inference pools to the gateway YAML",
    category: "Control plane",
    feature: "local_inference",
    body: { version: 0 },
  },
  {
    method: "POST",
    path: "/api/v1/admin/local-inference/pools/{id}/replicas/{replica}/{action}",
    title: "Start, stop or restart one local inference replica",
    category: "Control plane",
    feature: "local_inference",
    body: {},
  },
  {
    method: "GET",
    path: "/api/v1/admin/branding/public",
    title: "Public console branding (pre-login)",
    category: "Control plane",
    feature: "console_branding",
    publicAuth: true,
  },
  {
    method: "GET",
    path: "/api/v1/admin/branding",
    title: "Effective console branding and its source",
    category: "Control plane",
    feature: "branding_management",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/branding",
    title: "Set console branding",
    category: "Control plane",
    feature: "branding_management",
    body: {
      version: 0,
      branding: {
        product_name: "Acme AI",
        accent_color: "#9ca8ff",
        support_url: "https://help.example.com",
      },
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/branding",
    title: "Revert console branding to the declared base",
    category: "Control plane",
    feature: "branding_management",
    body: { version: 0 },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/keys/{id}/owner",
    title: "Bind or clear a key's attribution owner",
    category: "Control plane",
    feature: "identity_ownership",
    body: { owner: { kind: "user", id: "$USER_ID" }, version: 0 },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/keys/{id}/require",
    title: "Set the attribution a key's requests must declare",
    category: "Control plane",
    feature: "attribution_requirements",
    body: { require: { end_user: true, tags: ["project"] }, version: 0 },
  },
  {
    method: "PUT",
    path: "/api/v1/admin/teams/{id}/require",
    title: "Set the attribution every key of a team must declare",
    category: "Control plane",
    feature: "attribution_requirements",
    body: { require: { end_user: true, tags: [] }, version: 0 },
  },
  {
    method: "GET",
    path: "/api/v1/admin/workloads",
    query: "status=active&limit=50",
    title: "List team workloads (non-human owners)",
    category: "Control plane",
    feature: "identity_ownership",
  },
  {
    method: "POST",
    path: "/api/v1/admin/workloads",
    title: "Create a team workload",
    category: "Control plane",
    feature: "identity_ownership",
    body: { team: "$TEAM_ID", name: "Invoice agent", description: "" },
  },
  {
    method: "GET",
    path: "/api/v1/admin/workloads/{id}",
    title: "Inspect a workload and the keys it owns",
    category: "Control plane",
    feature: "identity_ownership",
  },
  {
    method: "PUT",
    path: "/api/v1/admin/workloads/{id}",
    title: "Edit or disable a workload",
    category: "Control plane",
    feature: "identity_ownership",
    body: {
      name: "Invoice agent",
      description: "",
      disabled: false,
      version: 0,
    },
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/workloads/{id}",
    title: "Delete a workload without active keys",
    category: "Control plane",
    feature: "identity_ownership",
  },
  {
    method: "POST",
    path: "/api/v1/admin/workloads/{id}/revoke-keys",
    title: "Kill switch: revoke every managed key a workload owns",
    category: "Control plane",
    feature: "identity_ownership",
  },
  {
    method: "DELETE",
    path: "/api/v1/admin/keys/{id}",
    title: "Delete managed API key",
    category: "Control plane",
    feature: "key_deletion",
  },
];

export function keyRouteScopes(
  config: Config | null,
): { scope: string; label: string; paths: string[] }[] {
  const unique = new Map<string, { label: string; paths: string[] }>();
  for (const endpoint of endpoints) {
    if (
      endpoint.category === "Inference" &&
      (endpoint.scope?.startsWith("route:") ||
        endpoint.scope?.startsWith("vector_store:") ||
        endpoint.scope?.startsWith("scores:") ||
        endpoint.scope?.startsWith("evals:") ||
        endpoint.scope?.startsWith("prompts:") ||
        endpoint.scope?.startsWith("batches:")) &&
      inferenceFlagEnabled(endpoint, config) &&
      (!endpoint.feature || config?.features[endpoint.feature])
    ) {
      const current = unique.get(endpoint.scope) || {
        label: endpoint.title,
        paths: [],
      };
      current.paths.push(endpoint.path);
      unique.set(endpoint.scope, current);
    }
  }
  return [...unique].map(([scope, value]) => ({ scope, ...value }));
}

function inferenceFlagEnabled(
  endpoint: Endpoint,
  config: Config | null,
): boolean {
  if (!endpoint.capability) return true;
  const flag = config?.inference_capability_flags?.[endpoint.capability];
  return Boolean(flag && config?.features[flag]);
}

const quote = (value: string) => `'${value.replaceAll("'", "'\\''")}'`;

// Native console MFA routes have their own examples and states.
const nativeMFAPath = (path: string) =>
  path === "/api/v1/admin/mfa" ||
  path.startsWith("/api/v1/admin/mfa/") ||
  path === "/api/v1/admin/security/local-mfa" ||
  path === "/api/v1/admin/users/{id}/mfa" ||
  path === "/api/v1/admin/users/{id}/mfa/reset";

export function exampleFor(
  endpoint: Endpoint,
  config: Config | null,
  origin: string,
): string {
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
  if (endpoint.path.startsWith("/v1/passthrough/"))
    return passthroughExampleFor(endpoint, config, origin);
  if (endpoint.path === "/api/v1/admin/keys/{id}/source-cidrs")
    return keySourceExampleFor(endpoint, origin);
  if (endpoint.path === "/api/v1/admin/security/managed-key-cache")
    return managedKeyCacheExampleFor(endpoint, origin);
  if (endpoint.path.startsWith("/api/v1/admin/saml/"))
    return samlExampleFor(endpoint, origin);
  if (endpoint.path === "/v1/registry/benchmarks") {
    const profile =
      !config?.features.model_registry_coding_benchmarks &&
      config?.features.model_registry_value_benchmarks
        ? "value"
        : "coding";
    return `BASE_URL=${quote(origin)}\n# Original dataset cohort; profile flags are independent. No inference or token-price estimate.\ncurl --fail-with-body -sS --get "$BASE_URL/v1/registry/benchmarks" --data-urlencode 'profile=${profile}' --data-urlencode 'cohort=terminal_bench_4' --data-urlencode 'limit=50' --data-urlencode 'offset=0'`;
  }
  if (endpoint.path === "/v1/registry/compare")
    return `BASE_URL=${quote(origin)}
: "${"${REGISTRY_MODEL_IDS:?Set one to six unique comma-separated exact IDs from /v1/registry/models}"}"
INCLUDE_GENERAL_ECI="${"${INCLUDE_GENERAL_ECI:-false}"}"
curl --fail-with-body -sS --get "$BASE_URL/v1/registry/compare" --data-urlencode "models=$REGISTRY_MODEL_IDS" --data-urlencode "include_general_eci=$INCLUDE_GENERAL_ECI"`;
  if (endpoint.path === "/v1/registry/providers/{id}")
    return `BASE_URL=${quote(origin)}
: "${"${REGISTRY_PROVIDER_ID:?Set an exact provider ID returned by /v1/registry/providers}"}"
curl --fail-with-body -sS "$BASE_URL/v1/registry/providers/$REGISTRY_PROVIDER_ID?limit=50&offset=0"`;
  if (
    endpoint.path === "/v1/registry/models" &&
    config?.features.model_registry_filters
  )
    return `BASE_URL=${quote(origin)}
curl --fail-with-body -sS "$BASE_URL/v1/registry/models?limit=50&offset=0&input_modalities=text&tools=true&sort=input_price&direction=asc"`;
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
CSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)
VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/model-registry/settings" | jq -er .version)
jq -n --argjson version "$VERSION" ${endpoint.method === "DELETE" ? "'{version:$version}'" : '--argjson metadata "${MODELSDEV_METADATA:-false}" --arg fetch_timeout "${FETCH_TIMEOUT:-30s}" --arg cache_ttl "${CACHE_TTL:-15m}" \'{version:$version,model_registry:{fetch_timeout:$fetch_timeout,cache_ttl:$cache_ttl,sources:{cost_map:true,modelsdev:$metadata}}}\''} | curl --fail-with-body -sS -X ${endpoint.method} -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/model-registry/settings"`;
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
CSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)
VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/model-rankings/settings" | jq -er .version)
jq -n --argjson version "$VERSION" ${endpoint.method === "DELETE" ? "'{version:$version}'" : '--arg fetch_timeout "${FETCH_TIMEOUT:-30s}" --arg cache_ttl "${CACHE_TTL:-15m}" \'{version:$version,model_rankings:{fetch_timeout:$fetch_timeout,cache_ttl:$cache_ttl}}\''} | curl --fail-with-body -sS -X ${endpoint.method} -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/model-rankings/settings"`;
  }
  if (endpoint.path === "/api/v1/admin/pricing/estimate") {
    return `set -eu
BASE_URL=${quote(origin)}
: "${"${GATEWAY_ADMIN_TOKEN:?Set an authorized console token}"}"
: "${"${CATALOG_MODEL_ID:?Choose an exact published model ID}"}"
CATALOG_SOURCE="${"${CATALOG_SOURCE:-openrouter}"}"
COOKIE_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE"' EXIT
CSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -er .csrf_token)
jq -n --arg source "$CATALOG_SOURCE" --arg model "$CATALOG_MODEL_ID" --arg input "${"${INPUT_TOKENS:-1000}"}" --arg output "${"${OUTPUT_TOKENS:-500}"}" --arg requests "${"${REQUESTS_PER_DAY:-1}"}" '{source:$source,model_id:$model,input_tokens:$input,output_tokens:$output,requests_per_day:$requests}' | curl --fail-with-body -sS -X POST -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/pricing/estimate"`;
  }
  if (endpoint.path === "/api/v1/admin/models/{id}/unpublish") {
    return `BASE_URL=${quote(origin)}
: "${"${GATEWAY_ADMIN_TOKEN:?Set GATEWAY_ADMIN_TOKEN}"}"
: "${"${MODEL_ALIAS:?Choose the exact published alias to unpublish}"}"
COOKIE_FILE=$(mktemp)
trap 'rm -f "$COOKIE_FILE"' EXIT
CSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -r .csrf_token)
CONTROL_VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/config" | jq -r .version)
MODEL_PATH=$(printf '%s' "$MODEL_ALIAS" | jq -sRr @uri)
jq -nc --argjson version "$CONTROL_VERSION" '{version:$version}' | curl --fail-with-body -sS -X POST -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/models/$MODEL_PATH/unpublish"`;
  }
  if (endpoint.path === "/api/v1/admin/license") {
    const base = `BASE_URL=${quote(origin)}\n: "${"${GATEWAY_ADMIN_TOKEN:?Set GATEWAY_ADMIN_TOKEN}"}"\nCOOKIE_FILE=$(mktemp)\ntrap 'rm -f "$COOKIE_FILE"' EXIT\nCSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -r .csrf_token)`;
    const read = `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/license"`;
    if (endpoint.method === "GET") return `${base}\n${read}`;
    const current = `CONTROL_VERSION=$(${read} | jq -r .version)`;
    const payload =
      endpoint.method === "PUT"
        ? `: "${"${LICENSE_FILE:?Set LICENSE_FILE to the vendor-issued license file}"}"\njq -Rs --argjson version "$CONTROL_VERSION" '{version:$version,key:rtrimstr("\\n")}' "$LICENSE_FILE"`
        : `jq -nc --argjson version "$CONTROL_VERSION" '{version:$version}'`;
    return `${base}\n${current}\n${payload} | curl --fail-with-body -sS -X ${endpoint.method} -b "$COOKIE_FILE" -H "X-CSRF-Token: $CSRF_TOKEN" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/license"`;
  }
  if (
    endpoint.path.startsWith("/v1/video-jobs") ||
    (endpoint.path === "/v1/videos/generations" && config?.features.quota_video)
  )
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
  const model =
    config?.models.find(
      (m) =>
        !m.disabled &&
        (!endpoint.capability ||
          (m.capabilities?.length
            ? m.capabilities.includes(endpoint.capability)
            : endpoint.capability === "chat")),
    )?.id || "<model-alias>";
  const provider =
    config?.models.find((m) => m.id === model)?.targets[0]?.provider ||
    "<provider-id>";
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
    .replace("{credential_id}", "$CREDENTIAL_ID")
    .replace("{channel}", "$ALERT_CHANNEL_ID")
    .replace("{team}", "$TEAM_ID")
    .replace("{alert}", "$ALERT_ID")
    .replace("{item_id}", "$ITEM_ID")
    .replace("{file_id}", "$CONTAINER_FILE_ID")
    .replace(
      "{model}",
      model === "<model-alias>" ? model : encodeURIComponent(model),
    )
    .replace(
      "{id}",
      identityDetail
        ? "$IDENTITY_ID"
        : endpoint.path.startsWith("/v1/conversations/")
          ? "$CONVERSATION_ID"
          : endpoint.path.includes("/interactions/")
            ? "<interaction-id>"
            : endpoint.path.includes("/containers/")
              ? "$CONTAINER_ID"
              : endpoint.path.includes("/requests/")
                ? "<request-id>"
                : endpoint.path.includes("/models/")
                  ? encodeURIComponent(model)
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
  const base = `BASE_URL=${quote(origin)}`;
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
    args.push(`  -F ${quote(`model=${model}`)}`, `  -F 'file=@audio.wav'`);
  else if (endpoint.body) {
    args.push(
      `  -H 'Content-Type: ${oidcLogout ? "application/x-www-form-urlencoded" : "application/json"}'`,
    );
    const exampleBody = {
      ...endpoint.body,
      ...(typeof endpoint.body.version === "number" && config
        ? { version: config.version }
        : {}),
    };
    const body = JSON.stringify(exampleBody)
      .replaceAll("$MODEL", model)
      .replaceAll("$PROVIDER", provider);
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
    return `${base}\n${required}${mcpSetup}${command}`;
  }
  const login = `COOKIE_FILE=$(mktemp)\nCSRF_TOKEN=$(printf '%s' "$GATEWAY_ADMIN_TOKEN" | jq -Rs '{token:.}' | curl --fail-with-body -sS -c "$COOKIE_FILE" -H 'Content-Type: application/json' --data-binary @- "$BASE_URL/api/v1/admin/login" | jq -r .csrf_token)`;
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
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/teams" | jq -r '.data[] | [.id,.name] | @tsv'\n: "${"${TEAM_ID:?Set TEAM_ID to an active team ID from the list above}"}"\nMODEL_ALIAS=${quote(model)}`
      : "",
    rateCreate
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/teams" | jq -r '.data[] | [.id,.name] | @tsv'\n: "${"${TEAM_ID:?Set TEAM_ID to an active team ID from the list above}"}"`
      : "",
    userUpdate
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/users" | jq -r '.data[] | [.id,.name,.version] | @tsv'\n: "${"${USER_ID:?Set USER_ID to an active user ID from the list above}"}"\nUSER_VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/users" | jq -r --arg id "$USER_ID" '.data[] | select(.id==$id) | .version')\n: "${"${USER_VERSION:?User not found}"}"`
      : "",
    teamUpdate || teamPolicy
      ? `curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/teams" | jq -r '.data[] | [.id,.name,.version] | @tsv'\n: "${"${TEAM_ID:?Set TEAM_ID to an active team ID from the list above}"}"\nTEAM_VERSION=$(curl --fail-with-body -sS -b "$COOKIE_FILE" "$BASE_URL/api/v1/admin/teams" | jq -r --arg id "$TEAM_ID" '.data[] | select(.id==$id) | .version')\n: "${"${TEAM_VERSION:?Team not found}"}"${teamPolicy && endpoint.method === "PUT" ? `\nMODEL_ALIAS=${quote(model)}` : ""}`
      : "",
  ]
    .filter(Boolean)
    .join("\n");
  return `${base}\n: "${"${GATEWAY_ADMIN_TOKEN:?Set GATEWAY_ADMIN_TOKEN}"}"\n${login}${control ? `\n${control}` : ""}\n${command}\nrm -f "$COOKIE_FILE"${priceReplace ? ' "$PRICE_BOOK_FILE"' : ""}`;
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
