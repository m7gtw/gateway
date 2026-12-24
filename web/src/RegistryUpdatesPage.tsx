import { Help } from "./Help";
import { docsHref } from "./docsSite.ts";
import { useEffect, useRef, useState } from "react";
import { Boxes, ArrowUpRight, RefreshCw, Rss } from "lucide-react";
import {
  readRegistryList,
  uniqueSourceText,
  type RegistryList,
  type RegistryOffer,
} from "./publicRegistry";
import { PublishedOffer, SourceProvenance } from "./PublicRegistryPage";
import {
  defaultUpdates,
  historyKinds,
  registryUpdatesRoute,
  registryUpdatesURL,
  updatesAPIQuery,
  readRegistryHistory,
  readRegistryLifecycle,
  type UpdatesQuery,
  type UpdatesView,
  type HistoryEvent,
  type HistorySnapshot,
  type LifecycleSnapshot,
} from "./registryHistory";
import "./publicRegistry.css";
import "./registryHistory.css";
const views = {
  history: "Catalog history",
  new: "Added listings",
  declared: "Published deprecations",
  replacement: "Replacements",
} as const;
const human = (value: string) => value.replaceAll("_", " ");
function CatalogLink({ offer }: { offer: RegistryOffer }) {
  const p = new URLSearchParams();
  if (new TextEncoder().encode(offer.model_id).length <= 256)
    p.set("q", offer.model_id);
  return (
    <a href={"/registry" + (p.size ? "?" + p : "")}>
      Search current catalog <ArrowUpRight size={12} />
    </a>
  );
}
function EventCard({ event }: { event: HistoryEvent }) {
  const [open, setOpen] = useState(false);
  return (
    <article
      className="update-event"
      aria-label={"Source event " + event.offer_id}
    >
      <div className="update-event-header">
        <div>
          <div className="heading-with-help">
            <h3>{event.model_id}</h3>
            <Help>
              Catalog commit recording time, not a model launch, release,
              evaluation or provider-effective price date. Additions can be new
              seller entries, aliases or restored listings; removals do not
              prove provider shutdown.
            </Help>
          </div>
          <code>{event.offer_id}</code>
          <p>{event.provider} · original listing identity</p>
        </div>
        <time dateTime={event.source_timestamp} title={event.source_timestamp}>
          {new Date(event.source_timestamp).toLocaleString()}
        </time>
      </div>
      <div className="update-kinds">
        {event.kinds.map((kind) => (
          <span key={kind}>{historyKinds[kind]}</span>
        ))}
      </div>

      <div className="updates-inline-links">
        <a href={event.source_url} target="_blank" rel="noopener noreferrer">
          Original catalog commit <ArrowUpRight size={12} />
        </a>
        <a
          href={registryUpdatesURL({
            ...defaultUpdates(),
            offer_id: event.offer_id,
          })}
        >
          History for this exact listing
        </a>
        <CatalogLink offer={event.after ?? event.before!} />
      </div>
      <details open={open} onToggle={(e) => setOpen(e.currentTarget.open)}>
        <summary>
          Before and after source facts · {event.changed_fields.length} changed
          fields
        </summary>
        {open && (
          <>
            <p>
              Recorded fields: {event.changed_fields.map(human).join(" · ")}.
              Amounts retain their original units and currency. A catalog
              correction is not proof of a provider-announced price change;
              missing fields remain unknown.
            </p>
            <div className="update-snapshots">
              <section>
                <h4>Parent snapshot</h4>
                {event.before ? (
                  <PublishedOffer offer={event.before} />
                ) : (
                  <p>Listing not present in the parent snapshot.</p>
                )}
              </section>
              <section>
                <h4>Commit snapshot</h4>
                {event.after ? (
                  <PublishedOffer offer={event.after} />
                ) : (
                  <p>Listing not present after this catalog commit.</p>
                )}
              </section>
            </div>
            <p>
              <code>Commit {event.commit}</code>
            </p>
            <p>
              <code>First parent {event.parent}</code>
            </p>
            <code>Event {event.id}</code>
          </>
        )}
      </details>
    </article>
  );
}
function HistoryDetails({ data }: { data: HistorySnapshot }) {
  return (
    <section
      className="updates-window"
      aria-label="Original history source window"
    >
      <h2>One explicit window of original commits</h2>
      <p>{data.method}</p>
      <p className="updates-warning">
        Source page {data.window.page} captures up to {data.window.commit_limit}{" "}
        file commits and each first-parent diff. This is a bounded window, not
        complete history. Navigate older source pages separately from event
        pagination. Date range and source counts describe this page before
        filters.
      </p>
      <dl>
        <div>
          <dt>Captured file commits</dt>
          <dd>
            {data.window.commit_count} · source page {data.window.page}
          </dd>
        </div>
        <div>
          <dt>Oldest selected commit recording</dt>
          <dd>{data.window.oldest_timestamp || "No selected commits"}</dd>
        </div>
        <div>
          <dt>Newest selected commit recording</dt>
          <dd>{data.window.newest_timestamp || "No selected commits"}</dd>
        </div>
      </dl>
      <p>
        {data.source.stale ? "Stale source capture" : "Source capture"} ·
        fetched{" "}
        <time dateTime={data.source.fetched_at}>
          {new Date(data.source.fetched_at).toLocaleString()}
        </time>
        . Fetch time is separate from commit and effective lifecycle dates.
      </p>
      <div className="updates-inline-links">
        <a
          href={data.source.source_url}
          target="_blank"
          rel="noopener noreferrer"
        >
          Original file history <ArrowUpRight size={13} />
        </a>
        <a
          href={data.source.license_url}
          target="_blank"
          rel="noopener noreferrer"
        >
          {data.source.license} <ArrowUpRight size={13} />
        </a>
      </div>
      <p>{data.source.attribution}</p>
      <details className="updates-license">
        <summary>Window commits, SHA-256 and license</summary>
        <ul>
          {data.window.commits.map((commit) => (
            <li key={commit}>
              <code>{commit}</code>
            </li>
          ))}
        </ul>
        <code>{data.source.data_sha256}</code>
        <pre>{data.source.license_notice}</pre>
      </details>
      <ul className="updates-caption">
        {uniqueSourceText(data.source.warnings, data.warnings).map(
          (warning, i) => (
            <li key={i}>{human(warning)}</li>
          ),
        )}
      </ul>
    </section>
  );
}
function LifecycleTable({ data }: { data: LifecycleSnapshot }) {
  return (
    <section
      className="lifecycle-panel"
      aria-label="Published source lifecycle listings"
    >
      <h2>Published lifecycle facts, per original listing</h2>
      <p className="updates-warning">
        Statuses compare the published deprecation date with the UTC
        source-capture date ({new Date(data.as_of).toISOString().slice(0, 10)}).
        A passed date is not proof the provider is unavailable. Replacements are
        source recommendations; they never change gateway aliases, routing or
        access.
      </p>
      <div
        className="updates-scroll"
        role="region"
        aria-label="Scrollable published lifecycle listings"
        tabIndex={0}
      >
        <table className="lifecycle-table">
          <thead>
            <tr>
              <th scope="col">Original listing</th>
              <th scope="col">Published effective date</th>
              <th scope="col">Source status</th>
              <th scope="col">Published replacement</th>
              <th scope="col">Source / research</th>
            </tr>
          </thead>
          <tbody>
            {data.rows.map(({ offer, status }) => (
              <tr key={offer.id}>
                <td>
                  <strong>{offer.name || offer.model_id}</strong>
                  <code>{offer.id}</code>
                  <small>
                    {offer.provider} · {offer.mode || "Mode not published"}
                  </small>
                </td>
                <td>
                  <strong>
                    {offer.deprecation_date || "Date not published"}
                  </strong>
                  <small>Effective lifecycle date; not announcement time</small>
                </td>
                <td>
                  <strong>
                    {status === "scheduled"
                      ? "Scheduled date"
                      : status === "effective_date_passed"
                        ? "Published date has passed"
                        : "Effective date unknown"}
                  </strong>
                  <small>
                    As of {data.as_of}; provider health not inferred
                  </small>
                </td>
                <td>
                  <strong>
                    {offer.successor_model || "Replacement not published"}
                  </strong>
                  <small>
                    No inferred equivalent model or automatic migration
                  </small>
                </td>
                <td>
                  {offer.deprecation_url && (
                    <a
                      href={offer.deprecation_url}
                      target="_blank"
                      rel="noopener noreferrer"
                    >
                      Original notice <ArrowUpRight size={12} />
                    </a>
                  )}
                  <div className="updates-inline-links">
                    <CatalogLink offer={offer} />
                    {data.history_enabled && (
                      <a
                        href={registryUpdatesURL({
                          ...defaultUpdates(),
                          offer_id: offer.id,
                        })}
                      >
                        Exact listing history
                      </a>
                    )}
                  </div>
                  <small>
                    {offer.release_date
                      ? `Published model release date: ${offer.release_date}`
                      : "Model release date not published"}
                  </small>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {!data.rows.length && (
        <p className="registry-empty">
          No published lifecycle listings match these exact source filters.
          Missing dates or replacements were not inferred.
        </p>
      )}
      <SourceProvenance snapshot={data} />
    </section>
  );
}
export function RegistryUpdatesPage() {
  const initial = registryUpdatesRoute(
      window.location.pathname,
      window.location.search,
    ),
    [location, setLocation] = useState(
      () => window.location.pathname + window.location.search,
    ),
    [revision, setRevision] = useState(0),
    [draft, setDraft] = useState<UpdatesQuery>(() =>
      initial.valid ? initial.query : defaultUpdates(),
    ),
    [meta, setMeta] = useState<RegistryList | null>(null),
    [metaError, setMetaError] = useState(""),
    [result, setResult] = useState<{
      key: string;
      history?: HistorySnapshot;
      lifecycle?: LifecycleSnapshot;
    } | null>(null),
    [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const route = registryUpdatesRoute(
      window.location.pathname,
      window.location.search,
    ),
    key = location + ":" + revision,
    current = useRef(key),
    abort = useRef<AbortController | undefined>(undefined);
  current.current = key;
  useEffect(() => {
    const listener = () => {
      const next = registryUpdatesRoute(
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
      .then((data) => {
        if (c.signal.aborted) return;
        setMeta(data);
        const enabled = ["history", "new"].includes(route.query.view)
          ? data.history_enabled
          : data.lifecycle_enabled;
        if (enabled !== true) {
          abort.current?.abort();
          setResult(null);
          setBusy(false);
        }
      })
      .catch(() => {
        if (!c.signal.aborted)
          setMetaError(
            "Public availability could not be refreshed. Each source endpoint still enforces its own flags.",
          );
      });
    return () => c.abort();
  }, [route.valid, revision]);
  const matches =
      route.valid && JSON.stringify(route.query) === JSON.stringify(draft),
    enabled = meta
      ? (route.valid && ["history", "new"].includes(route.query.view)
          ? meta.history_enabled
          : meta.lifecycle_enabled) === true
      : null;
  useEffect(() => {
    abort.current?.abort();
    setResult(null);
    setError("");
    if (!route.valid || !matches || enabled === false) {
      setBusy(false);
      return;
    }
    const captured = route.query,
      c = new AbortController();
    abort.current = c;
    setBusy(true);
    fetch(updatesAPIQuery(captured), {
      credentials: "omit",
      cache: "no-store",
      signal: c.signal,
      headers: { Accept: "application/json" },
    })
      .then(async (r) => {
        if (!r.ok) throw { status: r.status };
        const raw = await r.json();
        return ["history", "new"].includes(captured.view)
          ? { key, history: readRegistryHistory(raw, captured) }
          : { key, lifecycle: readRegistryLifecycle(raw, captured) };
      })
      .then((data) => {
        if (!c.signal.aborted && current.current === key) setResult(data);
      })
      .catch((e) => {
        if (c.signal.aborted || current.current !== key) return;
        setError(
          e?.status === 404
            ? "This source history or lifecycle feature is disabled or unavailable."
            : "The original source window could not be verified. No missing events, dates or zero prices were fabricated.",
        );
      })
      .finally(() => {
        if (!c.signal.aborted && current.current === key) setBusy(false);
      });
    return () => c.abort();
  }, [key, matches, enabled === false]);
  function navigate(query: UpdatesQuery) {
    try {
      const url = registryUpdatesURL(query);
      window.history.pushState({}, "", url);
      setDraft(query);
      setLocation(window.location.pathname + window.location.search);
      setRevision((v) => v + 1);
    } catch (e) {
      setError((e as Error).message);
    }
  }
  function edit(patch: Partial<UpdatesQuery>) {
    abort.current?.abort();
    setResult(null);
    setBusy(false);
    setError("");
    setDraft((v) => ({ ...v, ...patch, offset: 0 }));
  }
  const view =
      result?.key === key && matches && enabled !== false ? result : null,
    history = view?.history,
    lifecycle = view?.lifecycle,
    total = history?.total ?? lifecycle?.total ?? 0,
    offset = history?.offset ?? lifecycle?.offset ?? 0,
    rows = history?.events.length ?? lifecycle?.rows.length ?? 0,
    rss =
      (history?.rss_enabled ?? lifecycle?.rss_enabled ?? meta?.rss_enabled) ===
      true;
  let rssURL: string | null = null;
  try {
    if (rss) rssURL = updatesAPIQuery(draft, true);
  } catch {
    /* An unapplied invalid draft cannot create a feed link. */
  }
  return (
    <main className="public-registry registry-updates-page">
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
          <a href="/registry">Models</a>
          {meta?.providers_enabled && (
            <a href="/registry/providers">Providers</a>
          )}
          {meta?.compare_enabled && <a href="/registry/compare">Compare</a>}
          {meta?.cost_comparison_enabled && (
            <a href="/registry/calculator">Calculator</a>
          )}
          {(meta?.coding_benchmarks_enabled ||
            meta?.value_benchmarks_enabled) && (
            <a href="/registry/benchmarks">Benchmarks</a>
          )}
          <a href="/registry/updates" className="registry-nav-active">
            Updates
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
      <section className="updates-heading">
        <div className="registry-kicker">PUBLIC SOURCE / CHANGE DISCOVERY</div>
        <div className="heading-with-help">
          <h1>Follow the source changes.</h1>
          <Help>
            Original commit diffs, published lifecycle dates and replacement
            notices. Every listing keeps its identity; a catalog recording never
            becomes an invented release date or a routing change.
          </Help>
        </div>
      </section>
      {!route.valid ? (
        <section className="registry-empty" role="alert">
          <h2>That updates URL is not valid.</h2>
          <a href="/registry/updates">Browse source updates</a>
        </section>
      ) : (
        <>
          <section className="updates-panel" aria-label="Source change filters">
            <div className="updates-tabs" aria-label="Source update views">
              {Object.entries(views).map(([name, label]) => (
                <button
                  key={name}
                  type="button"
                  className="registry-button subtle"
                  aria-pressed={draft.view === name}
                  disabled={
                    meta !== null &&
                    (["history", "new"].includes(name)
                      ? meta.history_enabled
                      : meta.lifecycle_enabled) !== true
                  }
                  onClick={() =>
                    navigate({
                      ...draft,
                      view: name as UpdatesView,
                      kind: "all",
                      page: 1,
                      offset: 0,
                    })
                  }
                >
                  {label}
                </button>
              ))}
            </div>
            <form
              onSubmit={(e) => {
                e.preventDefault();
                navigate({ ...draft, offset: 0 });
              }}
            >
              <div className="updates-form">
                <label>
                  Search original source changes
                  <input
                    value={draft.q}
                    onChange={(e) => edit({ q: e.target.value })}
                  />
                </label>
                <label>
                  Exact provider ID
                  <input
                    value={draft.provider}
                    onChange={(e) => edit({ provider: e.target.value })}
                  />
                </label>
                <label>
                  Exact original offer ID
                  <input
                    value={draft.offer_id}
                    onChange={(e) => edit({ offer_id: e.target.value })}
                  />
                </label>
                <label>
                  Exact published model label
                  <input
                    value={draft.model_id}
                    onChange={(e) => edit({ model_id: e.target.value })}
                  />
                </label>
                {draft.view === "history" && (
                  <label>
                    Change category
                    <select
                      value={draft.kind}
                      onChange={(e) =>
                        edit({ kind: e.target.value as UpdatesQuery["kind"] })
                      }
                    >
                      {Object.entries(historyKinds).map(([id, label]) => (
                        <option value={id} key={id}>
                          {label}
                        </option>
                      ))}
                    </select>
                  </label>
                )}
                {["history", "new"].includes(draft.view) && (
                  <label>
                    Original source page
                    <input
                      inputMode="numeric"
                      value={draft.page}
                      onChange={(e) => edit({ page: Number(e.target.value) })}
                    />
                  </label>
                )}
              </div>
              <div className="updates-actions">
                <button
                  className="registry-button"
                  type="submit"
                  disabled={busy}
                >
                  Apply source filters
                </button>
                <button
                  type="button"
                  className="registry-button subtle"
                  onClick={() => navigate({ ...draft, offset: 0 })}
                >
                  <RefreshCw size={14} />
                  Refresh source capture
                </button>
                <button
                  type="button"
                  className="registry-button subtle"
                  onClick={() =>
                    navigate({ ...defaultUpdates(), view: draft.view })
                  }
                >
                  Clear source filters
                </button>
                {rssURL && (
                  <a className="registry-button subtle" href={rssURL}>
                    <Rss size={14} />
                    Subscribe to selected source RSS
                  </a>
                )}
              </div>
            </form>
            <p className="updates-caption">
              {["history", "new"].includes(draft.view)
                ? "Source page and event pagination are separate. Added listings mean additions recorded in this source window, which can include aliases, seller listings and restored entries."
                : "Lifecycle facts come from the current published source snapshot. They do not require a historical fetch or certify provider availability."}{" "}
              Provider/model history filters match either the parent or commit
              snapshot, preserving identity changes.
            </p>
            {rss && (
              <p className="updates-caption">
                RSS follows the selected source page and filters, with stable
                original-event identifiers. It is a public reader subscription,
                not an outbound notification service.
              </p>
            )}
            {metaError && <p role="status">{metaError}</p>}
          </section>
          {enabled === false && (
            <section className="registry-empty" role="alert">
              <h2>This source update view is not enabled.</h2>
              <p>
                History and current lifecycle have separate operational flags.
              </p>
            </section>
          )}
          {busy && (
            <p className="registry-empty" role="status">
              Reading original source changes…
            </p>
          )}
          {error && (
            <p className="updates-error" role="alert">
              {error}
            </p>
          )}
          {history && (
            <>
              <HistoryDetails data={history} />
              <section aria-label="Original source change events">
                {history.events.map((event) => (
                  <EventCard key={event.id} event={event} />
                ))}
                {!history.events.length && (
                  <p className="registry-empty">
                    No source events match these filters in the selected commit
                    page. Older source pages may contain other events.
                  </p>
                )}
              </section>
              <div className="updates-pagination">
                <button
                  className="registry-button subtle"
                  disabled={history.window.page <= 1}
                  onClick={() =>
                    navigate({
                      ...draft,
                      page: history.window.page - 1,
                      offset: 0,
                    })
                  }
                >
                  Newer source commits
                </button>
                <span>
                  Original source page {history.window.page} ·{" "}
                  {history.window.commit_count} selected commits
                </span>
                <button
                  className="registry-button subtle"
                  disabled={
                    !history.window.has_more || history.window.page >= 1000
                  }
                  onClick={() =>
                    navigate({
                      ...draft,
                      page: history.window.page + 1,
                      offset: 0,
                    })
                  }
                >
                  Older source commits
                </button>
              </div>
            </>
          )}
          {lifecycle && <LifecycleTable data={lifecycle} />}
          <>
            {view && (
              <div className="updates-pagination">
                <button
                  className="registry-button subtle"
                  disabled={!offset}
                  onClick={() =>
                    navigate({ ...draft, offset: Math.max(0, offset - 50) })
                  }
                >
                  Previous result listings
                </button>
                <span>
                  {rows ? offset + 1 : 0}–{offset + rows} of {total}{" "}
                  {history
                    ? "events in this source page"
                    : "published lifecycle listings"}
                </span>
                <button
                  className="registry-button subtle"
                  disabled={offset + 50 >= total || offset + 50 > 10000}
                  onClick={() => navigate({ ...draft, offset: offset + 50 })}
                >
                  Next result listings
                </button>
              </div>
            )}
          </>
        </>
      )}
    </main>
  );
}
