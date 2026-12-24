import { Help } from "./Help";
import { docsHref } from "./docsSite.ts";
import {
  useEffect,
  useRef,
  useState,
  type MouseEvent,
  type ReactNode,
} from "react";
import { ArrowLeft, ArrowUpRight, Boxes, RefreshCw } from "lucide-react";
import { registryModelURL, publicRegistryLink } from "./publicRegistry";
import { SourceProvenance, PublishedOffer } from "./PublicRegistryPage";
import {
  registryProviderRoute,
  registryProviderURL,
  registryProviderPath,
  readProviderIndex,
  readProviderDetail,
  providerSorts,
  coverageKeys,
  type ProviderIndex,
  type ProviderDetail,
  type ProviderSort,
  type PriceCoverage,
} from "./registryProviders";
import "./publicRegistry.css";
import "./registryProviders.css";
const priceLabels = {
  input_price: "Input",
  output_price: "Output",
  cache_read_price: "Cache read",
  cache_write_price: "Cache write",
};
function Coverage({ value }: { value: PriceCoverage }) {
  return (
    <div className="registry-provider-coverage">
      <strong>
        {value.eligible_models
          ? `${value.lowest_models} / ${value.eligible_models}`
          : "No eligible comparison"}
      </strong>
      <small>
        {value.tied_models} tied · {value.priced_models} priced
      </small>
    </div>
  );
}
function MetadataLink({
  url,
  children,
}: {
  url?: string;
  children: ReactNode;
}) {
  const safe = publicRegistryLink(url);
  return safe ? (
    <a href={safe} target="_blank" rel="noopener noreferrer">
      {children}
      <ArrowUpRight size={13} />
    </a>
  ) : null;
}
function ProviderMethod() {
  return (
    <aside
      className="registry-provider-method"
      aria-label="Provider price comparison methodology"
    >
      <h2 aria-label="What “lowest” counts.">
        What “lowest” counts.
        <Help>
          <span className="help-paragraph">
            Counts cover the full source snapshot, independently of this search
            or page. Each comparison uses an exact model label and nonempty
            mode, at least two distinct providers, and one known USD base
            text-token rate. Each provider contributes its lowest matching offer
            once per model and price column. Lowest counts include ties; tied
            counts are a subset.
          </span>
          <span className="help-paragraph">
            Input, output and cache columns are independent. Native media,
            batch, context-tier, service, DBU and conditional rates remain in
            original offer details; they are excluded from these counts. No
            combined cheapest-call, invoice, latency or adapter-support claim is
            made. When no comparison is eligible, the share is unknown; it is
            not a zero-percent result. Lowest-count sorting uses raw
            lowest-model counts. Eligible denominators are shown for context;
            missing eligibility sorts last in both directions.
          </span>
        </Help>
      </h2>
    </aside>
  );
}
export function RegistryProvidersPage() {
  const [location, setLocation] = useState(
      () => window.location.pathname + window.location.search,
    ),
    [revision, setRevision] = useState(0),
    [query, setQuery] = useState(""),
    [endpoint, setEndpoint] = useState("");
  const route = registryProviderRoute(
      window.location.pathname,
      window.location.search,
    ),
    key = location + ":" + revision,
    current = useRef(key);
  current.current = key;
  const [result, setResult] = useState<{
      key: string;
      data: ProviderIndex | ProviderDetail;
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
    setQuery(route.kind !== "invalid" ? route.q : "");
    setEndpoint(route.kind !== "invalid" ? route.endpoint || "" : "");
    if (route.kind === "invalid") {
      setBusy(false);
      return;
    }
    const captured = route,
      controller = new AbortController();
    setBusy(true);
    const path = registryProviderURL(captured).replace(
        "/registry/providers",
        "/v1/registry/providers",
      ),
      url = new URL(path, window.location.origin);
    url.searchParams.set("limit", "50");
    url.searchParams.set("offset", String(captured.offset));
    fetch(url.pathname + url.search, {
      credentials: "omit",
      cache: "no-store",
      signal: controller.signal,
      headers: { Accept: "application/json" },
    })
      .then(async (response) => {
        if (!response.ok) throw { status: response.status };
        const raw = await response.json();
        return captured.kind === "index"
          ? readProviderIndex(raw, { offset: captured.offset, limit: 50 })
          : readProviderDetail(raw, captured.id, {
              offset: captured.offset,
              limit: 50,
            });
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
                ? "Provider research is disabled or this source provider is no longer listed."
                : e?.status === 400
                  ? "This provider research query is invalid. Use a shorter search or an exact published endpoint path."
                  : "The public provider source could not be verified. No configured provider or substitute price was used.",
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
  function click(e: MouseEvent<HTMLAnchorElement>, to: string) {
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
  const link = (to: string, children: ReactNode) => (
    <a href={to} onClick={(e) => click(e, to)}>
      {children}
    </a>
  );
  const data = result?.key === key ? result.data : null,
    index = data && "providers" in data ? data : null,
    detail = data && "provider" in data ? data : null;
  const paths =
      index?.facets.supported_endpoints ||
      detail?.provider.supported_endpoints ||
      [],
    allPaths =
      endpoint && !paths.includes(endpoint) ? [endpoint, ...paths] : paths;
  return (
    <main className="public-registry registry-providers-page">
      <header className="registry-header">
        <a className="registry-brand" href="/registry">
          <span className="registry-brand-icon">
            <Boxes size={23} />
          </span>
          <span>
            m7gtw<small>MODEL REGISTRY</small>
          </span>
        </a>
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
          <a href="/registry">Models</a>
          {link("/registry/providers", "Providers")}
          {data?.compare_enabled && <a href="/registry/compare">Compare</a>}
          {data?.cost_comparison_enabled && (
            <a href="/registry/calculator">Calculator</a>
          )}
          {data?.docs_enabled && docsHref(data.docs_site_url) && (
            <a
              href={docsHref(
                data.docs_site_url,
                "features/public-model-research/",
              )}
            >
              Documentation
              <ArrowUpRight size={13} />
            </a>
          )}
        </nav>
      </header>
      <section className="registry-provider-heading">
        {route.kind === "provider" && (
          <div className="registry-back">
            {link(
              "/registry/providers",
              <>
                <ArrowLeft size={14} /> All source providers
              </>,
            )}
          </div>
        )}
        <div className="registry-kicker">PUBLIC SOURCE / PROVIDER RESEARCH</div>
        <h1>
          {detail
            ? detail.provider.name
            : route.kind === "invalid"
              ? "Provider page unavailable"
              : "Explore published provider offers."}
        </h1>
        <p>
          Original public catalog entries and source metadata. These are not
          your configured gateway connections, account models or certified
          adapters.
        </p>
        {detail && <code>{detail.provider.provider_id}</code>}
      </section>
      {route.kind === "invalid" ? (
        <section className="registry-empty">
          <h2>That provider address is not valid.</h2>
          <p>Use a published provider link and canonical query parameters.</p>
          {link("/registry/providers", "Browse source providers")}
        </section>
      ) : (
        <>
          <form
            className="registry-provider-toolbar"
            role="search"
            aria-label="Public provider research search"
            onSubmit={(e) => {
              e.preventDefault();
              const next = registryProviderURL(route, {
                q: query,
                endpoint: endpoint || undefined,
                offset: 0,
              });
              if (
                registryProviderRoute(
                  window.location.pathname,
                  new URL(next, window.location.origin).search,
                ).kind === "invalid"
              ) {
                setError({
                  key,
                  message:
                    "Search accepts up to 256 UTF-8 bytes. Select an exact published endpoint path.",
                });
                return;
              }
              navigate(next);
            }}
          >
            <div>
              <label htmlFor="provider-research-query">
                {route.kind === "index"
                  ? "Search source providers"
                  : "Search original offers"}
              </label>
              <input
                id="provider-research-query"
                type="search"
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder="Exact source identity or name"
              />
            </div>
            <div>
              <label htmlFor="provider-research-endpoint">
                Published model endpoint
              </label>
              <select
                id="provider-research-endpoint"
                value={endpoint}
                onChange={(e) => setEndpoint(e.target.value)}
              >
                <option value="">Any published or unknown path</option>
                {allPaths.map((path) => (
                  <option key={path} value={path}>
                    {path}
                  </option>
                ))}
              </select>
            </div>
            <div className="registry-provider-actions">
              <button className="registry-button" type="submit">
                Apply provider search
              </button>
              <button
                className="registry-button subtle"
                type="button"
                onClick={() =>
                  navigate(
                    route.kind === "index"
                      ? "/registry/providers"
                      : registryProviderPath(route.id),
                  )
                }
              >
                Reset provider search
              </button>
              <button
                className="registry-button subtle"
                type="button"
                disabled={busy}
                onClick={() => setRevision((value) => value + 1)}
              >
                <RefreshCw size={14} /> Reload
              </button>
            </div>
          </form>
          {busy && (
            <p className="registry-loading" role="status">
              Loading original provider metadata…
            </p>
          )}
          {error?.key === key && (
            <section className="registry-empty" role="alert">
              <h2>Public provider research unavailable</h2>
              <p>{error.message}</p>
              <a href="/registry">Return to source models</a>
            </section>
          )}
          {detail && (
            <section
              className="registry-provider-overview"
              aria-label="Published provider metadata"
            >
              <dl>
                <div>
                  <dt>Model/service listings</dt>
                  <dd>{detail.provider.model_count.toLocaleString()}</dd>
                </div>
                <div>
                  <dt>Original offers</dt>
                  <dd>{detail.provider.offer_count.toLocaleString()}</dd>
                </div>
                <div>
                  <dt>Published modes</dt>
                  <dd>{detail.provider.modes.join(", ") || "Not published"}</dd>
                </div>
              </dl>
              <div>
                <h2>Source metadata</h2>
                {detail.provider.metadata_source ? (
                  <>
                    <p>
                      Name and optional URLs: models.dev. A published API URL is
                      information only, not a configured connection.
                    </p>
                    <div className="registry-inline-links">
                      <MetadataLink url={detail.provider.docs_url}>
                        Publisher documentation
                      </MetadataLink>
                    </div>
                    <p>
                      <strong>Published API URL</strong>
                      <code>{detail.provider.api_url || "Not published"}</code>
                    </p>
                  </>
                ) : (
                  <p>
                    Provider name, documentation and API URL enrichment not
                    published. Exact original provider identifier retained.
                  </p>
                )}
                <h3 aria-label="Published model endpoints">
                  Published model endpoints
                  <Help>
                    Source-declared paths only. They do not establish gateway
                    routes or provider-adapter support.
                  </Help>
                </h3>

                {detail.provider.supported_endpoints.length ? (
                  <ul>
                    {detail.provider.supported_endpoints.map((path) => (
                      <li key={path}>
                        <code>{path}</code>
                      </li>
                    ))}
                  </ul>
                ) : (
                  <p>Endpoint paths not published.</p>
                )}
              </div>
            </section>
          )}
          {data && <ProviderMethod />}
          {index && (
            <section
              className="registry-provider-index"
              aria-label="Original public source providers"
            >
              <div className="registry-provider-sort">
                <span>
                  {index.total.toLocaleString()} matching source providers
                </span>
                <div>
                  <label htmlFor="provider-research-sort">Sort providers</label>
                  <select
                    id="provider-research-sort"
                    value={
                      route.kind === "index"
                        ? route.sort || "provider"
                        : "provider"
                    }
                    onChange={(e) => {
                      if (route.kind === "index")
                        navigate(
                          registryProviderURL(route, {
                            sort: e.target.value as ProviderSort,
                            offset: 0,
                          }),
                        );
                    }}
                  >
                    {Object.entries(providerSorts).map(([key, label]) => (
                      <option key={key} value={key}>
                        {label}
                      </option>
                    ))}
                  </select>
                  <label htmlFor="provider-research-direction">Direction</label>
                  <select
                    id="provider-research-direction"
                    value={
                      route.kind === "index" ? route.direction || "asc" : "asc"
                    }
                    onChange={(e) => {
                      if (route.kind === "index")
                        navigate(
                          registryProviderURL(route, {
                            direction: e.target.value as "asc" | "desc",
                            offset: 0,
                          }),
                        );
                    }}
                  >
                    <option value="asc">Ascending</option>
                    <option value="desc">Descending</option>
                  </select>
                </div>
              </div>
              {index.providers.length ? (
                <div
                  className="registry-provider-table-scroll"
                  role="region"
                  aria-label="Scrollable public provider comparison"
                  tabIndex={0}
                >
                  <table className="registry-provider-table">
                    <thead>
                      <tr>
                        <th>Source provider</th>
                        <th>Listings / offers</th>
                        <th>Published model endpoints</th>
                        {coverageKeys.map((key) => (
                          <th key={key}>
                            {priceLabels[key]} lowest / eligible
                            <small>Ties included · base USD/token only</small>
                          </th>
                        ))}
                      </tr>
                    </thead>
                    <tbody>
                      {index.providers.map((provider) => (
                        <tr key={provider.id}>
                          <td>
                            <h2>
                              {link(
                                registryProviderPath(provider.id),
                                provider.name,
                              )}
                            </h2>
                            <code>{provider.provider_id}</code>
                            {provider.metadata_source && (
                              <small>Display metadata: models.dev</small>
                            )}
                          </td>
                          <td>
                            <strong>
                              {provider.model_count.toLocaleString()} listings
                            </strong>
                            <small>
                              {provider.offer_count.toLocaleString()} offers
                            </small>
                            <small>
                              {provider.modes.join(", ") || "Mode unknown"}
                            </small>
                          </td>
                          <td>
                            {provider.supported_endpoints.length ? (
                              provider.supported_endpoints.map((path) => (
                                <code key={path}>{path}</code>
                              ))
                            ) : (
                              <span>Not published</span>
                            )}
                          </td>
                          {coverageKeys.map((key) => (
                            <td key={key}>
                              <Coverage value={provider.price_coverage[key]} />
                            </td>
                          ))}
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              ) : (
                <section className="registry-empty">
                  <h2>No matching source providers</h2>
                  <p>
                    Try a different original name or published endpoint path.
                  </p>
                </section>
              )}
            </section>
          )}
          {detail && (
            <>
              <section
                className="registry-provider-comparison"
                aria-label="Provider comparable rate coverage"
              >
                <h2>Full-source comparable rate coverage</h2>
                <div>
                  {coverageKeys.map((key) => (
                    <article key={key}>
                      <h3>{priceLabels[key]}</h3>
                      <Coverage value={detail.provider.price_coverage[key]} />
                    </article>
                  ))}
                </div>
              </section>
              <section
                className="registry-provider-offers"
                aria-label="Original provider offers"
              >
                <h2>
                  Original offers{" "}
                  <span>{detail.total.toLocaleString()} matching</span>
                </h2>
                {detail.offers.length ? (
                  detail.offers.map((row) => (
                    <article
                      className="registry-provider-offer-row"
                      key={row.offer.id}
                    >
                      <div>
                        <div>
                          <a href={registryModelURL(row.model_group_id)}>
                            {row.model_id}
                            <ArrowUpRight size={14} />
                          </a>
                          <code>{row.offer.id}</code>
                        </div>
                        <span className="registry-tag">
                          {row.mode || "Mode not published"}
                        </span>
                      </div>
                      <details>
                        <summary>
                          Inspect original rates, conditions, limits and
                          endpoints
                        </summary>
                        <PublishedOffer offer={row.offer} />
                      </details>
                    </article>
                  ))
                ) : (
                  <div className="registry-empty">
                    <h3>No matching original offers</h3>
                    <p>Missing metadata is not inferred.</p>
                  </div>
                )}
              </section>
            </>
          )}
          {data && (
            <div className="registry-pagination registry-provider-pagination">
              <span>
                Showing{" "}
                {index?.providers.length || detail?.offers.length
                  ? data.offset + 1
                  : 0}
                –
                {index?.providers.length || detail?.offers.length
                  ? data.offset +
                    (index?.providers.length || detail?.offers.length || 0)
                  : 0}{" "}
                of {data.total.toLocaleString()}
              </span>
              <div>
                <button
                  className="registry-button subtle"
                  disabled={!data.offset}
                  onClick={() =>
                    navigate(
                      registryProviderURL(route, {
                        offset: Math.max(0, data.offset - data.limit),
                      }),
                    )
                  }
                >
                  Previous provider page
                </button>
                <button
                  className="registry-button subtle"
                  disabled={
                    data.offset + data.limit >= data.total ||
                    data.offset + data.limit > 10000
                  }
                  onClick={() =>
                    navigate(
                      registryProviderURL(route, {
                        offset: data.offset + data.limit,
                      }),
                    )
                  }
                >
                  Next provider page
                </button>
              </div>
            </div>
          )}
          {data && <SourceProvenance snapshot={data} />}
        </>
      )}
      <footer className="registry-footer">
        <Boxes size={16} />
        <p>
          Public catalog research does not grant model access. Provider
          configuration, credentials and routing remain private and explicit.
        </p>
      </footer>
    </main>
  );
}
