import { Help } from "./Help";
import { docsHref } from "./docsSite.ts";
import { defaultUpdates, registryUpdatesURL } from "./registryHistory";
import {
  useEffect,
  useRef,
  useState,
  type MouseEvent,
  type ReactNode,
} from "react";
import {
  ArrowLeft,
  ArrowUpRight,
  Boxes,
  ChevronRight,
  RefreshCw,
  Search,
  ShieldCheck,
} from "lucide-react";
import {
  publicRegistryLink,
  registryListURL,
  registryModelURL,
  registryRate,
  registryChatExample,
  registryPythonExample,
  registryYAMLExample,
  registryRoute,
  readRegistryList,
  readRegistryDetail,
  type RegistryModel,
  type RegistryOffer,
  type RegistrySnapshot,
  type RegistryList,
  type RegistryDetail,
} from "./publicRegistry";
import "./publicRegistry.css";
import {
  RegistryResearchFilters,
  RegistryResearchTable,
} from "./RegistryResearch";
import { registryProviderSearchURL } from "./registryProviders";
import { appendRegistryFilters } from "./registryFilters";
const human = (value: string) =>
  value.replace(/^supports_/, "").replaceAll("_", " ");
function PublicLink({
  value,
  children,
}: {
  value: unknown;
  children: ReactNode;
}) {
  const safe = publicRegistryLink(value);
  return safe ? (
    <a href={safe} target="_blank" rel="noopener noreferrer">
      {children}
      <ArrowUpRight size={13} />
    </a>
  ) : null;
}
export function SourceProvenance({ snapshot }: { snapshot: RegistrySnapshot }) {
  return (
    <section
      className="registry-provenance"
      aria-label="Public catalog provenance"
    >
      <div>
        <h2 aria-label="Research with the source in view.">
          Research with the source in view.
          <Help>
            Source metadata is advisory. It does not certify gateway support,
            access, availability or final billing.
          </Help>
        </h2>
        <p>{snapshot.method}</p>
      </div>
      <div className="registry-source-grid">
        {snapshot.sources.map((source) => (
          <article key={source.source}>
            <div className="registry-source-head">
              <strong>
                {source.source === "cost_map"
                  ? "Community cost map"
                  : "models.dev"}
              </strong>
              <span
                className={
                  source.stale ? "registry-state stale" : "registry-state"
                }
              >
                {source.stale ? "Stale capture" : "Source capture"}
              </span>
            </div>
            <p>
              Fetched{" "}
              <time dateTime={source.fetched_at}>
                {new Date(source.fetched_at).toLocaleString()}
              </time>
            </p>
            <p>Capture freshness is not model release or evaluation recency.</p>
            <PublicLink value={source.source_url}>Original source</PublicLink>
            <p>{source.attribution}</p>
            <p>
              {source.entry_count.toLocaleString()} source entries
              {source.included_offer_count !== undefined
                ? ` · ${source.included_offer_count.toLocaleString()} included offers`
                : ""}
              {source.excluded_entry_count !== undefined
                ? ` · ${source.excluded_entry_count.toLocaleString()} excluded entries`
                : ""}
            </p>
            <div className="registry-inline-links">
              <PublicLink value={source.license_url}>MIT license</PublicLink>
              {snapshot.docs_enabled && docsHref(snapshot.docs_site_url) && (
                <a
                  href={docsHref(
                    snapshot.docs_site_url,
                    "security/third-party/",
                  )}
                >
                  Third-party notices
                </a>
              )}
            </div>
            <details>
              <summary>Original license notice</summary>
              <pre>{source.license_notice}</pre>
            </details>
            <details>
              <summary>Snapshot SHA-256</summary>
              <code>{source.data_sha256}</code>
            </details>
          </article>
        ))}
      </div>
      {snapshot.warnings.length > 0 && (
        <ul className="registry-source-warnings">
          {snapshot.warnings.map((warning, index) => (
            <li key={index}>{human(warning)}</li>
          ))}
        </ul>
      )}
    </section>
  );
}
export function PublishedOffer({
  offer,
  providersEnabled = false,
  updatesView,
}: {
  offer: RegistryOffer;
  providersEnabled?: boolean;
  updatesView?: "history" | "declared";
}) {
  return (
    <article
      className="registry-offer"
      aria-label={`Published offer ${offer.id}`}
    >
      <div className="registry-offer-header">
        <div>
          <span className="registry-kicker">ORIGINAL PUBLIC OFFER</span>
          <h3>
            {providersEnabled ? (
              <a href={registryProviderSearchURL(offer.provider)}>
                {offer.provider}
              </a>
            ) : (
              offer.provider
            )}
          </h3>
          <code>{offer.id}</code>
        </div>
        {offer.mode && (
          <span className="registry-tag">{human(offer.mode)}</span>
        )}
      </div>
      <div className="registry-offer-columns">
        <div>
          <h4>Published limits</h4>
          <dl className="registry-facts">
            {(
              [
                ["max_input_tokens", "Input tokens"],
                ["max_output_tokens", "Output tokens"],
                ["max_tokens", "Other token limit"],
              ] as const
            ).map(([key, label]) => (
              <div key={key}>
                <dt>{label}</dt>
                <dd>
                  {offer.limits[key] === undefined
                    ? "Not published"
                    : offer.limits[key]?.toLocaleString()}
                </dd>
              </div>
            ))}
          </dl>
          <h4>Modalities</h4>
          <dl className="registry-facts">
            <div>
              <dt>Input</dt>
              <dd>{offer.input_modalities.join(", ") || "Not published"}</dd>
            </div>
            <div>
              <dt>Output</dt>
              <dd>{offer.output_modalities.join(", ") || "Not published"}</dd>
            </div>
          </dl>
          <h4>Published model endpoints</h4>
          {offer.supported_endpoints.length ? (
            <ul className="registry-published-endpoints">
              {offer.supported_endpoints.map((path) => (
                <li key={path}>
                  <code>{path}</code>
                </li>
              ))}
            </ul>
          ) : (
            <p className="registry-muted">Endpoint paths not published.</p>
          )}
          {offer.metadata_source && (
            <p className="registry-muted">
              Name / release metadata: models.dev
              {offer.release_date ? ` · ${offer.release_date}` : ""}
              {offer.name ? ` · ${offer.name}` : ""}
            </p>
          )}
          {offer.deprecation_date && (
            <p className="registry-lifecycle">
              Source deprecation date: {offer.deprecation_date}
            </p>
          )}
          {offer.successor_model && (
            <p className="registry-muted">
              Source successor: <code>{offer.successor_model}</code>
            </p>
          )}
          <div className="registry-inline-links">
            {updatesView && (
              <a
                href={registryUpdatesURL({
                  ...defaultUpdates(),
                  view: updatesView,
                  offer_id: offer.id,
                })}
              >
                Source lifecycle / history
              </a>
            )}
            <PublicLink value={offer.source_url}>
              Offer documentation
            </PublicLink>
            <PublicLink value={offer.deprecation_url}>
              Deprecation notice
            </PublicLink>
          </div>
        </div>
        <div>
          <h4 aria-label="Published features">
            Published features
            <Help>
              Missing fields are unknown. A published “No” is preserved.
            </Help>
          </h4>

          {Object.keys(offer.features).length ? (
            <dl className="registry-facts">
              {Object.entries(offer.features).map(([key, value]) => (
                <div key={key}>
                  <dt>{human(key)}</dt>
                  <dd
                    className={
                      value ? "registry-feature-yes" : "registry-feature-no"
                    }
                  >
                    {value ? "Yes" : "No"}
                  </dd>
                </div>
              ))}
            </dl>
          ) : (
            <p className="registry-muted">
              No feature flags published for this offer.
            </p>
          )}
        </div>
      </div>
      <div className="registry-offer-prices">
        <h4 aria-label="Original published rates">
          Original published rates
          <Help>
            Selected published scalar rates retain native units and conditions.
            Unpublished fees, taxes and other charges may be absent. These are
            source list rates, not an invoice or gateway price book.
          </Help>
        </h4>

        {offer.prices.length ? (
          <div
            className="registry-rates"
            role="table"
            aria-label={`Published rates ${offer.id}`}
          >
            {offer.prices.map((price, index) => (
              <div role="row" key={index}>
                <div role="cell">
                  <strong>{human(price.parameter)}</strong>
                  {price.condition && (
                    <small>Condition: {price.condition}</small>
                  )}
                </div>
                <code role="cell">{registryRate(price)}</code>
              </div>
            ))}
          </div>
        ) : (
          <p className="registry-muted">
            Prices not published. Unknown does not mean free.
          </p>
        )}
      </div>
    </article>
  );
}
function CopyExample({ title, code }: { title: string; code: string }) {
  const [copied, setCopied] = useState("");
  return (
    <div className="registry-code-example">
      <div>
        <h3>{title}</h3>
        <button
          className="registry-button subtle"
          onClick={() => {
            if (!navigator.clipboard) {
              setCopied("Select the example to copy");
              return;
            }
            void navigator.clipboard
              .writeText(code)
              .then(() => setCopied("Copied"))
              .catch(() => setCopied("Select the example to copy"));
          }}
        >
          Copy {title}
        </button>
      </div>
      {copied && <span role="status">{copied}</span>}
      <pre>
        <code>{code}</code>
      </pre>
    </div>
  );
}
function IntegrationGuidance({
  model,
  docsRoot,
}: {
  model: RegistryModel;
  docsRoot?: string;
}) {
  return (
    <section
      className="registry-integration"
      aria-label="Gateway integration guidance"
    >
      <div>
        <span className="registry-kicker">FROM RESEARCH TO A ROUTE</span>
        <h2>Configure access explicitly.</h2>
        <ol>
          <li>
            Choose a provider connection supported by your gateway and configure
            its credentials privately.
          </li>
          <li>
            Create a gateway alias with the correct capability, upstream model
            and approved routing policy.
          </li>
          <li>
            Issue a scoped gateway key and call your configured alias. The
            source model ID on this page is not that alias.
          </li>
        </ol>
        <div className="registry-inline-links">
          {docsHref(docsRoot) && (
            <a href={docsHref(docsRoot)}>
              m7gtw documentation <ArrowUpRight size={13} />
            </a>
          )}
          <a href="/ui#models">
            Operator setup <ArrowUpRight size={13} />
          </a>
        </div>
      </div>
      <div>
        {model.mode === "chat" ? (
          <>
            <p className="registry-muted">
              Examples use an alias configured by your operator, never a catalog
              identifier. The YAML is a fragment for a supported
              OpenAI-compatible upstream, not a complete deployment; merge it
              with existing authorization and replace the placeholders.
            </p>
            <CopyExample title="cURL example" code={registryChatExample} />
            <CopyExample
              title="Python SDK example"
              code={registryPythonExample}
            />
            <CopyExample
              title="YAML setup fragment"
              code={registryYAMLExample}
            />
          </>
        ) : (
          <>
            <h3>Use the matching API contract</h3>
            <p className="registry-muted">
              Check the documented capability and request format for this
              modality after your operator creates an alias. No chat
              compatibility is inferred from a catalog entry.
            </p>
          </>
        )}
      </div>
    </section>
  );
}
export function PublicRegistryPage() {
  const [location, setLocation] = useState(
      () => window.location.pathname + window.location.search,
    ),
    [revision, setRevision] = useState(0),
    [query, setQuery] = useState("");
  const route = registryRoute(window.location.pathname, window.location.search),
    key = location + ":" + revision;
  const current = useRef(key);
  current.current = key;
  const [result, setResult] = useState<{
      key: string;
      data: RegistryList | RegistryDetail;
    } | null>(null),
    [error, setError] = useState<{ key: string; message: string } | null>(null),
    [busy, setBusy] = useState(false);
  useEffect(() => {
    const listener = () =>
      setLocation(window.location.pathname + window.location.search);
    window.addEventListener("popstate", listener);
    return () => window.removeEventListener("popstate", listener);
  }, []);
  useEffect(() => {
    setResult(null);
    setError(null);
    setQuery(route.kind === "list" ? route.q : "");
    if (route.kind === "invalid") {
      setBusy(false);
      return;
    }
    const controller = new AbortController();
    setBusy(true);
    const captured = route;
    const path =
      captured.kind === "model"
        ? `/v1/registry/models/${captured.id}`
        : `/v1/registry/models?${appendRegistryFilters(new URLSearchParams({ q: captured.q, limit: "50", offset: String(captured.offset) }), captured.filters || {})}`;
    fetch(path, {
      credentials: "omit",
      cache: "no-store",
      signal: controller.signal,
      headers: { Accept: "application/json" },
    })
      .then(async (response) => {
        if (!response.ok) throw { status: response.status };
        const raw = await response.json();
        return captured.kind === "model"
          ? readRegistryDetail(raw, captured.id)
          : readRegistryList(raw, { offset: captured.offset, limit: 50 });
      })
      .then((data) => {
        if (!controller.signal.aborted && current.current === key)
          setResult({ key, data });
      })
      .catch((e) => {
        if (!controller.signal.aborted && current.current === key)
          setError({
            key,
            message:
              e?.status === 404
                ? "This registry or model is not available. The public portal may be disabled, or this model may no longer be listed."
                : e?.status === 400
                  ? "This catalog query is invalid. Return to the model index and try a shorter search."
                  : "The public source snapshot could not be verified. Try reloading; no substitute model or price was used.",
          });
      })
      .finally(() => {
        if (!controller.signal.aborted && current.current === key)
          setBusy(false);
      });
    return () => controller.abort();
  }, [key]);
  function navigate(to: string) {
    window.history.pushState({}, "", to);
    setLocation(window.location.pathname + window.location.search);
    window.scrollTo({ top: 0 });
  }
  function linkClick(e: MouseEvent<HTMLAnchorElement>, to: string) {
    if (
      e.button === 0 &&
      !e.metaKey &&
      !e.ctrlKey &&
      !e.shiftKey &&
      !e.altKey
    ) {
      e.preventDefault();
      navigate(to);
    }
  }
  const link = (to: string, children: ReactNode, className?: string) => (
    <a href={to} className={className} onClick={(e) => linkClick(e, to)}>
      {children}
    </a>
  );
  const data = result?.key === key ? result.data : null,
    list = data && "models" in data ? data : null,
    detail = data && "model" in data ? data : null;
  return (
    <main className="public-registry">
      <header className="registry-header">
        {link(
          "/registry",
          <>
            <span className="registry-brand-icon">
              <Boxes size={23} />
            </span>
            <span>
              m7gtw <small>MODEL REGISTRY</small>
            </span>
          </>,
          "registry-brand",
        )}
        <nav aria-label="Public registry navigation">
          {data?.general_benchmarks_enabled && (
            <a href="/registry/quality">General quality</a>
          )}
          {data?.hub_enabled && <a href="/hub">Published aliases</a>}
          {(data?.history_enabled || data?.lifecycle_enabled) && (
            <a
              href={
                "/registry/updates?view=" +
                (data?.history_enabled ? "history" : "declared")
              }
            >
              Updates
            </a>
          )}
          {(data?.coding_benchmarks_enabled ||
            data?.value_benchmarks_enabled) && (
            <a href="/registry/benchmarks">Benchmarks</a>
          )}
          {link("/registry", "Models", "registry-nav-active")}
          {data?.providers_enabled && (
            <a href="/registry/providers">Providers</a>
          )}
          {data?.compare_enabled && <a href="/registry/compare">Compare</a>}
          {data?.cost_comparison_enabled && (
            <a href="/registry/calculator">Calculator</a>
          )}
          {data?.docs_enabled && docsHref(data.docs_site_url) && (
            <a href={docsHref(data.docs_site_url)}>
              Documentation <ArrowUpRight size={13} />
            </a>
          )}
        </nav>
      </header>
      <section className="registry-hero">
        {route.kind === "model"
          ? link(
              "/registry",
              <>
                <ArrowLeft size={15} /> All source models
              </>,
              "registry-back",
            )
          : null}
        <div className="registry-kicker">
          OPEN MODEL RESEARCH / SOURCE FIRST
        </div>
        <h1>
          {detail
            ? detail.model.name
            : route.kind === "model"
              ? "Model research"
              : route.kind === "invalid"
                ? "Page unavailable"
                : "Find the model. Understand the offer."}
        </h1>
        <p>
          {detail
            ? detail.model.model_id
            : "Explore original public offers, published limits, capabilities and native list rates. Source metadata stays separate from your private gateway configuration."}
        </p>
        <div className="registry-hero-bottom">
          <span>
            <ShieldCheck size={15} /> Public metadata · no provider credentials
          </span>
          {list && <span>{list.total.toLocaleString()} model families</span>}
          {detail && (
            <span>
              {detail.model.offer_count} published{" "}
              {detail.model.offer_count === 1 ? "offer" : "offers"}
            </span>
          )}
        </div>
      </section>
      {route.kind === "invalid" ? (
        <section className="registry-empty">
          <h2>That registry address is not valid.</h2>
          <p>Use an exact model link or return to the public model index.</p>
          {link("/registry", "Browse source models", "registry-button")}
        </section>
      ) : (
        <>
          {route.kind === "list" && (
            <form
              className="registry-toolbar"
              role="search"
              aria-label="Public model search"
              onSubmit={(e) => {
                e.preventDefault();
                const next = registryListURL(query, 0, route.filters);
                if (
                  registryRoute(
                    "/registry",
                    new URL(next, window.location.origin).search,
                  ).kind === "invalid"
                ) {
                  setError({
                    key,
                    message:
                      "Search accepts up to 256 UTF-8 bytes without control characters.",
                  });
                  return;
                }
                navigate(next);
              }}
            >
              <label htmlFor="registry-search">
                <Search size={18} />
                <span className="sr-only">Search public source models</span>
                <input
                  id="registry-search"
                  type="search"
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                  placeholder="Search exact model, provider or original offer ID"
                />
              </label>
              <button type="submit" className="registry-button">
                Search models
              </button>
              <button
                type="button"
                className="registry-button subtle"
                disabled={busy}
                onClick={() => setRevision((v) => v + 1)}
              >
                <RefreshCw size={15} /> Reload
              </button>
            </form>
          )}
          {list?.filters_enabled && route.kind === "list" && (
            <RegistryResearchFilters
              key={location}
              facets={list.facets}
              active={route.filters || {}}
              onApply={(filters) =>
                navigate(registryListURL(query, 0, filters))
              }
              onReset={() => navigate("/registry")}
            />
          )}
          {busy && (
            <p className="registry-loading" role="status">
              Loading the public source snapshot…
            </p>
          )}
          {error?.key === key && (
            <section className="registry-empty" role="alert">
              <h2>Source catalog unavailable</h2>
              <p>{error.message}</p>
              <button
                className="registry-button"
                onClick={() => setRevision((v) => v + 1)}
              >
                Try again
              </button>
              {link("/registry", "Return to model index", "registry-back")}
            </section>
          )}
          {list && (
            <section
              className="registry-results"
              aria-label="Public model families"
            >
              <div className="registry-section-title">
                <div>
                  <span className="registry-kicker">SOURCE MODEL FAMILIES</span>
                  <h2>Research the published options.</h2>
                </div>
                <span>
                  {list.models.length} on this page ·{" "}
                  {list.total.toLocaleString()} matching
                </span>
              </div>
              {list.models.length &&
              list.filters_enabled &&
              route.kind === "list" ? (
                <RegistryResearchTable
                  models={list.models}
                  active={route.filters || {}}
                  onSort={(sort) =>
                    navigate(
                      registryListURL(route.q, 0, {
                        ...route.filters,
                        sort,
                        direction:
                          (route.filters?.sort || "model") === sort &&
                          route.filters?.direction !== "desc"
                            ? "desc"
                            : "asc",
                      }),
                    )
                  }
                  link={link}
                />
              ) : list.models.length ? (
                <div className="registry-model-grid">
                  {list.models.map((model) => (
                    <article className="registry-model-card" key={model.id}>
                      <div className="registry-model-card-top">
                        <span className="registry-model-icon">
                          <Boxes size={20} />
                        </span>
                        {model.mode && (
                          <span className="registry-tag">
                            {human(model.mode)}
                          </span>
                        )}
                      </div>
                      <h3>{link(registryModelURL(model.id), model.name)}</h3>
                      <code>{model.model_id}</code>
                      <div className="registry-provider-tags">
                        {model.providers.map((provider) => (
                          <span key={provider}>
                            {list.providers_enabled ? (
                              <a href={registryProviderSearchURL(provider)}>
                                {provider}
                              </a>
                            ) : (
                              provider
                            )}
                          </span>
                        ))}
                      </div>
                      <div className="registry-card-bottom">
                        <span>
                          {model.offer_count} original{" "}
                          {model.offer_count === 1 ? "offer" : "offers"}
                        </span>
                        {link(
                          registryModelURL(model.id),
                          <>
                            View model <ChevronRight size={15} />
                          </>,
                        )}
                      </div>
                    </article>
                  ))}
                </div>
              ) : (
                <div className="registry-empty">
                  <h3>No source models found</h3>
                  <p>
                    Try an exact source model, provider or offer identifier.
                  </p>
                </div>
              )}
              <div className="registry-pagination">
                <span>
                  Showing {list.models.length ? list.offset + 1 : 0}–
                  {list.offset + list.models.length} of{" "}
                  {list.total.toLocaleString()}
                </span>
                <div>
                  <button
                    className="registry-button subtle"
                    disabled={list.offset === 0}
                    onClick={() =>
                      navigate(
                        registryListURL(
                          route.kind === "list" ? route.q : "",
                          Math.max(0, list.offset - list.limit),
                          route.kind === "list" ? route.filters : undefined,
                        ),
                      )
                    }
                  >
                    Previous models
                  </button>
                  <button
                    className="registry-button subtle"
                    disabled={
                      list.offset + list.limit >= list.total ||
                      list.offset + list.limit > 10000
                    }
                    onClick={() =>
                      navigate(
                        registryListURL(
                          route.kind === "list" ? route.q : "",
                          list.offset + list.limit,
                          route.kind === "list" ? route.filters : undefined,
                        ),
                      )
                    }
                  >
                    Next models
                  </button>
                </div>
              </div>
            </section>
          )}
          {detail && (
            <>
              <section
                className="registry-detail-summary"
                aria-label="Source model summary"
              >
                <div>
                  <span className="registry-kicker">EXACT SOURCE FAMILY</span>
                  <code>{detail.model.model_id}</code>
                  <p>
                    Grouped by exact source label and mode; model versions,
                    regions and quantization remain distinct. Similar names do
                    not establish equivalent weights.
                  </p>
                </div>
                <div className="registry-provider-tags">
                  {detail.model.providers.map((provider) => (
                    <span key={provider}>{provider}</span>
                  ))}
                  {detail.model.mode && <span>{human(detail.model.mode)}</span>}
                </div>
              </section>
              <section
                className="registry-offers"
                aria-label="Original public provider offers"
              >
                <div className="registry-section-title">
                  <div>
                    <span className="registry-kicker">
                      PUBLISHED SOURCE DETAIL
                    </span>
                    <h2>Original offers. Explicit differences.</h2>
                  </div>
                  <span>{detail.model.offer_count} public offers</span>
                </div>
                {detail.model.offers.map((offer) => (
                  <PublishedOffer
                    key={offer.id}
                    offer={offer}
                    providersEnabled={detail.providers_enabled}
                    updatesView={
                      detail.history_enabled
                        ? "history"
                        : detail.lifecycle_enabled
                          ? "declared"
                          : undefined
                    }
                  />
                ))}
              </section>
              <IntegrationGuidance
                model={detail.model}
                docsRoot={
                  detail.docs_enabled ? detail.docs_site_url : undefined
                }
              />
            </>
          )}
          {data && <SourceProvenance snapshot={data} />}
        </>
      )}
      <footer className="registry-footer">
        <Boxes size={17} />
        <p>
          Research metadata is not a routed model or an access grant. Configure
          providers, aliases, credentials and policy privately before making a
          gateway request.
        </p>
      </footer>
    </main>
  );
}
