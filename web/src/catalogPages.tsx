import { configParameterCatalog } from "./parameterCatalog.ts";
import {
  ProviderNetworkFields,
  ProviderNetworkSummary,
} from "./ProviderNetworkFields";
import {
  providerNetworkDefinition,
  readNetworkAccess,
  readNetworkEditor,
  readProxyPools,
  readNetworkFacts,
  networkProfileError,
  networkPayload,
  type NetworkReferences,
} from "./providerNetwork";
import type { ProviderNetwork } from "./api";
import { entityEnum } from "./entityConstraints.ts";
import { CacheStatusPanel } from "./CacheStatusPanel";
import { SemanticCachePanel } from "./SemanticCachePanel";
import { MCPToolsPanel } from "./MCPToolsPanel";
import { MCPExecutionSettingsPanel } from "./MCPExecutionSettingsPanel";
import { MCPToolSearchPanel } from "./MCPToolSearchPanel";
import { AssetDiscoveryPanel } from "./AssetDiscoveryPanel";
import { MCPExecutionAuditPanel } from "./MCPExecutionAuditPanel";
import { MCPIngressPanel } from "./MCPIngressPanel";
import { MCPAppsPolicyPanel } from "./MCPAppsPolicyPanel";
import { ManagementMCPPanel } from "./ManagementMCPPanel";
import { MCPTeamCredentials } from "./MCPTeamCredentials";
import { RoutingStatusPanel } from "./RoutingStatusPanel";
import {
  providerMetricsPathPattern,
  providerMetricsPayload,
  providerMetricsSettingsSummary,
  providerMetricsSummary,
} from "./providerMetrics";
import {
  type ProviderBatchStorage,
  providerBatchFields,
  providerBatchPayload,
} from "./providerBatchStorage";
import {
  providerLabelsPayload,
  providerLabelsText,
  providerRequestLabelsSummary,
} from "./providerRequestLabels";
import { ImageInputsPanel } from "./ImageInputsPanel";
import { FileInputsPanel } from "./FileInputsPanel";
import { ProxyPoolsPanel } from "./ProxyPoolsPanel";
import { StreamTimeoutsEditor } from "./StreamTimeoutsEditor";
import { ResiliencePolicyEditor } from "./ResiliencePolicyEditor";
import { ResiliencePanel } from "./ResiliencePanel";
import { can } from "./api";
import { bootstrapEnum } from "./bootstrapPolicy.ts";
import { matchingParameterCatalog } from "./parameterCatalog.ts";
import { useEffect, useRef, useState } from "react";
import {
  mcpDrift,
  mcpHealthSummary,
  mcpScheduleText,
  newerHealth,
  type MCPHealthResult,
  type MCPScheduledHealth,
  type MCPScheduledSettings,
} from "./mcpHealth";
import { Boxes, Search, Server, ShieldCheck } from "lucide-react";
import { AboutPanel } from "./AboutPanel";
import { MCPBootHistory } from "./MCPBootHistory";
import {
  api,
  type Config,
  type ProviderAuth,
  type ProviderPreset,
} from "./api";
import {
  ProviderCredentialsFields,
  ProviderPoolSummary,
} from "./ProviderCredentialsFields";
import {
  readProviderPoolDefinition,
  readProviderCredentialAccess,
  findProviderPoolView,
  providerPoolDraft,
  providerPoolPayload,
  providerPoolAccess,
  type ProviderPoolDraft,
} from "./providerCredentials";
import { ProviderAuthFields } from "./ProviderAuthFields";
import {
  providerProtocols,
  providerAuthPayload,
  readProviderAuth,
  resetAuthForProtocol,
  requiresFreshSecret,
  usesStaticSecret,
} from "./providerAuth";
import { Empty } from "./components";
import { ListToolbar } from "./ListToolbar";
import { matchesSearch } from "./listFilters";

// "Name: value" lines to a header map; the server validates names and
// refuses reserved ones, so the console does not duplicate that list.
function parseHeaders(text: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const line of text.split("\n")) {
    const at = line.indexOf(":");
    if (at > 0) out[line.slice(0, at).trim()] = line.slice(at + 1).trim();
  }
  return out;
}

// Header names, one per line or comma separated; the server validates them
// and refuses the names the gateway owns.
function parseHeaderNames(text: string): string[] {
  return text
    .split(/[\n,]/)
    .map((name) => name.trim())
    .filter(Boolean);
}

const deniedProviderConfigs = new WeakSet<Config>();

type ProviderView = "connections" | "integrations" | "resilience" | "cache";

const protocolLabel = (protocol: string) =>
  providerProtocols.find(([id]) => id === protocol)?.[1] || protocol;

// The catalog groups integrations into clickable cards that open the form
// already filled in, instead of a list with no action.
const integrationGroups: [string, string, (p: ProviderPreset) => boolean][] = [
  [
    "Native APIs",
    "Providers called in their own protocol, keeping features the OpenAI format does not carry.",
    (p) => !p.local && !p.template && p.protocol !== "openai",
  ],
  [
    "Cloud platforms",
    "Models hosted in your cloud account. The address includes your resource, region or workspace.",
    (p) => !!p.template,
  ],
  [
    "OpenAI-compatible APIs",
    "Hosted providers that speak the OpenAI API.",
    (p) => !p.local && !p.template && p.protocol === "openai",
  ],
  [
    "Local runtimes",
    "Model servers running on your own machines or cluster.",
    (p) => !!p.local,
  ],
];

function networkReferenceKey(
  provider: Config["providers"][number] | undefined,
): string {
  return JSON.stringify(provider?.network_references ?? null);
}
export function ProvidersPage({
  config,
  csrf,
  onChanged,
  onAddModel,
}: {
  config: Config | null;
  csrf: string;
  onChanged: () => Promise<void>;
  // Opens the model catalog on this connection's live models.
  onAddModel?: (providerID: string) => void;
}) {
  const providerRead = can(config, "providers:read");
  const providerWritable =
    can(config, "providers:manage") &&
    !!config?.features.provider_management &&
    !deniedProviderConfigs.has(config!);
  const providerSchemaValid = matchingParameterCatalog(
    configParameterCatalog(config),
  );
  const catalog = !!config?.features.provider_catalog && providerRead;
  const poolAccess = readProviderCredentialAccess(
    config?.provider_credential_access,
  );
  const poolPolicy = readProviderPoolDefinition(configParameterCatalog(config));
  const networkDefinition = providerNetworkDefinition(
    configParameterCatalog(config),
  );
  const networkAccess = readNetworkAccess(
    config?.provider_network_access,
    networkDefinition,
  );
  // Another connection's add, removal or references must not close an open
  // editor; the edited connection's own references are checked below.
  const networkAuthority = JSON.stringify([
    config?.features.provider_network,
    config?.provider_network_access,
    !!networkDefinition,
  ]);
  const providerAuthority = `${providerPoolAccess(config, csrf)}:${config?.admin_user_id}:${config?.admin_role}:${config?.permissions.join(",")}:${config?.features.provider_catalog}:${config?.features.provider_management}:${providerSchemaValid}:${networkAuthority}`;
  const currentProviderAuthority = useRef(providerAuthority);
  currentProviderAuthority.current = providerAuthority;

  const streamEditor =
    !!config?.features.stream_timeouts &&
    !!config.features.stream_timeout_management &&
    can(config, "resilience:read");
  const resilience =
    !!config &&
    ((providerRead &&
      (config.features.active_health_checks ||
        config.features.health_based_routing ||
        config.features.shared_circuit_breaker ||
        config.features.circuit_breaker ||
        config.features.weighted_routing ||
        config.features.destination_limits ||
        config.features.latency_routing ||
        config.features.adaptive_routing ||
        config.features.routing_affinity ||
        config.features.tool_aware_routing ||
        config.features.auto_route_session_hold ||
        config.features.canary_routing ||
        config.features.shared_routing_state)) ||
      (config.features.resilience_management &&
        can(config, "resilience:read")) ||
      streamEditor);
  const caching =
    providerRead &&
    !!config &&
    (config.features.exact_cache || config.features.semantic_cache);
  const tabs: [ProviderView, string][] = [
    ...(catalog
      ? ([
          ["connections", "Connections"],
          ...(config?.features.provider_presets !== false
            ? [["integrations", "Integrations"] as [ProviderView, string]]
            : []),
        ] as [ProviderView, string][])
      : []),
    ...(resilience
      ? ([["resilience", "Resilience"]] as [ProviderView, string][])
      : []),
    ...(caching ? ([["cache", "Cache"]] as [ProviderView, string][]) : []),
  ];
  const [query, setQuery] = useState("");
  const [directoryQuery, setDirectoryQuery] = useState("");
  const [protocolFilter, setProtocolFilter] = useState("");
  const [credentialFilter, setCredentialFilter] = useState("");
  const [editingID, setEditingID] = useState<string | null>(null);
  const [id, setID] = useState("");
  const [baseURL, setBaseURL] = useState("");
  const [protocol, setProtocol] = useState("openai");
  const [apiVersion, setAPIVersion] = useState("");
  const [secret, setSecret] = useState("");
  const [poolDraft, setPoolDraft] = useState<ProviderPoolDraft | null>(null);
  const [originalPool, setOriginalPool] = useState(false);
  const [networkDraft, setNetworkDraft] = useState<ProviderNetwork | null>(
    null,
  );
  const [networkDirty, setNetworkDirty] = useState(false);
  const [networkRefs, setNetworkRefs] = useState<NetworkReferences | null>(
    null,
  );
  const [networkIssue, setNetworkIssue] = useState("");
  const [networkPools, setNetworkPools] = useState<string[]>([]);
  const [originalNetwork, setOriginalNetwork] = useState(false);
  const providerOperation = useRef(0);
  const providerRequest = useRef<AbortController | null>(null);
  // The network references reviewed when the editor opened for a connection.
  const reviewedNetworkRefs = useRef("");
  const [preset, setPreset] = useState("");
  const [auth, setAuth] = useState<ProviderAuth>({ type: "bearer" });
  const [originalAuthType, setOriginalAuthType] = useState("bearer");
  const [draftVersion, setDraftVersion] = useState<number | null>(null);
  const [authIssue, setAuthIssue] = useState("");
  const [customEndpointURL, setCustomEndpointURL] = useState("");
  // Fixed provider headers, one "Name: value" per line; never credentials.
  const [headersText, setHeadersText] = useState("");
  // Client headers forwarded to this provider, one name per line.
  const [forwardText, setForwardText] = useState("");
  // The model server's own metrics (provider_metrics_scrape). Kept
  // and sent back even while the flag is off: the server rebuilds the
  // provider on every save, so leaving them out would clear them.
  const [metricsPath, setMetricsPath] = useState("");
  // Static request labels of a Vertex AI connection, as name: value lines.
  const [labelsText, setLabelsText] = useState("");
  // Vertex AI Priority PayGo of the connection (vertex_priority_paygo):
  // "" (off), "on" or "provisioned_first", sent back on every save.
  const [priorityPayGo, setPriorityPayGo] = useState("");
  const [metricsCredential, setMetricsCredential] = useState(false);
  // Vertex AI and Bedrock batch storage (provider_batches).
  const [batchStorage, setBatchStorage] = useState<ProviderBatchStorage>({});
  const [batchStored, setBatchStored] = useState(false);
  const [httpVersion, setHTTPVersion] = useState("");
  const [presets, setPresets] = useState<ProviderPreset[]>([]);
  const staticSecret = usesStaticSecret(auth.type);
  const [selectedView, setView] = useState<ProviderView>("connections");
  const view = tabs.some(([id]) => id === selectedView)
    ? selectedView
    : tabs[0]?.[0];
  useEffect(() => {
    if (!catalog || !providerSchemaValid) {
      setEditingID(null);
      setDraftVersion(null);
      setSecret("");
      setPresets([]);
      return;
    }
    if (config?.features.provider_presets === false) {
      setPresets([]);
      return;
    }
    if ((editingID === null && view !== "integrations") || presets.length)
      return;
    const abort = new AbortController();
    api<{ data: ProviderPreset[] }>("/provider-presets", {
      signal: abort.signal,
    })
      .then((r) => {
        if (!abort.signal.aborted)
          setPresets(Array.isArray(r?.data) ? r.data : []);
      })
      .catch(() => {
        if (!abort.signal.aborted) setPresets([]);
      });
    return () => abort.abort();
  }, [
    config?.features.provider_presets,
    editingID,
    view,
    catalog,
    providerSchemaValid,
  ]);
  useEffect(() => {
    providerOperation.current++;
    providerRequest.current?.abort();
    setPoolDraft(null);
    setOriginalPool(false);
    setNetworkDraft(null);
    setNetworkDirty(false);
    setNetworkRefs(null);
    setNetworkIssue("");
    setOriginalNetwork(false);
    setEditingID(null);
    setDraftVersion(null);
    setSecret("");
    setAuthIssue("");
    setAuth({ type: "bearer" });
    setBaseURL("");
    setHeadersText("");
    setForwardText("");
    setMetricsPath("");
    setMetricsCredential(false);
    setPriorityPayGo("");
    setBatchStorage({});
    setBatchStored(false);
    setCustomEndpointURL("");
    setPreset("");
    setAPIVersion("");
    setHTTPVersion("");
    setBusy(false);
  }, [
    config?.admin_user_id,
    config?.admin_role,
    catalog,
    providerSchemaValid,
    config?.features.provider_management,
    config?.permissions.includes("providers:manage"),
    config?.features.provider_credential_pools,
    config?.features.provider_credential_cooldowns,
    poolAccess.pool_write,
    poolAccess.cooldown_write,
    networkAuthority,
    csrf,
  ]);
  useEffect(() => {
    providerOperation.current++;
    providerRequest.current?.abort();
    setBusy(false);
    setSecret("");
    setPoolDraft((d) =>
      d
        ? { ...d, entries: d.entries.map((v) => ({ ...v, secret: "" })) }
        : null,
    );
  }, [id, protocol, JSON.stringify(auth), baseURL, apiVersion, preset]);
  useEffect(
    () => () => {
      providerOperation.current++;
      providerRequest.current?.abort();
    },
    [],
  );
  // A concurrent removal of the edited connection, or a change to its own
  // network references, closes its editor, so a draft is never validated
  // against stale references or kept for a connection that no longer exists.
  const editedProvider = editingID
    ? config?.providers.find((p) => p.id === editingID)
    : undefined;
  const editedNetworkRefs = networkReferenceKey(editedProvider);
  useEffect(() => {
    if (
      editingID &&
      (!editedProvider || editedNetworkRefs !== reviewedNetworkRefs.current)
    )
      closeProviderEditor();
  }, [editingID, !!editedProvider, editedNetworkRefs]);
  function closeProviderEditor() {
    providerOperation.current++;
    providerRequest.current?.abort();
    setEditingID(null);
    setDraftVersion(null);
    setSecret("");
    setPoolDraft(null);
    setOriginalPool(false);
    setNetworkDraft(null);
    setNetworkDirty(false);
    setNetworkRefs(null);
    setNetworkIssue("");
    setOriginalNetwork(false);
    setBusy(false);
  }
  function applyPreset(id: string) {
    setPreset(id);
    const p = presets.find((x) => x.id === id);
    if (!p) return;
    setProtocol(p.protocol);
    setBaseURL(p.base_url);
    setAPIVersion(p.protocol === "anthropic" ? "2023-06-01" : "");
    setSecret("");
    try {
      setAuth(
        readProviderAuth(p.auth, p.protocol, configParameterCatalog(config)),
      );
      setAuthIssue("");
    } catch (e) {
      setAuthIssue((e as Error).message);
    }
  }
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  function openEditor(provider?: Config["providers"][number]) {
    providerOperation.current++;
    providerRequest.current?.abort();
    setPoolDraft(null);
    setOriginalPool(!!provider?.credentials?.length);
    setNetworkDirty(false);
    setNetworkDraft(null);
    setNetworkRefs(null);
    setNetworkIssue("");
    const facts = provider
      ? readNetworkFacts(
          provider.network_policy,
          config?.features.provider_network === true,
        )
      : null;
    setOriginalNetwork(!!facts?.configured);
    if (networkAccess.write && networkDefinition) {
      if (provider) {
        // An existing provider may require only its admitted pools.
        const pools =
          readProxyPools(
            (provider as { network_proxy_pools?: unknown }).network_proxy_pools,
          ) ?? [];
        const n = readNetworkEditor(
          provider,
          networkDefinition,
          config?.features.provider_network === true,
          pools,
        );
        if (n) {
          setNetworkDraft(n.profile);
          setNetworkRefs(n.references);
          setNetworkPools(pools);
        } else
          setNetworkIssue(
            "Network policy metadata is unavailable. Reload the console before editing this provider.",
          );
      } else {
        setNetworkRefs(networkAccess.references);
        setNetworkPools(networkAccess.pools);
      }
    } else if (provider && !facts && networkDefinition)
      setNetworkIssue(
        "Network policy metadata is unavailable. Reload before editing this provider.",
      );
    const version = config?.version;
    const validVersion =
      typeof version === "number" &&
      Number.isSafeInteger(version) &&
      version >= 0;
    setDraftVersion(validVersion ? version : null);
    reviewedNetworkRefs.current = networkReferenceKey(provider);
    setEditingID(provider?.id || "");
    setID(provider?.id || "");
    setBaseURL(provider?.base_url || "");
    setProtocol(provider?.protocol || "openai");
    setAPIVersion(provider?.api_version || "");
    setPreset(provider?.preset || "");
    setCustomEndpointURL(
      provider?.custom_endpoint === true ? provider.base_url : "",
    );
    try {
      if (!validVersion)
        throw new Error(
          "Configuration version is unavailable. Reload before editing this connection.",
        );
      const next = readProviderAuth(
        provider?.auth,
        provider?.protocol || "openai",
      );
      if (provider?.auth_type !== undefined && provider.auth_type !== next.type)
        throw new Error(
          "Unsupported authentication settings. This connection is read-only; review its configuration with a compatible API before editing.",
        );
      if (provider?.credentials !== undefined) {
        const view = poolPolicy
          ? findProviderPoolView(config?.providers, provider.id, poolPolicy)
          : null;
        if (!view)
          throw new Error(
            "Credential pool metadata is unavailable or unsupported. This connection is read-only.",
          );
        setPoolDraft(providerPoolDraft(view));
      }
      setAuth(next);
      setOriginalAuthType(next.type);
      setAuthIssue("");
    } catch (e) {
      setAuthIssue((e as Error).message);
    }
    setHTTPVersion(provider?.http_version || "");
    setHeadersText(
      Object.entries(provider?.headers || {})
        .map(([name, value]) => `${name}: ${value}`)
        .join("\n"),
    );
    setForwardText((provider?.forward_client_headers || []).join("\n"));
    setMetricsPath(provider?.metrics_path || "");
    setMetricsCredential(provider?.metrics_credential === true);
    setLabelsText(providerLabelsText(provider?.request_labels));
    setPriorityPayGo(
      provider?.priority_paygo && provider.priority_paygo !== "off"
        ? provider.priority_paygo
        : "",
    );
    setBatchStorage({ ...(provider?.batch || {}) });
    setBatchStored(Boolean(provider?.batch));
    setSecret("");
    setMessage("");
  }
  function openPreset(preset: ProviderPreset) {
    openEditor();
    setID(preset.id);
    applyPreset(preset.id);
  }
  async function save(e: React.FormEvent) {
    e.preventDefault();
    if (
      !config ||
      !catalog ||
      !providerSchemaValid ||
      !providerWritable ||
      !config.features.provider_management ||
      draftVersion === null ||
      authIssue ||
      networkIssue ||
      (originalNetwork && !networkAccess.write) ||
      ((originalPool || poolDraft) && !poolAccess.pool_write)
    )
      return;
    const operation = ++providerOperation.current,
      controller = new AbortController();
    providerRequest.current?.abort();
    providerRequest.current = controller;
    const valid = () =>
      providerOperation.current === operation &&
      currentProviderAuthority.current === providerAuthority &&
      !controller.signal.aborted;
    setBusy(true);
    setMessage("");
    try {
      if (
        !poolDraft &&
        (originalPool ||
          requiresFreshSecret(editingID, originalAuthType, auth.type)) &&
        !secret
      )
        throw new Error("This authentication change requires a fresh API key.");
      if (poolDraft && (!poolPolicy || !staticSecret))
        throw new Error(
          "Remove the pool before changing to a cloud-identity or keyless authentication mode.",
        );
      const pool =
        poolDraft && poolPolicy
          ? providerPoolPayload(poolDraft, poolPolicy)
          : null;
      const authPayload = providerAuthPayload(
        auth,
        protocol,
        configParameterCatalog(config),
      );
      await api(
        `/providers/${encodeURIComponent(id)}`,
        {
          method: "PUT",
          signal: controller.signal,
          body: JSON.stringify({
            version: draftVersion,
            provider: {
              id,
              protocol,
              base_url: baseURL,
              api_version:
                protocol === "anthropic" || protocol === "runway"
                  ? apiVersion
                  : "",
              ...(preset ? { preset } : {}),
              // Omitted when empty: the server rebuilds the provider on
              // every save, so leaving it out also clears old headers.
              ...(httpVersion ? { http_version: httpVersion } : {}),
              ...(headersText.trim()
                ? { headers: parseHeaders(headersText) }
                : {}),
              ...(parseHeaderNames(forwardText).length
                ? { forward_client_headers: parseHeaderNames(forwardText) }
                : {}),
              ...providerMetricsPayload(metricsPath, metricsCredential),
              ...providerLabelsPayload(labelsText),
              ...(priorityPayGo ? { priority_paygo: priorityPayGo } : {}),
              ...providerBatchPayload(batchStorage, batchStored),
              auth: authPayload,
              ...networkPayload(
                networkDirty,
                networkDraft,
                networkDefinition,
                networkRefs,
                networkPools,
              ),
              ...(pool
                ? pool.provider
                : originalPool
                  ? { credentials: [] }
                  : {}),
            },
            secret: staticSecret && !pool ? secret : "",
            ...(pool ? { credential_secrets: pool.credential_secrets } : {}),
          }),
        },
        csrf,
      );
      if (!valid()) return;
      closeProviderEditor();
      await onChanged();
    } catch (e) {
      if (!valid()) return;
      const status = (e as Error & { status?: number }).status;
      if (status === 401 || status === 403 || status === 404) {
        deniedProviderConfigs.add(config);
        closeProviderEditor();
        setAuthIssue("");
      }
      setMessage((e as Error).message);
    } finally {
      if (valid()) setBusy(false);
    }
  }
  async function remove(id: string) {
    if (
      !config ||
      !providerWritable ||
      !window.confirm(
        `Remove the managed configuration for ${id}? A YAML provider reverts to its declared settings; a console provider is removed.`,
      )
    )
      return;
    const operation = ++providerOperation.current,
      controller = new AbortController();
    providerRequest.current?.abort();
    providerRequest.current = controller;
    const valid = () =>
      providerOperation.current === operation &&
      currentProviderAuthority.current === providerAuthority &&
      !controller.signal.aborted;
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/providers/${encodeURIComponent(id)}`,
        {
          method: "DELETE",
          signal: controller.signal,
          body: JSON.stringify({ version: config.version }),
        },
        csrf,
      );
      if (valid()) await onChanged();
    } catch (e) {
      if (!valid()) return;
      if (
        [401, 403, 404].includes((e as Error & { status?: number }).status ?? 0)
      ) {
        deniedProviderConfigs.add(config);
        closeProviderEditor();
      }
      setMessage((e as Error).message);
    } finally {
      if (valid()) setBusy(false);
    }
  }
  const providers = (config?.providers || []).filter(
    (p) =>
      matchesSearch(query, p.id, p.protocol, p.base_url) &&
      (!protocolFilter || p.protocol === protocolFilter) &&
      (!credentialFilter ||
        (p.credential_configured ? "present" : "missing") === credentialFilter),
  );
  const canConnect = (preset: ProviderPreset) =>
    providerWritable &&
    providerSchemaValid &&
    (preset.protocol !== "anthropic" || !!config.features.anthropic_messages) &&
    (preset.protocol !== "gemini" ||
      !!config.features.gemini_generate_content) &&
    (preset.protocol !== "systemone" || !!config.features.systemone_decisions);
  const directory = presets.filter((p) =>
    matchesSearch(directoryQuery, p.id, p.name, p.protocol, p.base_url),
  );
  return (
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">GATEWAY / PROVIDERS</div>
          <h1>Providers</h1>
          <p>
            The upstream APIs your gateway sends traffic to, how it behaves when
            they fail, and what it can answer without calling them.
          </p>
        </div>
        <div className="identity-actions">
          {catalog && (
            <span className="count-pill">
              {config?.providers.length || 0} providers
            </span>
          )}
          {catalog &&
            providerWritable &&
            config?.features.provider_management &&
            providerSchemaValid && (
              <button
                className="identity-button primary"
                onClick={() => openEditor()}
              >
                Add provider
              </button>
            )}
        </div>
      </div>
      {message && (
        <div className="identity-message" role="alert">
          {message}
        </div>
      )}
      {config?.features.provider_metrics_scrape &&
        providerMetricsSettingsSummary(config) && (
          <p className="feature-help provider-metrics-settings">
            {providerMetricsSettingsSummary(config)}
          </p>
        )}
      {config?.features.provider_request_labels &&
        providerRequestLabelsSummary(config) && (
          <p className="feature-help provider-request-labels-settings">
            {providerRequestLabelsSummary(config)}
          </p>
        )}
      {config?.features.proxy_pools && can(config, "providers:read") && (
        <ProxyPoolsPanel refresh={`${config.admin_user_id}:${message}`} />
      )}
      {catalog &&
        config?.features.provider_management &&
        providerSchemaValid &&
        editingID !== null &&
        providerWritable && (
          <form className="panel identity-form" onSubmit={(e) => void save(e)}>
            <div className="panel-head">
              <h3>{editingID ? `Edit ${editingID}` : "Add provider"}</h3>
            </div>
            {draftVersion !== null && (
              <p className="feature-help">
                Draft configuration version {draftVersion}. Close and reopen the
                editor to review a newer configuration.
              </p>
            )}
            {authIssue ? (
              <p role="alert">{authIssue}</p>
            ) : (
              <div className="identity-grid">
                {!editingID &&
                  config?.features.provider_presets !== false &&
                  presets.length > 0 && (
                    <label className="identity-wide">
                      Preset
                      <select
                        value={preset}
                        onChange={(e) => applyPreset(e.target.value)}
                        aria-label="Provider preset"
                      >
                        <option value="">Custom endpoint</option>
                        {presets.map((p) => (
                          <option key={p.id} value={p.id}>
                            {p.name}
                            {p.template ? " (fill in the URL)" : ""}
                          </option>
                        ))}
                      </select>
                    </label>
                  )}
                <label>
                  Provider ID
                  <input
                    value={id}
                    onChange={(e) => setID(e.target.value.toLowerCase())}
                    disabled={Boolean(editingID)}
                    pattern="[a-z][a-z0-9_-]{0,63}"
                    maxLength={64}
                    required
                    placeholder="deepinfra"
                  />
                </label>
                <label>
                  Protocol
                  <select
                    value={protocol}
                    onChange={(e) => {
                      setProtocol(e.target.value);
                      setAuth(resetAuthForProtocol(e.target.value, auth));
                      setSecret("");
                      setAPIVersion(
                        e.target.value === "anthropic"
                          ? "2023-06-01"
                          : e.target.value === "runway"
                            ? "2024-11-06"
                            : "",
                      );
                    }}
                  >
                    {providerProtocols
                      .filter(
                        ([id, , flag]) =>
                          !flag || config?.features[flag] || id === protocol,
                      )
                      .map(([id, label]) => (
                        <option key={id} value={id}>
                          {label}
                        </option>
                      ))}
                  </select>
                </label>
                {protocol === "cloudflare_ai" && (
                  <p>
                    Replace <code>your-account-id</code> with your Cloudflare
                    account ID before saving. Use the Workers AI API token as
                    the credential.
                  </p>
                )}
                <label>
                  Base URL
                  <input
                    type="url"
                    value={baseURL}
                    onChange={(e) => setBaseURL(e.target.value)}
                    required
                    placeholder="https://api.deepinfra.com/v1/openai"
                  />
                </label>
                {(protocol === "anthropic" || protocol === "runway") && (
                  <label>
                    Native API version
                    <input
                      value={apiVersion}
                      onChange={(e) => setAPIVersion(e.target.value)}
                      pattern="[0-9]{4}-[0-9]{2}-[0-9]{2}"
                      placeholder="2023-06-01"
                    />
                  </label>
                )}
                <label>
                  HTTP version
                  <select
                    value={httpVersion}
                    onChange={(e) => setHTTPVersion(e.target.value)}
                    aria-label="HTTP version"
                  >
                    <option value="">
                      Automatic (HTTP/2; HTTP/1.1 for Google)
                    </option>
                    {bootstrapEnum("providers[].http_version").values.map(
                      (v) => (
                        <option key={v} value={v}>
                          {v === "auto"
                            ? "Automatic (explicit)"
                            : v === "http1"
                              ? "HTTP/1.1"
                              : "HTTP/2"}
                        </option>
                      ),
                    )}
                  </select>
                </label>
                <label>
                  Fixed headers (optional, one per line)
                  <textarea
                    value={headersText}
                    onChange={(e) => setHeadersText(e.target.value)}
                    rows={2}
                    placeholder="anthropic-workspace-id: wrkspc_..."
                    aria-describedby="provider-headers-help"
                  />
                  <small id="provider-headers-help">
                    Sent on every call to this provider. Not for credentials:
                    values are visible to administrators.
                  </small>
                </label>
                <label>
                  Forwarded client headers (optional, one name per line)
                  <textarea
                    value={forwardText}
                    onChange={(e) => setForwardText(e.target.value)}
                    rows={2}
                    placeholder="OpenAI-Beta"
                    aria-describedby="provider-forward-help"
                  />
                  <small id="provider-forward-help">
                    Copied from the client&apos;s request to this provider, as
                    sent. Nothing else the client sends is forwarded;
                    credential, cookie, tracing and signing headers are refused.
                  </small>
                </label>
                {(config.features.provider_static_labels ||
                  labelsText.trim()) &&
                  protocol === "gemini" && (
                    <label>
                      Static request labels (optional, one per line)
                      <textarea
                        value={labelsText}
                        onChange={(e) => setLabelsText(e.target.value)}
                        rows={2}
                        placeholder="app: m7gtw"
                        aria-describedby="provider-labels-help"
                      />
                      <small id="provider-labels-help">
                        Vertex AI only: sent as request labels on every
                        generateContent call of this connection while the
                        provider_static_labels flag is on, so the cloud bill can
                        be filtered by them. Lowercase letters, digits, _ and -.
                      </small>
                    </label>
                  )}
                {(config.features.vertex_priority_paygo || priorityPayGo) &&
                  protocol === "gemini" && (
                    <label>
                      Vertex AI Priority PayGo
                      <select
                        value={priorityPayGo}
                        onChange={(e) => setPriorityPayGo(e.target.value)}
                        aria-describedby="provider-priority-help"
                      >
                        <option value="">Off (standard pay-as-you-go)</option>
                        <option value="on">On: Priority PayGo only</option>
                        <option value="provisioned_first">
                          Provisioned Throughput first, then Priority PayGo
                        </option>
                      </select>
                      <small id="provider-priority-help">
                        Gemini on Vertex AI at the global, us or eu location
                        only. While the vertex_priority_paygo flag is on, each
                        generateContent call asks Google for Priority PayGo; the
                        answer is billed at the priority price, or at the
                        standard one when Google downgrades it.
                      </small>
                    </label>
                  )}
                {config.features.provider_metrics_scrape && (
                  <>
                    <label>
                      Model server metrics path (optional)
                      <input
                        value={metricsPath}
                        onChange={(e) => setMetricsPath(e.target.value)}
                        pattern={providerMetricsPathPattern}
                        maxLength={256}
                        placeholder="/metrics"
                        aria-describedby="provider-metrics-help"
                      />
                      <small id="provider-metrics-help">
                        For a self-hosted model server (vLLM, llama.cpp): the
                        path of its own Prometheus metrics, read on this
                        connection&apos;s host and never another. The gateway
                        scrapes it on an interval and shows the series in
                        /metrics and OTLP with this connection as the{" "}
                        <code>provider</code> label. Empty: not scraped.
                      </small>
                    </label>
                    <label className="identity-check">
                      <input
                        type="checkbox"
                        checked={metricsCredential}
                        disabled={!metricsPath.trim()}
                        onChange={(e) => setMetricsCredential(e.target.checked)}
                      />
                      Send this connection&apos;s bearer secret with the metrics
                      scrape (only for a server whose metrics need it)
                    </label>
                  </>
                )}
                {config.features.provider_batches &&
                  (protocol === "bedrock" ||
                    protocol === "gemini" ||
                    (protocol === "openai" &&
                      baseURL.includes("/endpoints/openapi"))) && (
                    <fieldset aria-label="Batch storage">
                      <legend>Batch storage (Vertex AI and Bedrock)</legend>
                      <small>
                        Where a provider batch reads its input and writes its
                        results: Cloud Storage prefixes for Vertex AI (Gemini,
                        or partner and open models on the OpenAI-compatible
                        endpoint in a region), S3 prefixes and the job&apos;s
                        service role for Bedrock. Empty: this connection runs no
                        provider batch.
                      </small>
                      {providerBatchFields
                        .filter((f) => protocol === "bedrock" || !f.bedrockOnly)
                        .map((f) => (
                          <label key={f.key}>
                            {f.label}
                            <input
                              value={batchStorage[f.key] || ""}
                              maxLength={2048}
                              placeholder={f.placeholder}
                              onChange={(e) =>
                                setBatchStorage({
                                  ...batchStorage,
                                  [f.key]: e.target.value,
                                })
                              }
                            />
                          </label>
                        ))}
                    </fieldset>
                  )}
                <ProviderAuthFields
                  auth={auth}
                  protocol={protocol}
                  customEndpoint={
                    protocol === "bedrock" &&
                    !!customEndpointURL &&
                    baseURL === customEndpointURL
                  }
                  onChange={(next) => {
                    if (next.type !== auth.type) setSecret("");
                    setAuth(next);
                  }}
                />
                {editingID &&
                  usesStaticSecret(originalAuthType) &&
                  !staticSecret && (
                    <p role="status" className="identity-wide">
                      Saving removes this connection&apos;s current API-key
                      selection. Returning to an API-key type requires a fresh
                      key.
                    </p>
                  )}
                {poolPolicy && (
                  <ProviderCredentialsFields
                    policy={poolPolicy}
                    draft={poolDraft}
                    onChange={(v) => {
                      setPoolDraft(v);
                      setSecret("");
                    }}
                    supportsStatic={staticSecret}
                    weighted={
                      config.features.provider_credential_pools === true
                    }
                    cooldowns={
                      config.features.provider_credential_cooldowns === true
                    }
                    busy={busy}
                    poolWrite={poolAccess.pool_write}
                    cooldownWrite={poolAccess.cooldown_write}
                  />
                )}
                {staticSecret && !poolDraft && (
                  <label>
                    API key
                    <input
                      type="password"
                      value={secret}
                      onChange={(e) => setSecret(e.target.value)}
                      required={
                        originalPool ||
                        requiresFreshSecret(
                          editingID,
                          originalAuthType,
                          auth.type,
                        )
                      }
                      autoComplete="new-password"
                      placeholder={
                        originalPool ||
                        requiresFreshSecret(
                          editingID,
                          originalAuthType,
                          auth.type,
                        )
                          ? "Fresh provider credential required"
                          : "Leave blank to keep current credential"
                      }
                    />
                  </label>
                )}
              </div>
            )}
            {networkDefinition && networkAccess.write && (
              <ProviderNetworkFields
                profile={networkDraft}
                references={networkRefs}
                pools={networkPools}
                poolsEnabled={config.features.proxy_pools === true}
                definition={networkDefinition}
                enabled={config.features.provider_network === true}
                write={networkAccess.write && !networkIssue}
                busy={busy}
                onChange={(v) => {
                  setNetworkDraft(v);
                  setNetworkDirty(true);
                }}
              />
            )}
            {!networkAccess.write && originalNetwork && (
              <p role="status">
                This provider has a read-only network profile. Saving or
                reverting the provider requires network-policy write access.
              </p>
            )}
            {networkIssue && <p role="alert">{networkIssue}</p>}
            <div className="identity-form-foot">
              <span>
                The credential is encrypted in PostgreSQL and is never shown
                again. Use HTTPS outside local port-forward.
              </span>
              <div className="identity-actions">
                <button
                  type="button"
                  className="identity-button"
                  onClick={closeProviderEditor}
                >
                  Cancel
                </button>
                <button
                  className="identity-button primary"
                  disabled={
                    busy ||
                    !!authIssue ||
                    !!networkIssue ||
                    (originalNetwork && !networkAccess.write) ||
                    (networkDirty &&
                      !!networkProfileError(
                        networkDraft,
                        networkDefinition,
                        networkRefs,
                        networkPools,
                      )) ||
                    draftVersion === null ||
                    ((originalPool || !!poolDraft) && !poolAccess.pool_write)
                  }
                >
                  Save provider
                </button>
              </div>
            </div>
          </form>
        )}
      <div className="page-tabs" role="tablist" aria-label="Provider views">
        {tabs.map(([id, label]) => (
          <button
            key={id}
            role="tab"
            aria-selected={view === id}
            className={view === id ? "active" : ""}
            onClick={() => setView(id)}
          >
            {label}
          </button>
        ))}
      </div>
      {catalog && view === "connections" && (
        <>
          <ListToolbar
            label="Providers"
            query={query}
            onQuery={setQuery}
            count={providers.length}
            total={config?.providers.length || 0}
            onReset={() => {
              setQuery("");
              setProtocolFilter("");
              setCredentialFilter("");
            }}
          >
            <select
              aria-label="Provider protocol"
              value={protocolFilter}
              onChange={(e) => setProtocolFilter(e.target.value)}
            >
              <option value="">All protocols</option>
              {[...new Set(config?.providers.map((p) => p.protocol))].map(
                (value) => (
                  <option key={value}>{value}</option>
                ),
              )}
            </select>
            <select
              aria-label="Provider credential"
              value={credentialFilter}
              onChange={(e) => setCredentialFilter(e.target.value)}
            >
              <option value="">Any credential state</option>
              <option value="present">Credential present</option>
              <option value="missing">Credential missing</option>
            </select>
          </ListToolbar>
          {!providers.length && (
            <Empty label="No configured providers match these filters" />
          )}
          <div className="catalog-grid">
            {providers.map((p) => (
              <div className="panel catalog-card" key={p.id}>
                <span className="catalog-glyph">
                  <Server size={20} />
                </span>
                <h3>{p.id}</h3>
                <span
                  className={
                    "feature-status " +
                    (p.credential_configured ? "enabled" : "")
                  }
                >
                  {p.credential_configured
                    ? "Credential present"
                    : "Credential missing"}
                </span>
                <p>
                  {p.protocol} protocol
                  {p.api_version ? ` · API ${p.api_version}` : ""}
                  {p.effective_http
                    ? ` · ${p.effective_http === "http1" ? "HTTP/1.1" : "HTTP/2"}`
                    : ""}{" "}
                  · {p.source === "console" ? "Console override" : "YAML"}
                </p>
                <code>{p.base_url}</code>
                {config.features.provider_metrics_scrape && p.metrics_path && (
                  <p className="provider-metrics-state">
                    {providerMetricsSummary(p.metrics_path, p.metrics_scrape)}
                  </p>
                )}
                <ProviderNetworkSummary
                  value={p.network_policy}
                  enabled={config.features.provider_network === true}
                />
                {p.credentials && (
                  <ProviderPoolSummary provider={p} policy={poolPolicy} />
                )}

                {p.custom_endpoint && (
                  <p className="provider-custom-endpoint">
                    Custom endpoint from the YAML: AWS credentials go to this
                    host
                    {p.allow_insecure_http ? " (plain HTTP allowed)" : ""}.
                  </p>
                )}
                <div className="catalog-foot">
                  {
                    config?.models.filter((m) =>
                      m.targets.some((t) => t.provider === p.id),
                    ).length
                  }{" "}
                  model aliases
                  {/* The next step after a connection: a model on it. */}
                  {onAddModel &&
                    // Only where the live listing can answer: not a plan
                    // (client_subscription) connection, not a protocol the
                    // gateway cannot list.
                    p.model_listing === true &&
                    !config?.models.some((m) =>
                      m.targets.some((t) => t.provider === p.id),
                    ) &&
                    config?.features.external_model_catalog &&
                    config.features.provider_model_discovery &&
                    can(config, "catalog:read") &&
                    can(config, "models:manage") && (
                      <button
                        type="button"
                        className="identity-link"
                        onClick={() => onAddModel(p.id)}
                      >
                        Add a model from {p.id}
                      </button>
                    )}
                  {providerWritable &&
                    config?.features.provider_management &&
                    providerSchemaValid && (
                      <div className="identity-actions">
                        <button
                          className="identity-link"
                          disabled={busy}
                          onClick={() => openEditor(p)}
                        >
                          Edit
                        </button>
                        {p.source === "console" && (
                          <button
                            className="identity-link"
                            disabled={
                              busy ||
                              (!!readNetworkFacts(
                                p.network_policy,
                                config.features.provider_network === true,
                              )?.configured &&
                                !networkAccess.write)
                            }
                            onClick={() => void remove(p.id)}
                          >
                            {p.declared ? "Revert to YAML" : "Remove"}
                          </button>
                        )}
                      </div>
                    )}
                </div>
              </div>
            ))}
          </div>
          <div className="info-strip">
            <ShieldCheck size={18} />
            YAML credentials use Kubernetes Secrets. Console credentials are
            encrypted in PostgreSQL and never returned by the API.
          </div>
        </>
      )}
      {catalog && view === "integrations" && (
        <>
          <AboutPanel id="provider-integrations" title="Connect a new provider">
            <p>
              Every provider the gateway knows how to call, with its address and
              authentication already filled in. Pick one to open the form ready
              to save; you only add the credential.
            </p>
          </AboutPanel>
          <label className="list-search integration-search">
            <Search size={16} aria-hidden="true" />
            <input
              type="search"
              aria-label="Search integrations"
              placeholder={`Search ${presets.length || ""} integrations…`}
              value={directoryQuery}
              onChange={(e) => setDirectoryQuery(e.target.value)}
            />
          </label>
          {!presets.length && <Empty label="Loading integrations…" />}
          {integrationGroups.map(([group, description, match]) => {
            const items = directory.filter(match);
            if (!items.length) return null;
            return (
              <section
                key={group}
                className="integration-group"
                aria-label={group}
              >
                <div className="catalog-section-heading">
                  <h2>
                    {group} <span className="count-pill">{items.length}</span>
                  </h2>
                  <p>{description}</p>
                </div>
                <div className="integration-grid">
                  {items.map((preset) => {
                    const configured = config?.providers.find(
                      (p) => p.id === preset.id || p.preset === preset.id,
                    );
                    const ready = !configured && canConnect(preset);
                    return (
                      <button
                        key={preset.id}
                        className="integration-card"
                        disabled={!configured && !ready}
                        onClick={() =>
                          configured
                            ? (openEditor(configured), setView("connections"))
                            : (openPreset(preset), setView("connections"))
                        }
                        aria-label={
                          (configured ? "Edit " : "Connect ") + preset.name
                        }
                      >
                        <span className="integration-name">{preset.name}</span>
                        <span className="integration-meta">
                          {protocolLabel(preset.protocol)}
                          {preset.embeddings ? " · embeddings" : ""}
                          {preset.template ? " · fill in your URL" : ""}
                        </span>
                        <span
                          className={
                            "integration-state " +
                            (configured ? "configured" : ready ? "ready" : "")
                          }
                        >
                          {configured
                            ? "Configured"
                            : ready
                              ? "Connect"
                              : "Needs a feature flag or permission"}
                        </span>
                      </button>
                    );
                  })}
                </div>
              </section>
            );
          })}
        </>
      )}
      {resilience && view === "resilience" && config && (
        <>
          <AboutPanel
            id="provider-resilience"
            title="What happens when a provider fails"
          >
            <ul>
              <li>
                <b>Circuit breaker:</b> after a run of consecutive failures the
                gateway stops sending traffic to that destination for a short
                cooldown, then lets one request through to test it. This avoids
                waiting on timeouts from a provider that is down.
              </li>
              <li>
                <b>Retries and fallbacks:</b> which errors are retried, how many
                times, and when to move to the next target of a model.
              </li>
              <li>
                <b>Routing and capacity:</b> how traffic is split across the
                targets of a model (weights, lowest latency) and the per
                destination limits that keep one provider from being overloaded.
              </li>
            </ul>
            <p>
              An open circuit is not a provider health check.{" "}
              {config.features.shared_circuit_breaker
                ? "Circuit admissions are coordinated through PostgreSQL; active probes report their endpoint observation separately."
                : "Circuit state reflects this process only; active probe observations are reported separately."}
            </p>
          </AboutPanel>
          {providerRead &&
            (config.features.circuit_breaker ||
              config.features.active_health_checks ||
              config.features.shared_circuit_breaker) && (
              <ResiliencePanel config={config} />
            )}
          {config.features.resilience_management &&
            can(config, "resilience:read") && (
              <ResiliencePolicyEditor
                config={config}
                csrf={csrf}
                onChanged={onChanged}
              />
            )}
          {config.features.stream_timeouts &&
            config.features.stream_timeout_management &&
            can(config, "resilience:read") && (
              <StreamTimeoutsEditor
                key={`${config.admin_user_id}:${config.admin_role}:${[...config.permissions].sort().join(",")}`}
                config={config}
                csrf={csrf}
                onChanged={onChanged}
              />
            )}
          {providerRead &&
            (config.features.weighted_routing ||
              config.features.routing_strategies ||
              config.features.destination_limits ||
              config.features.latency_routing ||
              config.features.adaptive_routing ||
              config.features.routing_affinity ||
              config.features.tool_aware_routing ||
              config.features.auto_route_session_hold ||
              config.features.canary_routing ||
              config.features.shared_routing_state) && (
              <RoutingStatusPanel config={config} />
            )}
          {providerRead &&
            (config.features.image_input_translation ||
              config.features.image_url_download) && (
              <ImageInputsPanel config={config} />
            )}
          {providerRead &&
            (config.features.gemini_file_inputs ||
              config.features.gemini_file_defaults ||
              config.features.gemini_interactions) && (
              <FileInputsPanel config={config} />
            )}
        </>
      )}
      {caching && view === "cache" && config && (
        <>
          <AboutPanel
            id="provider-cache"
            title="Answering without calling the provider"
          >
            <ul>
              <li>
                <b>Exact response cache:</b> an identical request (same model,
                messages and parameters) gets the stored answer. Zero cost and
                no change in quality.
              </li>
              <li>
                <b>Chat answer cache (semantic):</b> a request that means the
                same thing as an earlier one, even with different wording, gets
                the stored answer when the similarity is above the threshold.
              </li>
            </ul>
            <p>
              Both are the gateway&apos;s own cache. Prompt caching done by the
              provider (cached input tokens) is reported in Usage and in each
              request log.
            </p>
          </AboutPanel>
          {config.features.exact_cache && (
            <CacheStatusPanel config={config} csrf={csrf} />
          )}
          {config.features.semantic_cache && (
            <SemanticCachePanel config={config} csrf={csrf} />
          )}
        </>
      )}
    </>
  );
}

export function MCPPage({
  config,
  csrf,
  onChanged,
}: {
  config: Config | null;
  csrf: string;
  onChanged: () => Promise<void>;
}) {
  const schemaValid = matchingParameterCatalog(configParameterCatalog(config));
  const mayEdit =
    schemaValid &&
    can(config, "mcp:manage") &&
    !!config?.features.mcp_management;
  const editAuthority = useRef({ allowed: mayEdit, generation: 0 });
  if (editAuthority.current.allowed !== mayEdit)
    editAuthority.current = {
      allowed: mayEdit,
      generation: editAuthority.current.generation + 1,
    };
  useEffect(
    () => () => {
      editAuthority.current.generation++;
    },
    [],
  );
  const [query, setQuery] = useState("");
  const [statusFilter, setStatusFilter] = useState("");
  const [editingID, setEditingID] = useState<string | null>(null);
  const [id, setID] = useState("");
  const [name, setName] = useState("");
  const [url, setURL] = useState("");
  const [scopes, setScopes] = useState("");
  const [disabled, setDisabled] = useState(false);
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  const [health, setHealth] = useState<Record<string, MCPHealthResult>>({});
  const [scheduled, setScheduled] = useState<
    Record<string, MCPScheduledHealth>
  >({});
  const [scheduleSettings, setScheduleSettings] =
    useState<MCPScheduledSettings>();
  const [checking, setChecking] = useState("");
  useEffect(() => {
    if (!mayEdit) {
      setEditingID(null);
      setID("");
      setName("");
      setURL("");
      setScopes("");
      setMessage("");
      setBusy(false);
    }
  }, [mayEdit]);
  const healthEnabled = Boolean(
    config?.features.mcp_health_checks &&
    config?.features.mcp_execution &&
    config?.features.mcp_registry,
  );
  // Reading cached results never contacts an MCP server; only the explicit
  // per-server action below does.
  useEffect(() => {
    if (!healthEnabled || !can(config, "mcp:read")) {
      setHealth({});
      return;
    }
    let live = true;
    api<{ items: MCPHealthResult[] }>("/mcp/health")
      .then((data) => {
        if (live)
          setHealth(
            Object.fromEntries(
              data.items.map((item) => [item.server_id, item]),
            ),
          );
      })
      .catch(() => live && setHealth({}));
    return () => {
      live = false;
    };
  }, [healthEnabled, config?.version]);
  const scheduleEnabled = Boolean(
    healthEnabled && config?.features.mcp_scheduled_health,
  );
  function applySchedule(data: {
    items: MCPScheduledHealth[];
    scheduled_health: MCPScheduledSettings;
  }) {
    setScheduled(
      Object.fromEntries(data.items.map((item) => [item.server_id, item])),
    );
    setScheduleSettings(data.scheduled_health);
  }
  // The schedule and its last results are read from storage; reading never
  // contacts a server.
  useEffect(() => {
    if (!scheduleEnabled || !can(config, "mcp:read")) {
      setScheduled({});
      return;
    }
    let live = true;
    api<{
      items: MCPScheduledHealth[];
      scheduled_health: MCPScheduledSettings;
    }>("/mcp/scheduled-health")
      .then((data) => live && applySchedule(data))
      .catch(() => live && setScheduled({}));
    return () => {
      live = false;
    };
  }, [scheduleEnabled, config?.version]);
  async function setSchedule(serverID: string, enabled: boolean | null) {
    setMessage("");
    try {
      applySchedule(
        await api<{
          items: MCPScheduledHealth[];
          scheduled_health: MCPScheduledSettings;
        }>(
          `/mcp/servers/${encodeURIComponent(serverID)}/scheduled-health`,
          { method: "PUT", body: JSON.stringify({ enabled }) },
          csrf,
        ),
      );
    } catch (e) {
      setMessage((e as Error).message);
    }
  }
  async function checkHealth(serverID: string) {
    setChecking(serverID);
    setMessage("");
    try {
      const result = await api<MCPHealthResult>(
        `/mcp/servers/${encodeURIComponent(serverID)}/health`,
        { method: "POST" },
        csrf,
      );
      setHealth((current) => ({ ...current, [serverID]: result }));
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setChecking("");
    }
  }
  function openEditor(server?: Config["mcp_servers"][number]) {
    setEditingID(server?.id || "");
    setID(server?.id || "");
    setName(server?.name || "");
    setURL(server?.url || "");
    setScopes(server?.scopes?.join(", ") || "");
    setDisabled(server?.disabled || false);
    setMessage("");
  }
  async function save(e: React.FormEvent) {
    e.preventDefault();
    if (!config || !editAuthority.current.allowed) return;
    const generation = editAuthority.current.generation;
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/mcp/servers/${encodeURIComponent(id)}`,
        {
          method: "PUT",
          body: JSON.stringify({
            version: config.version,
            server: {
              id,
              name: name.trim(),
              transport: entityEnum("mcp_servers[].transport").values[0],
              url,
              scopes: scopes
                .split(",")
                .map((scope) => scope.trim())
                .filter(Boolean),
              disabled,
            },
          }),
        },
        csrf,
      );
      if (
        !editAuthority.current.allowed ||
        editAuthority.current.generation !== generation
      )
        return;
      setEditingID(null);
      await onChanged();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function remove(server: Config["mcp_servers"][number]) {
    if (
      !config ||
      !editAuthority.current.allowed ||
      !window.confirm(
        server.declared
          ? `Revert ${server.id} to its YAML definition?`
          : `Remove ${server.id} from the MCP registry?`,
      )
    )
      return;
    setBusy(true);
    setMessage("");
    try {
      await api(
        `/mcp/servers/${encodeURIComponent(server.id)}`,
        { method: "DELETE", body: JSON.stringify({ version: config.version }) },
        csrf,
      );
      await onChanged();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const servers = (config?.mcp_servers || []).filter(
    (item) =>
      matchesSearch(query, item.id, item.name, item.url, item.scopes) &&
      (!statusFilter ||
        (item.disabled ? "disabled" : "active") === statusFilter),
  );
  return (
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">CATALOG / MCP</div>
          <h1>MCP registry</h1>
          <p>
            Central inventory of MCP servers and scoped discovery endpoints.
          </p>
        </div>
        <div className="identity-actions">
          <span className="count-pill">
            {config?.mcp_servers.length || 0} servers
          </span>
          {mayEdit && (
            <button
              className="identity-button primary"
              onClick={() => openEditor()}
            >
              Add server
            </button>
          )}
        </div>
      </div>
      {message && (
        <div className="identity-message" role="alert">
          {message}
        </div>
      )}
      {editingID !== null && mayEdit && (
        <form className="panel identity-form" onSubmit={(e) => void save(e)}>
          <div className="panel-head">
            <h3>{editingID ? `Edit ${editingID}` : "Add MCP server"}</h3>
          </div>
          <div className="identity-grid">
            <label>
              Server ID
              <input
                value={id}
                onChange={(e) => setID(e.target.value.toLowerCase())}
                disabled={Boolean(editingID)}
                pattern="[a-z][a-z0-9_-]{0,63}"
                maxLength={64}
                required
                placeholder="knowledge-base"
              />
            </label>
            <label>
              Display name
              <input
                value={name}
                onChange={(e) => setName(e.target.value)}
                maxLength={128}
                required
                placeholder="Knowledge base"
              />
            </label>
            <label>
              Streamable HTTP endpoint
              <input
                type="url"
                value={url}
                onChange={(e) => setURL(e.target.value)}
                required
                placeholder="https://mcp.example.com/mcp"
              />
            </label>
            <label>
              Required scopes, comma separated
              <input
                value={scopes}
                onChange={(e) => setScopes(e.target.value)}
                placeholder="team:team_id"
              />
            </label>
          </div>
          <label className="identity-check">
            <input
              type="checkbox"
              checked={disabled}
              onChange={(e) => setDisabled(e.target.checked)}
            />
            Disable discovery for this server
          </label>
          <div className="identity-form-foot">
            <span>
              Every caller needs mcp:read. A team:&lt;team_id&gt; scope limits
              visibility to keys assigned to that team. No tool calls occur
              here.
            </span>
            <div className="identity-actions">
              <button
                type="button"
                className="identity-button"
                onClick={() => setEditingID(null)}
              >
                Cancel
              </button>
              <button className="identity-button primary" disabled={busy}>
                Save server
              </button>
            </div>
          </div>
        </form>
      )}
      <ListToolbar
        label="MCP servers"
        query={query}
        onQuery={setQuery}
        count={servers.length}
        total={config?.mcp_servers.length || 0}
        onReset={() => {
          setQuery("");
          setStatusFilter("");
        }}
      >
        <select
          aria-label="MCP status"
          value={statusFilter}
          onChange={(e) => setStatusFilter(e.target.value)}
        >
          <option value="">All statuses</option>
          <option value="active">Active</option>
          <option value="disabled">Disabled</option>
        </select>
      </ListToolbar>
      {!config?.features.mcp_registry ? (
        <Empty label="MCP registry is disabled by configuration" />
      ) : servers.length ? (
        <div className="catalog-grid">
          {servers.map((s) => (
            <div className="panel catalog-card" key={s.id}>
              <span className="catalog-glyph">
                <Boxes size={20} />
              </span>
              <h3>{s.name}</h3>
              <p>
                {s.id} · {s.transport} ·{" "}
                {s.source === "console" ? "Console" : "YAML"}
                {s.disabled ? " · Disabled" : ""}
              </p>
              <code>{s.url}</code>
              {config?.features.mcp_team_credentials &&
                config.features.mcp_execution &&
                s.execution_trusted &&
                !s.disabled &&
                can(config, "mcp:manage") && (
                  <MCPTeamCredentials serverID={s.id} csrf={csrf} />
                )}
              {healthEnabled && s.execution_trusted && !s.disabled && (
                <MCPHealthRow
                  result={newerHealth(health[s.id], scheduled[s.id]?.result)}
                  checking={checking === s.id}
                  canCheck={can(config, "mcp:manage")}
                  onCheck={() => void checkHealth(s.id)}
                  schedule={scheduleEnabled ? scheduled[s.id] : undefined}
                  scheduleSettings={scheduleSettings}
                  onSchedule={(enabled) => void setSchedule(s.id, enabled)}
                />
              )}
              {healthEnabled &&
                config?.features.mcp_boot_discovery_history &&
                s.execution_trusted &&
                can(config, "mcp:read") && <MCPBootHistory serverID={s.id} />}
              <div className="catalog-foot">
                {(s.scopes || []).length
                  ? `Required: mcp:read + ${s.scopes.join(", ")}`
                  : "Required: mcp:read"}
                {mayEdit && (
                  <div className="identity-actions">
                    <button
                      className="identity-link"
                      disabled={busy}
                      onClick={() => openEditor(s)}
                    >
                      Edit
                    </button>
                    {s.source === "console" && (
                      <button
                        className="identity-link"
                        disabled={busy}
                        onClick={() => void remove(s)}
                      >
                        {s.declared ? "Revert to YAML" : "Remove"}
                      </button>
                    )}
                  </div>
                )}
              </div>
            </div>
          ))}
        </div>
      ) : (
        <Empty label="No MCP servers match these filters" />
      )}
      <AssetDiscoveryPanel
        enabled={Boolean(config?.features.asset_discovery)}
      />
      {/* The execution settings mean nothing while MCP execution is off. */}
      <MCPExecutionSettingsPanel
        mcp_execution={
          config?.features.mcp_execution ? config.mcp_execution : undefined
        }
        openapi_enabled={Boolean(config?.features.mcp_openapi_tools)}
        schedule_enabled={Boolean(config?.features.mcp_scheduled_health)}
        user_oauth_enabled={Boolean(config?.features.mcp_user_oauth)}
      />
      <MCPToolSearchPanel
        enabled={Boolean(
          config?.features.mcp_tool_search &&
          config?.features.mcp_execution &&
          config?.features.mcp_registry,
        )}
        mcp_execution={config?.mcp_execution}
      />
      <MCPIngressPanel
        enabled={Boolean(
          config?.features.mcp_ingress &&
          config?.features.mcp_execution &&
          config?.features.mcp_registry,
        )}
        composed={Boolean(config?.features.mcp_composition)}
        apps_enabled={Boolean(config?.features.mcp_apps)}
        servers={config?.mcp_servers || []}
        mcp_execution={config?.mcp_execution}
        protocol={config?.mcp_protocol}
      />
      {config?.features.mcp_apps && config.features.mcp_ingress && (
        <MCPAppsPolicyPanel config={config} csrf={csrf} />
      )}
      {config?.features.management_mcp && can(config, "config:read") && (
        <ManagementMCPPanel config={config} csrf={csrf} />
      )}
      <MCPExecutionAuditPanel
        enabled={Boolean(
          config?.features.mcp_execution_audit &&
          config?.features.mcp_execution &&
          can(config, "mcp_audit:read"),
        )}
        mcp_execution={config?.mcp_execution}
      />
      <MCPToolsPanel
        servers={config?.mcp_servers || []}
        enabled={Boolean(
          config?.features.mcp_execution && config?.features.mcp_registry,
        )}
      />
      <div className="info-strip">
        <ShieldCheck size={18} />
        Registry metadata does not grant execution. The optional REST tool
        facade uses pinned boot trust and the legacy MCP 2025-11-25 profile;
        Health checks run only on request, only for servers with boot execution
        trust; OAuth and the current protocol profile remain separate
        capabilities.
      </div>
    </>
  );
}

function MCPHealthRow({
  result,
  checking,
  canCheck,
  onCheck,
  schedule,
  scheduleSettings,
  onSchedule,
}: {
  result?: MCPHealthResult;
  checking: boolean;
  canCheck: boolean;
  onCheck: () => void;
  schedule?: MCPScheduledHealth;
  scheduleSettings?: MCPScheduledSettings;
  onSchedule?: (enabled: boolean | null) => void;
}) {
  const summary = mcpHealthSummary(result);
  return (
    <div className="mcp-health">
      <span
        className={`mcp-health-badge ${summary.tone}`}
        title={
          result
            ? `Checked ${new Date(result.checked_at).toLocaleString()}` +
              (result.missing_tools.length
                ? ` · missing: ${result.missing_tools.join(", ")}`
                : "") +
              (mcpDrift(result) ? ` · ${mcpDrift(result)}` : "")
            : undefined
        }
      >
        {summary.text}
      </span>
      {mcpDrift(result) && (
        <small className="mcp-drift">{mcpDrift(result)}</small>
      )}
      {canCheck && (
        <button className="identity-link" disabled={checking} onClick={onCheck}>
          {checking ? "Checking…" : "Check health"}
        </button>
      )}
      {schedule && (
        <small className="mcp-schedule" aria-label="Scheduled health checks">
          {mcpScheduleText(schedule, scheduleSettings)}
          {canCheck && onSchedule && (
            <select
              aria-label="Scheduled checks"
              value={
                schedule.enabled_source === "console"
                  ? schedule.enabled
                    ? "on"
                    : "off"
                  : "inherit"
              }
              onChange={(e) =>
                onSchedule(
                  e.target.value === "inherit" ? null : e.target.value === "on",
                )
              }
            >
              <option value="inherit">Inherit</option>
              <option value="on">On</option>
              <option value="off">Off</option>
            </select>
          )}
        </small>
      )}
    </div>
  );
}
