import { Help } from "./Help";
import { docsHref } from "./docsSite.ts";
import { useEffect, useRef, useState } from "react";
import {
  ArrowDown,
  ArrowUp,
  ArrowUpRight,
  Boxes,
  RefreshCw,
  X,
} from "lucide-react";
import {
  readRegistryList,
  registryModelURL,
  publicRegistryLink,
  type RegistryList,
  type RegistryModel,
} from "./publicRegistry";
import {
  readRegistryComparison,
  registryCompareRoute,
  registryCompareURL,
  moveComparisonID,
  featureCoverage,
  modalityProfiles,
  type ComparisonSnapshot,
  type ComparisonModel,
} from "./registryCompare";
import { SourceProvenance, PublishedOffer } from "./PublicRegistryPage";
import { registrySorts, type RegistryMetric } from "./registryFilters";
import "./publicRegistry.css";
import "./registryCompare.css";
const labels = {
  not_requested: "Not requested",
  not_applicable: "Not applicable to this source mode",
  unavailable: "Source unavailable · score unknown",
  unmatched: "No exact source match · score unknown",
};
function Metric({ value }: { value?: RegistryMetric }) {
  return value ? (
    <div className="comparison-metric">
      <strong>
        {value.currency === "USD"
          ? `$${value.value}`
          : value.unit === "tokens"
            ? BigInt(value.value).toLocaleString()
            : value.value}
      </strong>
      <small>
        {value.provider} ·{" "}
        {value.unit === "per_token" ? "USD / text token" : value.source}
      </small>
      <code>{value.offer_id}</code>
    </div>
  ) : (
    <span className="comparison-unknown">Not published</span>
  );
}
function ECI({ entry }: { entry: ComparisonModel }) {
  const row = entry.general_eci.result;
  return entry.general_eci.status === "matched" && row ? (
    <div className="comparison-metric">
      <strong>{row.score} ECI points</strong>
      <small>Full-snapshot rank #{row.rank}</small>
      <code>{row.model}</code>
      <small>
        {row.ci_low !== undefined
          ? `Source credible interval ${row.ci_low}–${row.ci_high}`
          : "Interval unpublished"}
      </small>
      <small>Source date {row.source_date}</small>
      <small>{row.organization || "Organization not published"}</small>
    </div>
  ) : (
    <span className="comparison-unknown">
      {labels[entry.general_eci.status as keyof typeof labels]}
    </span>
  );
}
function SourceECI({ data }: { data: ComparisonSnapshot }) {
  const source = data.general_eci_source;
  if (!source)
    return data.general_eci_requested ? (
      <p className="comparison-notice">
        No general ECI source snapshot is available or applicable. Scores stay
        unknown; no substitute benchmark is used.
      </p>
    ) : null;
  return (
    <section
      className="comparison-eci-source"
      aria-label="General ECI source provenance"
    >
      <h2 aria-label="General capability · original ECI source">
        General capability · original ECI source
        <Help>
          Window: {source.window}. Points have no percentage scale or fixed
          ceiling. Sampling counts are unavailable; benchmark coverage and
          selection bias apply.
        </Help>
      </h2>
      <p>{source.attribution}</p>
      <p>{source.method}</p>

      <p>
        {source.stale ? "Stale source capture" : "Source capture"} · fetched{" "}
        <time dateTime={source.fetched_at}>
          {new Date(source.fetched_at).toLocaleString()}
        </time>
        . Fetch freshness is not evaluation recency.
      </p>
      <div className="registry-inline-links">
        {[
          [source.source_url, "Source methodology"],
          [source.data_url, "Published dataset"],
          [source.license_url, source.license],
        ].map(([url, label]) =>
          publicRegistryLink(url) ? (
            <a key={url} href={url} target="_blank" rel="noopener noreferrer">
              {label}
              <ArrowUpRight size={13} />
            </a>
          ) : null,
        )}
      </div>
      <details>
        <summary>Source SHA-256</summary>
        <code>{source.data_sha256}</code>
      </details>
      {source.warnings.length > 0 && (
        <ul>
          {source.warnings.map((warning, index) => (
            <li key={index}>{warning.replaceAll("_", " ")}</li>
          ))}
        </ul>
      )}
    </section>
  );
}
function OriginalOffers({ model }: { model: RegistryModel }) {
  const [open, setOpen] = useState(false),
    [page, setPage] = useState(0),
    size = 10;
  return (
    <details
      className="comparison-original-model"
      id={`compare-original-${model.id}`}
      onToggle={(e) => setOpen(e.currentTarget.open)}
    >
      <summary>
        {model.name} · {model.offer_count} original offers
      </summary>
      {open && (
        <>
          <p>
            Original facts from this comparison snapshot. Each provider offer
            retains its own limits, features, native rates and conditions.
          </p>
          {model.offers.slice(page * size, (page + 1) * size).map((offer) => (
            <PublishedOffer key={offer.id} offer={offer} />
          ))}
          <div className="comparison-original-pages">
            <button
              className="registry-button subtle"
              disabled={!page}
              onClick={() => setPage((value) => value - 1)}
            >
              Previous original offers
            </button>
            <span>
              Page {page + 1} of {Math.ceil(model.offers.length / size)}
            </span>
            <button
              className="registry-button subtle"
              disabled={(page + 1) * size >= model.offers.length}
              onClick={() => setPage((value) => value + 1)}
            >
              Next original offers
            </button>
          </div>
        </>
      )}
    </details>
  );
}
function FactsTable({ data }: { data: ComparisonSnapshot }) {
  const features = [
    ...new Set([
      "supports_function_calling",
      "supports_response_schema",
      "supports_reasoning",
      "supports_prompt_caching",
      "supports_vision",
      ...data.models.flatMap((entry) =>
        entry.model.offers.flatMap((offer) => Object.keys(offer.features)),
      ),
    ]),
  ];
  const row = (
    label: string,
    cells: (entry: ComparisonModel) => React.ReactNode,
  ) => (
    <tr key={label}>
      <th scope="row">{label}</th>
      {data.models.map((entry) => (
        <td key={entry.model.id}>{cells(entry)}</td>
      ))}
    </tr>
  );
  return (
    <section
      className="comparison-facts"
      aria-label="Selected source model comparison"
    >
      <p>
        Columns summarize original offers independently. A maximum limit and the
        lowest input/output/cache rates may come from different offers; each
        summary names its origin. They are not one configured deployment or a
        complete request price. Scroll horizontally for all selected columns.
      </p>
      <div
        className="comparison-table-scroll"
        role="region"
        aria-label="Scrollable selected-model comparison"
        tabIndex={0}
      >
        <table
          className="comparison-table"
          style={{ minWidth: `${190 + data.models.length * 280}px` }}
        >
          <thead>
            <tr>
              <th>Published source fact</th>
              {data.models.map((entry) => (
                <th key={entry.model.id}>
                  <a href={registryModelURL(entry.model.id)}>
                    {entry.model.name}
                    <ArrowUpRight size={13} />
                  </a>
                  <code>{entry.model.model_id}</code>
                  {(data.coding_benchmarks_enabled ||
                    data.value_benchmarks_enabled) && (
                    <a
                      href={
                        "/registry/benchmarks?" +
                        new URLSearchParams({
                          profile: data.coding_benchmarks_enabled
                            ? "coding"
                            : "value",
                          cohort: "terminal_bench_4",
                          ...(new TextEncoder().encode(entry.model.model_id)
                            .length <= 256
                            ? { q: entry.model.model_id }
                            : {}),
                        })
                      }
                    >
                      Search original coding runs
                    </a>
                  )}
                  <small>
                    {entry.model.offer_count} original offers ·{" "}
                    {entry.model.mode || "Mode unknown"}
                  </small>
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {row("Original providers", (entry) => (
              <span>{entry.model.providers.join(", ")}</span>
            ))}
            {Object.entries(registrySorts)
              .filter(([key]) => key !== "model")
              .map(([key, label]) =>
                row(label, (entry) => (
                  <Metric
                    value={
                      entry.model.columns?.[
                        key as keyof NonNullable<RegistryModel["columns"]>
                      ]
                    }
                  />
                )),
              )}
            {row("Input modality profiles", (entry) => (
              <ul className="comparison-profiles">
                {modalityProfiles(entry.model, "input_modalities")
                  .slice(0, 3)
                  .map((profile, index) => (
                    <li key={index}>
                      {profile.value} · {profile.count} offers
                    </li>
                  ))}
                {modalityProfiles(entry.model, "input_modalities").length >
                  3 && <li>More profiles in original offers below</li>}
              </ul>
            ))}
            {row("Output modality profiles", (entry) => (
              <ul className="comparison-profiles">
                {modalityProfiles(entry.model, "output_modalities")
                  .slice(0, 3)
                  .map((profile, index) => (
                    <li key={index}>
                      {profile.value} · {profile.count} offers
                    </li>
                  ))}
                {modalityProfiles(entry.model, "output_modalities").length >
                  3 && <li>More profiles in original offers below</li>}
              </ul>
            ))}
            {features.map((key) =>
              row(
                key.replace(/^supports_/, "").replaceAll("_", " "),
                (entry) => {
                  const counts = featureCoverage(entry.model, key);
                  return (
                    <div className="comparison-feature">
                      <strong>
                        {counts.yes && counts.no
                          ? "Mixed published values"
                          : counts.unknown === entry.model.offer_count
                            ? "Unknown across offers"
                            : counts.unknown
                              ? "Partial source coverage"
                              : counts.yes
                                ? "Yes across published offers"
                                : "No across published offers"}
                      </strong>
                      <small>
                        {counts.yes} Yes · {counts.no} No · {counts.unknown}{" "}
                        Unknown
                      </small>
                    </div>
                  );
                },
              ),
            )}
            {row("Deprecation date coverage", (entry) => (
              <span>
                {
                  entry.model.offers.filter(
                    (offer) => offer.deprecation_date !== undefined,
                  ).length
                }{" "}
                of {entry.model.offer_count} offers publish a date. A future
                date does not mean already deprecated.
              </span>
            ))}
            {row("Source successor coverage", (entry) => (
              <span>
                {
                  entry.model.offers.filter(
                    (offer) => offer.successor_model !== undefined,
                  ).length
                }{" "}
                of {entry.model.offer_count} offers publish a successor. Exact
                identifiers remain in original offers below.
              </span>
            ))}
            {row("General ECI · optional", (entry) => (
              <ECI entry={entry} />
            ))}
          </tbody>
        </table>
      </div>
    </section>
  );
}
export function RegistryComparePage() {
  const [location, setLocation] = useState(
      () => window.location.pathname + window.location.search,
    ),
    [revision, setRevision] = useState(0),
    [query, setQuery] = useState(""),
    [searchQuery, setSearchQuery] = useState(""),
    [searchOffset, setSearchOffset] = useState(0),
    [searchRevision, setSearchRevision] = useState(0),
    [enabled, setEnabled] = useState<boolean | null>(null);
  const route = registryCompareRoute(
      window.location.pathname,
      window.location.search,
    ),
    key = location + ":" + revision,
    current = useRef(key);
  current.current = key;
  const compareAbort = useRef<AbortController | null>(null),
    labelsCache = useRef(new Map<string, string>());
  const [comparison, setComparison] = useState<{
      key: string;
      data: ComparisonSnapshot;
    } | null>(null),
    [error, setError] = useState<{ key: string; message: string } | null>(null),
    [busy, setBusy] = useState(false),
    [search, setSearch] = useState<RegistryList | null>(null),
    [searchBusy, setSearchBusy] = useState(false),
    [searchError, setSearchError] = useState(""),
    [copied, setCopied] = useState("");
  const [selectorOpen, setSelectorOpen] = useState(() => {
    const initial = registryCompareRoute(
      window.location.pathname,
      window.location.search,
    );
    return initial.valid && !initial.ids.length;
  });
  useEffect(() => {
    const listener = () =>
      setLocation(window.location.pathname + window.location.search);
    window.addEventListener("popstate", listener);
    return () => window.removeEventListener("popstate", listener);
  }, []);
  const valid = route.valid;
  useEffect(() => {
    setSearch(null);
    setSearchError("");
    if (!valid) {
      setSearchBusy(false);
      return;
    }
    const controller = new AbortController();
    setSearchBusy(true);
    const p = new URLSearchParams({
      q: searchQuery,
      limit: "12",
      offset: String(searchOffset),
    });
    fetch(`/v1/registry/models?${p}`, {
      credentials: "omit",
      cache: "no-store",
      signal: controller.signal,
      headers: { Accept: "application/json" },
    })
      .then(async (response) => {
        if (!response.ok) throw new Error();
        return readRegistryList(await response.json(), {
          offset: searchOffset,
          limit: 12,
        });
      })
      .then((data) => {
        if (controller.signal.aborted) return;
        setSearch(data);
        if (data.compare_enabled !== true) {
          setEnabled(false);
          compareAbort.current?.abort();
          setComparison(null);
          setBusy(false);
        } else setEnabled(true);
      })
      .catch(() => {
        if (!controller.signal.aborted)
          setSearchError(
            "Public model selection is unavailable. No configured inventory was used.",
          );
      })
      .finally(() => {
        if (!controller.signal.aborted) setSearchBusy(false);
      });
    return () => controller.abort();
  }, [valid, searchQuery, searchOffset, searchRevision]);
  useEffect(() => {
    compareAbort.current?.abort();
    setComparison(null);
    setError(null);
    setCopied("");
    if (!route.valid || !route.ids.length) {
      setBusy(false);
      return;
    }
    const controller = new AbortController();
    compareAbort.current = controller;
    setBusy(true);
    const captured = route;
    const url = registryCompareURL(captured.ids, captured.includeECI).replace(
      "/registry/compare",
      "/v1/registry/compare",
    );
    fetch(url, {
      credentials: "omit",
      cache: "no-store",
      signal: controller.signal,
      headers: { Accept: "application/json" },
    })
      .then(async (response) => {
        if (!response.ok) throw { status: response.status };
        return readRegistryComparison(await response.json(), {
          ids: captured.ids,
          includeECI: captured.includeECI,
        });
      })
      .then((data) => {
        if (controller.signal.aborted || current.current !== key) return;
        setComparison({ key, data });
        labelsCache.current = new Map(
          data.models.map((entry) => [entry.model.id, entry.model.name]),
        );
        setEnabled(true);
      })
      .catch((e) => {
        if (controller.signal.aborted || current.current !== key) return;
        setError({
          key,
          message:
            e?.status === 404
              ? "Comparison is disabled or an exact selected source ID is no longer listed. Remove that selection or return to source models."
              : "The selected source comparison could not be verified. No substitute model, rate or benchmark score was used.",
        });
      })
      .finally(() => {
        if (!controller.signal.aborted && current.current === key)
          setBusy(false);
      });
    return () => controller.abort();
  }, [key]);
  function navigate(
    ids: string[],
    eci = route.valid ? route.includeECI : false,
  ) {
    labelsCache.current = new Map(
      [...labelsCache.current].filter(([id]) => ids.includes(id)),
    );
    window.history.pushState({}, "", registryCompareURL(ids, eci));
    setLocation(window.location.pathname + window.location.search);
  }
  const data =
      enabled !== false && comparison?.key === key ? comparison.data : null,
    ids = route.valid ? route.ids : [];
  return (
    <main className="public-registry registry-compare-page">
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
          {search?.general_benchmarks_enabled && (
            <a href="/registry/quality">General quality</a>
          )}
          {search?.hub_enabled && <a href="/hub">Published aliases</a>}
          {(search?.history_enabled || search?.lifecycle_enabled) && (
            <a
              href={
                "/registry/updates?view=" +
                (search?.history_enabled ? "history" : "declared")
              }
            >
              Updates
            </a>
          )}
          {(search?.coding_benchmarks_enabled ||
            search?.value_benchmarks_enabled) && (
            <a href="/registry/benchmarks">Benchmarks</a>
          )}
          <a href="/registry">Models</a>
          {search?.providers_enabled && (
            <a href="/registry/providers">Providers</a>
          )}
          {search?.cost_comparison_enabled && (
            <a href="/registry/calculator">Calculator</a>
          )}
          <a className="registry-nav-active" href="/registry/compare">
            Compare
          </a>
          {search?.docs_enabled && docsHref(search.docs_site_url) && (
            <a
              href={docsHref(
                search.docs_site_url,
                "features/public-model-research/",
              )}
            >
              Documentation
              <ArrowUpRight size={13} />
            </a>
          )}
        </nav>
      </header>
      <section className="comparison-heading">
        <div className="registry-kicker">PUBLIC SOURCE / SIDE BY SIDE</div>
        <h1>Compare the source facts.</h1>
        <p>
          Select up to six exact model or service listings. Original offers,
          units and unknowns stay distinct; comparison never configures a route
          or makes an inference request.
        </p>
      </section>
      {!route.valid ? (
        <section className="registry-empty" role="alert">
          <h2>That comparison URL is not valid.</h2>
          <p>Use one to six unique source IDs in their intended order.</p>
          <a href="/registry/compare">Start a new comparison</a>
        </section>
      ) : (
        <>
          {enabled === false && (
            <section className="registry-empty" role="alert">
              <h2>Public comparison is not enabled.</h2>
              <p>
                This instance has not enabled the optional source comparison
                feature.
              </p>
              <a href="/registry">Browse source models</a>
            </section>
          )}
          {enabled !== false && (
            <>
              <section
                className="comparison-selection"
                aria-label="Selected comparison models"
              >
                <div>
                  <div className="heading-with-help">
                    <h2>
                      Your comparison <span>{ids.length} / 6</span>
                    </h2>
                    <Help>
                      ECI is an external general-capability index in points, not
                      a percentage or a local workload result. Only exact source
                      labels in known text modes can match.
                    </Help>
                  </div>
                  <button
                    className="registry-button subtle"
                    disabled={!ids.length}
                    onClick={() => navigate([], false)}
                  >
                    Clear comparison
                  </button>
                </div>
                {ids.length ? (
                  <ol>
                    {ids.map((id, index) => (
                      <li key={id}>
                        <div>
                          <strong>
                            {data?.models.find((entry) => entry.model.id === id)
                              ?.model.name ||
                              labelsCache.current.get(id) ||
                              search?.models.find((model) => model.id === id)
                                ?.name ||
                              "Exact selected source ID"}
                          </strong>
                          <code>{id}</code>
                        </div>
                        <div className="comparison-selection-actions">
                          <button
                            aria-label={`Move selected model ${index + 1} earlier`}
                            disabled={!index}
                            onClick={() =>
                              navigate(moveComparisonID(ids, index, -1))
                            }
                          >
                            <ArrowUp size={14} />
                          </button>
                          <button
                            aria-label={`Move selected model ${index + 1} later`}
                            disabled={index === ids.length - 1}
                            onClick={() =>
                              navigate(moveComparisonID(ids, index, 1))
                            }
                          >
                            <ArrowDown size={14} />
                          </button>
                          <button
                            aria-label={`Remove selected model ${index + 1}`}
                            onClick={() =>
                              navigate(ids.filter((value) => value !== id))
                            }
                          >
                            <X size={14} />
                          </button>
                        </div>
                      </li>
                    ))}
                  </ol>
                ) : (
                  <p>
                    Start with an exact source model from the search below.
                    Nothing is selected automatically.
                  </p>
                )}
                <div className="comparison-selection-footer">
                  <label>
                    <input
                      type="checkbox"
                      checked={route.includeECI}
                      disabled={!ids.length}
                      onChange={(e) => navigate(ids, e.target.checked)}
                    />{" "}
                    Include original general ECI source · explicit opt-in
                  </label>
                  <div>
                    <button
                      className="registry-button subtle"
                      disabled={!ids.length || busy}
                      onClick={() => setRevision((value) => value + 1)}
                    >
                      <RefreshCw size={14} /> Reload comparison
                    </button>
                    <button
                      className="registry-button subtle"
                      disabled={!ids.length}
                      onClick={() => {
                        if (!navigator.clipboard) {
                          setCopied("Copy the address from your browser.");
                          return;
                        }
                        void navigator.clipboard
                          .writeText(window.location.href)
                          .then(() => setCopied("Comparison URL copied"))
                          .catch(() =>
                            setCopied("Copy the address from your browser."),
                          );
                      }}
                    >
                      Copy comparison URL
                    </button>
                  </div>
                </div>

                {copied && <p role="status">{copied}</p>}
              </section>
              <details
                className="comparison-selector-shell"
                open={selectorOpen}
                onToggle={(e) => setSelectorOpen(e.currentTarget.open)}
              >
                <summary>Find and add source models</summary>
                <section
                  className="comparison-search"
                  aria-label="Public comparison model selector"
                >
                  <form
                    onSubmit={(e) => {
                      e.preventDefault();
                      if (
                        new TextEncoder().encode(query).length > 256 ||
                        /[\p{Cc}]/u.test(query)
                      ) {
                        setSearchError(
                          "Search accepts up to 256 UTF-8 bytes without control characters.",
                        );
                        return;
                      }
                      setSearchOffset(0);
                      setSearchQuery(query);
                      setSearchRevision((value) => value + 1);
                    }}
                  >
                    <div>
                      <label htmlFor="comparison-search-query">
                        Search original models and service listings
                      </label>
                      <input
                        id="comparison-search-query"
                        type="search"
                        value={query}
                        onChange={(e) => setQuery(e.target.value)}
                        placeholder="Exact source model, provider or original offer ID"
                      />
                    </div>
                    <button className="registry-button" type="submit">
                      Search comparison models
                    </button>
                  </form>
                  {searchError && <p role="alert">{searchError}</p>}
                  {searchBusy ? (
                    <p role="status">Loading public model selection…</p>
                  ) : (
                    search && (
                      <>
                        <div className="comparison-search-results">
                          {search.models.map((model) => (
                            <article key={model.id}>
                              <div>
                                <strong>{model.name}</strong>
                                <code>{model.model_id}</code>
                                <small>
                                  {model.providers.join(", ")} ·{" "}
                                  {model.mode || "Mode unknown"}
                                </small>
                              </div>
                              <button
                                className="registry-button subtle"
                                disabled={
                                  ids.includes(model.id) || ids.length >= 6
                                }
                                onClick={() => {
                                  labelsCache.current.set(model.id, model.name);
                                  navigate([...ids, model.id]);
                                }}
                              >
                                {ids.includes(model.id)
                                  ? "Selected"
                                  : "Add model"}
                              </button>
                            </article>
                          ))}
                        </div>
                        {!search.models.length && (
                          <p>No matching public source models.</p>
                        )}
                        <div className="comparison-search-pages">
                          <span>
                            {search.models.length} on this page ·{" "}
                            {search.total.toLocaleString()} matching
                          </span>
                          <div>
                            <button
                              className="registry-button subtle"
                              disabled={!searchOffset}
                              onClick={() =>
                                setSearchOffset((value) =>
                                  Math.max(0, value - 12),
                                )
                              }
                            >
                              Previous selection results
                            </button>
                            <button
                              className="registry-button subtle"
                              disabled={
                                searchOffset + 12 >= search.total ||
                                searchOffset + 12 > 10000
                              }
                              onClick={() =>
                                setSearchOffset((value) => value + 12)
                              }
                            >
                              Next selection results
                            </button>
                          </div>
                        </div>
                      </>
                    )
                  )}
                </section>
              </details>
              {busy && (
                <p className="registry-loading" role="status">
                  Loading one coherent comparison source snapshot…
                </p>
              )}
              {error?.key === key && (
                <section className="registry-empty" role="alert">
                  <h2>Selected comparison unavailable</h2>
                  <p>{error.message}</p>
                </section>
              )}
              {data && (
                <>
                  <FactsTable data={data} />
                  <SourceECI data={data} />
                  <section
                    className="comparison-original"
                    aria-label="Original offers in comparison snapshot"
                  >
                    <h2>Inspect the original offers.</h2>
                    <p>
                      Inspect all published rates, including native currencies,
                      cache/batch/context/service conditions and lifecycle
                      metadata. Opened offer views are paginated locally over
                      this same captured snapshot.
                    </p>
                    {data.models.map((entry) => (
                      <OriginalOffers
                        key={key + entry.model.id}
                        model={entry.model}
                      />
                    ))}
                  </section>
                  <SourceProvenance snapshot={data} />
                </>
              )}
            </>
          )}
        </>
      )}
      <footer className="registry-footer">
        <Boxes size={16} />
        <p>
          Source research does not establish identical weights, provider access
          or gateway capability. Configure aliases, credentials and policy
          privately before using a model.
        </p>
      </footer>
    </main>
  );
}
