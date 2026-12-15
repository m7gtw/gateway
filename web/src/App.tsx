import { BackgroundField } from "./BackgroundField";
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
import {
  Activity,
  Blocks,
  Bot,
  BellRing,
  Siren,
  ShieldAlert,
  Trash2,
  Boxes,
  Check,
  CircleHelp,
  Gauge,
  History,
  Gavel,
  FileLock2,
  KeyRound,
  Users,
  Terminal,
  LogOut,
  Menu,
  ScrollText,
  Waypoints,
  ListTree,
  Cpu,
  Server,
  Settings2,
  ShieldCheck,
  X,
  Building2,
  Link2,
  ServerCog,
  Database,
  FlaskConical,
  Layers,
  GraduationCap,
  Box,
  Globe,
  LayoutDashboard,
} from "lucide-react";
import {
  api,
  getConfig,
  can,
  number,
  time,
  type Config,
  type Event,
  type Model,
  type Page,
} from "./api";
import { Detail, Empty, Login, ModelEditor } from "./components";
import { ModelsPage, ConfigurationPage } from "./pages";
import { AnalyticsPage } from "./AnalyticsPage";
import { DashboardsPage } from "./DashboardsPage";
import { mayLeave } from "./unsavedGuard";
import { PageTabs, type PageTab } from "./PageTabs";
import { GatewayMenu } from "./GatewayMenu";
import type { LogFilters } from "./logQuery";
import { LogsPage } from "./logs";
import {
  RequestJourneyPanel,
  fetchJourney,
  journeyIDFromHash,
} from "./RequestJourneyPanel";
import { RequestTrace, TraceDrawer } from "./TraceDrawer";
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
import { agentsAvailable } from "./agents.ts";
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
import { AlertsPage } from "./AlertsPage";
import { GuardrailsPage } from "./GuardrailsPage";
import { RecycleBinPage } from "./RecycleBinPage";
import { CapturedContent, ContentCapturePage } from "./ContentCapture";
import { PageBoundary } from "./PageBoundary";
import { EndpointsPage } from "./endpointsPage";
import { RatePoliciesPage } from "./ratePoliciesPage";
import { ConsoleUsersPage } from "./consoleUsersPage";
import { BrandMark } from "./BrandingEditor";
import { AskAI } from "./AskAI";
import { PendingAgentChanges } from "./ManagementMCPPanel";
import { useGatewayStatus } from "./gatewayStatus";
import { applyBranding, productName, type Branding } from "./branding";
import { NativeMFALogin } from "./NativeMFALogin";
import { AccountSecurityPage } from "./AccountSecurityPage";
import { readPendingView, type PendingView } from "./nativeMFA.ts";
import { CustomerViewPage } from "./CustomerViewPage";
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
function pageAvailable(config: Config | null, page: Page): boolean {
  // The agent registry is served by any agent protocol's flag.
  const featureOn =
    page === "agents"
      ? agentsAvailable(config)
      : featureAvailable(config, pageFeatures[page] ?? "ui");
  if (scopedFeatureMode(config) && !featureOn) return false;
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
// "ACCESS CONTROL" in the menu becomes "Access control" in the breadcrumb.
function sectionLabel(group?: string) {
  return group ? group[0] + group.slice(1).toLowerCase() : "Gateway";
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
  const [page, setPage] = useState<Page>(() => pageFromHash() ?? "analytics");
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
  const tracesOn =
    featureAvailable(config, "span_store") &&
    featureAvailable(config, "request_logs");
  // The trace explorer: the Traces screen, and the detail with
  // its waterfall, graph and tabs wherever a trace opens.
  const explorerOn =
    tracesOn &&
    featureAvailable(config, "trace_explorer") &&
    can(config, "logs:read");
  // Agent runs: the screen needs what the server's routes need.
  // The agents page.
  const agentUsageOn = explorerOn && featureAvailable(config, "agent_insights");
  const agentRunsOn =
    featureAvailable(config, "agent_recognition") &&
    featureAvailable(config, "agent_sessions") &&
    featureAvailable(config, "session_tracking") &&
    featureAvailable(config, "request_logs") &&
    featureAvailable(config, "usage_analytics") &&
    can(config, "logs:read");
  // Topics: the flag and its own read permission.
  const topicsOn =
    featureAvailable(config, "topics") && can(config, "topics:read");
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
  const modelOperation = useRef(0),
    modelAbort = useRef<AbortController | null>(null);
  const closeModelEditor = () => {
    modelOperation.current++;
    modelAbort.current?.abort();
    setEditing(null);
  };
  useEffect(() => {
    modelOperation.current++;
    modelAbort.current?.abort();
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
        // A link (#/analytics) opened by someone without the permission lands
        // on the first page the role can see, instead of an empty screen.
        setPage((current) =>
          pageAvailable(next, current)
            ? current
            : ((["analytics", "models", "keys", "providers"] as Page[]).find(
                (p) => pageAvailable(next, p),
              ) ?? current),
        );
        if (
          mcpNotice &&
          next.features.mcp_user_oauth &&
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
    if (next !== page && !mayLeave()) return;
    if (next === "logs") setLogSeed({});
    setPage(next);
  }
  async function logout() {
    if (!mayLeave()) return;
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
      setPage("analytics");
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
    payload?: unknown,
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
      const result = await api<{ version: number }>(
        "/models/" + encodeURIComponent(value.id),
        {
          method,
          body: JSON.stringify({
            version: reviewedVersion,
            ...(method === "PUT" ? { model: payload } : {}),
          }),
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
    // A model alias carries only its ID, canonical model (or, for a moving
    // alias, what it follows) and disabled state.
    const modelPayload = value.follows
      ? {
          id: value.id,
          follows: {
            family: value.follows.family,
            provider: value.follows.provider,
          },
          targets: [],
          passthrough: null,
          disabled: value.disabled,
        }
      : value.alias_of
        ? {
            id: value.id,
            alias_of: value.alias_of,
            targets: [],
            passthrough: null,
            disabled: value.disabled,
          }
        : {
            hub: value.hub,
            system_prompt: value.system_prompt,
            passthrough: value.passthrough ?? null,
            request_timeout: value.request_timeout,
            attempt_timeout: value.attempt_timeout,
            stream_timeouts: value.stream_timeouts,
            id: value.id,
            targets: value.targets,
            capabilities: value.capabilities,
            input_modalities: value.input_modalities,
            cache: value.cache,
            semantic_cache: value.semantic_cache,
            retry: value.retry,
            latency_routing: value.latency_routing,
            adaptive_routing: value.adaptive_routing,
            affinity: value.affinity,
            canary: value.canary,
            prompt_compression: value.prompt_compression,
            context_overflow: value.context_overflow,
            auto_route: value.auto_route,
            routing_strategy: value.routing_strategy,
            context_window_fallback: value.context_window_fallback,
            content_policy_fallback: value.content_policy_fallback,
            unsupported_parameters: value.unsupported_parameters,
            stream_usage: value.stream_usage,
            stream_settle_on_disconnect: value.stream_settle_on_disconnect,
            batch: value.batch,
            speech: value.speech,
            file_defaults: value.file_defaults,
            max_request_body_mib: value.max_request_body_mib,
            // models[].codex: edited in ModelCodexFields; passed on
            // as it stands so a save of another field does not erase it.
            codex: value.codex,
            disabled: value.disabled,
          };
    const result = await modelWrite(
      "PUT",
      value,
      reviewedVersion,
      modelPayload,
    );
    setNotice(`Model ${value.id} updated · version ${result.version}`);
    setTimeout(() => setNotice(""), 5000);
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
  const f = config?.features;
  // The Logs tabs depend on flag and permission; the menu item points at the
  // first one the role can open.
  const logTabs: PageTab[] = [
    ...(pageAvailable(config, "logs")
      ? [{ id: "logs" as Page, label: "Requests" }]
      : []),
    ...(featureAvailable(config, "durable_usage") &&
    can(config, "analytics:read")
      ? [{ id: "durability" as Page, label: "Delivery receipts" }]
      : []),
    ...(featureAvailable(config, "audit_explorer") && can(config, "audit:read")
      ? [{ id: "audit" as Page, label: "Admin audit" }]
      : []),
  ];
  // Topics sits under the Evals menu item, as a tab next to Evaluations.
  const evalTabs: PageTab[] = [
    ...(featureAvailable(config, "evals") && pageAvailable(config, "evals")
      ? [{ id: "evals" as Page, label: "Evaluations" }]
      : []),
    ...(topicsOn ? [{ id: "topics" as Page, label: "Topics" }] : []),
  ];
  const teamScopedRole = ["user", "team_viewer", "team_admin"].includes(
    config?.admin_role ?? "",
  );
  // Sections: what is observed, what the gateway routes, what is built, who
  // has access and how the product is configured. `show` combines flag and
  // role; the permission comes from menuPermissions.
  const allNav: {
    id: Page;
    label: string;
    icon: React.ReactNode;
    group: string;
    show?: boolean;
  }[] = [
    {
      id: "analytics",
      label: "Usage",
      icon: <Activity size={18} />,
      group: "OBSERVABILITY",
    },
    {
      id: "dashboards",
      label: "Dashboards",
      icon: <LayoutDashboard size={18} />,
      group: "OBSERVABILITY",
      show:
        featureAvailable(config, "custom_dashboards") &&
        featureAvailable(config, "usage_analytics"),
    },
    {
      id: logTabs[0]?.id ?? "logs",
      label: "Logs",
      icon: <ScrollText size={18} />,
      group: "OBSERVABILITY",
      show: logTabs.length > 0,
    },
    {
      id: "traces",
      label: "Traces",
      icon: <Waypoints size={18} />,
      group: "OBSERVABILITY",
      show: explorerOn,
    },
    {
      id: "agent_usage",
      label: "Agent usage",
      icon: <ListTree size={18} />,
      group: "OBSERVABILITY",
      show: agentUsageOn,
    },
    {
      id: "agent_runs",
      label: "Agent runs",
      icon: <ListTree size={18} />,
      group: "OBSERVABILITY",
      show: agentRunsOn,
    },
    {
      id: evalTabs[0]?.id ?? "evals",
      label: "Evals",
      icon: <FlaskConical size={18} />,
      group: "OBSERVABILITY",
      show: featureAvailable(config, "evals") || evalTabs.length > 0,
    },
    // What the alert rules found; the channels stay under Settings.
    {
      id: "alert_inbox",
      label: "Alerts",
      icon: <Siren size={18} />,
      group: "OBSERVABILITY",
      show: featureAvailable(config, "alert_rules"),
    },
    // First in Gateway: creating the key is the first step for any client,
    // and at the end of the menu nobody found it.
    {
      id: "keys",
      label: "Virtual keys",
      icon: <KeyRound size={18} />,
      group: "GATEWAY",
    },
    {
      id: "models",
      label: "Model catalog",
      icon: <Blocks size={18} />,
      group: "GATEWAY",
    },
    {
      id: "ai_hub",
      label: "AI hub",
      icon: <Globe size={18} />,
      group: "GATEWAY",
      show:
        featureAvailable(config, "public_model_hub") &&
        ["admin", "viewer", "operator"].includes(config?.admin_role || ""),
    },
    {
      id: "providers",
      label: "Providers",
      icon: <Server size={18} />,
      group: "GATEWAY",
    },
    {
      id: "local_inference",
      label: "Local inference",
      icon: <Cpu size={18} />,
      group: "GATEWAY",
      show: featureAvailable(config, "local_inference"),
    },
    {
      id: "guardrails",
      label: "Guardrails",
      icon: <ShieldAlert size={18} />,
      group: "GATEWAY",
      show: featureAvailable(config, "guardrails"),
    },
    {
      id: "rate_policies",
      label: "Rate policies",
      icon: <Gauge size={18} />,
      group: "GATEWAY",
    },
    {
      id: "prompts",
      label: "Prompt registry",
      icon: <Boxes size={18} />,
      group: "GATEWAY",
      show:
        featureAvailable(config, "prompt_registry") &&
        (config?.admin_role === "admin" ||
          featureAvailable(config, "prompt_scoped_read")),
    },
    {
      id: "skills",
      label: "Skill registry",
      icon: <Blocks size={18} />,
      group: "GATEWAY",
      show: featureAvailable(config, "skill_registry"),
    },
    {
      id: "mcp",
      label: "MCP registry",
      icon: <Boxes size={18} />,
      group: "GATEWAY",
    },
    {
      id: "mcp_servers",
      label: "MCP servers",
      icon: <ServerCog size={18} />,
      group: "GATEWAY",
      show: featureAvailable(config, "mcp_connect"),
    },
    {
      id: "artifacts",
      label: "Artifacts",
      icon: <Boxes size={18} />,
      group: "GATEWAY",
      show: featureAvailable(config, "artifacts"),
    },
    {
      id: "agents",
      label: "Agents",
      icon: <Link2 size={18} />,
      group: "GATEWAY",
      show: agentsAvailable(config),
    },
    {
      id: "vector_stores",
      label: "Vector stores",
      icon: <Database size={18} />,
      group: "GATEWAY",
      show: featureAvailable(config, "vector_stores"),
    },
    {
      id: "playground",
      label: "Playground",
      icon: <Terminal size={18} />,
      group: "DEVELOPER",
      show: featureAvailable(config, "playground"),
    },
    {
      id: "access",
      label: "API reference",
      icon: <Terminal size={18} />,
      group: "DEVELOPER",
    },
    {
      id: "mcp_team",
      label: "Team MCP",
      icon: <Link2 size={18} />,
      group: "DEVELOPER",
      show:
        (featureAvailable(config, "mcp_submissions") &&
          can(config, "mcp_submissions:submit")) ||
        (featureAvailable(config, "mcp_session_management") &&
          can(config, "mcp_sessions:read")),
    },
    {
      id: "mcp_connections",
      label: "MCP connections",
      icon: <Link2 size={18} />,
      group: "DEVELOPER",
      show:
        featureAvailable(config, "mcp_user_oauth") && !!config?.admin_user_id,
    },
    {
      id: "batches",
      label: "Batches",
      icon: <Layers size={18} />,
      group: "DEVELOPER",
      show: featureAvailable(config, "batches"),
    },
    {
      id: "fine_tuning",
      label: "Fine-tuning",
      icon: <GraduationCap size={18} />,
      group: "DEVELOPER",
      show: featureAvailable(config, "fine_tuning"),
    },
    {
      id: "containers",
      label: "Containers",
      icon: <Box size={18} />,
      group: "DEVELOPER",
      show: featureAvailable(config, "containers"),
    },
    {
      id: "teams",
      label: "Teams",
      icon: <Users size={18} />,
      group: "ACCESS CONTROL",
    },
    {
      id: "workloads",
      label: "Workloads",
      icon: <Bot size={18} />,
      group: "ACCESS CONTROL",
      show:
        featureAvailable(config, "identity_ownership") &&
        featureAvailable(config, "identity_management"),
    },
    {
      id: "users",
      label: "Console users",
      icon: <ShieldCheck size={18} />,
      group: "ACCESS CONTROL",
      show: featureAvailable(config, "console_users"),
    },
    {
      id: "organizations",
      label: "Organizations",
      icon: <Building2 size={18} />,
      group: "ACCESS CONTROL",
      show:
        featureAvailable(config, "organizations") &&
        !config?.admin_organization_id,
    },
    {
      id: "my_organization",
      label: "My organization",
      icon: <Building2 size={18} />,
      group: "ACCESS CONTROL",
      show: !!config?.admin_organization_id && !!config?.features.organizations,
    },
    {
      id: "access_groups",
      label: "Access groups",
      icon: <Boxes size={18} />,
      group: "ACCESS CONTROL",
      show: featureAvailable(config, "access_groups"),
    },
    {
      id: "quotas",
      label: "Budget & TPM",
      icon: <ShieldCheck size={18} />,
      group: "ACCESS CONTROL",
      show:
        !!(f?.budget_limits || f?.tpm_limits || f?.quota_management) &&
        !teamScopedRole,
    },
    {
      id: "entitlements",
      label: "Plans & entitlements",
      icon: <ShieldCheck size={18} />,
      group: "ACCESS CONTROL",
      show:
        featureAvailable(config, "entitlement_management") &&
        featureAvailable(config, "plan_entitlements"),
    },
    {
      id: "usage_tags",
      label: "Usage tags",
      icon: <Boxes size={18} />,
      group: "ACCESS CONTROL",
      show: featureAvailable(config, "usage_tags"),
    },
    {
      id: "attribution_groups",
      label: "Attribution groups",
      icon: <Boxes size={18} />,
      group: "ACCESS CONTROL",
      show: featureAvailable(config, "attribution_groups") && !teamScopedRole,
    },
    {
      id: "customer_portal",
      label: "Customer portal",
      icon: <Boxes size={18} />,
      group: "ACCESS CONTROL",
      // Team administrators manage their own teams' customers.
      show:
        featureAvailable(config, "customer_portal") &&
        (!teamScopedRole || config?.admin_role === "team_admin"),
    },
    {
      id: "configuration",
      label: "Settings & sources",
      icon: <Settings2 size={18} />,
      group: "SETTINGS",
    },
    {
      id: "alerts",
      label: "Alert channels",
      icon: <BellRing size={18} />,
      group: "SETTINGS",
      show: featureAvailable(config, "alert_channels"),
    },
    {
      id: "extensions",
      label: "Extensions",
      icon: <Blocks size={18} />,
      group: "SETTINGS",
      show: featureAvailable(config, "extensions"),
    },
    {
      id: "queues",
      label: "Durable queues",
      icon: <Layers size={18} />,
      group: "SETTINGS",
      show: featureAvailable(config, "durable_queues"),
    },
    {
      id: "retention",
      label: "Metadata retention",
      icon: <History size={18} />,
      group: "SETTINGS",
      show: featureAvailable(config, "metadata_retention"),
    },
    {
      id: "data_governance",
      label: "Data governance",
      icon: <Gavel size={18} />,
      group: "SETTINGS",
      show:
        config?.admin_role === "admin" &&
        (featureAvailable(config, "legal_holds") ||
          featureAvailable(config, "audit_retention") ||
          featureAvailable(config, "audit_tamper_evidence") ||
          featureAvailable(config, "end_user_deletion")),
    },
    {
      id: "content_capture",
      label: "Content capture",
      icon: <FileLock2 size={18} />,
      group: "SETTINGS",
      show: featureAvailable(config, "content_capture"),
    },
    {
      id: "recycle_bin",
      label: "Recycle bin",
      icon: <Trash2 size={18} />,
      group: "SETTINGS",
      show: featureAvailable(config, "recycle_bin"),
    },
    {
      id: "account_security",
      label: "Account security",
      icon: <KeyRound size={18} />,
      group: "ACCOUNT",
      // An operator control, not a tenant entitlement: every role keeps
      // access to its own factors while native console MFA is on.
      show: config?.features.local_mfa === true,
    },
  ];
  const nav = allNav.filter(
    (item) => item.show !== false && pageAvailable(config, item.id),
  );
  const inLogs = logTabs.some((tab) => tab.id === page);
  const inEvals = evalTabs.some((tab) => tab.id === page);
  const current = inLogs
    ? nav.find((item) => item.label === "Logs")
    : inEvals
      ? nav.find((item) => item.label === "Evals")
      : nav.find((item) => item.id === page);
  const allowed = Boolean(current);
  return (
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
                {item.icon}
                <span>{item.label}</span>
                {current === item && <span className="nav-active-dot" />}
              </button>
            </React.Fragment>
          ))}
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
            {config?.features.management_mcp && csrf && (
              <PendingAgentChanges csrf={csrf} />
            )}
            <PageBoundary page={page}>
              {allowed ? (
                <>
                  {config && !config.can_manage && (
                    <div className="success-banner">
                      <ShieldCheck size={17} />{" "}
                      {config.admin_role === "user" ||
                      config.admin_role === "team_viewer" ||
                      config.admin_role === "team_admin"
                        ? `${config.admin_role === "team_admin" ? "Team administrator · team access" : "Team viewer · read-only access"} for ${config.viewer_team_ids.join(", ")}`
                        : config.admin_role === "operator"
                          ? "Operator · providers, models, MCP and rate policies; identity and governance changes require an administrator"
                          : "Read-only viewer · changes require an administrator session"}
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
                  {inLogs && (
                    <PageTabs
                      label="Logs views"
                      tabs={logTabs}
                      page={page}
                      onSelect={navigate}
                    />
                  )}
                  {inEvals && (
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
                              if (a.scope !== "traces") p.set("scope", a.scope);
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
                      setEditing={setEditing}
                      openProviders={() => setPage("providers")}
                      catalogSource={catalogSource}
                      setCatalogSource={setCatalogSource}
                    />
                  )}
                  {page === "providers" &&
                    ((config?.features.provider_catalog &&
                      can(config, "providers:read")) ||
                    streamTimeoutEditorAvailable(config) ? (
                      <ProvidersPage
                        config={config}
                        csrf={csrf}
                        onChanged={async () => setConfig(await getConfig())}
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
                  {page === "durability" && <DurabilityPage config={config} />}
                  {page === "quotas" && config && (
                    <BudgetWorkspace config={config} csrf={csrf} />
                  )}
                  {page === "entitlements" && config && (
                    <EntitlementsPage config={config} csrf={csrf} />
                  )}
                  {page === "teams" && (
                    <TeamsPage config={config} csrf={csrf} />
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
                    <VectorStoresPage config={config} csrf={csrf} />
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
                    <MyOrganizationPage config={config} csrf={csrf} />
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
                        setPlaygroundHandoffOwner(null);
                        authRequest.current++;
                        setCsrf("");
                        setConfig(null);
                        setPage("analytics");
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
                      config={config}
                      csrf={csrf}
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
            <div className="drawer" onClick={(e) => e.stopPropagation()}>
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
                  key={selected.request_id}
                  requestID={selected.request_id}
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
              <Detail label="Request ID" value={selected.request_id} copy />
              <Detail label="Trace ID" value={selected.trace_id} copy />
              {tracesOn && selected.trace_id && (
                <RequestTrace
                  requestID={selected.request_id}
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
              <Detail label="Key ID" value={selected.key_id} />
              <Detail label="Team" value={selected.team || "Unassigned"} />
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
            evaluatorUsageAllowed={
              featureAvailable(config, "alias_evaluator_usage") &&
              featureAvailable(config, "evaluators") &&
              can(config, "evals:read")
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
}
