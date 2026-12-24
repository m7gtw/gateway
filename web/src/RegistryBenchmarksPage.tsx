import { Help } from "./Help";
import { docsHref } from "./docsSite.ts";
import { useEffect, useRef, useState } from "react";
import { Boxes, ArrowUpRight, RefreshCw } from "lucide-react";
import {
  uniqueSourceText,
  readRegistryList,
  type RegistryList,
} from "./publicRegistry";
import {
  registryBenchmarksRoute,
  registryBenchmarksURL,
  readRegistryBenchmarks,
  type BenchmarkQuery,
  type BenchmarkSnapshot,
  type BenchmarkProfile,
} from "./registryBenchmarks";
import "./publicRegistry.css";
import "./registryBenchmarks.css";
const human = (value: string) => value.replaceAll("_", " ");
function SourceDetails({ data }: { data: BenchmarkSnapshot }) {
  const source = data.source;
  return (
    <section
      className="benchmark-source"
      aria-label="Original benchmark source provenance"
    >
      <h2>Original source, method and rights</h2>
      <p>{source.attribution}</p>
      <p>{data.method}</p>
      <p>
        {source.stale ? "Stale source capture" : "Source capture"} · fetched{" "}
        <time dateTime={source.fetched_at}>
          {new Date(source.fetched_at).toLocaleString()}
        </time>
        . Fetch time is not a new evaluation date.
      </p>
      <dl>
        <div>
          <dt>Dataset</dt>
          <dd>
            {data.cohorts[0].dataset} · {data.cohorts[0].dataset_version}
          </dd>
        </div>
        <div>
          <dt>Harness policy</dt>
          <dd>{data.cohorts[0].harness}</dd>
        </div>
        <div>
          <dt>Source revision</dt>
          <dd>
            <code>{source.revision}</code>
          </dd>
        </div>
      </dl>
      <p>{data.cohorts[0].settings}</p>
      {data.cohorts[0].method !== data.method && (
        <p>{data.cohorts[0].method}</p>
      )}
      <p>
        <code>{data.cohorts[0].dataset_ref}</code>
      </p>
      <div>
        <a href={source.source_url} target="_blank" rel="noopener noreferrer">
          Original leaderboard <ArrowUpRight size={13} />
        </a>
        <a href={source.data_url} target="_blank" rel="noopener noreferrer">
          Captured original submissions <ArrowUpRight size={13} />
        </a>
        <a href={source.license_url} target="_blank" rel="noopener noreferrer">
          {source.license} <ArrowUpRight size={13} />
        </a>
      </div>
      <details>
        <summary>License and source capture SHA-256</summary>
        <code>{source.data_sha256}</code>
        <pre>{source.license_notice}</pre>
      </details>
      <ul>
        {uniqueSourceText(source.warnings, data.warnings).map((warning, i) => (
          <li key={i}>{human(warning)}</li>
        ))}
      </ul>
    </section>
  );
}
function RunTable({ data }: { data: BenchmarkSnapshot }) {
  return (
    <section className="benchmark-results" aria-label="Original benchmark runs">
      <div className="benchmark-summary">
        <div>
          <div className="heading-with-help">
            <h2>
              {data.profile === "coding"
                ? "Coding success, per source configuration"
                : "Source-reported same-run value"}
            </h2>
            <Help>
              Coding percentages and source-reported value are distinct metrics.
              General ECI keeps its original point scale in the selected-model
              comparison; no ECI score is converted here. Selection/publication
              bias, task reuse and incomplete coverage apply.
            </Help>
          </div>
          <p>
            {data.total} original configurations ·{" "}
            {data.profile === "coding"
              ? "server order by exact success fraction"
              : "server order by available same-run value; unknown values last"}
            . Every configuration remains distinct; no best-per-model row is
            substituted.
          </p>
        </div>
        <span className="benchmark-caption">Terminal-Bench 4.0</span>
      </div>
      <p className="benchmark-notice">
        Cost and time completeness are unknown. Current source generation may
        round costs to two decimals; legacy aggregate precision varies. Missing
        cost or duration may count as zero. Positive reported costs support a
        directional same-run ratio, not proof of complete expenditure. Zero or
        absent cost never means free or infinite value. Different agents,
        versions, reasoning settings and unreported harness details are not a
        controlled model-only head-to-head.
      </p>
      <div
        className="benchmark-scroll"
        role="region"
        aria-label="Scrollable original benchmark runs"
        tabIndex={0}
      >
        <table className="benchmark-table">
          <thead>
            <tr>
              <th scope="col">Original model / run</th>
              <th scope="col">Agent / settings</th>
              <th scope="col">Coding success</th>
              <th scope="col">Successful trials / $100</th>
              <th scope="col">Reported cost / time</th>
              <th scope="col">Source / exact fractions</th>
            </tr>
          </thead>
          <tbody>
            {data.rows.map((row) => (
              <tr key={row.id}>
                <td>
                  <strong>{row.model_name}</strong>
                  <code>{row.model_id}</code>
                  <small>
                    {row.model_organization || "Organization not published"}
                  </small>
                  <code>{row.source_id}</code>
                </td>
                <td>
                  <strong>{row.agent_name}</strong>
                  <code>{row.agent}</code>
                  <small>Agent version: {row.agent_version}</small>
                  <small>
                    Reasoning label: {row.reasoning_label || "Not reported"}
                  </small>
                  <small>
                    {row.reasoning_effort === null
                      ? "Reasoning value not reported"
                      : `Published value: ${row.reasoning_effort}`}
                  </small>
                  <small>
                    Full harness/settings coverage unknown · evaluation date
                    unknown
                  </small>
                </td>
                <td>
                  <strong>
                    {row.coding
                      ? row.coding.decimal
                      : row.reported_accuracy_percent}
                    %
                  </strong>
                  <small>
                    {row.successes} successes / {row.trials} trials
                  </small>
                  <small>
                    Source rounded accuracy: {row.reported_accuracy_percent}%
                  </small>
                  <small>
                    {row.reported_accuracy_ci95_half_width_percent !== undefined
                      ? `Source-reported 95% half-width ±${row.reported_accuracy_ci95_half_width_percent} percentage points`
                      : "Source interval not reported"}
                  </small>
                </td>
                <td>
                  {row.value.status === "available" ? (
                    <>
                      <strong>{row.value.decimal}</strong>
                      <small>Source-reported same-run value</small>
                      <small>Cost coverage unknown</small>
                    </>
                  ) : (
                    <>
                      <strong className="benchmark-unknown">Unknown</strong>
                      <small>
                        {data.profile === "coding"
                          ? "Value profile not requested"
                          : "Positive reported aggregate cost required"}
                      </small>
                    </>
                  )}
                </td>
                <td>
                  <strong>
                    {row.reported_total_cost_usd !== undefined
                      ? `$${row.reported_total_cost_usd}`
                      : "Cost not reported"}
                  </strong>
                  <small>Aggregate USD · original source precision</small>
                  <small>Cost completeness unknown</small>
                  <small>
                    {row.reported_avg_duration_seconds !== undefined
                      ? `${row.reported_avg_duration_seconds} seconds · source-reported average`
                      : "Average duration not reported"}
                  </small>
                  <small>Time coverage unknown</small>
                </td>
                <td>
                  <a
                    href={row.source_url}
                    target="_blank"
                    rel="noopener noreferrer"
                  >
                    Original submission <ArrowUpRight size={12} />
                  </a>
                  <small>Published model release date: {row.source_date}</small>
                  <details>
                    <summary>Exact ratios and limitations</summary>
                    <small>
                      {row.coding
                        ? `Coding: ${row.coding.numerator} / ${row.coding.denominator} percent`
                        : "Derived coding profile not requested; original source accuracy shown."}
                    </small>
                    {row.value.status === "available" && (
                      <small>
                        Value: {row.value.numerator} / {row.value.denominator}{" "}
                        successful trials / $100
                      </small>
                    )}
                    <small>
                      Display: half-up to 6 decimal places. No browser
                      calculation.
                    </small>
                    <ul>
                      {row.warnings.map((warning, i) => (
                        <li key={i}>{human(warning)}</li>
                      ))}
                    </ul>
                    <code>{row.id}</code>
                  </details>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {!data.rows.length && (
        <p className="registry-empty">
          No original runs match these exact source filters. No similar model or
          alternate dataset was substituted.
        </p>
      )}
    </section>
  );
}
export function RegistryBenchmarksPage() {
  const initial = registryBenchmarksRoute(
      window.location.pathname,
      window.location.search,
    ),
    [location, setLocation] = useState(
      () => window.location.pathname + window.location.search,
    ),
    [revision, setRevision] = useState(0),
    [draft, setDraft] = useState<BenchmarkQuery>(() =>
      initial.valid
        ? initial.query
        : { profile: "coding", cohort: "terminal_bench_4", q: "", offset: 0 },
    ),
    [chosen, setChosen] = useState(() => initial.valid && initial.chosen),
    [meta, setMeta] = useState<RegistryList | null>(null),
    [metaError, setMetaError] = useState(""),
    [data, setData] = useState<{
      key: string;
      value: BenchmarkSnapshot;
    } | null>(null),
    [error, setError] = useState(""),
    [busy, setBusy] = useState(false);
  const route = registryBenchmarksRoute(
      window.location.pathname,
      window.location.search,
    ),
    key = location + ":" + revision,
    current = useRef(key),
    abort = useRef<AbortController | undefined>(undefined);
  current.current = key;
  useEffect(() => {
    const listener = () => {
      const next = registryBenchmarksRoute(
        window.location.pathname,
        window.location.search,
      );
      if (next.valid) {
        setDraft(next.query);
        setChosen(next.chosen);
      }
      setLocation(window.location.pathname + window.location.search);
    };
    window.addEventListener("popstate", listener);
    return () => window.removeEventListener("popstate", listener);
  }, []);
  useEffect(() => {
    setMetaError("");
    if (!route.valid) return;
    const c = new AbortController();
    fetch("/v1/registry/models?limit=1&offset=0", {
      credentials: "omit",
      cache: "no-store",
      signal: c.signal,
      headers: { Accept: "application/json" },
    })
      .then(async (r) => {
        if (!r.ok) throw new Error();
        return readRegistryList(await r.json(), { limit: 1, offset: 0 });
      })
      .then((value) => {
        if (c.signal.aborted) return;
        setMeta(value);
        const enabled =
          route.query.profile === "coding"
            ? value.coding_benchmarks_enabled
            : value.value_benchmarks_enabled;
        if (enabled !== true) {
          abort.current?.abort();
          setData(null);
          setBusy(false);
        }
      })
      .catch(() => {
        if (!c.signal.aborted)
          setMetaError(
            "Public feature availability could not be refreshed. Source endpoints still enforce their own flags.",
          );
      });
    return () => c.abort();
  }, [route.valid, revision]);
  const appliedMatchesDraft =
    route.valid && JSON.stringify(route.query) === JSON.stringify(draft);
  const selectedProfileEnabled = meta
    ? (draft.profile === "coding"
        ? meta.coding_benchmarks_enabled
        : meta.value_benchmarks_enabled) === true
    : null;
  const profileEnabled = meta
    ? (route.valid && route.query.profile === "value"
        ? meta.value_benchmarks_enabled
        : meta.coding_benchmarks_enabled) === true
    : null;
  useEffect(() => {
    abort.current?.abort();
    setData(null);
    setError("");
    if (
      !route.valid ||
      !route.chosen ||
      !chosen ||
      !appliedMatchesDraft ||
      profileEnabled === false
    ) {
      setBusy(false);
      return;
    }
    const c = new AbortController();
    abort.current = c;
    setBusy(true);
    const captured = route.query,
      p = new URLSearchParams({
        profile: captured.profile,
        cohort: captured.cohort,
        limit: "50",
        offset: String(captured.offset),
      });
    if (captured.q) p.set("q", captured.q);
    if (captured.model_id !== undefined) p.set("model_id", captured.model_id);
    fetch(`/v1/registry/benchmarks?${p}`, {
      credentials: "omit",
      cache: "no-store",
      signal: c.signal,
      headers: { Accept: "application/json" },
    })
      .then(async (r) => {
        if (!r.ok) throw { status: r.status };
        return readRegistryBenchmarks(await r.json(), captured);
      })
      .then((value) => {
        if (!c.signal.aborted && current.current === key)
          setData({ key, value });
      })
      .catch((e) => {
        if (c.signal.aborted || current.current !== key) return;
        setError(
          e?.status === 404
            ? "This benchmark profile is disabled or unavailable on this instance."
            : "The original benchmark snapshot could not be verified. No substitute run, score or cost was used.",
        );
      })
      .finally(() => {
        if (!c.signal.aborted && current.current === key) setBusy(false);
      });
    return () => c.abort();
  }, [key, profileEnabled === false, chosen, appliedMatchesDraft]);
  function edit(patch: Partial<BenchmarkQuery>) {
    abort.current?.abort();
    setData(null);
    setError("");
    setBusy(false);
    setDraft((value) => ({ ...value, ...patch, offset: 0 }));
  }
  function navigate(query: BenchmarkQuery) {
    try {
      const url = registryBenchmarksURL(query);
      window.history.pushState({}, "", url);
      setDraft(query);
      setChosen(true);
      setLocation(window.location.pathname + window.location.search);
      setRevision((value) => value + 1);
    } catch (e) {
      setError((e as Error).message);
    }
  }
  const view =
    data?.key === key &&
    profileEnabled !== false &&
    chosen &&
    appliedMatchesDraft
      ? data.value
      : null;
  return (
    <main className="public-registry registry-benchmarks-page">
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
          {meta?.general_benchmarks_enabled && (
            <a href="/registry/quality">General quality</a>
          )}
          {meta?.hub_enabled && <a href="/hub">Published aliases</a>}
          {(meta?.history_enabled || meta?.lifecycle_enabled) && (
            <a
              href={
                "/registry/updates?view=" +
                (meta?.history_enabled ? "history" : "declared")
              }
            >
              Updates
            </a>
          )}
          <a href="/registry">Models</a>
          {meta?.providers_enabled && (
            <a href="/registry/providers">Providers</a>
          )}
          {meta?.compare_enabled && <a href="/registry/compare">Compare</a>}
          {meta?.cost_comparison_enabled && (
            <a href="/registry/calculator">Calculator</a>
          )}
          <a className="registry-nav-active" href="/registry/benchmarks">
            Benchmarks
          </a>
          {meta?.docs_enabled && docsHref(meta.docs_site_url) && (
            <a
              href={docsHref(
                meta.docs_site_url,
                "features/public-model-research/",
              )}
            >
              Documentation
            </a>
          )}
        </nav>
      </header>
      <section className="benchmark-heading">
        <div className="registry-kicker">
          PUBLIC SOURCE / ORIGINAL CONFIGURATIONS
        </div>
        <div className="heading-with-help">
          <h1>Coding success. Reported value.</h1>
          <Help>
            Explore original model-and-agent runs within an explicit dataset
            cohort. Success counts and source-reported costs stay attached to
            the same run, with their coverage and settings visible.
          </Help>
        </div>
      </section>
      {!route.valid ? (
        <section className="registry-empty" role="alert">
          <h2>That benchmark URL is not valid.</h2>
          <a href="/registry/benchmarks">Choose a source cohort</a>
        </section>
      ) : (
        <>
          <section
            className="benchmark-panel"
            aria-label="Benchmark source filters"
          >
            <div className="benchmark-tabs" aria-label="Benchmark profiles">
              {meta?.general_benchmarks_enabled && (
                <a className="registry-button subtle" href="/registry/quality">
                  General capability · ECI points
                </a>
              )}
              {(["coding", "value"] as BenchmarkProfile[]).map((profile) => (
                <button
                  key={profile}
                  type="button"
                  className="registry-button subtle"
                  aria-pressed={draft.profile === profile}
                  disabled={
                    meta !== null &&
                    (profile === "coding"
                      ? meta.coding_benchmarks_enabled
                      : meta.value_benchmarks_enabled) !== true
                  }
                  onClick={() => {
                    const next = { ...draft, profile, offset: 0 };
                    if (chosen) navigate(next);
                    else edit({ profile });
                  }}
                >
                  {profile === "coding"
                    ? "Coding success"
                    : "Source-reported value"}
                </button>
              ))}
            </div>
            <form
              onSubmit={(e) => {
                e.preventDefault();
                if (!chosen) {
                  setError(
                    "Choose the explicit source dataset cohort before loading runs.",
                  );
                  return;
                }
                navigate({ ...draft, offset: 0 });
              }}
            >
              <div className="benchmark-form-grid">
                <label>
                  Source dataset cohort
                  <select
                    value={chosen ? draft.cohort : ""}
                    onChange={(e) => {
                      setChosen(e.target.value !== "");
                      edit({ cohort: "terminal_bench_4" });
                    }}
                  >
                    <option value="">Choose a source cohort</option>
                    <option value="terminal_bench_4">
                      Terminal-Bench 4.0 · pinned task-set digest · Harbor
                    </option>
                  </select>
                </label>
                <label>
                  Search original runs
                  <input
                    value={draft.q}
                    onChange={(e) => edit({ q: e.target.value })}
                  />
                </label>
                <label>
                  Exact source model ID
                  <input
                    value={draft.model_id ?? ""}
                    onChange={(e) =>
                      edit({ model_id: e.target.value || undefined })
                    }
                  />
                </label>
              </div>
              <div className="benchmark-actions">
                <button
                  className="registry-button"
                  type="submit"
                  disabled={busy}
                >
                  Load original runs
                </button>
                <button
                  className="registry-button subtle"
                  type="button"
                  onClick={() => {
                    if (chosen) navigate({ ...draft, offset: 0 });
                    else setRevision((value) => value + 1);
                  }}
                >
                  <RefreshCw size={14} />
                  Refresh captured source
                </button>
                {draft.model_id !== undefined && (
                  <button
                    className="registry-button subtle"
                    type="button"
                    onClick={() => {
                      const next = { ...draft, model_id: undefined, offset: 0 };
                      if (chosen) navigate(next);
                      else edit(next);
                    }}
                  >
                    Clear exact model filter
                  </button>
                )}
              </div>
            </form>
            <p className="benchmark-caption">
              Ordering is owned by the server: exact coding success descending,
              or available same-run value descending with unknowns last. All
              original agent/settings configurations remain listed. Source
              cohort membership does not certify a controlled comparison across
              agents or full harness settings.
            </p>
            {metaError && <p role="status">{metaError}</p>}
          </section>
          {selectedProfileEnabled === false && (
            <section className="registry-empty" role="alert">
              <h2>This benchmark profile is not enabled.</h2>
              <p>
                Coding and value have independent operational flags. Choose
                another enabled profile or return to source models.
              </p>
            </section>
          )}
          {busy && (
            <p className="registry-empty" role="status">
              Loading original benchmark configurations…
            </p>
          )}
          {error && (
            <p className="benchmark-error" role="alert">
              {error}
            </p>
          )}
          {view && (
            <>
              <RunTable data={view} />
              <div className="benchmark-pagination">
                <button
                  className="registry-button subtle"
                  disabled={!view.offset}
                  onClick={() =>
                    navigate({
                      ...draft,
                      offset: Math.max(0, view.offset - view.limit),
                    })
                  }
                >
                  Previous benchmark runs
                </button>
                <span>
                  {view.rows.length ? view.offset + 1 : 0}–
                  {view.offset + view.rows.length} of {view.total}
                </span>
                <button
                  className="registry-button subtle"
                  disabled={
                    view.offset + view.limit >= view.total ||
                    view.offset + view.limit > 10000
                  }
                  onClick={() =>
                    navigate({ ...draft, offset: view.offset + view.limit })
                  }
                >
                  Next benchmark runs
                </button>
              </div>
              <SourceDetails data={view} />
            </>
          )}
        </>
      )}
    </main>
  );
}
