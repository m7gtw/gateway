import { Help } from "./Help";
import { docsHref } from "./docsSite.ts";
import { useEffect, useRef, useState } from "react";
import { Boxes, ArrowUpRight, RefreshCw } from "lucide-react";
import { uniqueSourceText } from "./publicRegistry";
import {
  registryQualityRoute,
  registryQualityURL,
  defaultQuality,
  readRegistryQuality,
  type QualityQuery,
  type QualitySnapshot,
} from "./registryQuality";
import "./publicRegistry.css";
import "./registryQuality.css";
function QualitySource({ data }: { data: QualitySnapshot }) {
  const source = data.source;
  return (
    <section
      className="quality-source"
      aria-label="Original general-capability source provenance"
    >
      <h2 aria-label="General capability, in original ECI points">
        General capability, in original ECI points
        <Help>
          Window: {source.window}. Sampling and trial counts are not published
          in this profile. Scores have no percentage scale or fixed ceiling;
          source selection, benchmark coverage and sampling bias apply. These
          are external research facts, not local quality or provider
          availability.
        </Help>
      </h2>
      <p>{source.attribution}</p>
      {uniqueSourceText([data.method, source.method]).map((method, i) => (
        <p key={i}>{method}</p>
      ))}

      <p>
        {source.stale ? "Stale source capture" : "Source capture"} · fetched{" "}
        <time dateTime={source.fetched_at}>
          {new Date(source.fetched_at).toLocaleString()}
        </time>
        . Capture freshness is not evaluation recency. Source model dates stay
        separate from the capture timestamp.
      </p>
      <div className="quality-links">
        <a href={source.source_url} target="_blank" rel="noopener noreferrer">
          Original ECI methodology <ArrowUpRight size={13} />
        </a>
        <a href={source.data_url} target="_blank" rel="noopener noreferrer">
          Original dataset <ArrowUpRight size={13} />
        </a>
        <a href={source.license_url} target="_blank" rel="noopener noreferrer">
          {source.license} <ArrowUpRight size={13} />
        </a>
      </div>
      <details>
        <summary>Original source capture SHA-256</summary>
        <code>{source.data_sha256}</code>
      </details>
      <ul>
        {uniqueSourceText(source.warnings, data.warnings).map((warning, i) => (
          <li key={i}>{warning.replaceAll("_", " ")}</li>
        ))}
      </ul>
    </section>
  );
}
export function RegistryQualityPage() {
  const initial = registryQualityRoute(
      window.location.pathname,
      window.location.search,
    ),
    [location, setLocation] = useState(
      () => window.location.pathname + window.location.search,
    ),
    [revision, setRevision] = useState(0),
    [draft, setDraft] = useState<QualityQuery>(() =>
      initial.valid ? initial.query : defaultQuality(),
    ),
    [result, setResult] = useState<{
      key: string;
      data: QualitySnapshot;
    } | null>(null),
    [organizations, setOrganizations] = useState<string[]>([]),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const route = registryQualityRoute(
      window.location.pathname,
      window.location.search,
    ),
    key = location + ":" + revision,
    current = useRef(key),
    abort = useRef<AbortController | undefined>(undefined);
  current.current = key;
  const matches =
    route.valid && JSON.stringify(draft) === JSON.stringify(route.query);
  useEffect(() => {
    const listener = () => {
      const next = registryQualityRoute(
        window.location.pathname,
        window.location.search,
      );
      if (next.valid) setDraft(next.query);
      setLocation(window.location.pathname + window.location.search);
    };
    window.addEventListener("popstate", listener);
    return () => window.removeEventListener("popstate", listener);
  }, []);
  useEffect(() => {
    abort.current?.abort();
    setResult(null);
    setError("");
    if (!route.valid || !matches) {
      setBusy(false);
      return;
    }
    const c = new AbortController();
    abort.current = c;
    setBusy(true);
    const query = route.query,
      p = new URLSearchParams({ limit: "50", offset: String(query.offset) });
    if (query.q) p.set("q", query.q);
    if (query.organization) p.set("organization", query.organization);
    fetch("/v1/registry/quality?" + p, {
      credentials: "omit",
      cache: "no-store",
      signal: c.signal,
      headers: { Accept: "application/json" },
    })
      .then(async (r) => {
        if (!r.ok) throw { status: r.status };
        return readRegistryQuality(await r.json(), query);
      })
      .then((data) => {
        if (!c.signal.aborted && current.current === key) {
          setOrganizations(data.facets.organizations);
          setResult({ key, data });
        }
      })
      .catch((e) => {
        if (c.signal.aborted || current.current !== key) return;
        setOrganizations([]);
        setError(
          e?.status === 404
            ? "Public general capability research is not enabled on this instance."
            : "The original general-capability snapshot could not be verified. No private inventory, substitute score or zero value was used.",
        );
      })
      .finally(() => {
        if (!c.signal.aborted && current.current === key) setBusy(false);
      });
    return () => c.abort();
  }, [key, matches]);
  function navigate(query: QualityQuery) {
    try {
      const url = registryQualityURL(query);
      window.history.pushState({}, "", url);
      setDraft(query);
      setLocation(window.location.pathname + window.location.search);
      setRevision((v) => v + 1);
    } catch (e) {
      setError((e as Error).message);
    }
  }
  function edit(patch: Partial<QualityQuery>) {
    abort.current?.abort();
    setResult(null);
    setBusy(false);
    setError("");
    setDraft((value) => ({ ...value, ...patch, offset: 0 }));
  }
  const data = result?.key === key && matches ? result.data : null;
  return (
    <main className="public-registry registry-quality-page">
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
          <a href="/registry">Models</a>
          {data?.providers_enabled && (
            <a href="/registry/providers">Providers</a>
          )}
          {data?.compare_enabled && <a href="/registry/compare">Compare</a>}
          {data?.cost_comparison_enabled && (
            <a href="/registry/calculator">Calculator</a>
          )}
          <a href="/registry/quality" className="registry-nav-active">
            General quality
          </a>
          {(data?.coding_benchmarks_enabled ||
            data?.value_benchmarks_enabled) && (
            <a href="/registry/benchmarks">Coding / value</a>
          )}
          {(data?.history_enabled || data?.lifecycle_enabled) && (
            <a
              href={
                "/registry/updates?view=" +
                (data.history_enabled ? "history" : "declared")
              }
            >
              Updates
            </a>
          )}
          {data?.hub_enabled && <a href="/hub">Published aliases</a>}
          {data?.docs_enabled && docsHref(data.docs_site_url) && (
            <a
              href={docsHref(
                data.docs_site_url,
                "features/public-model-research/",
              )}
            >
              Documentation
            </a>
          )}
        </nav>
      </header>
      <section className="quality-heading">
        <div className="registry-kicker">
          PUBLIC SOURCE / GENERAL CAPABILITY
        </div>
        <h1>See the full source ranking.</h1>
        <p>
          Explore the complete original ECI profile. General capability points,
          source credible intervals and model identity stay separate from coding
          success, reported run value and gateway routing.
        </p>
      </section>
      {!route.valid ? (
        <section className="registry-empty" role="alert">
          <h2>That general-quality URL is not valid.</h2>
          <a href="/registry/quality">Browse original ECI</a>
        </section>
      ) : (
        <>
          <form
            className="quality-filters"
            aria-label="General capability source filters"
            onSubmit={(e) => {
              e.preventDefault();
              navigate({ ...draft, offset: 0 });
            }}
          >
            <div className="quality-form-grid">
              <label>
                Search original ECI models
                <input
                  value={draft.q}
                  onChange={(e) => edit({ q: e.target.value })}
                />
              </label>
              <label>
                Published organization
                <select
                  value={draft.organization}
                  onChange={(e) => edit({ organization: e.target.value })}
                >
                  <option value="">
                    All published and unknown organizations
                  </option>
                  {organizations.map((org) => (
                    <option value={org} key={org}>
                      {org}
                    </option>
                  ))}
                  {draft.organization &&
                    !organizations.includes(draft.organization) && (
                      <option value={draft.organization}>
                        {draft.organization}
                      </option>
                    )}
                </select>
              </label>
            </div>
            <div className="quality-actions">
              <button className="registry-button" type="submit" disabled={busy}>
                Apply ECI filters
              </button>
              <button
                type="button"
                className="registry-button subtle"
                onClick={() => navigate({ ...draft, offset: 0 })}
              >
                <RefreshCw size={14} />
                Refresh original ECI
              </button>
              <button
                type="button"
                className="registry-button subtle"
                onClick={() => navigate(defaultQuality())}
              >
                Clear ECI filters
              </button>
            </div>
            <p>
              Filters preserve the full-snapshot rank; a filtered page does not
              create a new ranking. Exact published organizations are used,
              without joining private aliases or guessing vendor names.
            </p>
          </form>
          {busy && (
            <p className="registry-empty" role="status">
              Loading original general-capability profile…
            </p>
          )}
          {error && (
            <p className="quality-error" role="alert">
              {error}
            </p>
          )}
          {data && (
            <>
              <section
                className="quality-results"
                aria-label="Original general ECI results"
              >
                <div className="quality-summary">
                  <div className="heading-with-help">
                    <h2>{data.total} matching source models</h2>
                    <Help>
                      ECI is not a percentage, coding success rate or local
                      evaluation. Full-snapshot ranks use deterministic
                      score-descending/source-ID ordering; original positions
                      remain visible after filtering. Source credible intervals
                      have no invented confidence level or sample count.
                    </Help>
                  </div>
                  <span>ECI points · original full-snapshot order</span>
                </div>

                <div
                  className="quality-scroll"
                  role="region"
                  aria-label="Scrollable original general ECI"
                  tabIndex={0}
                >
                  <table className="quality-table">
                    <thead>
                      <tr>
                        <th scope="col">Full-snapshot rank</th>
                        <th scope="col">Original model</th>
                        <th scope="col">General ECI points</th>
                        <th scope="col">Source credible interval</th>
                        <th scope="col">Published source model date</th>
                      </tr>
                    </thead>
                    <tbody>
                      {data.rows.map((row) => (
                        <tr key={row.model}>
                          <td>
                            <strong>#{row.rank}</strong>
                          </td>
                          <td>
                            <strong>{row.name}</strong>
                            <code>{row.model}</code>
                            <small>
                              {row.organization || "Organization not published"}
                            </small>
                          </td>
                          <td>
                            <strong>{row.score}</strong>
                            <small>ECI points · not percent</small>
                          </td>
                          <td>
                            {row.ci_low !== undefined ? (
                              <>
                                <strong>
                                  {row.ci_low}–{row.ci_high}
                                </strong>
                                <small>Original source interval</small>
                              </>
                            ) : (
                              <span>Interval not published</span>
                            )}
                          </td>
                          <td>
                            <time dateTime={row.source_date}>
                              {row.source_date}
                            </time>
                            <small>
                              Source model date, not fetch or proven evaluation
                              time
                            </small>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
                {!data.rows.length && (
                  <p className="registry-empty">
                    No original ECI rows match these source filters. No alias or
                    similar model was substituted.
                  </p>
                )}
              </section>
              <div className="quality-pagination">
                <button
                  className="registry-button subtle"
                  disabled={!data.offset}
                  onClick={() =>
                    navigate({
                      ...draft,
                      offset: Math.max(0, data.offset - data.limit),
                    })
                  }
                >
                  Previous ECI models
                </button>
                <span>
                  {data.rows.length ? data.offset + 1 : 0}–
                  {data.offset + data.rows.length} of {data.total}
                </span>
                <button
                  className="registry-button subtle"
                  disabled={
                    data.offset + data.limit >= data.total ||
                    data.offset + data.limit > 10000
                  }
                  onClick={() =>
                    navigate({ ...draft, offset: data.offset + data.limit })
                  }
                >
                  Next ECI models
                </button>
              </div>
              <QualitySource data={data} />
            </>
          )}
        </>
      )}
    </main>
  );
}
