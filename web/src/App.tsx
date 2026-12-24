import { BackgroundField } from "./BackgroundField";
import { TeamNamesConfig } from "./teamNames";
import { scrollPageToTop, scrollPageWithKeys } from "./shellScroll";
import { ThemeSwitch } from "./ThemeSwitch";
import { promptDelegationActions } from "./promptDelegations";
import { SourceOfTruthBanner } from "./SourceOfTruthPanel";
import { SharedTokenBanner } from "./SharedTokenBanner";
import { configParameterCatalog } from "./parameterCatalog.ts";
import {
  activeResilienceDefinitions,
  targetHealthPresent,
  targetHealthAccess,
} from "./activeResilience";
import {
  passthroughDefinition,
  passthroughMutationError,
} from "./modelPassthrough";
import {
  systemPromptDefinition,
  systemPromptAccess,
  equalSystemPrompt,
  modelPolicySource,
  configuredModelPolicy,
} from "./modelSystemPrompt";
import {
  targetWhenDefinition,
  targetConditionAccess,
  targetWhenPresent,
} from "./targetWhen";
import { RegistryQualityPage } from "./RegistryQualityPage";
import { RegistryUpdatesPage } from "./RegistryUpdatesPage";
import { RegistryBenchmarksPage } from "./RegistryBenchmarksPage";
import { RegistryWorkloadPage } from "./RegistryWorkloadPage";
import { RegistryComparePage } from "./RegistryComparePage";
import { RegistryProvidersPage } from "./RegistryProvidersPage";
import { PublicRegistryPage } from "./PublicRegistryPage";
import { PublicHubPage } from "./PublicHubPage";
import {
  featureAvailable,
  featureAccessKey,
  scopedFeatureMode,
} from "./featureAccess";
import { matchingParameterCatalog } from "./parameterCatalog.ts";
import { SkillRegistryPage } from "./SkillRegistryPage";
import { BudgetWorkspace } from "./BudgetWorkspace";
import { UsageTagsPage } from "./UsageTagsPage";
import { AttributionGroupsPage } from "./AttributionGroupsPage";
import { CustomerPortalPage } from "./CustomerPortalPage";
import { PromptRegistryPage } from "./PromptRegistryPage";
import { RetentionPage } from "./RetentionPage";
import { DataGovernancePage } from "./DataGovernancePage";
import { DurabilityPage } from "./DurabilityPage";
import { EntitlementsPage } from "./EntitlementsPage";
import { PlaygroundPage } from "./Playground";
import React, {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import {
  setPlaygroundHandoffOwner,
  revokePlaygroundHandoffOwner,
} from "./playgroundHandoff";
import { Check, CircleHelp, LogOut, Menu, ShieldCheck, X } from "lucide-react";
import {
  api,
  getConfig,
  can,
  number,
  time,
  type Config,
  type Event,
  type Model,
  type ModelWriteResult,
  type Page,
} from "./api";
import {
  Detail,
  Empty,
  Login,
  ModelEditor,
  ModelSaveConfirmation,
} from "./components";
import { ModelsPage, ConfigurationPage } from "./pages";
import { setTargetProbeSession } from "./TargetProbes";
import {
  modelTestAvailable,
  type ModelTestResult,
} from "./ModelConnectionTest";
import { modelSaveBody } from "./modelSaveBody";
import { AnalyticsPage } from "./AnalyticsPage";
import { HomePage } from "./HomePage";
import { DashboardsPage } from "./DashboardsPage";
import { mayLeave } from "./unsavedGuard";
import { PageTitleTabs } from "./PageTitle";
import { PageTabs, type PageTab } from "./PageTabs";
import { GatewayMenu } from "./GatewayMenu";
import type { LogFilters } from "./logQuery";
import { LogsPage } from "./logs";
import { clearTestCalls } from "./testCallHint";
import {
  RequestJourneyPanel,
  fetchJourney,
  journeyIDFromHash,
} from "./RequestJourneyPanel";
import { RequestTrace, TraceDrawer } from "./TraceDrawer";
import { RequestCost, RequestIdentityFields } from "./RequestLogDetails";
import { RequestInspection } from "./RequestInspection";
import { TraceDetail } from "./TraceDetail";
import { RequestReplay, isMCPOperation, replayAllowed } from "./ReplayRequest";
import { TracesPage } from "./TracesPage";
import { SessionsPage, useExplorerScope } from "./SessionsPage";
import { AgentUsagePage } from "./AgentUsagePage";
import { AgentRunsPage } from "./AgentRunsPage";
import { agentRunsHash } from "./agentRunModel.ts";
import { TopicsPage, topicsOffText } from "./TopicsPage";
import type { EvaluatorDraft } from "./TopicDetail";
import { topicsHash } from "./topicsModel.ts";
import { AuditExplorerPage } from "./audit";
import { MCPPage, ProvidersPage } from "./catalogPages";
import { ArtifactsPage } from "./ArtifactsPage";
import { KeysPage, TeamsPage } from "./identityPages";
import { WorkloadsPage } from "./WorkloadsPage";
import { AccessGroupsPage } from "./AccessGroupsPage";
import { OrganizationsPage } from "./OrganizationsPage";
import { MyOrganizationPage } from "./MyOrganizationPage";
import { MCPServersPage } from "./MCPServersPage";
import { VectorStoresPage } from "./VectorStoresPage";
import { AgentsPage } from "./AgentsPage";
import { agentProtocols, agentsAvailable } from "./agents.ts";
import { HiddenPages, type HiddenPage, type MenuGate } from "./HiddenPages";
import { AIHubPage } from "./AIHubPage";
import { PanicControl } from "./PanicControl";
import { EvalsPage } from "./EvalsPage";
import { BatchesPage } from "./BatchesPage";
import { FineTuningPage } from "./FineTuningPage";
import { ContainersPage } from "./ContainersPage";
import {
  MCPConnectionsPage,
  readMCPNotice,
  type MCPNotice,
} from "./MCPConnectionsPage";
import { MCPTeamPage } from "./MCPTeamPage";
import { DurableQueuesPage } from "./DurableQueuesPage";
import { LocalInferencePage } from "./LocalInferencePage";
import { ExtensionsPage } from "./ExtensionsPage";
import { AlertChannelsPage } from "./AlertChannelsPage";
import { EventWebhooksPage } from "./EventWebhooksPage";
import { AlertsPage } from "./AlertsPage";
import { GuardrailsPage } from "./GuardrailsPage";
import { RecycleBinPage } from "./RecycleBinPage";
import { CapturedContent, ContentCapturePage } from "./ContentCapture";
import { PageBoundary } from "./PageBoundary";
import { PageFlags } from "./PageFlags";
import { EndpointsPage } from "./endpointsPage";
import { RatePoliciesPage } from "./ratePoliciesPage";
import { ConsoleUsersPage } from "./consoleUsersPage";
import { BrandMark } from "./BrandingEditor";
import { AskAI } from "./AskAI";
import { PendingAgentChanges, proposalIDFromHash } from "./ManagementMCPPanel";
import { useGatewayStatus } from "./gatewayStatus";
import { applyBranding, productName, type Branding } from "./branding";
import { NativeMFALogin } from "./NativeMFALogin";
import { AccountSecurityPage } from "./AccountSecurityPage";
import { readPendingView, type PendingView } from "./nativeMFA.ts";
import { CustomerViewPage } from "./CustomerViewPage";
import {
  CommandPalette,
  PaletteButton,
  type PaletteItem,
} from "./CommandPalette";
import { readSession } from "./mfaClient.ts";

const menuPermissions: Record<Page, string> = {
  skills: "skills:read",
  usage_tags: "usage_tags:manage",
  attribution_groups: "quotas:read",
  customer_portal: "customers:read",
  prompts: "prompts:read",
  retention: "retention:manage",
  // Counts and dead-letter metadata; actions need queues:manage.
  queues: "queues:read",
  // Pools and replica state; start/stop needs local_inference:operate
  // and changing the pools local_inference:manage.
  local_inference: "local_inference:read",
  // Inventory and audit; actions need extensions:manage, :submit or :bind.
  extensions: "extensions:read",
  data_governance: "retention:manage",
  content_capture: "content_capture:manage",
  quotas: "quotas:read",
  entitlements: "entitlements:manage",
  durability: "analytics:read",
  playground: "playground:use",
  // Home reads the same totals as Usage.
  home: "analytics:read",
  analytics: "analytics:read",
  // Dashboards shared with the session, and its own.
  dashboards: "dashboards:read",
  logs: "logs:read",
  // The trace explorer reads what the request log does.
  traces: "logs:read",
  // Recognized agent runs are read like the traces.
  agent_runs: "logs:read",
  // The agents page reads the spans.
  agent_usage: "logs:read",
  // Topics has its own read permission.
  topics: "topics:read",
  audit: "audit:read",
  models: "models:read",
  providers: "providers:read",
  access: "endpoints:read",
  keys: "keys:read",
  teams: "teams:read",
  workloads: "workloads:read",
  access_groups: "access_groups:read",
  organizations: "organizations:read",
  my_organization: "teams:read",
  mcp_servers: "mcp_connect:read",
  // The library reads only the pages the session may open.
  artifacts: "session:read",
  vector_stores: "vector_stores:read",
  agents: "providers:read",
  evals: "evals:read",
  batches: "batches:read",
  fine_tuning: "fine_tuning:read",
  containers: "containers:read",
  mcp_connections: "mcp_oauth:self",
  // Proposals and sessions; each panel checks its own permission.
  mcp_team: "mcp_sessions:read",
  // Every console role manages its own factors.
  account_security: "session:read",
  alerts: "alerts:read",
  webhooks: "event_webhooks:manage",
  // The Alerts screen; the server scopes what each role sees.
  alert_inbox: "alert_rules:read",
  guardrails: "guardrails:read",
  recycle_bin: "recycle_bin:read",
  users: "users:manage",
  rate_policies: "rates:read",
  mcp: "mcp:read",
  configuration: "features:read",
  ai_hub: "config:read",
};

function streamTimeoutEditorAvailable(config: Config | null): boolean {
  return (
    !!config?.features.stream_timeouts &&
    !!config.features.stream_timeout_management &&
    can(config, "resilience:read")
  );
}
const pageFeatures: Partial<Record<Page, string>> = {
  alert_inbox: "alert_rules",
  webhooks: "event_webhooks",
  queues: "durable_queues",
  local_inference: "local_inference",
  extensions: "extensions",
  content_capture: "content_capture",
  analytics: "usage_analytics",
  dashboards: "custom_dashboards",
  logs: "request_logs",
  traces: "trace_explorer",
  agent_runs: "agent_recognition",
  agent_usage: "agent_insights",
  topics: "topics",
  durability: "durable_usage",
  audit: "audit_explorer",
  evals: "evals",
  skills: "skill_registry",
  prompts: "prompt_registry",
  mcp: "mcp_registry",
  mcp_servers: "mcp_connect",
  artifacts: "artifacts",
  vector_stores: "vector_stores",
  batches: "batches",
  fine_tuning: "fine_tuning",
  containers: "containers",
  playground: "playground",
  mcp_connections: "mcp_user_oauth",
  access: "endpoint_catalog",
  ai_hub: "public_model_hub",
};
// Keep the rail's feature rules and its hidden-page explanations together.
function menuGate(config: Config | null, ...flags: string[]): MenuGate {
  return flags.map((id) => ({ id, available: featureAvailable(config, id) }));
}

function gateOpen(gate: MenuGate): boolean {
  return gate.every((flag) => flag.available);
}

function connectionsFeature(config: Config | null): string {
  return config?.features.mcp_user_static_credentials &&
    !config.features.mcp_user_oauth
    ? "mcp_user_static_credentials"
    : "mcp_user_oauth";
}

function pageGate(
  config: Config | null,
  page: Page,
  ...requires: string[]
): MenuGate {
  const flag =
    page === "mcp_connections"
      ? connectionsFeature(config)
      : pageFeatures[page];
  return menuGate(config, ...(flag ? [flag, ...requires] : requires));
}

function scopedPageGate(config: Config | null, page: Page): MenuGate {
  if (page === "home") return [];
  return scopedFeatureMode(config)
    ? menuGate(
        config,
        (page === "mcp_connections"
          ? connectionsFeature(config)
          : pageFeatures[page]) ?? "ui",
      )
    : [];
}

function pageAvailable(config: Config | null, page: Page): boolean {
  // The agent registry is served by any agent protocol's flag.
  const featureOn =
    page === "agents"
      ? !scopedFeatureMode(config) || agentsAvailable(config)
      : gateOpen(scopedPageGate(config, page));
  return featureOn && pagePermitted(config, page);
}

function pagePermitted(config: Config | null, page: Page): boolean {
  if (page === "home") return config !== null;
  return (
    can(config, menuPermissions[page]) ||
    (page === "prompts" &&
      !!config?.features.prompt_scoped_write &&
      promptDelegationActions.some((action) => can(config, action))) ||
    (page === "keys" &&
      can(config, "keys:create") &&
      !!config?.can_manage_keys &&
      !!config.features.identity_management) ||
    (page === "providers" && streamTimeoutEditorAvailable(config))
  );
}

// Each page has a hash (#/logs) so that reloading or sharing the link comes
// back to the same place. The MCP OAuth fragments (#mcp-...) do not match
// this format and are still read by readMCPNotice.
// The journey order of the rail's groups; a group not listed goes last.
const MENU_GROUPS = [
  "GATEWAY",
  "ACCESS CONTROL",
  "POLICIES",
  "OBSERVABILITY",
  "AGENTS",
  "MCP",
  "PROMPTS",
  "SKILLS",
  "DATA",
  "COST ATTRIBUTION",
  "DEVELOPER",
  "SETTINGS",
  "ACCOUNT",
];
function menuGroupRank(group: string) {
  const rank = MENU_GROUPS.indexOf(group);
  return rank < 0 ? MENU_GROUPS.length : rank;
}
// "ACCESS CONTROL" in the menu becomes "Access control" in the breadcrumb.
// Acronyms (MCP) keep their case.
function sectionLabel(group?: string) {
  if (!group) return "Gateway";
  return group.length <= 3 ? group : group[0] + group.slice(1).toLowerCase();
}

// #/evals/compare?… (a comparison) and #/evals/review?… (a queue's
// review) open Evals, which reads and keeps them, and so do the
// evaluator screens (#/evals/evaluators…).
const evalsCompareHash =
  /^#\/evals\/(?:(?:compare|review)(?:\?|$)|evaluators(?:[/?]|$))/;
// #/evals?tab=monitors&state=alert: a tab of Evals, linked.
const evalsTabHash = /^#\/evals\?/;
// #/analytics?tab=Quality&range=7d: the Usage screen's tab and range.
const analyticsHash = /^#\/analytics\?/;
// #/dashboards/<id>, #/dashboards/<id>/edit and ?range=: one dashboard, its
// builder and a range of the reader's own.
const dashboardsHash = /^#\/dashboards[/?]/;
// The trace explorer keeps its own address: #/traces?scope=&q=… for a list
// and #/traces/<trace_id>?span=&view=&tab= for one trace.
const tracesHash = /^#\/traces(?:[/?]|$)/;
// A link to a saved view of the request log.
const logsViewHash = /^#\/logs\?view=sv_[0-9a-f]{24}$/;
const policyEditorHash = /^#\/(quotas|rate_policies|my_organization)\?policy=/;

function pageFromHash(): Page | null {
  // A request journey permalink (#/logs/request/<id>) opens the logs page.
  if (journeyIDFromHash()) return "logs";
  // A linked experiment comparison (#/evals/compare?runs=…) opens Evals.
  if (evalsCompareHash.test(window.location.hash)) return "evals";
  if (evalsTabHash.test(window.location.hash)) return "evals";
  if (analyticsHash.test(window.location.hash)) return "analytics";
  if (dashboardsHash.test(window.location.hash)) return "dashboards";
  if (tracesHash.test(window.location.hash)) return "traces";
  if (logsViewHash.test(window.location.hash)) return "logs";
  // #/agent_runs?… for the list and #/agent_runs/<run_id>?team= for one run.
  if (agentRunsHash.test(window.location.hash)) return "agent_runs";
  // #/topics?map=&facet=&view=&tab= and #/topics/<topic_id>.
  if (topicsHash.test(window.location.hash)) return "topics";
  // #/prompts?id=…&revision=… opens a prompt (a trace's chip).
  if (window.location.hash.startsWith("#/prompts?")) return "prompts";
  // #/playground?prompt=…&revision=…&request=… reopens a request in the
  // Playground's prompt variants (a trace's chip).
  if (window.location.hash.startsWith("#/playground?")) return "playground";
  // #/keys?key=<id>[&tab=…] opens one key, #/keys?new=1 the create form.
  if (window.location.hash.startsWith("#/keys?")) return "keys";
  if (window.location.hash.startsWith("#/teams?")) return "teams";
  const policyPage = policyEditorHash.exec(window.location.hash)?.[1];
  if (
    policyPage === "quotas" ||
    policyPage === "rate_policies" ||
    policyPage === "my_organization"
  )
    return policyPage;
  const match = /^#\/([a-z_]+)$/.exec(window.location.hash);
  return match && match[1] in menuPermissions ? (match[1] as Page) : null;
}

const deniedModelConfigs = new WeakSet<Config>();
export default function App() {
  if (
    window.location.pathname === "/registry/quality" ||
    window.location.pathname.startsWith("/registry/quality/")
  )
    return <RegistryQualityPage />;
  if (
    window.location.pathname === "/registry/updates" ||
    window.location.pathname.startsWith("/registry/updates/")
  )
    return <RegistryUpdatesPage />;
  if (
    window.location.pathname === "/registry/benchmarks" ||
    window.location.pathname.startsWith("/registry/benchmarks/")
  )
    return <RegistryBenchmarksPage />;
  if (
    window.location.pathname === "/registry/calculator" ||
    window.location.pathname.startsWith("/registry/calculator/")
  )
    return <RegistryWorkloadPage />;
  if (
    window.location.pathname === "/registry/compare" ||
    window.location.pathname.startsWith("/registry/compare/")
  )
    return <RegistryComparePage />;
  if (
    window.location.pathname === "/registry/providers" ||
    window.location.pathname.startsWith("/registry/providers/")
  )
    return <RegistryProvidersPage />;
  if (
    window.location.pathname === "/registry" ||
    window.location.pathname.startsWith("/registry/")
  )
    return <PublicRegistryPage />;
  // The read-only view an operator hands to its own customer.
  if (window.location.pathname.replace(/\/$/, "") === "/customer-view")
    return <CustomerViewPage />;
  return window.location.pathname.replace(/\/$/, "") === "/hub" ? (
    <PublicHubPage />
  ) : (
    <ConsoleApp />
  );
}

// SSO callbacks that need native console MFA land on #login=mfa; a refusal
// (no usable method for an identity that requires one) on
// #login=mfa_unavailable. Neither fragment carries a secret; both are
// removed from the address bar once read.
function readMFAFragment(): "mfa" | "mfa_unavailable" | "" {
  const hash = window.location.hash;
  if (hash !== "#login=mfa" && hash !== "#login=mfa_unavailable") return "";
  window.history.replaceState(
    null,
    "",
    window.location.pathname + window.location.search,
  );
  return hash === "#login=mfa" ? "mfa" : "mfa_unavailable";
}
const mfaRefusedText =
  "Single sign-on succeeded, but this identity requires console MFA and no usable method is enabled. Ask an administrator.";

function ConsoleApp() {
  const [csrf, setCsrf] = useState("");
  useEffect(() => setTargetProbeSession(csrf), [csrf]);
  // A pending native MFA sign-in: only its own step is shown, never the
  // console, until the server issues the session.
  const [pending, setPending] = useState<PendingView | null>(null);
  const [mfaRefused, setMFARefused] = useState(
    () => readMFAFragment() === "mfa_unavailable",
  );
  // Capture before a valid previous session normalizes this fixed callback
  // fragment. A failed new sign-in must never masquerade as that old identity.
  const [signInFailed, setSignInFailed] = useState(
    () => window.location.hash === "#login=failed",
  );
  const [loading, setLoading] = useState(true);
  // The bootstrap read answered 503: the session could not be checked
  // because the gateway's database did not answer. The person is not
  // signed out; the console says so and offers to retry.
  const [sessionUnavailable, setSessionUnavailable] = useState<string | null>(
    null,
  );
  const [loggingOut, setLoggingOut] = useState(false);
  const [logoutNotice, setLogoutNotice] = useState("");
  const authRequest = useRef(0);
  const [page, setPage] = useState<Page>(() => pageFromHash() ?? "home");
  const [policyLink, setPolicyLink] = useState(() =>
    policyEditorHash.test(window.location.hash) ? window.location.hash : "",
  );
  const policyID = policyLink.startsWith(`#/${page}?policy=`)
    ? new URLSearchParams(policyLink.slice(policyLink.indexOf("?") + 1)).get(
        "policy",
      ) || ""
    : "";
  // Read at load and on hash changes; consumed once the session and its
  // permissions are known.
  const [journeyLink, setJourneyLink] = useState<string | null>(() =>
    journeyIDFromHash(),
  );
  // Read once at load: the OAuth callback and mcp_auth_required links land
  // here with a fixed fragment.
  const [mcpNotice, setMCPNotice] = useState<MCPNotice | null>(() =>
    readMCPNotice(),
  );
  // A connect link opened while the console is already loaded only changes
  // the hash; without this listener nothing would happen.
  useEffect(() => {
    const onHash = () => {
      if (window.location.hash === "#login=failed") {
        setSignInFailed(true);
        return;
      }
      const mfa = readMFAFragment();
      if (mfa === "mfa_unavailable") {
        setMFARefused(true);
        return;
      }
      if (mfa === "mfa") {
        void readSession().then((s) => {
          const view = s.kind === "pending" ? readPendingView(s.view) : null;
          if (view) setPending(view);
        });
        return;
      }
      const next = readMCPNotice();
      if (next) {
        setMCPNotice(next);
        setPage("mcp_connections");
        return;
      }
      const fromHash = pageFromHash();
      if (fromHash) setPage(fromHash);
      setPolicyLink(
        policyEditorHash.test(window.location.hash) ? window.location.hash : "",
      );
      setJourneyLink(journeyIDFromHash());
    };
    window.addEventListener("hashchange", onHash);
    window.addEventListener("popstate", onHash);
    return () => {
      window.removeEventListener("hashchange", onHash);
      window.removeEventListener("popstate", onHash);
    };
  }, []);
  // The address this render's page was decided with. React runs the effect
  // below after the render is painted; a link followed in between (a pasted
  // trace link while the session is still being read) has already moved
  // the address, and its hashchange sets the page for the next render.
  // Writing this render's older page there replaced the link: #/traces/<id>
  // became #/analytics, then #/traces, and the trace never opened.
  const renderedHash = window.location.hash;
  useEffect(() => {
    // Before login the fragment may be an invite (#invite=); only after it
    // does the URL start reflecting the page.
    if (!csrf || readMCPNotice() || window.location.hash === "#/" + page)
      return;
    // A newer navigation owns the address (above).
    if (window.location.hash !== renderedHash) return;
    // A direct proposal link lands on Home and opens the pending changes fold.
    if (page === "home" && proposalIDFromHash()) return;
    // Keep a journey permalink in the address bar while it is being opened.
    if (page === "logs" && journeyIDFromHash()) return;
    // Keep a comparison link: Evals reads and updates it.
    if (page === "evals" && evalsCompareHash.test(window.location.hash)) return;
    if (page === "evals" && evalsTabHash.test(window.location.hash)) return;
    // Keep the Usage screen's tab and range: the screen reads and updates it.
    if (page === "analytics" && analyticsHash.test(window.location.hash))
      return;
    // Keep a dashboard, its builder and its range: the screen reads them.
    if (page === "dashboards" && dashboardsHash.test(window.location.hash))
      return;
    // Keep a trace or explorer link: the Traces screen reads and updates it.
    if (page === "traces" && tracesHash.test(window.location.hash)) return;
    // Keep a link to a saved view of the request log: the screen opens it.
    if (page === "logs" && logsViewHash.test(window.location.hash)) return;
    // Keep a run or a filtered list: the Agent runs screen reads and updates it.
    if (page === "agent_runs" && agentRunsHash.test(window.location.hash))
      return;
    // Keep a map, a facet, a view or a topic: the Topics screen reads it.
    if (page === "topics" && topicsHash.test(window.location.hash)) return;
    // Keep a prompt link: the prompt registry opens it.
    if (page === "prompts" && window.location.hash.startsWith("#/prompts?"))
      return;
    // Keep a request to reopen: the Playground reads it.
    if (
      page === "playground" &&
      window.location.hash.startsWith("#/playground?")
    )
      return;
    // Keep an open key or the create form: the keys page reads and updates it.
    if (page === "keys" && window.location.hash.startsWith("#/keys?")) return;
    if (page === "teams" && window.location.hash.startsWith("#/teams?")) return;
    if (policyEditorHash.test(renderedHash) && pageFromHash() === page) return;
    if (policyLink) setPolicyLink("");
    // Switching pages goes into history (Back works); the first marking of
    // a URL without a hash only replaces it.
    if (pageFromHash()) window.history.pushState(null, "", "#/" + page);
    else window.history.replaceState(null, "", "#/" + page);
  }, [page, csrf]);
  const [logSeed, setLogSeed] = useState<Partial<LogFilters>>({});
  // A query another screen opens the trace explorer with.
  const [traceSeed, setTraceSeed] = useState<string | undefined>(undefined);
  // A draft another screen opens the evaluator form with (Topics).
  const [evaluatorSeed, setEvaluatorSeed] = useState<
    (EvaluatorDraft["evaluator"] & { filter?: string }) | undefined
  >(undefined);
  // A query another screen opens a new alert rule with (trace_query).
  const [alertSeed, setAlertSeed] = useState<
    { signal: "requests" | "spans"; query: string } | undefined
  >(undefined);
  const [catalogSource, setCatalogSource] = useState("openrouter");
  const [config, setConfig] = useState<Config | null>(null);
  const [panicEngaged, setPanicEngaged] = useState(false);
  const gateway = useGatewayStatus(panicEngaged);
  const handoffChatAvailable =
    !!config?.inference_capability_flags.chat &&
    featureAvailable(config, config.inference_capability_flags.chat);
  // A link to a run, a dataset or an item followed while Evals
  // is open remounts it, so it opens what the link names.
  const [evalsLink, setEvalsLink] = useState(0);
  useEffect(() => {
    const onHash = () => {
      if (
        /^#\/evals\?tab=(experiments|datasets|suites)(&(run|dataset)=|$)/.test(
          window.location.hash,
        )
      )
        setEvalsLink((n) => n + 1);
    };
    window.addEventListener("hashchange", onHash);
    return () => window.removeEventListener("hashchange", onHash);
  }, []);
  const handoffScope = JSON.stringify([
    csrf,
    featureAccessKey(config),
    featureAvailable(config, "playground"),
    handoffChatAvailable,
    featureAvailable(config, "evals"),
    featureAvailable(config, "eval_capture"),
    loggingOut,
  ]);
  const handoffOwner = useMemo(
    () =>
      csrf &&
      !loggingOut &&
      featureAvailable(config, "playground") &&
      handoffChatAvailable &&
      can(config, "playground:use")
        ? { generation: Symbol("playground-session") }
        : null,
    [handoffScope],
  );
  // Set the committed owner before a child consumes its handoff. A new session
  // or access generation also remounts the sensitive source/destination below.
  useLayoutEffect(() => {
    setPlaygroundHandoffOwner(handoffOwner);
    return () => revokePlaygroundHandoffOwner(handoffOwner);
  }, [handoffOwner]);
  const modelAuthority = JSON.stringify([
    config?.admin_user_id,
    config?.admin_role,
    config?.permissions,
    config?.version,
    config?.features.public_model_hub,
    config?.features.admin_model_editor,
    config?.features.conditional_routing,
    config?.features.system_prompt,
    config?.features.active_health_checks,
    config?.features.health_based_routing,
    config?.features.shared_circuit_breaker,
    config?.target_health_access,
    !!activeResilienceDefinitions(configParameterCatalog(config)),
    config?.features.provider_passthrough,
    config?.features.provider_passthrough_usage,
    config?.passthrough_access,
    !!passthroughDefinition(configParameterCatalog(config)),
    config?.features.prompt_registry,
    config?.system_prompt_access,
    !!systemPromptDefinition(configParameterCatalog(config)),
    config?.target_condition_access,
    !!targetWhenDefinition(configParameterCatalog(config)),
    csrf,
  ]);
  const modelAuthorityRef = useRef(modelAuthority);
  modelAuthorityRef.current = modelAuthority;
  const [error, setError] = useState("");
  const [selected, setSelected] = useState<Event | null>(null);
  const [linkError, setLinkError] = useState("");
  // The trace drawer (span_store) opens above the request drawer.
  const [openTrace, setOpenTrace] = useState<{
    traceID: string;
    spanID?: string;
  } | null>(null);
  const selectedContext = featureAccessKey(config);
  useEffect(() => setSelected(null), [selectedContext]);
  useEffect(() => setOpenTrace(null), [selectedContext]);
  // Sessions and Users are scopes of the Traces screen.
  const explorerScope = useExplorerScope();
  const tracePrerequisites = pageGate(config, "logs", "span_store");
  const traceGate = [...pageGate(config, "traces"), ...tracePrerequisites];
  const tracesOn = gateOpen(tracePrerequisites);
  const requestDrawerKey = JSON.stringify([
    selectedContext,
    selected?.request_id,
    selected?.at,
    selected?.trace_id,
    tracesOn,
  ]);
  const explorerOn = gateOpen(traceGate) && pagePermitted(config, "traces");
  const agentUsageGate = [...pageGate(config, "agent_usage"), ...traceGate];
  const agentUsageOn =
    gateOpen(agentUsageGate) && pagePermitted(config, "agent_usage");
  const agentRunsGate = [
    ...pageGate(config, "agent_runs", "agent_sessions", "session_tracking"),
    ...pageGate(config, "logs"),
    ...pageGate(config, "analytics"),
  ];
  const agentRunsOn =
    gateOpen(agentRunsGate) && pagePermitted(config, "agent_runs");
  const topicsGate = pageGate(config, "topics");
  const topicsOn = gateOpen(topicsGate) && pagePermitted(config, "topics");
  const journeyOn =
    featureAvailable(config, "request_journey") &&
    featureAvailable(config, "request_logs") &&
    featureAvailable(config, "usage_analytics");
  // Opening a permalink or a related trace request asks the server with the
  // current session; a 404 says the same for missing and out-of-scope IDs.
  // Each open, close or context change supersedes earlier lookups: a late
  // answer never reopens the drawer or restores another context's request.
  const requestOpen = useRef<AbortController | null>(null);
  const cancelOpenRequest = () => {
    requestOpen.current?.abort();
    requestOpen.current = null;
  };
  useEffect(cancelOpenRequest, [selectedContext]);
  const openRequest = useCallback((id: string) => {
    requestOpen.current?.abort();
    const controller = new AbortController();
    requestOpen.current = controller;
    setLinkError("");
    fetchJourney(id, controller.signal)
      .then((j) => {
        if (requestOpen.current === controller) setSelected(j.event);
      })
      .catch((e: Error & { status?: number }) => {
        if (requestOpen.current !== controller) return;
        setLinkError(
          e.status === 404
            ? "No request with this ID is visible to you."
            : e.message,
        );
      });
  }, []);
  useEffect(() => {
    if (!journeyLink || !csrf || !config) return;
    setJourneyLink(null);
    if (journeyOn) openRequest(journeyLink);
    else setLinkError("Request journey links are disabled by configuration.");
  }, [journeyLink, csrf, config, journeyOn, openRequest]);
  const closeSelected = () => {
    cancelOpenRequest();
    setSelected(null);
    setLinkError("");
    if (journeyIDFromHash()) window.history.replaceState(null, "", "#/logs");
  };
  // Escape closes the request drawer wherever the focus is: its only
  // exits were the Close button and a click outside. A trace drawer open
  // above it takes the key first.
  const drawerOpen = Boolean(selected || linkError) && !openTrace;
  useEffect(() => {
    if (!drawerOpen) return;
    const onKey = (event: KeyboardEvent) => {
      // Not the Escape that ends an input method's composition.
      if (event.key !== "Escape" || event.defaultPrevented) return;
      if (event.isComposing) return;
      closeSelected();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
    // closeSelected reads only refs and setters.
  }, [drawerOpen]);

  const [editing, setEditing] = useState<Model | null>(null);
  const [editingTest, setEditingTest] = useState<{
    result: ModelTestResult;
    authority: string;
    csrf: string;
  }>();
  const [savedModel, setSavedModel] = useState<{
    model: Model;
    result: ModelWriteResult;
    csrf: string;
  } | null>(null);
  const modelOperation = useRef(0),
    modelAbort = useRef<AbortController | null>(null);
  const closeModelEditor = () => {
    modelOperation.current++;
    modelAbort.current?.abort();
    setEditingTest(undefined);
    setEditing(null);
  };
  // A page change by any route (menu, link, back/forward) closes the editor.
  const editorPage = React.useRef(page);
  useEffect(() => {
    if (editorPage.current !== page && editing) closeModelEditor();
    editorPage.current = page;
  });
  // Likewise a page change closes the request details drawer: left open, it
  // covered the next page and took its clicks.
  const drawerPage = React.useRef(page);
  useEffect(() => {
    if (drawerPage.current !== page && selected) {
      cancelOpenRequest();
      setSelected(null);
      setLinkError("");
    }
    drawerPage.current = page;
  });
  // Esc closes the model editor like any drawer (unsaved work still asks).
  useEffect(() => {
    if (!editing) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !e.defaultPrevented && mayLeave())
        closeModelEditor();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  });
  useEffect(() => {
    modelOperation.current++;
    modelAbort.current?.abort();
    setEditingTest(undefined);
    setEditing(null);
    return () => {
      modelOperation.current++;
      modelAbort.current?.abort();
    };
  }, [modelAuthority]);
  const policyCatalogValid = matchingParameterCatalog(
    configParameterCatalog(config),
  );
  useEffect(() => {
    if (!policyCatalogValid) setEditing(null);
  }, [policyCatalogValid]);
  const [mobileOpen, setMobileOpen] = useState(false);
  const [notice, setNotice] = useState("");
  const [branding, setBranding] = useState<Branding | null>(null);
  // Public, pre-login read; 404 (flag off) keeps the default presentation.
  useEffect(() => {
    api<Branding>("/branding/public")
      .then((b) => setBranding(b.product_name ? b : null))
      .catch(() => setBranding(null));
  }, [config?.features.console_branding]);
  useEffect(() => applyBranding(branding), [branding]);
  useEffect(() => {
    scrollPageToTop();
  }, [page]);
  useEffect(() => {
    window.addEventListener("keydown", scrollPageWithKeys);
    return () => window.removeEventListener("keydown", scrollPageWithKeys);
  }, []);
  function bootstrapSession() {
    setLoading(true);
    // 202 resumes a pending MFA sign-in (reload, SSO callback).
    readSession()
      .then((s) => {
        setSessionUnavailable(s.kind === "unavailable" ? s.message : null);
        if (s.kind === "session") setCsrf(s.csrf);
        else if (s.kind === "pending") setPending(readPendingView(s.view));
      })
      .finally(() => setLoading(false));
  }
  useEffect(bootstrapSession, []);
  useEffect(() => {
    const request = ++authRequest.current;
    if (!csrf || loggingOut) return;
    getConfig()
      .then((next) => {
        if (request !== authRequest.current) return;
        setConfig(next);
        if (
          mcpNotice &&
          next.features[connectionsFeature(next)] &&
          next.admin_user_id &&
          can(next, "mcp_oauth:self")
        )
          setPage("mcp_connections");
      })
      .catch((e) => {
        if (request === authRequest.current) setError(e.message);
      });
    return () => {
      if (request === authRequest.current) authRequest.current++;
    };
  }, [csrf, loggingOut]);
  // "Create alert rule" on the request log and the trace explorer: the
  // rule editor opens with the screen's query (alert_rules, trace_query).
  const createAlert =
    config &&
    featureAvailable(config, "alert_rules") &&
    featureAvailable(config, "trace_query") &&
    can(config, "alert_rules:manage")
      ? (seed: { signal: "requests" | "spans"; query: string }) => {
          setAlertSeed(seed);
          setPage("alert_inbox");
        }
      : undefined;
  function navigate(next: Page) {
    // A screen with unsaved work asks before it is left.
    if (next !== page) {
      if (!mayLeave()) return false;
      setSavedModel(null);
      // The model editor belongs to the page it was opened from.
      if (editing) closeModelEditor();
    }
    if (next === "logs") setLogSeed({});
    if (proposalIDFromHash()) window.history.pushState(null, "", "#/" + next);
    setPage(next);
    return true;
  }
  async function logout() {
    if (!mayLeave()) return;
    clearTestCalls();
    // Revoke immediately; a capture/config request may finish while POST waits.
    setPlaygroundHandoffOwner(null);
    authRequest.current++;
    setLoggingOut(true);
    setLogoutNotice("");
    setConfig(null);
    let endSession = "";
    try {
      const result = await api<{ end_session_url?: string } | undefined>(
        "/logout",
        { method: "POST" },
        csrf,
      );
      endSession = result?.end_session_url || "";
    } catch {
      setLogoutNotice(
        "The sign-out request failed. This tab was cleared, but the server session may still be active.",
      );
    } finally {
      setCsrf("");
      setConfig(null);
      setPage("home");
      setSelected(null);
      setLoggingOut(false);
    }
    // Federated sessions also end at the identity provider (oidc_rp_logout).
    if (endSession.startsWith("https://") || endSession.startsWith("http://"))
      window.location.assign(endSession);
  }
  async function modelWrite(
    method: "PUT" | "DELETE",
    value: Model,
    reviewedVersion: number | undefined,
  ) {
    if (
      !config ||
      !can(config, "models:manage") ||
      !config.features.admin_model_editor ||
      deniedModelConfigs.has(config)
    )
      throw new Error(
        "Model editing is unavailable; reload the console to review access.",
      );
    if (
      !Number.isSafeInteger(reviewedVersion) ||
      reviewedVersion !== config.version
    )
      throw new Error(
        "Configuration changed; close and review this model again.",
      );
    if (
      (targetHealthPresent(
        configuredModelPolicy(value.id, config.models)?.targets,
      ) ||
        targetHealthPresent(
          modelPolicySource(value, config.models)?.targets,
        )) &&
      (!activeResilienceDefinitions(configParameterCatalog(config)) ||
        !targetHealthAccess(config.target_health_access))
    )
      throw new Error("Target health configuration is read only.");
    const passIssue = passthroughMutationError(
      value,
      config.models,
      config.passthrough_access,
      passthroughDefinition(configParameterCatalog(config)),
    );
    if (passIssue) throw new Error(passIssue);
    if (
      method === "PUT" &&
      !equalSystemPrompt(
        configuredModelPolicy(value.id, config.models)?.system_prompt,
        modelPolicySource(value, config.models)?.system_prompt,
        systemPromptDefinition(configParameterCatalog(config)),
      ) &&
      !systemPromptAccess(config.system_prompt_access)
    )
      throw new Error(
        "System prompt binding changes require global administrator authority.",
      );
    if (
      (targetWhenPresent(
        configuredModelPolicy(value.id, config.models)?.targets,
      ) ||
        targetWhenPresent(modelPolicySource(value, config.models)?.targets)) &&
      (!targetWhenDefinition(configParameterCatalog(config)) ||
        !targetConditionAccess(config.target_condition_access))
    )
      throw new Error("Conditional target configuration is read only.");
    const authority = modelAuthorityRef.current,
      turn = ++modelOperation.current,
      abort = new AbortController();
    modelAbort.current?.abort();
    modelAbort.current = abort;
    const publish = () =>
      !abort.signal.aborted &&
      modelAuthorityRef.current === authority &&
      modelOperation.current === turn;
    try {
      const result = await api<ModelWriteResult>(
        "/models/" + encodeURIComponent(value.id),
        {
          method,
          body: JSON.stringify(
            method === "PUT"
              ? modelSaveBody(value, reviewedVersion)
              : { version: reviewedVersion },
          ),
          signal: abort.signal,
        },
        csrf,
      );
      if (!publish())
        throw new Error(
          "Model action no longer belongs to the current editor.",
        );
      const next = await getConfig(abort.signal);
      if (!publish())
        throw new Error(
          "Model action no longer belongs to the current editor.",
        );
      setConfig(next);
      setEditing(null);
      return result;
    } catch (cause) {
      if (
        publish() &&
        [401, 403, 404].includes((cause as { status?: number }).status || 0)
      ) {
        deniedModelConfigs.add(config);
        setEditing(null);
        setNotice(
          "Model editing was denied. Drafts discarded; reload the console to review access.",
        );
      }
      throw cause;
    }
  }
  async function saveModel(value: Model, reviewedVersion?: number) {
    if (!config) return;
    const result = await modelWrite("PUT", value, reviewedVersion);
    setSavedModel({ model: value, result, csrf });
  }
  // Routing version rollback: a new audited save of a stored
  // version; the console reloads the configuration like after a save.
  async function rollbackModel(
    value: Model,
    routingVersion: number,
    reviewedVersion: number,
  ) {
    if (!config || reviewedVersion !== config.version)
      throw new Error(
        "Configuration changed; close and review this model again.",
      );
    await api<{ version: number }>(
      "/models/" +
        encodeURIComponent(value.id) +
        "/routing-versions/" +
        routingVersion +
        "/rollback",
      { method: "POST", body: JSON.stringify({ version: reviewedVersion }) },
      csrf,
    );
    setConfig(await getConfig());
    setEditing(null);
    setNotice(
      `Model ${value.id} rolled back to routing version ${routingVersion}`,
    );
    setTimeout(() => setNotice(""), 5000);
  }
  async function unpublishModel(value: Model, reviewedVersion: number) {
    if (
      !config ||
      !can(config, "models:manage") ||
      !config.features.public_model_hub ||
      !config.features.admin_model_editor
    )
      throw new Error(
        "Publication management is unavailable. Reload your permissions.",
      );
    const authority = modelAuthorityRef.current;
    await api(
      "/models/" + encodeURIComponent(value.id) + "/unpublish",
      { method: "POST", body: JSON.stringify({ version: reviewedVersion }) },
      csrf,
    );
    if (modelAuthorityRef.current !== authority)
      throw new Error(
        "Your permissions or configuration changed. Close and review this model again.",
      );
    const next = await getConfig();
    if (modelAuthorityRef.current !== authority)
      throw new Error(
        "Your permissions or configuration changed. Close and review this model again.",
      );
    setConfig(next);
    setEditing(null);
    setNotice(`Public metadata for ${value.id} unpublished`);
  }
  async function deleteModel(value: Model, reviewedVersion?: number) {
    if (!config) return;
    await modelWrite("DELETE", value, reviewedVersion);
    setNotice(
      value.declared
        ? `Model ${value.id} reverted to YAML`
        : `Model ${value.id} deleted`,
    );
    setTimeout(() => setNotice(""), 5000);
  }
  if (loading || loggingOut)
    return (
      <div className="boot">
        <BackgroundField variant="entry" />
        <BrandMark branding={branding} size={24} />
      </div>
    );
  if (pending)
    return (
      <NativeMFALogin
        key={pending.challenge_csrf_token}
        view={pending}
        branding={branding}
        onAuthenticated={(token) => {
          setPending(null);
          setSignInFailed(false);
          setMFARefused(false);
          setLogoutNotice("");
          setCsrf(token);
        }}
        onExit={(message) => {
          setPending(null);
          setCsrf("");
          setConfig(null);
          setLogoutNotice(message);
        }}
      />
    );
  if (!csrf && sessionUnavailable !== null)
    return (
      <div className="login-shell">
        <BackgroundField variant="entry" />
        <div className="login-card">
          <div className="login-brand">
            <BrandMark branding={branding} size={25} large />
            <div className="login-brand-name">
              <span>{branding?.product_name || "m7gtw"}</span>
              <strong>Control plane</strong>
            </div>
          </div>
          <div className="login-copy">
            <h1>Storage unavailable</h1>
            <p>
              The gateway could not reach its database to check your session.
              You are still signed in; try again in a moment.
            </p>
          </div>
          {sessionUnavailable && (
            <div className="form-error" role="alert">
              {sessionUnavailable}
            </div>
          )}
          <button className="primary full" onClick={bootstrapSession}>
            Try again
          </button>
        </div>
      </div>
    );
  if (!csrf)
    return (
      <Login
        onLogin={(token) => {
          setSignInFailed(false);
          setMFARefused(false);
          setLogoutNotice("");
          setCsrf(token);
        }}
        onPending={(view) => {
          setLogoutNotice("");
          setMFARefused(false);
          setPending(view);
        }}
        branding={branding}
        notice={logoutNotice || (mfaRefused ? mfaRefusedText : "")}
      />
    );
  const logsGate = scopedPageGate(config, "logs");
  const receiptsGate = pageGate(config, "durability");
  const auditGate = pageGate(config, "audit");
  const evalsGate = pageGate(config, "evals");
  type MenuTab = PageTab & { gate: MenuGate; show: boolean; purpose: string };
  // The rail points to the first available tab. Keep the others for And more….
  const logPages: MenuTab[] = [
    {
      id: "logs",
      label: "Requests",
      gate: logsGate,
      show: pageAvailable(config, "logs"),
      purpose: "Inspect request metadata",
    },
    {
      id: "durability",
      label: "Delivery receipts",
      gate: receiptsGate,
      show: gateOpen(receiptsGate) && pagePermitted(config, "durability"),
      purpose: "Inspect usage delivery receipts",
    },
    {
      id: "audit",
      label: "Admin audit",
      gate: auditGate,
      show: gateOpen(auditGate) && pagePermitted(config, "audit"),
      purpose: "Review administrative changes",
    },
  ];
  const evalPages: MenuTab[] = [
    {
      id: "evals",
      label: "Evaluations",
      gate: evalsGate,
      show: gateOpen(evalsGate) && pageAvailable(config, "evals"),
      purpose: "Evaluate model and agent output",
    },
    {
      id: "topics",
      label: "Topics",
      gate: topicsGate,
      show: topicsOn,
      purpose: "Explore conversation topics",
    },
  ];
  const logTabs: PageTab[] = logPages.filter((tab) => tab.show);
  const evalTabs: PageTab[] = evalPages.filter((tab) => tab.show);
  const teamScopedRole = ["user", "team_viewer", "team_admin"].includes(
    config?.admin_role ?? "",
  );
  const rawGate = (id: string): MenuGate => [
    { id, available: config?.features[id] === true },
  ];
  const mcpTeamOptions = [
    {
      gate: menuGate(config, "mcp_submissions"),
      permission: "mcp_submissions:submit",
    },
    {
      gate: menuGate(config, "mcp_session_management"),
      permission: "mcp_sessions:read",
    },
  ];
  // Sections, in the order of a first setup: what the gateway serves (create
  // a key and try it, then connect providers and models), what is observed,
  // who has access, what developers build and how the product is configured.
  const allNav: {
    id: Page;
    label: string;
    group: string;
    purpose: string;
    gates?: MenuGate[];
    permitted?: boolean;
    structural?: string;
    tabs?: typeof logPages;
    show?: boolean;
  }[] = [
    {
      id: "home",
      label: "Home",
      group: "GATEWAY",
      purpose: "See gateway activity at a glance",
    },
    {
      id: "keys",
      label: "Virtual keys",
      group: "GATEWAY",
      purpose: "Manage virtual keys",
    },
    {
      id: "playground",
      label: "Playground",
      group: "GATEWAY",
      purpose: "Try models and compare responses",
      gates: [pageGate(config, "playground")],
    },
    {
      id: "providers",
      label: "Providers",
      group: "GATEWAY",
      purpose: "Connect and manage upstream providers",
    },
    {
      id: "models",
      label: "Model catalog",
      group: "GATEWAY",
      purpose: "Browse and configure model aliases",
    },
    {
      id: "local_inference",
      label: "Local inference",
      group: "GATEWAY",
      purpose: "Manage local model servers",
      gates: [pageGate(config, "local_inference")],
    },
    {
      id: "ai_hub",
      label: "AI hub",
      group: "GATEWAY",
      purpose: "Publish model aliases for discovery",
      gates: [pageGate(config, "ai_hub")],
      permitted: ["admin", "viewer", "operator"].includes(
        config?.admin_role || "",
      ),
    },
    {
      id: "rate_policies",
      label: "Rate policies",
      group: "POLICIES",
      purpose: "Manage request rate policies",
    },
    {
      id: "quotas",
      label: "Budget & TPM",
      group: "POLICIES",
      purpose: "Manage budgets and token limits",
      gates: ["budget_limits", "tpm_limits", "quota_management"].map(rawGate),
      permitted: !teamScopedRole,
    },
    {
      id: "guardrails",
      label: "Guardrails",
      group: "POLICIES",
      purpose: "Protect requests and responses with policies",
      gates: [menuGate(config, "guardrails")],
    },
    {
      id: "analytics",
      label: "Usage",
      group: "OBSERVABILITY",
      purpose: "Track requests, tokens and costs",
    },
    {
      id: logTabs[0]?.id ?? "logs",
      label: "Logs",
      group: "OBSERVABILITY",
      purpose: "Inspect request and audit records",
      tabs: logPages,
      show: logTabs.length > 0,
    },
    {
      id: "traces",
      label: "Traces",
      group: "OBSERVABILITY",
      purpose: "Follow requests across services",
      gates: [traceGate],
    },
    {
      id: "dashboards",
      label: "Dashboards",
      group: "OBSERVABILITY",
      purpose: "Build and share usage dashboards",
      gates: [
        [...pageGate(config, "dashboards"), ...pageGate(config, "analytics")],
      ],
    },
    // What the alert rules found; the channels stay under Settings.
    {
      id: "alert_inbox",
      label: "Alerts",
      group: "OBSERVABILITY",
      purpose: "Review alerts raised by rules",
      gates: [pageGate(config, "alert_inbox")],
    },
    {
      id: "agents",
      label: "Agents",
      group: "AGENTS",
      purpose: "Register and test agents",
      gates: agentProtocols.map(({ flag }) => menuGate(config, flag)),
    },
    {
      id: "agent_runs",
      label: "Agent runs",
      group: "AGENTS",
      purpose: "Inspect recognized agent runs",
      gates: [agentRunsGate],
    },
    {
      id: "agent_usage",
      label: "Agent usage",
      group: "AGENTS",
      purpose: "Track agent activity and usage",
      gates: [agentUsageGate],
    },
    {
      id: "mcp",
      label: "MCP registry",
      group: "MCP",
      purpose: "Discover MCP servers and tools",
    },
    {
      id: "mcp_servers",
      label: "MCP servers",
      group: "MCP",
      purpose: "Connect and manage MCP servers",
      gates: [pageGate(config, "mcp_servers")],
    },
    {
      id: "mcp_connections",
      label: "MCP connections",
      group: "MCP",
      purpose: "Connect your account to MCP servers",
      gates: [pageGate(config, "mcp_connections")],
      structural: !config?.admin_user_id
        ? "Sign in as a named user to connect an MCP account."
        : undefined,
    },
    {
      id: "mcp_team",
      label: "Team MCP",
      group: "MCP",
      purpose: "Review team MCP tools and sessions",
      gates: mcpTeamOptions.map(({ gate }) => gate),
      permitted: mcpTeamOptions.some(
        ({ gate, permission }) => gateOpen(gate) && can(config, permission),
      ),
    },
    {
      id: "artifacts",
      label: "Artifacts",
      group: "MCP",
      purpose: "Browse saved artifacts",
      gates: [pageGate(config, "artifacts")],
    },
    {
      id: "prompts",
      label: "Prompt registry",
      group: "PROMPTS",
      purpose: "Version, preview and share prompts",
      gates: [
        pageGate(
          config,
          "prompts",
          ...(config?.admin_role === "admin" ? [] : ["prompt_scoped_read"]),
        ),
      ],
    },
    {
      id: evalTabs[0]?.id ?? "evals",
      label: "Evals",
      group: "PROMPTS",
      purpose: "Evaluate model and agent output",
      tabs: evalPages,
      show: gateOpen(evalsGate) || evalTabs.length > 0,
    },
    {
      id: "skills",
      label: "Skill registry",
      group: "SKILLS",
      purpose: "Publish and share skills",
      gates: [pageGate(config, "skills")],
    },
    {
      id: "vector_stores",
      label: "Vector stores",
      group: "DATA",
      purpose: "Manage document stores",
      gates: [pageGate(config, "vector_stores")],
    },
    {
      id: "batches",
      label: "Batches",
      group: "DATA",
      purpose: "Run asynchronous batch jobs",
      gates: [pageGate(config, "batches")],
    },
    {
      id: "fine_tuning",
      label: "Fine-tuning",
      group: "DATA",
      purpose: "Manage model fine-tuning jobs",
      gates: [pageGate(config, "fine_tuning")],
    },
    {
      id: "containers",
      label: "Containers",
      group: "DATA",
      purpose: "Manage containers for tool execution",
      gates: [pageGate(config, "containers")],
    },
    {
      id: "teams",
      label: "Teams",
      group: "ACCESS CONTROL",
      purpose: "Manage teams and model access",
    },
    {
      id: "users",
      label: "Console users",
      group: "ACCESS CONTROL",
      purpose: "Manage console users and roles",
      gates: [menuGate(config, "console_users")],
    },
    {
      id: "organizations",
      label: "Organizations",
      group: "ACCESS CONTROL",
      purpose: "Manage organizations and their policies",
      gates: [menuGate(config, "organizations")],
      structural: config?.admin_organization_id
        ? "This page is for sessions outside an organization."
        : undefined,
    },
    {
      id: "my_organization",
      label: "My organization",
      group: "ACCESS CONTROL",
      purpose: "View your organization's teams and policies",
      gates: [rawGate("organizations")],
      structural: !config?.admin_organization_id
        ? "This session has no organization."
        : undefined,
    },
    {
      id: "access_groups",
      label: "Access groups",
      group: "ACCESS CONTROL",
      purpose: "Manage reusable sets of models",
      gates: [menuGate(config, "access_groups")],
    },
    {
      id: "entitlements",
      label: "Plans & entitlements",
      group: "ACCESS CONTROL",
      purpose: "Manage plans and tenant feature access",
      gates: [menuGate(config, "entitlement_management", "plan_entitlements")],
    },
    {
      id: "usage_tags",
      label: "Usage tags",
      group: "COST ATTRIBUTION",
      purpose: "Manage tags for usage attribution",
      gates: [menuGate(config, "usage_tags")],
    },
    {
      id: "attribution_groups",
      label: "Attribution groups",
      group: "COST ATTRIBUTION",
      purpose: "Group usage for cost reporting",
      gates: [menuGate(config, "attribution_groups")],
      permitted: !teamScopedRole,
    },
    {
      id: "workloads",
      label: "Workloads",
      group: "COST ATTRIBUTION",
      purpose: "Manage services and jobs that own keys",
      gates: [menuGate(config, "identity_ownership", "identity_management")],
    },
    {
      id: "customer_portal",
      label: "Customer portal",
      group: "COST ATTRIBUTION",
      // Team administrators manage their own teams' customers.
      purpose: "Manage customer usage and access",
      gates: [menuGate(config, "customer_portal")],
      permitted: !teamScopedRole || config?.admin_role === "team_admin",
    },
    {
      id: "access",
      label: "API reference",
      group: "DEVELOPER",
      purpose: "Browse API operations and examples",
    },
    {
      id: "configuration",
      label: "Settings & sources",
      group: "SETTINGS",
      purpose: "See gateway settings and their sources",
    },
    {
      id: "webhooks",
      label: "Webhooks",
      group: "SETTINGS",
      purpose: "Manage signed event endpoints and deliveries",
      gates: [pageGate(config, "webhooks")],
    },
    {
      id: "alerts",
      label: "Alert channels",
      group: "SETTINGS",
      purpose: "Configure alert delivery channels",
      gates: [menuGate(config, "alert_channels")],
    },
    {
      id: "extensions",
      label: "Extensions",
      group: "SETTINGS",
      purpose: "Inspect sandboxed extensions",
      gates: [pageGate(config, "extensions")],
    },
    {
      id: "queues",
      label: "Durable queues",
      group: "SETTINGS",
      purpose: "Inspect durable queues and failed deliveries",
      gates: [pageGate(config, "queues")],
    },
    {
      id: "retention",
      label: "Metadata retention",
      group: "SETTINGS",
      purpose: "Manage metadata retention",
      gates: [menuGate(config, "metadata_retention")],
    },
    {
      id: "data_governance",
      label: "Data governance",
      group: "SETTINGS",
      purpose: "Manage holds, audit retention and deletion",
      gates: [
        "legal_holds",
        "audit_retention",
        "audit_tamper_evidence",
        "end_user_deletion",
      ].map((id) => menuGate(config, id)),
      permitted: config?.admin_role === "admin",
    },
    {
      id: "content_capture",
      label: "Content capture",
      group: "SETTINGS",
      purpose: "Manage request and response capture",
      gates: [pageGate(config, "content_capture")],
    },
    {
      id: "recycle_bin",
      label: "Recycle bin",
      group: "SETTINGS",
      purpose: "Review deleted records",
      gates: [menuGate(config, "recycle_bin")],
    },
    {
      id: "account_security",
      label: "Account security",
      group: "ACCOUNT",
      // An operator control, not a tenant entitlement: every role keeps
      // access to its own factors while native console MFA is on.
      purpose: "Manage your sign-in factors",
      gates: [rawGate("local_mfa")],
    },
  ];
  // The rail's groups follow one order (web/AGENTS.md rule 8), whatever the
  // order of the entries above; within a group the entries keep theirs.
  allNav.sort((a, b) => menuGroupRank(a.group) - menuGroupRank(b.group));
  const evaluatedNav = allNav.map((item) => {
    const gates = item.gates ?? [scopedPageGate(config, item.id)];
    const show =
      (item.show ?? (!item.gates || gates.some(gateOpen))) &&
      !item.structural &&
      item.permitted !== false &&
      pageAvailable(config, item.id);
    return {
      ...item,
      gates,
      show,
      permissionDenied:
        item.permitted === false || !pagePermitted(config, item.id),
    };
  });
  const nav = evaluatedNav.filter((item) => item.show);
  const hidden = evaluatedNav.flatMap<HiddenPage>((item) => {
    if (item.tabs) {
      return item.tabs.flatMap((tab, index) =>
        item.show && tab.show
          ? []
          : [
              {
                group: item.group,
                label: !item.show && index === 0 ? item.label : tab.label,
                purpose: tab.purpose,
                gates: [tab.gate],
                permissionDenied: !pagePermitted(config, tab.id),
              },
            ],
      );
    }
    return item.show ? [] : [item];
  });
  const inLogs = logTabs.some((tab) => tab.id === page);
  const inEvals = evalTabs.some((tab) => tab.id === page);
  const current = inLogs
    ? nav.find((item) => item.label === "Logs")
    : inEvals
      ? nav.find((item) => item.label === "Evals")
      : nav.find((item) => item.id === page);
  const allowed = Boolean(current);
  const shell = (
    <div className="app-shell">
      <BackgroundField variant="shell" />
      <aside className={"sidebar " + (mobileOpen ? "open" : "")}>
        <div className="brand">
          <BrandMark branding={branding} size={17.5} />
          <div>
            <strong>{productName(branding)}</strong>
            <small>Control plane</small>
          </div>
        </div>
        <GatewayMenu config={config} onNavigate={navigate} />
        {/* A menu scrolled from its top fades at its top edge too
            (style.css); the attribute is set here, not by React, so a
            scroll does not render the console again. */}
        {config && <PaletteButton />}
        <nav
          onScroll={(e) =>
            e.currentTarget.toggleAttribute(
              "data-scrolled",
              e.currentTarget.scrollTop > 0,
            )
          }
        >
          {nav.map((item, index) => (
            <React.Fragment key={item.label}>
              {item.group !== nav[index - 1]?.group && (
                <div className="nav-section">{item.group}</div>
              )}
              <button
                className={"nav-item " + (current === item ? "active" : "")}
                aria-current={current === item ? "page" : undefined}
                onClick={() => {
                  navigate(item.id);
                  setMobileOpen(false);
                }}
              >
                <span>{item.label}</span>
              </button>
            </React.Fragment>
          ))}
          {config && (
            <CommandPalette
              items={[
                ...nav.map<PaletteItem>((item) => ({
                  id: "page:" + item.id,
                  label: item.label,
                  group: sectionLabel(item.group),
                  run: () => navigate(item.id),
                })),
                ...(nav.some((item) => item.id === "keys")
                  ? [
                      {
                        id: "create:key",
                        label: "Create virtual key",
                        group: "Create",
                        run: () => {
                          window.location.hash = "#/keys?new=1";
                          navigate("keys");
                        },
                      },
                    ]
                  : []),
                ...(nav.some((item) => item.id === "providers")
                  ? [
                      {
                        id: "create:provider",
                        label: "Add provider",
                        group: "Create",
                        run: () => navigate("providers"),
                      },
                    ]
                  : []),
                ...(nav.some((item) => item.id === "models")
                  ? [
                      {
                        id: "create:model",
                        label: "Add model",
                        group: "Create",
                        run: () => navigate("models"),
                      },
                    ]
                  : []),
                ...(nav.some((item) => item.id === "playground")
                  ? [
                      {
                        id: "create:chat",
                        label: "New Playground chat",
                        group: "Create",
                        run: () => navigate("playground"),
                      },
                    ]
                  : []),
              ]}
            />
          )}
          {config && hidden.length > 0 && (
            <HiddenPages
              config={config}
              pages={hidden}
              settingsAvailable={
                ["admin", "viewer"].includes(config.admin_role) &&
                can(config, "config:read") &&
                nav.some((item) => item.id === "configuration")
              }
              openSettings={() => {
                if (!navigate("configuration")) return false;
                setMobileOpen(false);
                return true;
              }}
            />
          )}
        </nav>
        <div className="sidebar-bottom">
          <div
            className="system-card"
            data-state={gateway.state}
            title={gateway.title}
          >
            <span className="system-pulse" aria-hidden="true" />
            <div>
              <strong aria-live="polite">{gateway.label}</strong>
              <span className="visually-hidden">{gateway.title}</span>
              <small>
                {["user", "team_viewer", "team_admin"].includes(
                  config?.admin_role ?? "",
                ) ? (
                  "Team-scoped access"
                ) : (
                  <>
                    {config?.models.length || 0} models ·{" "}
                    {config?.providers.length || 0} providers
                  </>
                )}
              </small>
            </div>
          </div>
          <button className="logout" onClick={() => void logout()}>
            <LogOut size={17} /> Sign out
          </button>
        </div>
      </aside>
      {mobileOpen && (
        <button
          className="navigation-backdrop"
          aria-label="Close navigation"
          onClick={() => setMobileOpen(false)}
        />
      )}
      <div className="main">
        <header className="topbar">
          <button
            className="mobile-menu"
            aria-label="Open navigation"
            aria-expanded={mobileOpen}
            onClick={() => setMobileOpen((v) => !v)}
          >
            <Menu size={20} />
          </button>
          <div className="breadcrumbs">
            <span>{sectionLabel(current?.group)}</span>
            <span className="separator">/</span>
            {inLogs ? (
              <>
                <span>Logs</span>
                <span className="separator">/</span>
                <strong>{logTabs.find((tab) => tab.id === page)?.label}</strong>
              </>
            ) : inEvals && evalTabs.length > 1 ? (
              <>
                <span>Evals</span>
                <span className="separator">/</span>
                <strong>
                  {evalTabs.find((tab) => tab.id === page)?.label}
                </strong>
              </>
            ) : (
              <strong>{current?.label}</strong>
            )}
          </div>
          <div className="top-actions">
            {config && (
              <PanicControl
                config={config}
                csrf={csrf}
                onEngagedChange={setPanicEngaged}
              />
            )}
            <span
              className="live-indicator"
              data-state={gateway.state}
              title={gateway.title}
            >
              <span aria-hidden="true" /> {gateway.short}
            </span>
            <ThemeSwitch />
            <div
              className="avatar"
              title={
                config
                  ? {
                      admin: "Administrator",
                      viewer: "Global viewer",
                      operator: "Operator",
                      user: "Team member",
                      team_admin: "Team administrator",
                      team_viewer: "Team viewer",
                    }[config.admin_role]
                  : "Loading role"
              }
            >
              {config
                ? {
                    admin: "AD",
                    viewer: "RO",
                    operator: "OP",
                    user: "US",
                    team_admin: "TA",
                    team_viewer: "TV",
                  }[config.admin_role]
                : "…"}
            </div>
          </div>
        </header>
        <div className="page-scroll">
          <main className="content">
            <PageTitleTabs.Provider
              value={
                inLogs ? (
                  <PageTabs
                    label="Logs views"
                    tabs={logTabs}
                    page={page}
                    onSelect={navigate}
                  />
                ) : inEvals && page !== "topics" ? (
                  <PageTabs
                    label="Evals views"
                    tabs={evalTabs}
                    page={page}
                    onSelect={navigate}
                  />
                ) : null
              }
            >
              <SharedTokenBanner config={config} />
              <SourceOfTruthBanner config={config} />
              {mfaRefused && (
                <div className="error-banner" role="alert">
                  <CircleHelp size={18} />
                  {mfaRefusedText} Current session unchanged.
                  <button
                    aria-label="Dismiss MFA sign-in notice"
                    onClick={() => setMFARefused(false)}
                  >
                    <X size={16} />
                  </button>
                </div>
              )}
              {signInFailed && (
                <div className="error-banner" role="alert">
                  <CircleHelp size={18} />
                  Sign-in failed; current session unchanged.
                  <button
                    aria-label="Dismiss sign-in failure notice"
                    onClick={() => setSignInFailed(false)}
                  >
                    <X size={16} />
                  </button>
                </div>
              )}
              <PageBoundary page={page}>
                {allowed ? (
                  <>
                    {config && !config.can_manage && (
                      <div
                        className="success-banner"
                        role="note"
                        aria-label="Session access"
                      >
                        <ShieldCheck size={17} aria-hidden="true" />
                        <span>
                          {config.admin_role === "user" ||
                          config.admin_role === "team_viewer" ||
                          config.admin_role === "team_admin"
                            ? `${config.admin_role === "team_admin" ? "Team administrator · team access" : "Team viewer · read-only access"} for ${config.viewer_team_ids.join(", ")}`
                            : config.admin_role === "operator"
                              ? "Operator · providers, models, MCP and rate policies; identity and governance changes require an administrator"
                              : "Read-only viewer · changes require an administrator session"}
                        </span>
                      </div>
                    )}
                    {error && (
                      <div className="error-banner">
                        <CircleHelp size={18} />
                        {error}
                        <button onClick={() => setError("")}>
                          <X size={16} />
                        </button>
                      </div>
                    )}
                    {notice && (
                      <div className="success-banner">
                        <Check size={17} />
                        {notice}
                      </div>
                    )}
                    {/* Pages with a PageTitle show these tabs on their title row. */}
                    {inEvals && page === "topics" && (
                      <PageTabs
                        label="Evals views"
                        tabs={evalTabs}
                        page={page}
                        onSelect={navigate}
                      />
                    )}
                    {page === "topics" && config && (
                      <TopicsPage
                        config={config}
                        csrf={csrf}
                        onOpenTraces={
                          explorerOn
                            ? (query) => {
                                setTraceSeed(query);
                                window.history.pushState(
                                  null,
                                  "",
                                  `#/traces?q=${encodeURIComponent(query)}`,
                                );
                                setPage("traces");
                              }
                            : undefined
                        }
                        onOpenAlerts={
                          pageAvailable(config, "alert_inbox") &&
                          featureAvailable(config, "alert_rules")
                            ? () => setPage("alert_inbox")
                            : undefined
                        }
                        onEvaluatorDraft={
                          featureAvailable(config, "evals") &&
                          can(config, "evals:manage") &&
                          pageAvailable(config, "evals")
                            ? (draft) => {
                                setEvaluatorSeed({
                                  ...draft.evaluator,
                                  filter: draft.rule_filter?.query,
                                });
                                window.history.pushState(null, "", "#/evals");
                                setPage("evals");
                              }
                            : undefined
                        }
                      />
                    )}
                    {page === "home" && config && (
                      <HomePage
                        config={config}
                        csrf={csrf}
                        onNavigate={navigate}
                      />
                    )}
                    {page === "analytics" && config && (
                      <AnalyticsPage
                        config={config}
                        csrf={csrf}
                        onInspectLogs={(filters) => {
                          setLogSeed(filters);
                          setPage("logs");
                        }}
                        onInspectTraces={
                          explorerOn
                            ? (a) => {
                                const p = new URLSearchParams();
                                if (a.scope !== "traces")
                                  p.set("scope", a.scope);
                                if (a.q) p.set("q", a.q);
                                p.set("from", a.from);
                                p.set("to", a.to);
                                setTraceSeed(undefined);
                                window.history.pushState(
                                  null,
                                  "",
                                  `#/traces?${p}`,
                                );
                                setPage("traces");
                              }
                            : undefined
                        }
                      />
                    )}
                    {page === "dashboards" && config && (
                      <DashboardsPage config={config} csrf={csrf} />
                    )}
                    {page === "logs" &&
                      config &&
                      (featureAvailable(config, "request_logs") &&
                      featureAvailable(config, "usage_analytics") ? (
                        <LogsPage
                          config={config}
                          csrf={csrf}
                          onSelect={setSelected}
                          onOpenRequest={journeyOn ? openRequest : undefined}
                          onOpenTrace={
                            tracesOn
                              ? (traceID) => setOpenTrace({ traceID })
                              : undefined
                          }
                          seed={logSeed}
                          onCreateAlert={createAlert}
                        />
                      ) : (
                        <Empty label="Request logs is disabled by configuration" />
                      ))}
                    {page === "traces" &&
                      config &&
                      (explorerOn ? (
                        (explorerScope === "sessions" &&
                          featureAvailable(config, "session_explorer")) ||
                        (explorerScope === "users" &&
                          featureAvailable(config, "end_user_pages")) ? (
                          <SessionsPage config={config} csrf={csrf} />
                        ) : (
                          <TracesPage
                            config={config}
                            csrf={csrf}
                            seedQuery={traceSeed}
                            onCreateAlert={createAlert}
                            onOpenRequest={journeyOn ? openRequest : undefined}
                            onOpenEvaluators={
                              featureAvailable(config, "evals") &&
                              can(config, "evals:read")
                                ? () => setPage("evals")
                                : undefined
                            }
                            onOpenPage={(next) => {
                              if (pageAvailable(config, next)) setPage(next);
                            }}
                          />
                        )
                      ) : (
                        <Empty label="The trace explorer is disabled by configuration" />
                      ))}
                    {page === "agent_usage" &&
                      config &&
                      (agentUsageOn ? (
                        <AgentUsagePage config={config} />
                      ) : (
                        <Empty label="The agents page is turned off. An administrator can turn on the agent_insights feature (it needs trace_explorer) under Settings, Features." />
                      ))}
                    {page === "agent_runs" &&
                      config &&
                      (agentRunsOn ? (
                        <AgentRunsPage config={config} tracesOn={explorerOn} />
                      ) : (
                        <Empty label="Agent runs are disabled by configuration" />
                      ))}
                    {page === "audit" &&
                      (config?.features.audit_explorer ? (
                        <AuditExplorerPage
                          canExport={Boolean(config.features.audit_export)}
                        />
                      ) : (
                        <Empty label="Administrative audit is disabled by configuration" />
                      ))}
                    {page === "models" && (
                      <ModelsPage
                        config={config}
                        csrf={csrf}
                        confirmation={
                          !editing &&
                          config &&
                          can(config, "models:manage") &&
                          savedModel &&
                          savedModel.csrf === csrf ? (
                            <ModelSaveConfirmation
                              model={savedModel.model}
                              result={savedModel.result}
                              config={config}
                              csrf={csrf}
                              onClose={() => setSavedModel(null)}
                            />
                          ) : undefined
                        }
                        setDisabled={
                          config &&
                          policyCatalogValid &&
                          !deniedModelConfigs.has(config)
                            ? async (model, version) => {
                                await modelWrite("PUT", model, version);
                              }
                            : undefined
                        }
                        setEditing={(model, result) => {
                          setSavedModel(null);
                          setEditingTest(
                            result
                              ? { result, authority: modelAuthority, csrf }
                              : undefined,
                          );
                          setEditing(model);
                        }}
                        openProviders={() => setPage("providers")}
                        catalogSource={catalogSource}
                        setCatalogSource={setCatalogSource}
                        onChanged={setConfig}
                        openSettings={() => setPage("configuration")}
                      />
                    )}
                    {page === "providers" &&
                      ((config?.features.provider_catalog &&
                        can(config, "providers:read")) ||
                      streamTimeoutEditorAvailable(config) ? (
                        <ProvidersPage
                          config={config}
                          csrf={csrf}
                          onChanged={async (signal) => {
                            const request = authRequest.current;
                            const next = await getConfig(signal);
                            if (
                              authRequest.current === request &&
                              !signal?.aborted
                            )
                              setConfig(next);
                          }}
                          onAddModel={(id) => {
                            setCatalogSource("connection:" + id);
                            setPage("models");
                          }}
                        />
                      ) : (
                        <Empty label="Provider catalog is disabled by configuration" />
                      ))}
                    {page === "keys" &&
                      (config?.features.api_access_catalog ||
                      config?.features.identity_management ? (
                        <KeysPage
                          config={config}
                          csrf={csrf}
                          onNavigate={setPage}
                        />
                      ) : (
                        <Empty label="API access catalog is disabled by configuration" />
                      ))}
                    {page === "mcp" && (
                      <MCPPage
                        config={config}
                        csrf={csrf}
                        onChanged={async () => setConfig(await getConfig())}
                      />
                    )}
                    {page === "usage_tags" && config && (
                      <UsageTagsPage config={config} csrf={csrf} />
                    )}
                    {page === "attribution_groups" && config && (
                      <AttributionGroupsPage config={config} csrf={csrf} />
                    )}
                    {page === "customer_portal" && config && (
                      <CustomerPortalPage config={config} csrf={csrf} />
                    )}
                    {page === "skills" && config && (
                      <SkillRegistryPage config={config} csrf={csrf} />
                    )}
                    {page === "prompts" && config && (
                      <PromptRegistryPage config={config} csrf={csrf} />
                    )}
                    {page === "extensions" && config && (
                      <ExtensionsPage config={config} csrf={csrf} />
                    )}
                    {page === "local_inference" && config && (
                      <LocalInferencePage
                        config={config}
                        csrf={csrf}
                        onChanged={async () => setConfig(await getConfig())}
                      />
                    )}
                    {page === "queues" && config && (
                      <DurableQueuesPage config={config} csrf={csrf} />
                    )}
                    {page === "retention" && config && (
                      <RetentionPage config={config} csrf={csrf} />
                    )}
                    {page === "data_governance" && config && (
                      <DataGovernancePage config={config} csrf={csrf} />
                    )}
                    {page === "durability" && (
                      <DurabilityPage config={config} />
                    )}
                    {page === "quotas" && config && (
                      <BudgetWorkspace
                        key={policyID}
                        config={config}
                        csrf={csrf}
                        policyID={policyID}
                      />
                    )}
                    {page === "entitlements" && config && (
                      <EntitlementsPage config={config} csrf={csrf} />
                    )}
                    {page === "teams" && (
                      <TeamsPage
                        key={renderedHash}
                        config={config}
                        csrf={csrf}
                      />
                    )}
                    {page === "content_capture" && config && (
                      <ContentCapturePage config={config} csrf={csrf} />
                    )}
                    {page === "recycle_bin" && config && (
                      <RecycleBinPage config={config} csrf={csrf} />
                    )}
                    {page === "guardrails" && config && (
                      <GuardrailsPage config={config} csrf={csrf} />
                    )}
                    {page === "webhooks" &&
                      config?.features.event_webhooks &&
                      can(config, "event_webhooks:manage") && (
                        <EventWebhooksPage
                          key={`${config.admin_user_id}:${csrf}`}
                          csrf={csrf}
                          viewer={config.admin_user_id ?? ""}
                        />
                      )}
                    {page === "alerts" && config && (
                      <AlertChannelsPage config={config} csrf={csrf} />
                    )}
                    {page === "alert_inbox" && config && (
                      <AlertsPage
                        config={config}
                        csrf={csrf}
                        seedRule={alertSeed}
                        onSeedTaken={() => setAlertSeed(undefined)}
                        onOpenRequest={journeyOn ? openRequest : undefined}
                        onOpenTrace={
                          tracesOn
                            ? (traceID, spanID) =>
                                setOpenTrace({ traceID, spanID })
                            : undefined
                        }
                        onInspectLogs={
                          featureAvailable(config, "request_logs") &&
                          featureAvailable(config, "usage_analytics") &&
                          can(config, "logs:read")
                            ? (filters) => {
                                setLogSeed(filters);
                                setPage("logs");
                              }
                            : undefined
                        }
                      />
                    )}
                    {page === "mcp_connections" && config && (
                      <MCPConnectionsPage
                        key={JSON.stringify(mcpNotice)}
                        config={config}
                        csrf={csrf}
                        notice={mcpNotice}
                      />
                    )}
                    {page === "mcp_team" && config && (
                      <MCPTeamPage config={config} csrf={csrf} />
                    )}
                    {page === "mcp_servers" && config && (
                      <MCPServersPage config={config} csrf={csrf} />
                    )}
                    {page === "artifacts" && config && (
                      <ArtifactsPage config={config} csrf={csrf} />
                    )}
                    {page === "ai_hub" && config && (
                      <AIHubPage config={config} csrf={csrf} />
                    )}
                    {page === "agents" && config && (
                      <AgentsPage config={config} csrf={csrf} />
                    )}
                    {page === "vector_stores" && config && (
                      <VectorStoresPage
                        key={JSON.stringify([csrf, featureAccessKey(config)])}
                        config={config}
                        csrf={csrf}
                      />
                    )}
                    {page === "evals" && config && (
                      <EvalsPage
                        key={handoffScope + evalsLink}
                        config={config}
                        csrf={csrf}
                        handoffOwner={handoffOwner}
                        evaluatorSeed={evaluatorSeed}
                        onEvaluatorSeedTaken={() => setEvaluatorSeed(undefined)}
                        onOpenTrace={
                          featureAvailable(config, "trace_explorer") &&
                          featureAvailable(config, "span_store") &&
                          can(config, "logs:read")
                            ? (traceID, spanID) =>
                                setOpenTrace({ traceID, spanID })
                            : undefined
                        }
                      />
                    )}
                    {page === "batches" && config && (
                      <BatchesPage config={config} csrf={csrf} />
                    )}
                    {page === "fine_tuning" && config && (
                      <FineTuningPage config={config} csrf={csrf} />
                    )}
                    {page === "containers" && config && (
                      <ContainersPage config={config} csrf={csrf} />
                    )}
                    {page === "organizations" && config && (
                      <OrganizationsPage config={config} csrf={csrf} />
                    )}
                    {page === "my_organization" && config && (
                      <MyOrganizationPage
                        key={policyID}
                        config={config}
                        csrf={csrf}
                        policyID={policyID}
                      />
                    )}
                    {page === "access_groups" && config && (
                      <AccessGroupsPage
                        config={config}
                        csrf={csrf}
                        onChanged={setConfig}
                      />
                    )}
                    {page === "workloads" && config && (
                      <WorkloadsPage config={config} csrf={csrf} />
                    )}
                    {page === "account_security" && config && (
                      <AccountSecurityPage
                        config={config}
                        csrf={csrf}
                        product={productName(branding)}
                        onSignedOut={() => {
                          clearTestCalls();
                          setPlaygroundHandoffOwner(null);
                          authRequest.current++;
                          setCsrf("");
                          setConfig(null);
                          setPage("home");
                          setSelected(null);
                          setLogoutNotice(
                            "Your factors changed and this session ended. Sign in again.",
                          );
                        }}
                      />
                    )}
                    {page === "users" && config?.can_manage && (
                      <ConsoleUsersPage config={config} csrf={csrf} />
                    )}
                    {page === "rate_policies" && (
                      <RatePoliciesPage
                        key={policyID}
                        config={config}
                        csrf={csrf}
                        policyID={policyID}
                        onChanged={setConfig}
                      />
                    )}
                    {page === "access" &&
                      (config?.features.endpoint_catalog ? (
                        <EndpointsPage config={config} onNavigate={setPage} />
                      ) : (
                        <Empty label="API endpoint catalog is disabled by configuration" />
                      ))}
                    {page === "playground" &&
                      config?.features.playground &&
                      can(config, "playground:use") && (
                        <PlaygroundPage
                          key={handoffScope}
                          config={config}
                          csrf={csrf}
                          handoffOwner={handoffOwner}
                        />
                      )}
                    {page === "configuration" && (
                      <ConfigurationPage
                        config={config}
                        csrf={csrf}
                        onChanged={setConfig}
                        onBrandingSaved={setBranding}
                      />
                    )}
                    {config && csrf && (
                      <PageFlags
                        page={page}
                        config={config}
                        csrf={csrf}
                        onNavigate={navigate}
                        onChanged={setConfig}
                      />
                    )}
                  </>
                ) : (
                  <Empty
                    label={
                      !config
                        ? "Loading permissions"
                        : page === "traces" &&
                            can(config, "logs:read") &&
                            !explorerOn
                          ? // A flag-gated screen names its flag.
                            "The trace explorer is turned off. An administrator can turn on the trace_explorer feature (it needs span_store) under Settings, Features."
                          : page === "agent_runs" &&
                              can(config, "logs:read") &&
                              !agentRunsOn
                            ? "Agent runs are turned off. An administrator can turn on the agent_recognition feature (it needs agent_sessions and span_store) under Settings, Features."
                            : page === "topics" &&
                                can(config, "topics:read") &&
                                !topicsOn
                              ? topicsOffText
                              : "This page is outside your console permissions"
                    }
                  />
                )}
              </PageBoundary>
              {config?.features.management_mcp &&
                config.admin_user_id &&
                csrf && <PendingAgentChanges csrf={csrf} />}
            </PageTitleTabs.Provider>
          </main>
        </div>
      </div>
      {config && csrf && <AskAI config={config} csrf={csrf} />}
      {linkError && !selected && (
        <div className="modal-backdrop" onClick={closeSelected}>
          <div
            className="drawer"
            role="dialog"
            aria-label="Request details"
            onClick={(e) => e.stopPropagation()}
          >
            <button
              className="close-button"
              aria-label="Close"
              onClick={closeSelected}
            >
              <X size={20} />
            </button>
            <div className="eyebrow violet">REQUEST JOURNEY</div>
            <h2>Request details</h2>
            <div className="journey-error" role="alert">
              {linkError}
            </div>
          </div>
        </div>
      )}
      {selected &&
        (!scopedFeatureMode(config) ||
          featureAvailable(config, "request_logs")) && (
          <div className="modal-backdrop" onClick={closeSelected}>
            <div
              className="drawer"
              role="dialog"
              aria-label="Request details"
              onClick={(e) => e.stopPropagation()}
            >
              <button
                className="close-button"
                aria-label="Close"
                onClick={closeSelected}
              >
                <X size={20} />
              </button>
              <div className="eyebrow violet">REQUEST JOURNEY</div>
              <h2>Request details</h2>
              <p className="drawer-intro">
                Use these IDs to connect gateway logs and distributed traces.
              </p>
              {linkError && (
                <div className="journey-error" role="alert">
                  {linkError}
                </div>
              )}
              {journeyOn ? (
                <RequestJourneyPanel
                  key={requestDrawerKey}
                  requestID={selected.request_id}
                  event={selected}
                  onOpenRequest={openRequest}
                  onOpenTrace={
                    tracesOn
                      ? (traceID, spanID) => setOpenTrace({ traceID, spanID })
                      : undefined
                  }
                  csrf={csrf}
                  canErase={
                    config?.admin_role === "admin" &&
                    can(config, "retention:manage")
                  }
                />
              ) : (
                <div className="journey">
                  <div className="journey-node">
                    <span>1</span>
                    <div>
                      <strong>Client request</strong>
                      <small>
                        {time(selected.at)} · {selected.principal}
                      </small>
                    </div>
                  </div>
                  <div className="journey-line" />
                  <div className="journey-node">
                    <span>2</span>
                    <div>
                      <strong>Gateway routing</strong>
                      <small>
                        {selected.operation} · {selected.model}
                      </small>
                    </div>
                  </div>
                  <div className="journey-line" />
                  <div className="journey-node">
                    <span>3</span>
                    <div>
                      <strong>Upstream provider</strong>
                      <small>
                        {selected.provider || "No provider selected"} · HTTP{" "}
                        {selected.status}
                      </small>
                    </div>
                  </div>
                </div>
              )}
              {!journeyOn && (
                <RequestInspection
                  key={requestDrawerKey}
                  event={selected}
                  tracesOn={tracesOn}
                />
              )}
              <Detail label="Request ID" value={selected.request_id} copy />
              <Detail label="Trace ID" value={selected.trace_id} copy />
              {tracesOn && selected.trace_id && (
                <RequestTrace
                  requestID={selected.request_id}
                  traceID={selected.trace_id}
                  onOpen={(traceID, spanID) =>
                    setOpenTrace({ traceID, spanID })
                  }
                />
              )}
              {replayAllowed(config, isMCPOperation(selected.operation)) &&
                selected.request_id && (
                  <RequestReplay
                    key={selected.request_id}
                    requestID={selected.request_id}
                    teamID={selected.team || undefined}
                    mcp={isMCPOperation(selected.operation)}
                    csrf={csrf}
                    onOpenTrace={(traceID) => setOpenTrace({ traceID })}
                  />
                )}
              <RequestIdentityFields identity={selected} />
              {featureAvailable(config, "usage_valuation") &&
                can(config, "analytics:read") && (
                  <RequestCost valuation={selected.valuation} />
                )}
              {config?.features.usage_tags &&
                selected.tags &&
                Object.keys(selected.tags).length > 0 && (
                  <Detail
                    label="Client-declared tags"
                    value={JSON.stringify(selected.tags)}
                  />
                )}
              <Detail label="Duration" value={`${selected.duration_ms} ms`} />
              <Detail
                label="Tokens"
                value={
                  selected.input_tokens === undefined
                    ? "Not reported by provider"
                    : `${number(selected.input_tokens)} input · ${number(selected.output_tokens || 0)} output`
                }
              />
              <div className="drawer-note">
                <ShieldCheck size={18} /> Request and response bodies are not
                stored in analytics.
              </div>
              <CapturedContent
                key={requestDrawerKey}
                config={config}
                csrf={csrf}
                requestId={selected.request_id}
              />
            </div>
          </div>
        )}
      {openTrace && explorerOn && (
        <TraceDetail
          key={openTrace.traceID}
          config={config}
          csrf={csrf}
          mode="drawer"
          traceID={openTrace.traceID}
          focusSpanID={openTrace.spanID}
          onClose={() => setOpenTrace(null)}
          onOpenTrace={(traceID, spanID) => setOpenTrace({ traceID, spanID })}
          onOpenEvaluators={
            featureAvailable(config, "evals") && can(config, "evals:read")
              ? () => {
                  setOpenTrace(null);
                  setPage("evals");
                }
              : undefined
          }
          onOpenRequest={
            journeyOn
              ? (id) => {
                  setOpenTrace(null);
                  openRequest(id);
                }
              : undefined
          }
          onOpenPage={(next) => {
            if (pageAvailable(config, next)) {
              setOpenTrace(null);
              setPage(next);
            }
          }}
          onFilter={(query) => {
            setOpenTrace(null);
            setTraceSeed(query);
            window.history.pushState(
              null,
              "",
              `#/traces?q=${encodeURIComponent(query)}`,
            );
            setPage("traces");
          }}
        />
      )}
      {openTrace && tracesOn && !explorerOn && (
        <TraceDrawer
          key={openTrace.traceID}
          traceID={openTrace.traceID}
          focusSpanID={openTrace.spanID}
          onClose={() => setOpenTrace(null)}
          onOpenTrace={(traceID, spanID) => setOpenTrace({ traceID, spanID })}
          onOpenEvaluators={
            featureAvailable(config, "evals") && can(config, "evals:read")
              ? () => {
                  setOpenTrace(null);
                  setPage("evals");
                }
              : undefined
          }
          onOpenRequest={
            journeyOn
              ? (id) => {
                  setOpenTrace(null);
                  openRequest(id);
                }
              : undefined
          }
        />
      )}
      {editing &&
        policyCatalogValid &&
        can(config, "models:manage") &&
        config && (
          <ModelEditor
            catalog={configParameterCatalog(config)}
            features={config.features}
            model={editing}
            providers={config.providers}
            models={config.models}
            csrf={csrf}
            key={modelAuthority}
            conditionWrite={targetConditionAccess(
              config.target_condition_access,
            )}
            writeAllowed={!deniedModelConfigs.has(config)}
            systemPromptWrite={systemPromptAccess(config.system_prompt_access)}
            passthroughCapability={config.passthrough_access}
            targetHealthCapability={config.target_health_access}
            promptInventoryAllowed={
              config.admin_role === "admin" &&
              can(config, "prompts:read") &&
              !!config.features.prompt_registry
            }
            modelAuthority={modelAuthority}
            testAllowed={modelTestAvailable(config, editing)}
            initialTest={
              editingTest?.authority === modelAuthority &&
              editingTest.csrf === csrf
                ? editingTest.result
                : undefined
            }
            resilienceRead={can(config, "providers:read")}
            evaluatorUsageAllowed={
              featureAvailable(config, "alias_evaluator_usage") &&
              featureAvailable(config, "evaluators") &&
              can(config, "evals:read")
            }
            discoveryAllowed={
              !!config.features.external_model_catalog &&
              !!config.features.provider_model_discovery &&
              can(config, "catalog:read")
            }
            onClose={closeModelEditor}
            onSave={saveModel}
            onDelete={deleteModel}
            controlVersion={config.version}
            onUnpublish={unpublishModel}
            onRollback={rollbackModel}
          />
        )}
    </div>
  );
  return (
    <TeamNamesConfig.Provider value={config}>{shell}</TeamNamesConfig.Provider>
  );
}
