import { Help } from "./Help";
import { docsHref } from "./docsSite.ts";
import { useEffect, useRef, useState } from "react";
import { Boxes, ArrowUpRight, RefreshCw, X } from "lucide-react";
import {
  readRegistryList,
  registryModelURL,
  publicRegistryLink,
  type RegistryList,
} from "./publicRegistry";
import { SourceProvenance } from "./PublicRegistryPage";
import { calculatorUnits, type CalculatorUnit } from "./costCalculator";
import {
  defaultWorkload,
  workloadRequest,
  workloadContext,
  registryWorkloadRoute,
  registryWorkloadURL,
  readWorkloadComparison,
  type WorkloadDraft,
  type WorkloadSnapshot,
  type WorkloadRow,
} from "./registryWorkload";
import "./publicRegistry.css";
import "./registryWorkload.css";
const human = (text: string) => text.replaceAll("_", " ");
function CostCell({
  row,
  period,
}: {
  row: WorkloadRow;
  period: "request" | "day" | "month";
}) {
  const q = row.quote,
    complete =
      period === "request"
        ? q.total_usd
        : period === "day"
          ? q.daily_usd
          : q.thirty_day_usd,
    partial =
      period === "request"
        ? q.known_subtotal_usd
        : period === "day"
          ? q.known_daily_subtotal_usd
          : q.known_thirty_day_subtotal_usd;
  return complete !== undefined ? (
    <>
      <strong>${complete}</strong>
      <small>
        Complete base profile
        {row.compatibility === "unknown" ? " · limits unknown; unranked" : ""}
      </small>
    </>
  ) : partial !== undefined ? (
    <>
      <strong>${partial}</strong>
      <small>Known subtotal only · incomplete</small>
    </>
  ) : (
    <>
      <strong>Unknown</strong>
      <small>{human(q.reason || row.compatibility)}</small>
    </>
  );
}
function Results({ data }: { data: WorkloadSnapshot }) {
  return (
    <section className="workload-results" aria-label="Workload cost results">
      <div className="workload-result-heading">
        <div>
          <h2 aria-label="Published cost, per original offer">
            Published cost, per original offer
            <Help>
              Projections use the offer’s published rates for the full input
              length. Cache, media-token pricing, hosted tools, service tiers,
              discounts, taxes, billable minimums and rounding may affect costs.
              The projection uses a fixed 30-day period. Unknown limits are
              unranked; incomplete subtotals never become totals.
            </Help>
          </h2>
          <p>
            {data.total} candidate offers · server order · only compatible
            complete base quotes receive a rank.
          </p>
        </div>
        <span>{data.workload.requests_per_day} requests / day</span>
      </div>

      <div
        className="workload-scroll"
        role="region"
        aria-label="Scrollable workload cost comparison"
        tabIndex={0}
      >
        <table className="workload-table">
          <thead>
            <tr>
              <th scope="col">Original offer / compatibility</th>
              <th scope="col">Per request · USD</th>
              <th scope="col">Per day · USD</th>
              <th scope="col">30 days · USD</th>
              <th scope="col">Rate basis / coverage</th>
            </tr>
          </thead>
          <tbody>
            {data.rows.map((row) => (
              <tr key={row.offer_id}>
                <td>
                  <a href={registryModelURL(row.model_group_id)}>
                    {row.model_id}
                  </a>
                  <code>{row.offer_id}</code>
                  <small>
                    {row.provider} · {row.mode || "Mode not published"}
                  </small>
                  <span className="workload-status">
                    {row.rank !== undefined
                      ? `Base-cost rank #${row.rank}`
                      : "Unranked"}{" "}
                    · {human(row.compatibility)}
                  </span>
                  {row.compatibility_reasons.map((reason) => (
                    <small key={reason}>{human(reason)}</small>
                  ))}
                </td>
                <td>
                  <CostCell row={row} period="request" />
                </td>
                <td>
                  <CostCell row={row} period="day" />
                </td>
                <td>
                  <CostCell row={row} period="month" />
                </td>
                <td>
                  <details>
                    <summary>
                      {human(row.quote.status)} · source details
                    </summary>
                    <small>Unit: {row.quote.unit}</small>
                    {row.quote.input_per_million !== undefined && (
                      <small>
                        Input: ${row.quote.input_per_million} / 1M text tokens
                      </small>
                    )}
                    {row.quote.output_per_million !== undefined && (
                      <small>
                        Output: ${row.quote.output_per_million} / 1M text tokens
                      </small>
                    )}
                    {row.quote.unit_price !== undefined && (
                      <small>
                        Native unit rate: ${row.quote.unit_price} /{" "}
                        {row.quote.unit}
                      </small>
                    )}
                    <small>
                      Confidence: {row.quote.confidence || "Not published"}
                    </small>
                    <small>
                      {row.quote.stale ? "Stale capture" : "Source capture"} ·{" "}
                      {row.quote.fetched_at || "Fetch date unavailable"}
                    </small>
                    {row.quote.source_url &&
                      publicRegistryLink(row.quote.source_url) && (
                        <a
                          href={row.quote.source_url}
                          target="_blank"
                          rel="noopener noreferrer"
                        >
                          Original rate source <ArrowUpRight size={12} />
                        </a>
                      )}
                    <code>Offer basis {row.quote.basis_id}</code>
                    <ul>
                      {[...row.quote.coverage, ...row.quote.warnings].map(
                        (item, i) => (
                          <li key={i}>{human(item)}</li>
                        ),
                      )}
                    </ul>
                  </details>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {!data.rows.length && (
        <p className="registry-empty">
          No source offers match this explicit workload profile.
        </p>
      )}
      <details className="workload-coverage">
        <summary>Captured scope, rate basis and source coverage</summary>
        <p>
          {data.scope.all_models
            ? "All applicable source candidates"
            : "Selected exact source models"}
          . Coverage counts describe the full captured source profile,
          independently of quantities and pagination. They are not competitive
          ranks.
        </p>
        <dl>
          {Object.entries(data.coverage).map(([key, value]) => (
            <div key={key}>
              <dt>{human(key)}</dt>
              <dd>{value}</dd>
            </div>
          ))}
        </dl>
        <code>Comparison basis {data.basis_id}</code>
        <p>{data.method}</p>
        <ul>
          {data.warnings.map((item, i) => (
            <li key={i}>{human(item)}</li>
          ))}
        </ul>
      </details>
      <SourceProvenance snapshot={data} />
    </section>
  );
}
export function RegistryWorkloadPage() {
  const [location, setLocation] = useState(
      () => window.location.pathname + window.location.search,
    ),
    [revision, setRevision] = useState(0),
    [draft, setDraft] = useState<WorkloadDraft>(() => {
      const r = registryWorkloadRoute(
        window.location.pathname,
        window.location.search,
      );
      return r.valid ? r.draft : defaultWorkload();
    }),
    [query, setQuery] = useState(""),
    [searchOffset, setSearchOffset] = useState(0),
    [searchRevision, setSearchRevision] = useState(0),
    [search, setSearch] = useState<RegistryList | null>(null),
    [searchError, setSearchError] = useState(""),
    [enabled, setEnabled] = useState<boolean | null>(null),
    [busy, setBusy] = useState(false),
    [result, setResult] = useState<{
      key: string;
      data: WorkloadSnapshot;
    } | null>(null),
    [error, setError] = useState(""),
    [drift, setDrift] = useState(false),
    [copied, setCopied] = useState(""),
    [manualURL, setManualURL] = useState("");
  const copyAttempt = useRef(0);
  const route = registryWorkloadRoute(
      window.location.pathname,
      window.location.search,
    ),
    key = location + ":" + revision,
    current = useRef(key),
    abort = useRef<AbortController | undefined>(undefined),
    basis = useRef<{ context: string; value: string } | undefined>(undefined),
    labels = useRef(new Map<string, string>());
  current.current = key;
  useEffect(() => {
    const listener = () => {
      const next = registryWorkloadRoute(
        window.location.pathname,
        window.location.search,
      );
      if (next.valid) setDraft(next.draft);
      setLocation(window.location.pathname + window.location.search);
    };
    window.addEventListener("popstate", listener);
    return () => window.removeEventListener("popstate", listener);
  }, []);
  useEffect(() => {
    setSearch(null);
    setSearchError("");
    if (!route.valid) return;
    const c = new AbortController();
    fetch(
      `/v1/registry/models?${new URLSearchParams({ q: query, limit: "12", offset: String(searchOffset) })}`,
      {
        credentials: "omit",
        cache: "no-store",
        signal: c.signal,
        headers: { Accept: "application/json" },
      },
    )
      .then(async (r) => {
        if (!r.ok) throw new Error();
        return readRegistryList(await r.json(), {
          offset: searchOffset,
          limit: 12,
        });
      })
      .then((data) => {
        if (c.signal.aborted) return;
        setSearch(data);
        data.models.forEach((model) =>
          labels.current.set(model.id, model.name),
        );
        if (data.cost_comparison_enabled !== true) {
          setEnabled(false);
          abort.current?.abort();
          setResult(null);
          setBusy(false);
        } else setEnabled(true);
      })
      .catch(() => {
        if (!c.signal.aborted)
          setSearchError(
            "Public model selection is unavailable. No private inventory is used.",
          );
      });
    return () => c.abort();
  }, [route.valid, query, searchOffset, searchRevision]);
  useEffect(() => {
    abort.current?.abort();
    setResult(null);
    setError("");
    setDrift(false);
    copyAttempt.current++;
    setCopied("");
    setManualURL("");
    if (!route.valid || !route.run || enabled === false) {
      setBusy(false);
      return;
    }
    const c = new AbortController();
    abort.current = c;
    const captured = route;
    const context = workloadContext(captured.draft);
    const expected =
      captured.basis ??
      (basis.current?.context === context ? basis.current.value : undefined);
    const body = workloadRequest(captured.draft, captured.offset, expected);
    setBusy(true);
    fetch("/v1/registry/cost-comparison", {
      method: "POST",
      credentials: "omit",
      cache: "no-store",
      signal: c.signal,
      headers: {
        Accept: "application/json",
        "Content-Type": "application/json",
      },
      body: JSON.stringify(body),
    })
      .then(async (r) => {
        if (!r.ok) throw { status: r.status };
        return readWorkloadComparison(await r.json(), body);
      })
      .then((data) => {
        if (c.signal.aborted || current.current !== key) return;
        basis.current = { context, value: data.basis_id };
        setResult({ key, data });
      })
      .catch((e) => {
        if (c.signal.aborted || current.current !== key) return;
        setDrift(e?.status === 409);
        setError(
          e?.status === 409
            ? "The source rate basis changed. Previous totals were cleared. Review the source and explicitly recalculate before comparing again."
            : e?.status === 404
              ? "Cost comparison is disabled or an exact selected source ID is no longer listed."
              : "The workload comparison could not be verified. No substitute rate or zero price is shown.",
        );
      })
      .finally(() => {
        if (!c.signal.aborted && current.current === key) setBusy(false);
      });
    return () => c.abort();
  }, [key, enabled === false]);
  function edit(patch: Partial<WorkloadDraft>) {
    abort.current?.abort();
    setBusy(false);
    setResult(null);
    setError("");
    copyAttempt.current++;
    setCopied("");
    setManualURL("");
    setDraft((value) => ({ ...value, ...patch }));
  }
  function navigate(offset = 0, fresh = false) {
    try {
      if (fresh) basis.current = undefined;
      const context = workloadContext(draft),
        quoteBasis =
          !fresh && basis.current?.context === context
            ? basis.current.value
            : undefined;
      const url = registryWorkloadURL(draft, offset, quoteBasis);
      window.history.pushState({}, "", url);
      setLocation(window.location.pathname + window.location.search);
      setRevision((v) => v + 1);
    } catch (e) {
      setError((e as Error).message);
    }
  }
  const data = enabled !== false && result?.key === key ? result.data : null;
  return (
    <main className="public-registry registry-workload-page">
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
          {search?.compare_enabled && <a href="/registry/compare">Compare</a>}
          <a className="registry-nav-active" href="/registry/calculator">
            Calculator
          </a>
          {search?.docs_enabled && docsHref(search.docs_site_url) && (
            <a
              href={docsHref(
                search.docs_site_url,
                "features/public-model-research/",
              )}
            >
              Documentation
            </a>
          )}
        </nav>
      </header>
      <section className="workload-heading">
        <div className="registry-kicker">PUBLIC SOURCE / EXPLICIT WORKLOAD</div>
        <div className="heading-with-help">
          <h1>Compare the same workload.</h1>
          <Help>
            Original provider offers, exact published rates and transparent
            unknowns. Read-only calculations use public data; no model is called
            or configured.
          </Help>
        </div>
      </section>
      {!route.valid ? (
        <section className="registry-empty" role="alert">
          <h2>That calculator URL is not valid.</h2>
          <a href="/registry/calculator">Start a new workload</a>
        </section>
      ) : enabled === false ? (
        <section className="registry-empty" role="alert">
          <h2>Public workload comparison is not enabled.</h2>
          <a href="/registry">Browse source models</a>
        </section>
      ) : (
        <>
          <form
            className="workload-form"
            aria-label="Workload parameters"
            onSubmit={(e) => {
              e.preventDefault();
              navigate();
            }}
          >
            <div className="workload-form-grid">
              <label>
                Candidate scope
                <select
                  value={draft.allModels ? "all" : "selected"}
                  onChange={(e) =>
                    edit({ allModels: e.target.value === "all" })
                  }
                >
                  <option value="all">
                    All applicable public source offers
                  </option>
                  <option value="selected">
                    Selected source models · up to six
                  </option>
                </select>
              </label>
              <label>
                Base profile
                <select
                  value={draft.profile}
                  onChange={(e) =>
                    edit({
                      profile: e.target.value as WorkloadDraft["profile"],
                    })
                  }
                >
                  <option value="text">Text tokens</option>
                  <option value="media">Scalar media unit</option>
                </select>
              </label>
              {draft.profile === "text" ? (
                <>
                  <label>
                    Input tokens / request
                    <input
                      inputMode="numeric"
                      value={draft.input}
                      onChange={(e) => edit({ input: e.target.value })}
                    />
                  </label>
                  <label>
                    Output tokens / request
                    <input
                      inputMode="numeric"
                      value={draft.output}
                      onChange={(e) => edit({ output: e.target.value })}
                    />
                  </label>
                </>
              ) : (
                <>
                  <label>
                    Published media unit
                    <select
                      value={draft.unit}
                      onChange={(e) =>
                        edit({ unit: e.target.value as CalculatorUnit })
                      }
                    >
                      {Object.entries(calculatorUnits).map(([value, label]) => (
                        <option key={value} value={value}>
                          {label}
                        </option>
                      ))}
                    </select>
                  </label>
                  <label>
                    Quantity / request
                    <input
                      inputMode="decimal"
                      value={draft.quantity}
                      onChange={(e) => edit({ quantity: e.target.value })}
                    />
                  </label>
                </>
              )}
              <label>
                Requests / day
                <input
                  inputMode="numeric"
                  value={draft.requests}
                  onChange={(e) => edit({ requests: e.target.value })}
                />
              </label>
            </div>
            <p className="workload-hint">
              Canonical nonnegative quantities: up to 18 integer digits; scalar
              media accepts up to 9 fractional digits. No currency is calculated
              in this browser.
            </p>
            {!draft.allModels && (
              <section
                className="workload-selection"
                aria-label="Selected workload models"
              >
                <h2>Choose exact source listings · {draft.ids.length}/6</h2>
                <div className="workload-selected">
                  {draft.ids.map((id) => (
                    <div key={id}>
                      <span>{labels.current.get(id) || id}</span>
                      <button
                        type="button"
                        className="registry-button subtle"
                        aria-label={`Remove ${labels.current.get(id) || id}`}
                        onClick={() =>
                          edit({
                            ids: draft.ids.filter((value) => value !== id),
                          })
                        }
                      >
                        <X size={14} />
                      </button>
                    </div>
                  ))}
                </div>
                <div className="workload-search">
                  <label>
                    Search public source models
                    <input
                      value={query}
                      onChange={(e) => {
                        setQuery(e.target.value);
                        setSearchOffset(0);
                      }}
                    />
                  </label>
                  <button
                    type="button"
                    className="registry-button subtle"
                    onClick={() => setSearchRevision((v) => v + 1)}
                  >
                    <RefreshCw size={14} />
                    Refresh source selection
                  </button>
                </div>
                {searchError && <p role="alert">{searchError}</p>}
                <div className="workload-options">
                  {search?.models.map((model) => (
                    <div key={model.id}>
                      <span>
                        <strong>{model.name}</strong>
                        <small>
                          {model.mode || "Mode unknown"} · {model.offer_count}{" "}
                          original offers
                        </small>
                        <code>{model.model_id}</code>
                      </span>
                      <button
                        type="button"
                        className="registry-button subtle"
                        disabled={
                          draft.ids.includes(model.id) || draft.ids.length >= 6
                        }
                        onClick={() => edit({ ids: [...draft.ids, model.id] })}
                      >
                        {draft.ids.includes(model.id)
                          ? "Selected"
                          : "Add model"}
                      </button>
                    </div>
                  ))}
                </div>
                {search && (
                  <div className="workload-pagination">
                    <button
                      type="button"
                      className="registry-button subtle"
                      disabled={!searchOffset}
                      onClick={() =>
                        setSearchOffset((v) => Math.max(0, v - 12))
                      }
                    >
                      Previous source models
                    </button>
                    <span>{search.total} source listings</span>
                    <button
                      type="button"
                      className="registry-button subtle"
                      disabled={
                        searchOffset + 12 >= search.total ||
                        searchOffset + 12 > 10000
                      }
                      onClick={() => setSearchOffset((v) => v + 12)}
                    >
                      Next source models
                    </button>
                  </div>
                )}
              </section>
            )}
            <div className="workload-actions">
              <button className="registry-button" type="submit" disabled={busy}>
                Compare base costs
              </button>
              <button
                type="button"
                className="registry-button subtle"
                onClick={() => {
                  basis.current = undefined;
                  window.history.pushState({}, "", "/registry/calculator");
                  setDraft(defaultWorkload());
                  setLocation("/registry/calculator");
                  setRevision((v) => v + 1);
                }}
              >
                Reset workload
              </button>
              {data && (
                <button
                  type="button"
                  className="registry-button subtle"
                  onClick={async () => {
                    const attempt = ++copyAttempt.current;
                    const url =
                      window.location.origin +
                      registryWorkloadURL(draft, data.offset, data.basis_id);
                    const fallback = () => {
                      if (attempt !== copyAttempt.current) return;
                      setCopied(
                        "Automatic copy is unavailable. Select and copy the workload URL below.",
                      );
                      setManualURL(url);
                    };
                    try {
                      if (
                        !navigator.clipboard ||
                        typeof navigator.clipboard.writeText !== "function"
                      ) {
                        fallback();
                        return;
                      }
                      await navigator.clipboard.writeText(url);
                      if (attempt === copyAttempt.current) {
                        setCopied("Workload URL copied.");
                        setManualURL("");
                      }
                    } catch {
                      fallback();
                    }
                  }}
                >
                  Copy workload URL
                </button>
              )}
            </div>
            {copied && <p role="status">{copied}</p>}
            {manualURL && (
              <label>
                Workload URL for manual copy
                <input
                  readOnly
                  value={manualURL}
                  onFocus={(event) => event.currentTarget.select()}
                />
              </label>
            )}
          </form>
          {busy && (
            <p className="registry-empty" role="status">
              Calculating exact public base quotes…
            </p>
          )}
          {error && (
            <section className="workload-error" role="alert">
              <p>{error}</p>
              {drift && (
                <button
                  className="registry-button"
                  onClick={() => navigate(0, true)}
                >
                  Review and recalculate current rates
                </button>
              )}
            </section>
          )}
          {data && (
            <>
              <Results data={data} />
              <div className="workload-pagination">
                <button
                  className="registry-button subtle"
                  disabled={!data.offset}
                  onClick={() =>
                    navigate(Math.max(0, data.offset - data.limit))
                  }
                >
                  Previous offers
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
                  onClick={() => navigate(data.offset + data.limit)}
                >
                  Next offers
                </button>
              </div>
            </>
          )}
        </>
      )}
    </main>
  );
}
