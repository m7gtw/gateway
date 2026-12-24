import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, can, type Config } from "./api";
import {
  filterRankings,
  readRankingsSnapshot,
  type RankingsSnapshot,
} from "./modelRankings";
import "./modelRankings.css";
import { ModelRankingsSettings } from "./ModelRankingsSettings";

export function ModelRankingsPanel({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const allowed = Boolean(
    config.features.model_rankings &&
    config.features.external_model_catalog &&
    can(config, "catalog:read"),
  );
  const context = JSON.stringify([
    config.admin_user_id,
    config.admin_role,
    config.permissions,
    config.version,
    allowed,
  ]);
  const current = useRef(context);
  current.current = context;
  const abort = useRef<AbortController | null>(null);
  const [result, setResult] = useState<{
    context: string;
    snapshot: RankingsSnapshot;
  } | null>(null);
  const [error, setError] = useState<{
    context: string;
    message: string;
  } | null>(null);
  const [busy, setBusy] = useState(false);
  const [query, setQuery] = useState(""),
    [organization, setOrganization] = useState("");
  const [page, setPage] = useState(0),
    [reload, setReload] = useState(0);
  useEffect(() => {
    abort.current?.abort();
    setResult(null);
    setError(null);
    setQuery("");
    setOrganization("");
    setPage(0);
    if (!allowed) {
      setBusy(false);
      return;
    }
    const controller = new AbortController();
    abort.current = controller;
    setBusy(true);
    api<unknown>("/model-rankings?source=epoch_eci", {
      signal: controller.signal,
    })
      .then((raw) => {
        if (!controller.signal.aborted && current.current === context)
          setResult({ context, snapshot: readRankingsSnapshot(raw) });
      })
      .catch((e: unknown) => {
        if (!controller.signal.aborted && current.current === context) {
          const status = (e as { status?: number }).status;
          setError({
            context,
            message:
              status === 403
                ? "Your current identity cannot read public rankings."
                : status === 503
                  ? "The ranking source is unavailable. No results were substituted."
                  : "Rankings could not be verified. Reload to request an attributed source snapshot.",
          });
        }
      })
      .finally(() => {
        if (!controller.signal.aborted && current.current === context)
          setBusy(false);
      });
    return () => controller.abort();
  }, [context, allowed, reload]);
  if (!allowed) return null;
  const snapshot = result?.context === context ? result.snapshot : null;
  const rows = filterRankings(snapshot?.models || [], query, organization),
    size = 25;
  const lastPage = Math.max(0, Math.ceil(rows.length / size) - 1),
    shownPage = Math.min(page, lastPage);
  const organizations = [
    ...new Set(
      snapshot?.models.flatMap((row) =>
        row.organization ? [row.organization] : [],
      ) || [],
    ),
  ].sort();
  return (
    <details className="feature-group catalog-fold">
      <summary>
        <strong>Capability rankings</strong>
        <small>Published capability scores, with their source and method</small>
      </summary>
      <section
        className="panel model-rankings"
        aria-label="Attributed public model rankings"
      >
        <div className="model-rankings-head">
          <div>
            <div className="eyebrow">PUBLIC BENCHMARK / GENERAL CAPABILITY</div>
            <h2 aria-label="Capability rankings">
              Capability rankings
              <Help>
                <span className="help-paragraph">
                  Epoch Capabilities Index (ECI), in points. Not a percentage,
                  popularity chart or local quality measurement.
                </span>
                <span className="help-paragraph">
                  Published source identifiers are not gateway aliases. Rankings
                  do not grant model access or prove workload quality. Sample
                  counts are unavailable.
                </span>
              </Help>
            </h2>
          </div>
          <button
            className="identity-button"
            disabled={busy}
            onClick={() => setReload((v) => v + 1)}
          >
            {busy ? "Loading rankings…" : "Reload rankings"}
          </button>
        </div>

        {error?.context === context && <p role="alert">{error.message}</p>}
        {busy && <p role="status">Loading the attributed source snapshot…</p>}
        <ModelRankingsSettings config={config} csrf={csrf} />
        {snapshot && (
          <>
            <div className="model-rankings-provenance">
              <div>
                <h3>Source and method</h3>
                <p>{snapshot.attribution}</p>
                <p>{snapshot.method}</p>
                <p>Window: {snapshot.window} · no gateway usage window.</p>
                <div className="model-rankings-links">
                  <a
                    href={snapshot.source_url}
                    target="_blank"
                    rel="noopener noreferrer"
                  >
                    Epoch methodology
                  </a>
                  <a
                    href={snapshot.data_url}
                    target="_blank"
                    rel="noopener noreferrer"
                  >
                    Published dataset
                  </a>
                  <a
                    href={snapshot.license_url}
                    target="_blank"
                    rel="noopener noreferrer"
                  >
                    {snapshot.license}
                  </a>
                </div>
              </div>
              <div>
                <div className="heading-with-help">
                  <h3>
                    {snapshot.stale ? "Stale source capture" : "Source capture"}
                  </h3>
                  <Help>
                    Fetch freshness is not evaluation recency. Original source
                    dates appear on each row.
                  </Help>
                </div>
                <p>
                  Fetched{" "}
                  <time dateTime={snapshot.fetched_at}>
                    {new Date(snapshot.fetched_at).toLocaleString()}
                  </time>
                </p>

                <details>
                  <summary>Snapshot SHA-256</summary>
                  <code>{snapshot.data_sha256}</code>
                </details>
              </div>
            </div>
            {snapshot.warnings.length > 0 && (
              <div className="model-rankings-warnings">
                <h3>Coverage and limitations</h3>
                <ul>
                  {snapshot.warnings.map((warning, index) => (
                    <li key={index}>{warning.replaceAll("_", " ")}</li>
                  ))}
                </ul>
              </div>
            )}
            <div
              className="model-rankings-filters"
              role="search"
              aria-label="Ranking filters"
            >
              <div>
                <label htmlFor="rankings-search">Search source models</label>
                <input
                  id="rankings-search"
                  type="search"
                  value={query}
                  onChange={(e) => {
                    setQuery(e.target.value);
                    setPage(0);
                  }}
                  placeholder="Name, organization or exact source ID"
                />
              </div>
              <div>
                <label htmlFor="rankings-organization">Organization</label>
                <select
                  id="rankings-organization"
                  value={organization}
                  onChange={(e) => {
                    setOrganization(e.target.value);
                    setPage(0);
                  }}
                >
                  <option value="">All organizations</option>
                  {organizations.map((value) => (
                    <option key={value} value={"org:" + value}>
                      {value}
                    </option>
                  ))}
                  {snapshot.models.some((row) => !row.organization) && (
                    <option value="unknown">Unknown organization</option>
                  )}
                </select>
              </div>
              <button
                className="identity-button"
                onClick={() => {
                  setQuery("");
                  setOrganization("");
                  setPage(0);
                }}
              >
                Clear ranking filters
              </button>
            </div>
            <p className="model-rankings-count" role="status">
              {rows.length} of {snapshot.models.length} source models · original
              ranks preserved
            </p>
            {rows.length ? (
              <div
                className="model-rankings-table"
                role="table"
                aria-label="Epoch ECI rankings"
              >
                <div
                  className="model-rankings-row model-rankings-columns"
                  role="row"
                >
                  <span role="columnheader">Rank</span>
                  <span role="columnheader">Source model</span>
                  <span role="columnheader">ECI points</span>
                  <span role="columnheader">Source date</span>
                </div>
                {rows
                  .slice(shownPage * size, (shownPage + 1) * size)
                  .map((row) => (
                    <div
                      className="model-rankings-row"
                      role="row"
                      key={row.model}
                    >
                      <div role="cell" className="model-rankings-rank">
                        <span className="model-rankings-mobile-label">
                          Source rank
                        </span>
                        #{row.rank}
                      </div>
                      <div role="cell">
                        <strong>{row.name}</strong>
                        <code>{row.model}</code>
                        <small>
                          {row.organization || "Unknown organization"}
                        </small>
                      </div>
                      <div role="cell">
                        <span className="model-rankings-mobile-label">
                          ECI points
                        </span>
                        <strong>{row.score}</strong>
                        <small>
                          {row.ci_low !== undefined
                            ? `Source credible interval ${row.ci_low}–${row.ci_high}`
                            : "Interval unpublished"}
                        </small>
                      </div>
                      <div role="cell">
                        <span className="model-rankings-mobile-label">
                          Source date
                        </span>
                        <time dateTime={row.source_date}>
                          {row.source_date}
                        </time>
                      </div>
                    </div>
                  ))}
              </div>
            ) : (
              <p className="model-rankings-empty">
                {snapshot.models.length
                  ? "No source models match these filters."
                  : "The source snapshot contains no ranked models."}
              </p>
            )}
            <div className="model-rankings-pagination">
              <span>
                Page {shownPage + 1} of {lastPage + 1}
              </span>
              <div>
                <button
                  className="identity-button"
                  disabled={shownPage === 0}
                  onClick={() => setPage(shownPage - 1)}
                >
                  Previous ranking page
                </button>
                <button
                  className="identity-button"
                  disabled={shownPage >= lastPage}
                  onClick={() => setPage(shownPage + 1)}
                >
                  Next ranking page
                </button>
              </div>
            </div>
          </>
        )}
      </section>
    </details>
  );
}
