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
import { useRef, useState } from "react";
import {
  ArrowRight,
  Blocks,
  Database,
  Server,
  SlidersHorizontal,
} from "lucide-react";
import { api, getConfig, type Config, type Model } from "./api";
import { Empty } from "./components";
import { AutomaticPricing } from "./AutomaticPricing";
import { RegistrySettings } from "./RegistrySettings";
import { ModelRankingsPanel } from "./ModelRankingsPanel";
import { CostCalculator } from "./CostCalculatorPanel";
import type { CalculatorSelection } from "./costCalculator";
import { ExternalCatalog } from "./externalCatalog";
import { ListToolbar } from "./ListToolbar";
import { matchesSearch } from "./listFilters";

// One model connection test, as the card shows it.
type ModelTest = {
  ok: boolean;
  status: number;
  latency_ms: number;
  provider?: string;
  upstream_model?: string;
  error_code?: string;
  error?: string;
  request_id: string;
};

export function ModelsPage({
  config,
  csrf,
  setEditing,
  openProviders,
  catalogSource,
  setCatalogSource,
}: {
  config: Config | null;
  csrf: string;
  setEditing: (v: Model) => void;
  openProviders: () => void;
  catalogSource: string;
  setCatalogSource: (source: string) => void;
}) {
  const [query, setQuery] = useState("");
  const [calculatorSelection, setCalculatorSelection] =
    useState<CalculatorSelection>({ source: "openrouter", model_id: "" });
  const calculatorRef = useRef<HTMLDivElement>(null);
  const estimate = (selection: CalculatorSelection) => {
    setCalculatorSelection(selection);
    calculatorRef.current?.scrollIntoView({ block: "start" });
  };
  const [status, setStatus] = useState("");
  const [capability, setCapability] = useState("");
  const [tests, setTests] = useState<
    Record<string, ModelTest | "running" | { failed: string }>
  >({});
  async function testModel(id: string) {
    setTests((t) => ({ ...t, [id]: "running" }));
    try {
      const result = await api<ModelTest>(
        `/models/${encodeURIComponent(id)}/test`,
        { method: "POST" },
        csrf,
      );
      setTests((t) => ({ ...t, [id]: result }));
    } catch (e) {
      setTests((t) => ({ ...t, [id]: { failed: (e as Error).message } }));
    }
  }
  const testable = (m: Model) =>
    config?.features.model_test !== false &&
    !m.disabled &&
    (!m.capabilities?.length ||
      m.capabilities.includes("chat") ||
      m.capabilities.includes("embeddings"));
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
          <h1>Model catalog</h1>
          <p>
            Explore published models, then configure the aliases your gateway
            routes.
          </p>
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
          {can(config, "models:manage") &&
            config?.features.admin_model_editor && (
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
            )}
        </div>
      </div>
      {config?.features.external_model_catalog && (
        <ExternalCatalog
          config={config}
          source={catalogSource}
          setSource={setCatalogSource}
          onPrepareAlias={setEditing}
          onConnectProvider={openProviders}
          onEstimate={estimate}
        />
      )}
      {config?.features.automatic_price_catalog && (
        <AutomaticPricing config={config} onEstimate={estimate} />
      )}
      {config && (
        <div ref={calculatorRef}>
          <CostCalculator
            config={config}
            selection={calculatorSelection}
            onSelection={setCalculatorSelection}
          />
        </div>
      )}
      {config && <ModelRankingsPanel config={config} csrf={csrf} />}
      {config?.features.model_registry && (
        <div className="registry-console-entry">
          <div>
            <h2>Public model research</h2>
            <p>
              Original external source metadata, separate from configured
              aliases and provider credentials.
            </p>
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
      )}
      {config && <RegistrySettings config={config} csrf={csrf} />}
      <div className="catalog-section-heading">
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
          <option value="">All statuses</option>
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
      {!models.length && (
        <Empty label="No configured models match these filters" />
      )}
      <div className="model-grid">
        {models.map((m) => (
          <div className="panel model-card" key={m.id}>
            <div className="model-card-top">
              <div className="model-glyph">
                <Blocks size={22} />
              </div>
              <span className={"active-pill" + (m.disabled ? " disabled" : "")}>
                <span /> {m.disabled ? "Disabled" : "Active"}
              </span>
            </div>
            <h3>{m.id}</h3>
            <small>
              {m.source === "console" ? "Console override" : "YAML"}
            </small>
            {!m.alias_of && !m.follows && (
              <div className="model-capabilities">
                {(m.capabilities?.length ? m.capabilities : ["chat"]).map(
                  (x) => (
                    <span key={x}>{x.replaceAll("_", " ")}</span>
                  ),
                )}
              </div>
            )}
            <div className="model-targets">
              {Object.entries(m.auto_route?.tiers || {}).map(
                ([tier, alias], i) => (
                  <div key={tier}>
                    <span className="target-index">{i + 1}</span>
                    <strong>{tier}</strong>
                    <ArrowRight size={14} />
                    <span>{alias}</span>
                  </div>
                ),
              )}
              {m.auto_route?.routes?.map((r, i) => (
                <div key={r.name}>
                  <span className="target-index">{i + 1}</span>
                  <strong>{r.name}</strong>
                  <ArrowRight size={14} />
                  <span>{r.target}</span>
                </div>
              ))}
              {m.targets.map((t, i) => (
                <div key={i}>
                  <span className="target-index">{i + 1}</span>
                  <strong>{t.provider}</strong>
                  <ArrowRight size={14} />
                  <span>{t.model}</span>
                </div>
              ))}
            </div>
            <div className="model-card-footer">
              <span>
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
                        : "Primary target"}
              </span>
              {can(config, "models:manage") && testable(m) && (
                <button
                  className="text-button"
                  aria-label={`Test ${m.id}`}
                  disabled={tests[m.id] === "running"}
                  onClick={() => void testModel(m.id)}
                >
                  {tests[m.id] === "running" ? "Testing…" : "Test"}
                </button>
              )}
              {can(config, "models:manage") &&
                config?.features.admin_model_editor &&
                !fileOwned(config, "models", m.id) && (
                  <button className="text-button" onClick={() => setEditing(m)}>
                    Edit routing <ArrowRight size={15} />
                  </button>
                )}
              {fileOwned(config, "models", m.id) && (
                <span className="lifecycle-notice">YAML-owned</span>
              )}
            </div>
            <ModelTestLine result={tests[m.id]} />
          </div>
        ))}
      </div>
      <div className="info-strip">
        <Database size={18} />
        <span>
          Models start in YAML. UI changes are validated and stored as versioned
          overrides in PostgreSQL.
        </span>
      </div>
    </>
  );
}

function ModelTestLine({
  result,
}: {
  result?: ModelTest | "running" | { failed: string };
}) {
  if (!result || result === "running") return null;
  if ("failed" in result)
    return (
      <p className="model-test bad" role="alert">
        {result.failed}
      </p>
    );
  return (
    <p
      className={"model-test " + (result.ok ? "good" : "bad")}
      role="status"
      title={`Request ${result.request_id}`}
    >
      {result.ok
        ? `Connected · ${result.latency_ms} ms · ${result.provider || "?"}${result.upstream_model ? ` · ${result.upstream_model}` : ""}`
        : `Failed · ${result.status} ${result.error_code || ""} · ${result.error || ""}`}
    </p>
  );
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
      (!group || f.group === group),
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
            <h1>Settings & sources</h1>
            <p>Read-only operator policy and counters for this replica.</p>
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
          <h1>Settings & sources</h1>
          <p>A clear view of what is configured and where it comes from.</p>
        </div>
      </div>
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
        <LoggingControl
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
      {config && (
        <AskAISettingsControl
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
        <BootPolicyControl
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
      {config && <SecretManagerPanel config={config} csrf={csrf} />}
      {config && <LogDestinationsPanel config={config} csrf={csrf} />}
      {config && <SAMLSettings config={config} csrf={csrf} />}
      {config && <FederatedMFASettings config={config} csrf={csrf} />}
      {config && <LocalMFASettings config={config} csrf={csrf} />}
      <LicenseEditor config={config} csrf={csrf} />
      <CacheBackendEditor config={config} csrf={csrf} />
      <BrandingEditor
        config={config}
        csrf={csrf}
        onSaved={onBrandingSaved || (() => {})}
      />
      <div className="settings-grid">
        <div className="panel settings-panel">
          <div className="panel-head">
            <div className="panel-title">
              <span className="panel-icon">
                <SlidersHorizontal size={18} />
              </span>
              <h3>Feature flags</h3>
            </div>
          </div>
          <p className="feature-help">
            YAML is the base. Console changes are versioned, audited and applied
            across replicas. Startup flags require a rollout.
          </p>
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
              {[...new Set(config?.feature_catalog.map((f) => f.group))].map(
                (value) => (
                  <option key={value}>{value}</option>
                ),
              )}
            </select>
          </ListToolbar>
          {!features.length && (
            <div className="list-empty">
              No feature flags match these filters.
            </div>
          )}
          <div className="settings-list">
            {features.map((feature) => (
              <div className="setting-row" key={feature.id}>
                <div>
                  <strong>{feature.id.replaceAll("_", " ")}</strong>
                  <small>
                    {feature.group} · {feature.description} ·{" "}
                    {feature.source === "console"
                      ? `Console override · YAML base: ${feature.base_enabled ? "Enabled" : "Disabled"}`
                      : feature.source === "default"
                        ? "Default (not in the YAML)"
                        : "YAML"}
                  </small>
                  {feature.integrity && (
                    <small
                      className={
                        "feature-integrity" +
                        (feature.integrity.at_risk ? " at-risk" : "")
                      }
                      role={feature.integrity.at_risk ? "alert" : undefined}
                    >
                      Data integrity: {feature.integrity.risk}
                    </small>
                  )}
                </div>
                <div className="feature-actions">
                  <span
                    className={
                      "feature-status " + (feature.enabled ? "enabled" : "")
                    }
                  >
                    {feature.enabled ? "Enabled" : "Disabled"}
                  </span>
                  {config?.can_manage &&
                    config.features.feature_management &&
                    feature.runtime_mutable && (
                      <>
                        <button
                          className="identity-button"
                          disabled={!!pending}
                          onClick={() =>
                            void changeFeature(feature.id, !feature.enabled)
                          }
                        >
                          {pending === feature.id
                            ? "Saving…"
                            : feature.enabled
                              ? "Disable"
                              : "Enable"}
                        </button>
                        {feature.source === "console" && (
                          <button
                            className="identity-button"
                            disabled={!!pending}
                            onClick={() => void changeFeature(feature.id)}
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
            ))}
          </div>
        </div>
        <div className="settings-side">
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
                    <h3>Manual price book</h3>
                  </div>
                  <span className="subtle">{config.price_book.length}</span>
                </div>
                <p className="feature-help">
                  Reviewed USD rates per 1M text tokens, or per media unit for a
                  model no catalog prices, keyed by provider connection and
                  upstream model. Advisory only; they do not affect routing.
                </p>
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
                <h3>Configuration sources</h3>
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
            <p>
              Secrets are never returned to this console. Base configuration and
              startup flags follow your deployment workflow.
            </p>
          </div>
        </div>
      </div>
    </>
  );
}
