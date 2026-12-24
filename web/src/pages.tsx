import { docsHref } from "./docsSite.ts";
import { RowMenu } from "./RowMenu";
import { PageTitle } from "./PageTitle";
import { Help } from "./Help";
import { configParameterCatalog } from "./parameterCatalog.ts";
import { FederatedMFASettings } from "./FederatedMFASettings";
import { LocalMFASettings } from "./LocalMFASettings";
import { SAMLSettings } from "./SAMLSettings";
import { LicenseEditor } from "./LicenseEditor";
import { DomainSettingsDetails } from "./DomainSettingsDetails";
import { InfrastructurePanel } from "./InfrastructurePanel";
import { ResponseHeadersSettings } from "./InferenceHttpSettings";
import { BootPolicyControl } from "./BootPolicyControl";
import { DatabaseBoundsControl } from "./DatabaseBoundsControl";
import { DestinationPolicyControl } from "./DestinationPolicyControl";
import { RealtimePolicyControl } from "./RealtimePolicyControl";
import { AskAISettingsControl } from "./AskAISettingsControl";
import { ManagedKeyCacheControl } from "./ManagedKeyCacheControl";
import { canReadManagedKeyCache } from "./managedKeyCachePolicy";
import { LoggingControl } from "./LoggingControl";
import { BootSettingsTable } from "./BootSettingsTable";
import { LifecycleSettingsTable } from "./LifecycleSettingsTable";
import { RuntimeSettingsTable } from "./RuntimeSettingsTable";
import { SecretManagerPanel } from "./SecretManagerPanel";
import { LogDestinationsPanel } from "./LogDestinationsPanel";
import { CacheBackendEditor } from "./CacheBackendEditor";
import { BrandingEditor } from "./BrandingEditor";
import type { Branding } from "./branding";
import { CostAdjustmentsEditor } from "./CostAdjustmentsEditor";
import { PriceBookEditor } from "./PriceBookEditor";
import { CatalogReviewPanel } from "./CatalogReviewPanel";
import { DisplayCurrencyPanel } from "./DisplayCurrencyPanel";
import { fileOwned, SourceOfTruthPanel } from "./SourceOfTruthPanel";
import { can } from "./api";
import { Fragment, useMemo, useRef, useState, type ReactNode } from "react";
import { ArrowRight, Database, Server, SlidersHorizontal } from "lucide-react";
import { api, getConfig, type Config, type Model } from "./api";
import { Empty } from "./components";
import { AutomaticPricing } from "./AutomaticPricing";
import { RegistrySettings } from "./RegistrySettings";
import { ModelRankingsPanel } from "./ModelRankingsPanel";
import { CostCalculator } from "./CostCalculatorPanel";
import type { CalculatorSelection } from "./costCalculator";
import { ExternalCatalog } from "./externalCatalog";
import {
  canDiscoverModels,
  ProviderModelsDialog,
} from "./ProviderModelsDialog";
import { TargetPriceLine, useResolvedPrices } from "./ModelPrice";
import { ListToolbar } from "./ListToolbar";
import { matchesSearch } from "./listFilters";
import { catalogProbes, TargetProbes, useProbeSelection } from "./TargetProbes";

import {
  ModelTestLine,
  modelTestAvailable,
  runModelTest,
  type ModelTestResult,
} from "./ModelConnectionTest";

export function ModelsPage({
  config,
  csrf,
  setEditing,
  setDisabled,
  openProviders,
  catalogSource,
  setCatalogSource,
  confirmation,
  onChanged,
  openSettings,
}: {
  config: Config | null;
  csrf: string;
  setEditing: (v: Model, test?: ModelTestResult) => void;
  setDisabled?: (v: Model, version: number) => Promise<void>;
  openProviders: () => void;
  catalogSource: string;
  setCatalogSource: (source: string) => void;
  confirmation?: ReactNode;
  onChanged?: (config: Config) => void;
  openSettings?: () => void;
}) {
  const prices = useResolvedPrices(config);
  const [query, setQuery] = useState("");
  const [reviewModels, setReviewModels] = useState(false);
  const [discoverOpen, setDiscoverOpen] = useState(() =>
    catalogSource.startsWith("connection:"),
  );
  const canReviewModels =
    canDiscoverModels(config) &&
    can(config, "models:read") &&
    !!config?.providers.some((p) => p.model_listing);
  const [calculatorSelection, setCalculatorSelection] =
    useState<CalculatorSelection>({ source: "openrouter", model_id: "" });
  const calculatorRef = useRef<HTMLDivElement>(null);
  const [calculatorOpen, setCalculatorOpen] = useState(false);
  const estimate = (selection: CalculatorSelection) => {
    setCalculatorOpen(true);
    setCalculatorSelection(selection);
    // After the fold opens, so the calculator is laid out.
    window.setTimeout(
      () => calculatorRef.current?.scrollIntoView({ block: "start" }),
      0,
    );
  };
  const [status, setStatus] = useState("");
  const [capability, setCapability] = useState("");
  const [tests, setTests] = useState<
    Record<string, { authority: string; result: ModelTestResult }>
  >({});
  const testAuthority = JSON.stringify([csrf, config?.version]);
  const testResult = (id: string) =>
    tests[id]?.authority === testAuthority ? tests[id].result : undefined;
  const [aliasAction, setAliasAction] = useState<{
    id: string;
    csrf: string;
    busy: boolean;
    message?: string;
  }>();
  const currentAction = aliasAction?.csrf === csrf ? aliasAction : undefined;
  async function toggleAlias(model: Model) {
    if (!config || !setDisabled || currentAction?.busy) return;
    const pending = { id: model.id, csrf, busy: true };
    setAliasAction(pending);
    let message: string;
    try {
      await setDisabled(
        { ...model, disabled: !model.disabled },
        config.version,
      );
      message = model.disabled ? "Enabled" : "Disabled";
    } catch (error) {
      message = (error as Error).message;
    }
    setAliasAction((action) =>
      action === pending ? { ...pending, busy: false, message } : action,
    );
  }
  const probes = useMemo(
    () => catalogProbes(config, csrf, "models"),
    [config, csrf],
  );
  const probeSelection = useProbeSelection();
  async function testModel(id: string) {
    const pending = { authority: testAuthority, result: "running" as const };
    setTests((t) => ({ ...t, [id]: pending }));
    const result = await runModelTest(id, csrf);
    setTests((t) =>
      t[id] === pending ? { ...t, [id]: { ...pending, result } } : t,
    );
  }
  const models = (config?.models || []).filter(
    (m) =>
      matchesSearch(
        query,
        m.id,
        m.targets.map((t) => [t.provider, t.model]),
        m.capabilities,
      ) &&
      (!status || (m.disabled ? "disabled" : "active") === status) &&
      (!capability || m.capabilities?.includes(capability)),
  );
  return (
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">ROUTING / CATALOG</div>
          <PageTitle title="Model catalog">
            Explore published models, then configure the aliases your gateway
            routes.
          </PageTitle>
        </div>
        <div className="identity-actions">
          <span className="count-pill">
            {config?.models.length || 0} configured aliases
          </span>
          {config?.features.public_model_hub && (
            <a
              className="identity-button"
              href="/hub"
              target="_blank"
              rel="noopener noreferrer"
            >
              View public hub
            </a>
          )}
          {canReviewModels && (
            <button
              type="button"
              className="identity-button"
              aria-expanded={reviewModels}
              onClick={() => setReviewModels(!reviewModels)}
            >
              Review model changes
            </button>
          )}
          {can(config, "models:manage") &&
            config?.features.admin_model_editor &&
            (config.providers.length ? (
              <button
                className="identity-button primary"
                onClick={() =>
                  setEditing({
                    id: "",
                    targets: [
                      { provider: config.providers[0]?.id || "", model: "" },
                    ],
                    capabilities: ["chat"],
                  })
                }
              >
                Add model
              </button>
            ) : config.features.provider_catalog &&
              config.features.provider_management &&
              can(config, "providers:manage") ? (
              <a className="identity-button primary" href="#/providers">
                Add a provider
              </a>
            ) : null)}
        </div>
      </div>
      {config && reviewModels && canReviewModels && (
        <ProviderModelsDialog
          key={`${csrf}:${config.admin_user_id}:${config.permissions.join(",")}:${!!config.features.admin_model_editor}`}
          config={config}
          csrf={csrf}
          onClose={() => setReviewModels(false)}
          onChanged={async () => {
            if (onChanged) onChanged(await getConfig());
          }}
        />
      )}
      <div className="catalog-section-heading" data-records-filter>
        <h2>Configured routes</h2>
        <p>Only these aliases can receive gateway traffic.</p>
      </div>
      <ListToolbar
        label="Configured models"
        query={query}
        onQuery={setQuery}
        count={models.length}
        total={config?.models.length || 0}
        onReset={() => {
          setQuery("");
          setStatus("");
          setCapability("");
        }}
      >
        <select
          aria-label="Model status"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
        >
          <option value="">Any status</option>
          <option value="active">Active</option>
          <option value="disabled">Disabled</option>
        </select>
        <select
          aria-label="Model capability"
          value={capability}
          onChange={(e) => setCapability(e.target.value)}
        >
          <option value="">All capabilities</option>
          {[
            ...new Set(config?.models.flatMap((m) => m.capabilities || [])),
          ].map((value) => (
            <option key={value}>{value}</option>
          ))}
        </select>
      </ListToolbar>
      {config && (
        <TargetProbes
          scope="models"
          csrf={csrf}
          version={config.version}
          probes={probes}
          selected={probeSelection.selected}
        />
      )}
      {!models.length && (
        <Empty
          records
          label={
            config?.models.length
              ? "No configured models match these filters"
              : "No model aliases configured"
          }
        />
      )}
      {/* Configured aliases as rows (web/AGENTS.md rule 10): one line per
          alias, its targets in one cell, actions in the Manage menu. */}
      {models.length > 0 && (
        <div
          data-records
          className="panel model-rows"
          role="table"
          aria-label="Configured routes"
        >
          <div className="model-row model-row-head" role="row">
            {probes.length > 0 && (
              <span role="columnheader" aria-label="Select" />
            )}
            <span role="columnheader">Alias</span>
            <span role="columnheader">Status</span>
            <span role="columnheader">Targets</span>
            <span role="columnheader">Routing</span>
            <span role="columnheader" className="model-row-actions">
              Actions
            </span>
          </div>
          {models.map((m) => (
            <div className="model-row" role="row" key={m.id}>
              {probes.length > 0 && (
                <span role="cell">
                  <input
                    type="checkbox"
                    aria-label={`Select ${m.id} for target checks`}
                    checked={probeSelection.selected.has(m.id)}
                    onChange={() => probeSelection.toggle(m.id)}
                  />
                </span>
              )}
              <span role="cell" className="model-row-name">
                <strong title={m.id}>{m.id}</strong>
                <small>
                  {m.source === "console" ? "Console" : "YAML"}
                  {!m.alias_of && !m.follows
                    ? ` · ${(m.capabilities?.length ? m.capabilities : ["chat"])
                        .map((x) => x.replaceAll("_", " "))
                        .join(", ")}`
                    : ""}
                </small>
              </span>
              <span role="cell">
                <span
                  className={"active-pill" + (m.disabled ? " disabled" : "")}
                >
                  <span />{" "}
                  {m.disabled
                    ? "Disabled"
                    : m.price_required_for?.length
                      ? "Price required"
                      : "Active"}
                </span>
              </span>
              <div role="cell" className="model-targets">
                {!!m.price_required_for?.length && (
                  <small>
                    Add a Price book rate for {m.price_required_for.join(", ")}.
                  </small>
                )}
                {Object.entries(m.auto_route?.tiers || {}).map(
                  ([tier, alias], i) => (
                    <div key={tier}>
                      <span className="target-index">{i + 1}</span>
                      <strong>{tier}</strong>
                      <ArrowRight size={13} />
                      <span>{alias}</span>
                    </div>
                  ),
                )}
                {m.auto_route?.routes?.map((r, i) => (
                  <div key={r.name}>
                    <span className="target-index">{i + 1}</span>
                    <strong>{r.name}</strong>
                    <ArrowRight size={13} />
                    <span>{r.target}</span>
                  </div>
                ))}
                {m.targets.map((t, i) => (
                  <Fragment key={i}>
                    <div>
                      <span className="target-index">{i + 1}</span>
                      <strong>{t.provider}</strong>
                      <ArrowRight size={13} />
                      <span>{t.model}</span>
                    </div>
                    {config && (
                      <TargetPriceLine
                        config={config}
                        csrf={csrf}
                        alias={m.id}
                        target={t}
                        items={prices.items}
                        openSettings={openSettings}
                        onSaved={(c) => {
                          prices.reload();
                          onChanged?.(c);
                        }}
                      />
                    )}
                  </Fragment>
                ))}
              </div>
              <span role="cell" className="model-row-routing">
                {m.follows
                  ? `Follows ${m.follows.family} on ${m.follows.provider} · ${
                      m.follow_resolution?.model
                        ? `serves ${m.follow_resolution.model}`
                        : "serves nothing"
                    }`
                  : m.alias_of
                    ? `Alias of ${m.alias_of}`
                    : m.auto_route
                      ? `Auto routing · default ${m.auto_route.default}`
                      : m.targets.length > 1
                        ? `${m.targets.length} fallback targets`
                        : "Single target"}
                <ModelTestLine result={testResult(m.id)} />
                {currentAction?.id === m.id && (
                  <small role="status">
                    {currentAction.busy ? "Saving…" : currentAction.message}
                  </small>
                )}
              </span>
              <span role="cell" className="model-row-actions">
                {fileOwned(config, "models", m.id) ? (
                  <span className="lifecycle-notice">YAML-owned</span>
                ) : null}
                {((!m.disabled && modelTestAvailable(config, m)) ||
                  (can(config, "models:manage") &&
                    config?.features.admin_model_editor &&
                    !fileOwned(config, "models", m.id))) && (
                  <RowMenu label={`Manage ${m.id}`}>
                    {!m.disabled && modelTestAvailable(config, m) && (
                      <button
                        className="identity-link"
                        aria-label={`Test ${m.id}`}
                        disabled={testResult(m.id) === "running"}
                        onClick={() => void testModel(m.id)}
                      >
                        {testResult(m.id) === "running" ? "Testing…" : "Test"}
                      </button>
                    )}
                    {can(config, "models:manage") &&
                      config?.features.admin_model_editor &&
                      !fileOwned(config, "models", m.id) && (
                        <>
                          <button
                            className="identity-link"
                            disabled={currentAction?.busy}
                            onClick={() => {
                              const result = testResult(m.id);
                              setEditing(
                                m,
                                result === "running" ? undefined : result,
                              );
                            }}
                          >
                            Edit routing
                          </button>
                          {setDisabled && m.source !== "local_inference" && (
                            <button
                              className="identity-link"
                              disabled={currentAction?.busy}
                              onClick={() => void toggleAlias(m)}
                            >
                              {m.disabled ? "Enable" : "Disable"}
                            </button>
                          )}
                        </>
                      )}
                  </RowMenu>
                )}
              </span>
            </div>
          ))}
        </div>
      )}
      {confirmation}
      <div className="info-strip">
        <Database size={18} />
        <span>
          Aliases come from YAML or from this console. Console changes are
          validated and stored as versioned entries in PostgreSQL.
        </span>
      </div>
      {/* Secondary tools fold under the configured aliases (the page's task):
          discovering published models, automatic pricing and the calculator. */}
      {config && <ModelRankingsPanel config={config} csrf={csrf} />}
      {config?.features.model_registry && (
        <details className="feature-group catalog-fold">
          <summary>
            <strong>Public model research</strong>
            <small>
              Model cards and published facts from the public registry
            </small>
          </summary>
          <div className="registry-console-entry">
            <div>
              <h2 aria-label="Public model research">
                Public model research
                <Help>
                  Original external source metadata, separate from configured
                  aliases and provider credentials.
                </Help>
              </h2>
            </div>
            <a
              className="identity-button"
              href="/registry"
              target="_blank"
              rel="noopener noreferrer"
            >
              Open model registry
            </a>
          </div>
        </details>
      )}
      {config && <RegistrySettings config={config} csrf={csrf} />}
      {config?.features.external_model_catalog && (
        <details
          className="feature-group catalog-fold"
          open={discoverOpen}
          onToggle={(event) => setDiscoverOpen(event.currentTarget.open)}
        >
          <summary>
            <strong>Discover available models</strong>
            <small>Published models from the catalogs and your providers</small>
          </summary>
          <ExternalCatalog
            config={config}
            source={catalogSource}
            setSource={setCatalogSource}
            onPrepareAlias={setEditing}
            onConnectProvider={openProviders}
            onEstimate={estimate}
          />
        </details>
      )}
      {config?.features.automatic_price_catalog && (
        <details className="feature-group catalog-fold">
          <summary>
            <strong>Automatic model pricing</strong>
            <small>Published rates and the sources that confirm them</small>
          </summary>
          <AutomaticPricing config={config} onEstimate={estimate} />
        </details>
      )}
      {config && (
        <details
          className="feature-group catalog-fold"
          open={calculatorOpen}
          onToggle={(e) => setCalculatorOpen(e.currentTarget.open)}
        >
          <summary>
            <strong>Cost calculator</strong>
            <small>Estimate a request or a monthly volume</small>
          </summary>
          <div ref={calculatorRef}>
            <CostCalculator
              config={config}
              selection={calculatorSelection}
              onSelection={setCalculatorSelection}
            />
          </div>
        </details>
      )}
    </>
  );
}

// Feature flags read in the menu's own groups (web/AGENTS.md rule 8): a flag
// joins the group of the pages it serves; the catalog group is the fallback.
const menuGroupOrder = [
  "Gateway",
  "Access control",
  "Policies",
  "Observability",
  "Agents",
  "MCP",
  "Prompts",
  "Skills",
  "Data",
  "Cost attribution",
  "Developer",
  "Settings",
];
function flagMenuGroup(f: { id: string; group: string }): string {
  const id = f.id;
  const has = (...words: string[]) => words.some((w) => id.includes(w));
  if (id.startsWith("mcp") || has("artifacts", "management_mcp")) return "MCP";
  if (id.startsWith("skill")) return "Skills";
  if (id.startsWith("a2a") || id.startsWith("ag_ui") || id.startsWith("agent"))
    return "Agents";
  if (
    id.startsWith("prompt") ||
    has(
      "eval",
      "judge",
      "review_",
      "experiment",
      "regression_suite",
      "topics",
      "annotat",
    )
  )
    return "Prompts";
  if (has("vector_store", "batches", "fine_tuning", "container", "file_upload"))
    return "Data";
  if (
    has(
      "guardrail",
      "quota",
      "budget",
      "rate_limit",
      "rate_polic",
      "tpm_",
      "concurrency",
      "attribution_requirements",
      "stream_admission",
    )
  )
    return "Policies";
  if (
    has(
      "usage_tag",
      "attribution_group",
      "customer_",
      "workload",
      "billing",
      "cost_",
      "fx_",
      "valuation",
      "pricing",
      "price",
      "financ",
    )
  )
    return "Cost attribution";
  if (
    has(
      "organization",
      "access_group",
      "user_",
      "identity",
      "console_users",
      "team_",
      "membership",
      "custom_role",
      "scim",
      "saml",
      "oidc",
      "setup_token",
      "entitlement",
      "invitation",
      "mfa",
    )
  )
    return "Access control";
  if (
    id.startsWith("playground") ||
    has("model", "provider", "routing", "cache", "alias")
  )
    return "Gateway";
  switch (f.group) {
    case "Observability":
      return "Observability";
    case "Inference":
    case "Catalog":
    case "Resilience":
    case "Infrastructure":
      return "Gateway";
    case "Limits":
    case "Guardrails":
      return "Policies";
    case "Finance":
      return "Cost attribution";
    case "Developer":
      return "Developer";
    case "Agents":
      return "Agents";
    case "MCP":
      return "MCP";
    default:
      return "Settings";
  }
}

export function ConfigurationPage({
  config,
  csrf,
  onChanged,
  onBrandingSaved,
}: {
  config: Config | null;
  csrf: string;
  onChanged: (config: Config) => void;
  onBrandingSaved?: (branding: Branding | null) => void;
}) {
  const [query, setQuery] = useState("");
  const [status, setStatus] = useState("");
  const [group, setGroup] = useState("");
  const features = (config?.feature_catalog || []).filter(
    (f) =>
      matchesSearch(query, f.id, f.group, f.description) &&
      (!status || String(f.enabled) === status) &&
      (!group || flagMenuGroup(f) === group),
  );
  const [pending, setPending] = useState("");
  const [error, setError] = useState("");
  const [configurationDenied, setConfigurationDenied] = useState(false);
  const configurationAccess = (value: Config | null) =>
    !!value &&
    ["admin", "viewer"].includes(value.admin_role) &&
    can(value, "features:read") &&
    can(value, "config:read");
  // Operators may read this one safe authentication-cache projection. This
  // does not widen the existing global configuration panels or writers.
  const limitedOperatorAccess = (value: Config | null) =>
    value?.admin_role === "operator" && canReadManagedKeyCache(value);
  const denied = (error: unknown) =>
    [401, 403].includes((error as { status?: number })?.status || 0);
  async function refreshConfiguration() {
    setPending("configuration-refresh");
    try {
      const next = await getConfig();
      setConfigurationDenied(
        !(configurationAccess(next) || limitedOperatorAccess(next)),
      );
      if (configurationAccess(next)) setError("");
      onChanged(next);
    } catch {
      setConfigurationDenied(true);
    } finally {
      setPending("");
    }
  }
  async function changeFeature(id: string, enabled?: boolean) {
    if (!config) return;
    setPending(id);
    setError("");
    try {
      await api(
        `/features/${encodeURIComponent(id)}`,
        {
          method: enabled === undefined ? "DELETE" : "PUT",
          body: JSON.stringify(
            enabled === undefined
              ? { version: config.version }
              : { version: config.version, enabled },
          ),
        },
        csrf,
      );
      const next = await getConfig();
      setConfigurationDenied(!configurationAccess(next));
      onChanged(next);
    } catch (e) {
      setError((e as Error).message);
      if (denied(e)) setConfigurationDenied(true);
      onChanged(
        await getConfig().catch((error: unknown) => {
          if (denied(error)) setConfigurationDenied(true);
          return config;
        }),
      );
    } finally {
      setPending("");
    }
  }
  if (
    configurationDenied ||
    (!configurationAccess(config) && !limitedOperatorAccess(config))
  )
    return (
      <div role="alert" className="error-banner">
        Configuration access unavailable. Refresh after access is restored.
        <button
          disabled={!!pending}
          onClick={() => void refreshConfiguration()}
        >
          Refresh configuration
        </button>
      </div>
    );
  if (config && limitedOperatorAccess(config))
    return (
      <>
        <div className="page-heading">
          <div>
            <div className="eyebrow violet">PLATFORM / SETTINGS</div>
            <PageTitle title="Settings & sources">
              Read-only operator policy and counters for this replica.
            </PageTitle>
          </div>
        </div>
        <ManagedKeyCacheControl
          config={config}
          csrf={csrf}
          onChanged={refreshConfiguration}
        />
      </>
    );
  return (
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">PLATFORM / SETTINGS</div>
          <PageTitle title="Settings & sources">
            A clear view of what is configured and where it comes from.
          </PageTitle>
        </div>
      </div>
      <div className="settings-grid">
        <div className="panel settings-panel">
          <div className="panel-head">
            <div className="panel-title">
              <span className="panel-icon">
                <SlidersHorizontal size={18} />
              </span>
              <h3 aria-label="Feature flags">
                Feature flags
                <Help>
                  YAML is the base. Console changes are versioned, audited and
                  applied across replicas. Startup flags require a rollout.
                </Help>
              </h3>
            </div>
          </div>

          {error && (
            <div role="alert" className="feature-error">
              {error}
            </div>
          )}
          <ListToolbar
            label="Feature flags"
            query={query}
            onQuery={setQuery}
            count={features.length}
            total={config?.feature_catalog.length || 0}
            onReset={() => {
              setQuery("");
              setStatus("");
              setGroup("");
            }}
          >
            <select
              aria-label="Feature status"
              value={status}
              onChange={(e) => setStatus(e.target.value)}
            >
              <option value="">All states</option>
              <option value="true">Enabled</option>
              <option value="false">Disabled</option>
            </select>
            <select
              aria-label="Feature group"
              value={group}
              onChange={(e) => setGroup(e.target.value)}
            >
              <option value="">All groups</option>
              {menuGroupOrder
                .filter((name) =>
                  config?.feature_catalog.some(
                    (f) => flagMenuGroup(f) === name,
                  ),
                )
                .map((value) => (
                  <option key={value}>{value}</option>
                ))}
            </select>
          </ListToolbar>
          {!features.length && (
            <div className="list-empty">
              No feature flags match these filters.
            </div>
          )}
          {/* Flags fold by group (closed), so the list reads as a short index;
              a search or a group filter opens the groups it matches. */}
          {menuGroupOrder
            .filter((name) => features.some((f) => flagMenuGroup(f) === name))
            .map((name) => {
              const inGroup = features.filter((f) => flagMenuGroup(f) === name);
              const on = inGroup.filter((f) => f.enabled).length;
              return (
                <details
                  className="feature-group"
                  key={name}
                  open={Boolean(query || group)}
                >
                  <summary>
                    <strong>{name}</strong>
                    <small>
                      {on} on · {inGroup.length - on} off
                    </small>
                  </summary>
                  <div className="settings-list">
                    {inGroup.map((feature) => {
                      const requested = feature.requested ?? feature.enabled;
                      const need = feature.needs_configuration;
                      const configure =
                        need &&
                        docsHref(
                          config?.docs_site_url || "https://m7gtw.com/docs/",
                          need.doc,
                        );
                      return (
                        <div className="setting-row" key={feature.id}>
                          <div>
                            <div className="heading-with-help">
                              <strong>{feature.id.replaceAll("_", " ")}</strong>
                              {feature.description && (
                                <Help label={`About ${feature.id}`}>
                                  {feature.description}
                                </Help>
                              )}
                            </div>
                            <small>
                              {feature.group} ·{" "}
                              {feature.source === "console"
                                ? `Console override · YAML base: ${feature.base_enabled ? "Enabled" : "Disabled"}`
                                : feature.source === "default"
                                  ? "Default (not in the YAML)"
                                  : "YAML"}
                            </small>
                            {need && (
                              <small>
                                {need.detail}{" "}
                                {configure && <a href={configure}>Configure</a>}
                              </small>
                            )}
                            {feature.integrity && (
                              <small
                                className={
                                  "feature-integrity" +
                                  (feature.integrity.at_risk ? " at-risk" : "")
                                }
                                role={
                                  feature.integrity.at_risk
                                    ? "alert"
                                    : undefined
                                }
                              >
                                Data integrity: {feature.integrity.risk}
                              </small>
                            )}
                          </div>
                          <div className="feature-actions">
                            <span
                              className={
                                "feature-status " +
                                (feature.enabled ? "enabled" : "")
                              }
                            >
                              {need
                                ? "Needs configuration"
                                : feature.enabled
                                  ? "Enabled"
                                  : "Disabled"}
                            </span>
                            {config?.can_manage &&
                              config.features.feature_management &&
                              feature.runtime_mutable && (
                                <>
                                  <button
                                    className="identity-button"
                                    disabled={!!pending}
                                    onClick={() =>
                                      void changeFeature(feature.id, !requested)
                                    }
                                  >
                                    {pending === feature.id
                                      ? "Saving…"
                                      : requested
                                        ? "Disable"
                                        : "Enable"}
                                  </button>
                                  {feature.source === "console" && (
                                    <button
                                      className="identity-button"
                                      disabled={!!pending}
                                      onClick={() =>
                                        void changeFeature(feature.id)
                                      }
                                    >
                                      Revert
                                    </button>
                                  )}
                                </>
                              )}
                            {!feature.runtime_mutable && (
                              <small
                                className="feature-rollout"
                                title="Read once at startup: change YAML and roll the gateway out"
                              >
                                Rollout · applies after a restart
                              </small>
                            )}
                          </div>
                        </div>
                      );
                    })}
                  </div>
                </details>
              );
            })}
        </div>
      </div>
      <details className="feature-group settings-group">
        <summary>
          <strong>Gateway</strong>
          <small>
            Infrastructure, network, startup, response headers, realtime and
            cache backends
          </small>
        </summary>
        <InfrastructurePanel
          snapshot={config?.infrastructure}
          showLoggingSettings={
            config?.features.ui === true &&
            config.features.boot_settings_view === true
          }
          showDatabaseSettings={
            config?.features.ui === true &&
            config.features.boot_settings_view === true
          }
          showNetworkSettings={
            config?.features.ui === true &&
            config.features.boot_settings_view === true
          }
          showPoolSettings={
            config?.features.ui === true &&
            config.features.boot_settings_view === true
          }
        />
        {config?.features.ui === true && can(config, "config:read") && (
          <ResponseHeadersSettings config={config} csrf={csrf} />
        )}
        {config?.features.ui === true &&
          config.features.boot_settings_view === true &&
          ["admin", "viewer"].includes(config.admin_role) &&
          can(config, "features:read") &&
          can(config, "config:read") && (
            <>
              <BootSettingsTable
                catalog={configParameterCatalog(config)}
                settings={config.infrastructure?.settings}
                healthcheckTarget={config.infrastructure?.healthcheck_target}
              />
              <LifecycleSettingsTable
                catalog={configParameterCatalog(config)}
                settings={config.infrastructure?.lifecycle_settings}
              />
              <RuntimeSettingsTable
                settings={config.infrastructure?.runtime_settings}
                catalog={configParameterCatalog(config)}
              />
              <DomainSettingsDetails snapshot={config.infrastructure} />
            </>
          )}
        {config && (
          <ManagedKeyCacheControl
            config={config}
            csrf={csrf}
            onChanged={refreshConfiguration}
          />
        )}
        {config && (
          <DatabaseBoundsControl
            config={config}
            csrf={csrf}
            onChanged={refreshConfiguration}
          />
        )}
        {config && (
          <BootPolicyControl
            config={config}
            csrf={csrf}
            onChanged={refreshConfiguration}
          />
        )}
        {config && (
          <DestinationPolicyControl
            config={config}
            csrf={csrf}
            onChanged={refreshConfiguration}
          />
        )}
        {config && (
          <RealtimePolicyControl
            config={config}
            csrf={csrf}
            onChanged={refreshConfiguration}
          />
        )}
        <CacheBackendEditor config={config} csrf={csrf} />
      </details>
      <details className="feature-group settings-group">
        <summary>
          <strong>Access control</strong>
          <small>Secrets, SAML and multi-factor sign-in</small>
        </summary>
        {config && <SecretManagerPanel config={config} csrf={csrf} />}
        {config && <SAMLSettings config={config} csrf={csrf} />}
        {config && <FederatedMFASettings config={config} csrf={csrf} />}
        {config && <LocalMFASettings config={config} csrf={csrf} />}
      </details>
      <details className="feature-group settings-group">
        <summary>
          <strong>Observability</strong>
          <small>Log level, request logging and log destinations</small>
        </summary>
        {config && (
          <LoggingControl
            config={config}
            csrf={csrf}
            onChanged={refreshConfiguration}
          />
        )}
        {config && <LogDestinationsPanel config={config} csrf={csrf} />}
      </details>
      <details className="feature-group settings-group settings-side">
        <summary>
          <strong>Cost attribution</strong>
          <small>
            Prices, price book, catalog review, cost adjustments and display
            currency
          </small>
        </summary>
        {config?.features.price_book_management &&
          can(config, "prices:read") && (
            <PriceBookEditor
              config={config}
              csrf={csrf}
              onChanged={onChanged}
            />
          )}
        {config?.features.fx_display && (
          <DisplayCurrencyPanel config={config} csrf={csrf} />
        )}
        {config?.source_of_truth && can(config, "config:read") && (
          <SourceOfTruthPanel
            config={config}
            csrf={csrf}
            onChanged={onChanged}
          />
        )}
        {config?.features.catalog_review && can(config, "prices:read") && (
          <CatalogReviewPanel
            config={config}
            csrf={csrf}
            onChanged={onChanged}
          />
        )}
        {config?.features.cost_adjustments && can(config, "prices:read") && (
          <CostAdjustmentsEditor config={config} csrf={csrf} />
        )}
        {config?.features.automatic_price_catalog && (
          <AutomaticPricing config={config} />
        )}
        {config?.features.manual_price_catalog &&
          can(config, "prices:read") && (
            <div className="panel settings-panel">
              <div className="panel-head">
                <div className="panel-title">
                  <span className="panel-icon">
                    <Database size={18} />
                  </span>
                  <h3 aria-label="Manual price book">
                    Manual price book
                    <Help>
                      Reviewed USD rates per 1M text tokens, or per media unit
                      for a model no catalog prices, keyed by provider
                      connection and upstream model. Advisory only; they do not
                      affect routing.
                    </Help>
                  </h3>
                </div>
                <span className="subtle">{config.price_book.length}</span>
              </div>

              {config.price_book.length === 0 ? (
                <p className="feature-help">
                  No manual rates declared in gateway.yaml.
                </p>
              ) : (
                <div className="settings-list">
                  {config.price_book.map((price) => (
                    <div
                      className="setting-row"
                      key={`${price.provider_id}/${price.model_id}`}
                    >
                      <div>
                        <strong>
                          {price.provider_id} / {price.model_id}
                        </strong>
                        <small>
                          {price.unit
                            ? `$${price.unit_price} ${price.unit.replaceAll("_", " ")}`
                            : `Input $${price.input_per_million} · Output $${price.output_per_million} / 1M text tokens`}{" "}
                          · effective {price.effective_from}
                        </small>
                        <small>
                          <a
                            href={price.source_url}
                            target="_blank"
                            rel="noreferrer"
                          >
                            Published source
                          </a>
                        </small>
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </div>
          )}
        <div className="panel settings-panel">
          <div className="panel-head">
            <div className="panel-title">
              <span className="panel-icon">
                <Server size={18} />
              </span>
              <h3>Providers</h3>
            </div>
            <span className="subtle">{config?.providers.length}</span>
          </div>
          <div className="settings-list">
            {config?.providers.map((p) => (
              <div className="provider-row" key={p.id}>
                <span className="provider-icon">
                  <Server size={17} />
                </span>
                <div>
                  <strong>{p.id}</strong>
                  <small>
                    {p.protocol} · {p.base_url}
                  </small>
                </div>
              </div>
            ))}
          </div>
        </div>
        <div className="panel settings-panel sources">
          <div className="panel-head">
            <div className="panel-title">
              <span className="panel-icon">
                <Database size={18} />
              </span>
              <h3 aria-label="Configuration sources">
                Configuration sources
                <Help>
                  Secrets are never returned to this console. Base configuration
                  and startup flags follow your deployment workflow.
                </Help>
              </h3>
            </div>
          </div>
          {[
            ["Base configuration", "base"],
            ["Model overrides", "model_overrides"],
            ["Provider overrides", "provider_overrides"],
            ["MCP registry overrides", "mcp_overrides"],
            ["Feature overrides", "feature_overrides"],
            ["Rate policy overrides", "rate_policy_overrides"],
          ].map(([label, key]) => (
            <div className="source-row" key={key}>
              <span>{label}</span>
              <strong>
                {config?.configuration_sources[key] || "Unavailable"}
              </strong>
            </div>
          ))}
          <div className="source-row">
            <span>Secrets</span>
            <strong>Environment / Secret</strong>
          </div>
        </div>
      </details>
      <details className="feature-group settings-group">
        <summary>
          <strong>Settings</strong>
          <small>Licence, Ask AI and console branding</small>
        </summary>
        <LicenseEditor config={config} csrf={csrf} />
        {config && (
          <AskAISettingsControl
            config={config}
            csrf={csrf}
            onChanged={refreshConfiguration}
          />
        )}
        <BrandingEditor
          config={config}
          csrf={csrf}
          onSaved={onBrandingSaved || (() => {})}
        />
      </details>
    </>
  );
}
