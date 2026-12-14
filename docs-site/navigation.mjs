// The product documentation's structure: what is published and in
// what order. Only the pages listed here reach the site and llms.txt; ADRs,
// delivery reports, reviews and benchmark audits stay in the repository as
// engineering records. A link to a page outside this list becomes plain text.
// The site is the user guide: records of how this project is built and
// qualified stay in the repository too, namely the delivery qualification
// (delivery), the project's own CI workflows and runner minutes (ci) and the
// test-fixture contract (validation-isolation).
// Each entry is a file in ../docs (a path such as "performance/overview" for
// a page in a subdirectory; its route uses the file name); a group may hold
// sub-groups.
export const navigation = [
  {
    label: "Get started",
    slug: "start",
    items: ["overview", "quickstart", "install-binary", "concepts", "how-it-works", "support"],
  },
  {
    label: "Features",
    slug: "features",
    groups: [
      { label: "Providers and models", items: ["feature-providers", "model-registry", "public-hub", "model-aliases", "public-model-research", "provider-research", "model-comparison", "workload-comparison", "general-quality", "coding-value-benchmarks", "model-history", "model-rankings", "providers", "maritaca", "local-inference", "local-inference-llama-cpp", "local-inference-mlx", "local-inference-ollama", "local-inference-vllm", "provider-network", "passthrough", "supported-clients", "subscription-passthrough", "bots-and-agent-apps", "provider-credentials", "capabilities", "speech", "file-inputs", "protocol-translation", "prompt-caching", "decisions"] },
      { label: "Routing and resilience", items: ["feature-routing", "routing-and-admission", "routing-strategies", "conditional-routing", "context-window-check", "auto-routing", "latency-routing", "adaptive-routing", "canary-routing", "resilience", "resilience-management", "stream-timeouts", "inference-retries", "request-parameter-policy"] },
      { label: "Costs and pricing", items: ["feature-costs", "cost-calculator", "automatic-pricing", "service-tier-pricing", "usage-valuation", "display-currency", "prompt-compression", "budgets-and-tpm", "quota-governance", "quota-protocols", "quota-finance", "billing-connectors", "optimization-insights", "native-billing-imports", "quota-video", "pricing", "price-book-management", "catalog-review"] },
      { label: "Access and governance", items: ["feature-access", "access-control", "custom-roles", "rate-limits", "request-ceilings", "external-authorization", "oidc", "oidc-providers", "oidc-vendors", "federated-mfa", "native-mfa", "oidc-groups", "oidc-logout", "saml", "jit-provisioning", "invitation-email", "idp-team-sync", "ldap-groups", "scim", "organizations", "organization-admins", "entitlements", "key-policy", "key-rotation", "disable-and-trash", "managed-key-cache", "identity-ownership", "jwt-inference", "usage-tags", "attribution-groups", "customer-portal", "content-capture", "data-governance"] },
      { label: "Guardrails", items: ["feature-guardrails", "guardrails", "judge-guardrails", "extensions"] },
      { label: "Cache", items: ["feature-cache", "exact-cache", "semantic-cache"] },
      { label: "Observability", items: ["feature-observability", "observability", "traces", "trace-explorer", "sessions-and-users", "agent-usage", "query-language", "otlp-ingest", "public-trace-api", "agent-recognition", "request-events", "response-headers", "provider-request-labels", "analytics-experience", "analytics-store", "analytics-saved-views", "dashboards", "external-usage", "ask-ai", "analytics-export", "alerting", "alert-rules", "durable-usage", "durable-queues", "stream-usage", "metadata-retention"] },
      { label: "Evals, prompts and Playground", items: ["feature-evals", "evals", "evaluators", "evaluation-results", "evaluation-tracing", "experiment-traces", "agent-evaluations", "agent-simulation", "evaluation-metrics", "evaluation-monitors", "route-experiments", "failure-insights", "topics", "human-review", "prompt-registry", "prompt-delegation", "enforced-system-prompt", "playground"] },
      { label: "MCP and agents", items: ["feature-mcp-agents", "mcp-execution", "mcp-ingress", "mcp-protocol-2026-07-28", "mcp-composition", "management-mcp", "artifacts", "mcp-execution-audit", "mcp-scheduled-health", "mcp-discovery-history", "mcp-delegation", "mcp-credential-reuse", "mcp-user-credentials", "mcp-token-exchange", "mcp-tool-search", "mcp-code-mode", "mcp-openapi-tools", "asset-discovery", "a2a-agents", "ag-ui-agents", "skill-registry", "skill-submissions", "skill-marketplace", "native-skills"] },
      { label: "Other APIs", items: ["feature-apis", "image-generation", "realtime", "batches", "fine-tuning", "containers", "vector-stores", "ocr", "moderations"] },
      { label: "Console", items: ["console", "setup-token", "console-branding"] },
    ],
  },
  {
    label: "Deploy and operate",
    slug: "operate",
    items: ["deployment-modes", "hosted-platforms", "product-names", "edition-defaults", "editions", "subscription-terms", "licensing", "operations", "kubernetes-availability", "kubernetes-production", "managed-postgres", "secret-managers", "mysql", "persistence-contracts", "cache-backends", "network-configuration", "http-input-limits", "cors", "shutdown", "runtime-configuration", "offline-bundle", "upgrade-n1-n", "version-support"],
  },
  {
    // This gateway's own numbers, measured locally. Comparisons with other
    // gateways never go here: they live under Benchmarks.
    label: "Performance",
    slug: "performance",
    items: ["performance/overview", "performance/method", "performance/local-load", "performance/trace-explorer", "performance/sessions-and-users", "performance/query-language", "performance/topics", "performance/prompt-traffic", "performance/otlp-ingest", "performance/trajectory-routing", "performance/judge-guardrails", "performance/guardrail-latency"],
  },
  {
    // Comparisons: with other gateways (the only pages that name them) and
    // between storage engines for the gateway's own data; and this
    // gateway's own load profiles (arrival rates, ramp, spike, soak).
    label: "Benchmarks",
    slug: "benchmarks",
    items: ["benchmarks/same-machine", "benchmarks/reproduction", "benchmarks/load-profiles", "benchmarks/analytics-store", "benchmarks/span-store-engines", "benchmarks/unknown-spend-and-disconnects"],
  },
  {
    label: "Security",
    slug: "security",
    items: ["trust", "secure-development", "threat-model", "owasp-llm-top-10", "data-inventory", "cryptography", "source-ip-controls", "keyring-rotation", "hardening", "business-continuity", "incident-response", "third-party", "security-assessment", "vulnerability-disclosure", "security"],
  },
  {
    // One design system for the console and this site: an overview
    // that leads to foundations, components and patterns.
    label: "Design system",
    slug: "design",
    items: ["design-system/overview"],
    groups: [
      { label: "Foundations", items: ["design-system/color", "design-system/typography", "design-system/layout-and-spacing", "design-system/motion", "design-system/iconography-and-brand"] },
      { label: "Components", items: ["design-system/buttons", "design-system/forms", "design-system/tables", "design-system/cards", "design-system/navigation", "design-system/charts"] },
      { label: "Patterns", items: ["design-system/empty-states", "design-system/error-states", "design-system/loading-states"] },
    ],
  },
  {
    label: "Reference",
    slug: "reference",
    items: ["variables", "feature-flag-integrity", "cli", "inference-flags", "configuration-parity", "gitops", "parameter-registry", "sdk-compatibility", "agent-resources", "enterprise-modules"],
  },
];

// Every published page with its section path, in reading order.
export function pages() {
  const out = [];
  for (const section of navigation) {
    for (const file of section.items || []) out.push({ file, section: section.slug, group: section.label });
    for (const group of section.groups || []) {
      for (const file of group.items) out.push({ file, section: section.slug, group: `${section.label} › ${group.label}` });
    }
  }
  return out;
}
