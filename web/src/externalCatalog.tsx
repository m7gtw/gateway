import { useEffect, useMemo, useRef, useState } from "react";
import { api, can, type Config, type Model } from "./api";
import { priceLabel } from "./catalogPricing";
import {
  accountCatalogProviders,
  catalogAliasDraft,
  catalogProvider,
} from "./catalogRouting";
import {
  catalogPage,
  catalogLifecycle,
  exploreCatalog,
} from "./catalogExplorer";

import {
  publicCatalogSources,
  readCatalogSnapshot,
  catalogResult,
  catalogSourceLink,
  mergeCatalogResults,
  type CatalogModel as ExternalModel,
  type CatalogResult,
} from "./catalogSnapshot";
import { Help } from "./Help";
import "./externalCatalog.css";
import type { CalculatorSelection, CalculatorSource } from "./costCalculator";

const accountSourceNames: Record<string, string> = {
  groq: "Groq",
  xai: "xAI",
  openai: "OpenAI",
  anthropic: "Anthropic",
  gemini: "Gemini",
};

async function allPublicSources(signal: AbortSignal): Promise<CatalogResult> {
  const sources = Object.keys(publicCatalogSources);
  const results = await Promise.allSettled(
    sources.map((source) =>
      api<unknown>(`/catalog/models?source=${source}`, { signal }),
    ),
  );
  return mergeCatalogResults(sources, results);
}

// The live models one configured connection serves (the same admin API the
// "Configured connection" source of the catalog reads).
export async function fetchConnectionModels(
  providerID: string,
  signal: AbortSignal,
): Promise<CatalogResult> {
  const params = new URLSearchParams({
    source: "connection",
    provider_id: providerID,
  });
  const value = await api<unknown>(`/catalog/models?${params}`, { signal });
  return catalogResult(readCatalogSnapshot(value, "connection"));
}

export function ExternalCatalog({
  config,
  source: sourceValue,
  setSource,
  onPrepareAlias,
  onConnectProvider,
  onEstimate,
}: {
  config: Config;
  source: string;
  setSource: (source: string) => void;
  onPrepareAlias: (model: Model) => void;
  onConnectProvider: () => void;
  onEstimate?: (selection: CalculatorSelection) => void;
}) {
  const [query, setQuery] = useState("");
  const [provider, setProvider] = useState("");
  const [mode, setMode] = useState("");
  const [modality, setModality] = useState("");
  const [minContext, setMinContext] = useState(0);
  const [lifecycle, setLifecycle] = useState<
    "" | "listed" | "scheduled" | "deprecated" | "inactive"
  >("");
  const [reload, setReload] = useState(0);
  const [sort, setSort] = useState<"published" | "name" | "context">(
    "published",
  );
  const [page, setPage] = useState(1);
  const listRef = useRef<HTMLDivElement>(null);
  const [loaded, setLoaded] = useState<{
    context: string;
    result: CatalogResult;
  } | null>(null);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  // "connection:<id>" opens the live models of one configured connection
  // (the Providers page's "Add a model" hands a new connection over here).
  const [source, handedConnection] = sourceValue.startsWith("connection:")
    ? ["connection", sourceValue.slice("connection:".length)]
    : [sourceValue, ""];
  const [selectedConnection, setSelectedConnection] =
    useState(handedConnection);
  useEffect(() => {
    if (handedConnection) setSelectedConnection(handedConnection);
  }, [handedConnection]);
  // First open on the untouched default source: when OpenRouter is not
  // connected but another connection can list its models, start there.
  const defaultedSource = useRef(false);
  useEffect(() => {
    if (defaultedSource.current) return;
    defaultedSource.current = true;
    if (
      sourceValue !== "openrouter" ||
      !config.features.external_model_catalog ||
      !config.features.provider_model_discovery ||
      !can(config, "catalog:read") ||
      catalogProvider("openrouter", config.providers)
    )
      return;
    const listing = config.providers.find(
      (p) => p.model_listing === true && p.credential_configured !== false,
    );
    if (listing) setSource("connection:" + listing.id);
  }, []);
  const accountSource = Boolean(accountSourceNames[source]);
  // "connection" lists any configured connection live, with its own auth.
  const connectionSource = source === "connection";
  const accountProviders = connectionSource
    ? config.providers
    : accountCatalogProviders(source, config.providers);
  const connectionID = accountProviders.some((p) => p.id === selectedConnection)
    ? selectedConnection
    : accountProviders[0]?.id || "";
  const allowed =
    !!config.features.external_model_catalog &&
    can(config, "catalog:read") &&
    (!accountSource || !!config.features.authenticated_provider_catalog) &&
    (!connectionSource || !!config.features.provider_model_discovery);
  const context = JSON.stringify([
    config.admin_user_id,
    config.admin_role,
    config.permissions,
    config.version,
    allowed,
    config.can_manage,
    config.features.catalog_onboarding,
    source,
    connectionID,
    reload,
  ]);
  const authority = useRef(context);
  authority.current = context;
  // Hide old data synchronously, before the effect has a chance to abort it.
  const snapshot =
    allowed && loaded?.context === context ? loaded.result : null;
  useEffect(() => {
    setProvider("");
    setMode("");
    setModality("");
    setMinContext(0);
    setLifecycle("");
    setSort("published");
    setPage(1);
    const abort = new AbortController();
    setLoading(false);
    setError("");
    setLoaded(null);
    if (!allowed || ((accountSource || connectionSource) && !connectionID))
      return () => abort.abort();
    setLoading(true);
    const params = new URLSearchParams({ source });
    if (accountSource || connectionSource)
      params.set("provider_id", connectionID);
    void (
      source === "all"
        ? allPublicSources(abort.signal)
        : api<unknown>(`/catalog/models?${params}`, {
            signal: abort.signal,
          }).then((value) => catalogResult(readCatalogSnapshot(value, source)))
    )
      .then((result) => {
        if (abort.signal.aborted || authority.current !== context) return;
        setLoaded({ context, result });
        if (result.sources.every((entry) => entry.state === "unavailable"))
          setError("No public catalog source returned a usable snapshot.");
      })
      .catch(() => {
        if (!abort.signal.aborted && authority.current === context)
          setError(
            "The source did not return a usable catalog. Try reloading.",
          );
      })
      .finally(() => {
        if (!abort.signal.aborted && authority.current === context)
          setLoading(false);
      });
    return () => abort.abort();
  }, [context, allowed, source, connectionID, accountSource, connectionSource]);
  const providers = useMemo(
    () =>
      [
        ...new Set(
          (snapshot?.models || [])
            .map((m) => m.provider)
            .filter((p): p is string => Boolean(p)),
        ),
      ].sort(),
    [snapshot],
  );
  const modes = useMemo(
    () =>
      [
        ...new Set(
          (snapshot?.models || [])
            .map((m) => m.mode)
            .filter((value): value is string => Boolean(value)),
        ),
      ].sort(),
    [snapshot],
  );
  const modalities = useMemo(
    () =>
      [
        ...new Set(
          (snapshot?.models || []).flatMap((model) => [
            ...(model.input_modalities || []),
            ...(model.output_modalities || []),
          ]),
        ),
      ].sort(),
    [snapshot],
  );
  const filtered = useMemo(
    () =>
      exploreCatalog(snapshot?.models || [], {
        query,
        provider,
        mode,
        modality,
        minContext,
        lifecycle,
        sort,
      }),
    [snapshot, query, provider, mode, modality, minContext, lifecycle, sort],
  );
  const currentPage = catalogPage(filtered, page);
  function changePage(nextPage: number) {
    setPage(nextPage);
    listRef.current?.scrollTo({ top: 0 });
  }
  const routeProvider = connectionSource
    ? accountProviders.find((p) => p.id === connectionID)
    : catalogProvider(source, config.providers);
  // In "All public sources" each row routes through its source's provider.
  const rowProvider = (m: ExternalModel) =>
    source === "all"
      ? catalogProvider(m.source, config.providers)
      : routeProvider;
  const canPrepare = Boolean(
    config.can_manage &&
    config.features.catalog_onboarding &&
    (routeProvider || source === "all"),
  );
  if (!allowed) return null;
  return (
    <section className="panel external-catalog">
      <div className="panel-head">
        <h3>
          Discover available models
          <Help>
            Published model metadata for comparison. A discovered model is
            available for routing only after you configure its provider and
            alias.
            {connectionSource && connectionID && (
              <>
                {" "}
                Listed live by <code>{connectionID}</code> with its own
                credentials; a wildcard alias such as{" "}
                <code>{connectionID}/*</code> with target model <code>*</code>{" "}
                exposes every model at once.
              </>
            )}
            {canPrepare &&
              " Preparing an alias copies the exact upstream model ID into a disabled draft: review its route capabilities and enable it before sending traffic."}{" "}
            Reload rereads the server cache. Rates and lifecycle data are
            advisory: they do not determine billed spend, availability or
            routing.
          </Help>
        </h3>
        <div className="external-catalog-actions">
          <span>{snapshot?.models?.length || 0} in source</span>
          <button
            className="identity-button"
            disabled={
              loading || ((accountSource || connectionSource) && !connectionID)
            }
            onClick={() => setReload((value) => value + 1)}
          >
            Reload catalog
          </button>
        </div>
      </div>
      {accountSource && !connectionID && (
        <div className="catalog-import-note">
          <span>
            Connect the matching {accountSourceNames[source]} provider to
            discover models visible to that account.
          </span>
          {config.can_manage && config.features.provider_management && (
            <button className="identity-link" onClick={onConnectProvider}>
              Open providers
            </button>
          )}
        </div>
      )}
      {accountSource && connectionID && (
        <p className="table-note">
          This account inventory is advisory. Check the route and modality
          contract before creating an alias; automatic alias preparation is
          unavailable for this source.
        </p>
      )}
      {connectionSource && !connectionID && (
        <div className="catalog-import-note">
          <span>Add a provider connection to list the models it serves.</span>
          {config.can_manage && config.features.provider_management && (
            <button className="identity-link" onClick={onConnectProvider}>
              Open providers
            </button>
          )}
        </div>
      )}
      {config.features.catalog_onboarding &&
        !accountSource &&
        !connectionSource &&
        (source === "openrouter" || source === "deepinfra") &&
        !routeProvider && (
          <div className="catalog-import-note">
            <span>
              Connect the {source === "openrouter" ? "OpenRouter" : "DeepInfra"}{" "}
              provider to prepare aliases from this source.
            </span>
            {config.can_manage &&
              config.features.provider_management &&
              config.features.provider_catalog && (
                <button className="identity-link" onClick={onConnectProvider}>
                  Open providers
                </button>
              )}
          </div>
        )}
      {(source === "cost_map" || source === "modelsdev") && (
        <p className="table-note">
          Community catalogs aggregate provider IDs that may differ from their
          native API model IDs. Verify the provider contract before routing.
        </p>
      )}
      <div className="filter-bar">
        <select
          aria-label="Catalog source"
          value={source}
          onChange={(e) => setSource(e.target.value)}
        >
          <option value="all">All public sources</option>
          <option value="openrouter">OpenRouter</option>
          <option value="deepinfra">DeepInfra</option>
          <option value="cost_map">Community cost map · multi-provider</option>
          <option value="modelsdev">models.dev · multi-provider</option>
          {config.features.provider_model_discovery && (
            <option value="connection">
              Configured connection · live models
            </option>
          )}
          {config.features.authenticated_provider_catalog && (
            <option value="groq">Groq · account models</option>
          )}
          {config.features.authenticated_provider_catalog && (
            <option value="xai">xAI · account models</option>
          )}
          {config.features.authenticated_provider_catalog && (
            <option value="openai">OpenAI · account models</option>
          )}
          {config.features.authenticated_provider_catalog && (
            <option value="anthropic">Anthropic · account models</option>
          )}
          {config.features.authenticated_provider_catalog && (
            <option value="gemini">Gemini · account models</option>
          )}
        </select>
        {((accountSource && accountProviders.length > 1) ||
          (connectionSource && accountProviders.length > 0)) && (
          <select
            aria-label="Provider connection"
            value={connectionID}
            onChange={(e) => setSelectedConnection(e.target.value)}
          >
            {accountProviders.map((p) => (
              <option key={p.id} value={p.id}>
                {p.id}
              </option>
            ))}
          </select>
        )}
        {(providers.length > 0 || modes.length > 0) && (
          <>
            <select
              aria-label="Model provider"
              value={provider}
              onChange={(e) => {
                setProvider(e.target.value);
                setPage(1);
              }}
            >
              <option value="">All providers</option>
              {providers.map((p) => (
                <option key={p} value={p}>
                  {p}
                </option>
              ))}
            </select>
            <select
              aria-label="Model mode"
              value={mode}
              onChange={(e) => {
                setMode(e.target.value);
                setPage(1);
              }}
            >
              <option value="">All modes</option>
              {modes.map((value) => (
                <option key={value} value={value}>
                  {value}
                </option>
              ))}
            </select>
          </>
        )}
        <select
          aria-label="Model modality"
          value={modality}
          onChange={(e) => {
            setModality(e.target.value);
            setPage(1);
          }}
        >
          <option value="">All modalities</option>
          {modalities.map((value) => (
            <option key={value} value={value}>
              {value}
            </option>
          ))}
        </select>
        <select
          aria-label="Minimum context"
          value={minContext}
          onChange={(e) => {
            setMinContext(Number(e.target.value));
            setPage(1);
          }}
        >
          <option value={0}>Any context</option>
          <option value={32768}>32K+ context</option>
          <option value={131072}>128K+ context</option>
          <option value={1048576}>1M+ context</option>
        </select>
        <select
          aria-label="Catalog sort"
          value={sort}
          onChange={(e) => {
            setSort(e.target.value as "published" | "name" | "context");
            setPage(1);
          }}
        >
          <option value="published">Published order</option>
          <option value="name">Name A–Z</option>
          <option value="context">Largest context</option>
        </select>
        <select
          aria-label="Model lifecycle"
          value={lifecycle}
          onChange={(e) => {
            setLifecycle(e.target.value as typeof lifecycle);
            setPage(1);
          }}
        >
          <option value="">All lifecycle states</option>
          <option value="listed">Listed</option>
          <option value="scheduled">Scheduled change</option>
          <option value="deprecated">Deprecated</option>
          <option value="inactive">Inactive or expired</option>
        </select>
        <input
          aria-label="Search discovered models"
          value={query}
          onChange={(e) => {
            setQuery(e.target.value);
            setPage(1);
          }}
          placeholder="Search model, parameter, tag or replacement"
        />
      </div>
      {loading && <p>Loading provider catalog…</p>}
      {error && !((accountSource || connectionSource) && !connectionID) && (
        <p role="alert">Catalog unavailable: {error}</p>
      )}
      {snapshot && (
        <>
          <ul
            className="external-catalog-sources"
            aria-label="Catalog source status"
          >
            {snapshot.sources.map((entry) => (
              <li key={entry.source} data-freshness={entry.state}>
                <strong>
                  {publicCatalogSources[entry.source] ||
                    accountSourceNames[entry.source] ||
                    "Configured connection"}
                </strong>
                <span>
                  {entry.state === "fresh"
                    ? "Fresh"
                    : entry.state === "stale"
                      ? "Stale · last valid snapshot"
                      : entry.state === "unknown"
                        ? "Freshness unknown"
                        : "Unavailable"}
                </span>
                {catalogSourceLink(entry.source, entry.source_url) && (
                  <a
                    href={catalogSourceLink(entry.source, entry.source_url)!}
                    target="_blank"
                    rel="noopener noreferrer"
                  >
                    Source catalog
                  </a>
                )}
                {entry.fetched_at && (
                  <time dateTime={entry.fetched_at}>
                    Fetched {new Date(entry.fetched_at).toLocaleString()}
                  </time>
                )}
              </li>
            ))}
          </ul>
          <div className="external-model-head" aria-hidden="true">
            <span>Model</span>
            <span>Context & modalities</span>
            <span>Parameters</span>
            <span>Availability & price</span>
          </div>
          <div className="external-model-list" ref={listRef}>
            {filtered.length === 0 && (
              <p className="table-note">
                No published models match these filters.
              </p>
            )}
            {currentPage.items.map((m) => (
              <div className="external-model-row" key={m.source + ":" + m.id}>
                <div>
                  <strong>{m.name}</strong>
                  <small>
                    {source === "all"
                      ? `${publicCatalogSources[m.source] || m.source} · `
                      : ""}
                    {m.provider ? `${m.provider} · ` : ""}
                    {m.id}
                  </small>
                </div>
                <div>
                  <span>
                    {m.context_length
                      ? `${m.context_length.toLocaleString()} context`
                      : "Context unknown"}
                  </span>
                  <small>
                    {[
                      m.input_modalities?.length
                        ? `Input: ${m.input_modalities.join(", ")}`
                        : "",
                      m.output_modalities?.length
                        ? `Output: ${m.output_modalities.join(", ")}`
                        : "",
                      ...(m.tags || []).slice(0, 5),
                    ]
                      .filter(Boolean)
                      .join(" · ") || "Capabilities unpublished"}
                  </small>
                </div>
                <div>
                  <span>
                    {m.parameters?.length
                      ? `${m.parameters.length} parameters`
                      : "Parameters unpublished"}
                  </span>
                  <small>{m.parameters?.slice(0, 5).join(", ")}</small>
                  {m.parameters && m.parameters.length > 5 && (
                    <details>
                      <summary>All parameters</summary>
                      <small>{m.parameters.join(", ")}</small>
                    </details>
                  )}
                </div>
                <div>
                  <span>{catalogLifecycle(m).label}</span>
                  {m.replaced_by && <small>Replacement: {m.replaced_by}</small>}
                  <small>{priceLabel(m)}</small>
                  {m.metadata && (
                    <details>
                      <summary>Published metadata</summary>
                      <code>{JSON.stringify(m.metadata)}</code>
                    </details>
                  )}
                  {m.pricing && (
                    <details>
                      <summary>Price details</summary>
                      <code>{JSON.stringify(m.pricing)}</code>
                    </details>
                  )}
                  {onEstimate &&
                    config.features.advisory_cost_calculator &&
                    can(config, "catalog:read") &&
                    Object.hasOwn(publicCatalogSources, m.source) && (
                      <button
                        className="identity-link external-model-action"
                        onClick={() =>
                          onEstimate({
                            source: m.source as CalculatorSource,
                            model_id: m.id,
                          })
                        }
                      >
                        Estimate cost
                      </button>
                    )}
                  {canPrepare && rowProvider(m) && (
                    <button
                      className="identity-link external-model-action"
                      onClick={() =>
                        onPrepareAlias(
                          catalogAliasDraft(m.id, rowProvider(m)!.id),
                        )
                      }
                    >
                      Prepare alias
                    </button>
                  )}
                </div>
              </div>
            ))}
          </div>
          <div className="catalog-pagination" aria-label="Catalog pagination">
            <span>
              {filtered.length} matches · page {currentPage.page} of{" "}
              {currentPage.pages}
            </span>
            <div>
              <button
                className="identity-button"
                disabled={currentPage.page === 1}
                onClick={() => changePage(currentPage.page - 1)}
              >
                Previous
              </button>
              <button
                className="identity-button"
                disabled={currentPage.page === currentPage.pages}
                onClick={() => changePage(currentPage.page + 1)}
              >
                Next
              </button>
            </div>
          </div>
        </>
      )}
    </section>
  );
}
