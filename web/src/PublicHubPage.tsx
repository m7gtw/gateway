import { useEffect, useMemo, useState } from "react";
import { Boxes, RefreshCw, Search, ShieldCheck } from "lucide-react";
import {
  filterPublicHub,
  readPublicHub,
  type PublicHubModel,
} from "./publicModelHub";
import "./publicModelHub.css";
import {
  filterHubItems,
  hubKinds,
  readHubListing,
  type HubListingKind,
  type PublicHubItem,
} from "./publicHubListings";
import { PublicHubListingCards } from "./PublicHubListingCards";

type HubTab = "models" | HubListingKind;
type KindState = { items: PublicHubItem[] } | { error: string };

// Each kind has its own disclosure flag: a 404 (or a non-JSON answer) hides
// its tab; a malformed JSON body shows the kind as unavailable instead.
function useHubKinds() {
  const [kinds, setKinds] = useState<
    Partial<Record<HubListingKind, KindState>>
  >({});
  useEffect(() => {
    const abort = new AbortController();
    for (const { kind, path } of hubKinds)
      void fetch(path, {
        signal: abort.signal,
        credentials: "omit",
        cache: "no-store",
        headers: { Accept: "application/json" },
      })
        .then(async (response) => {
          if (!response.ok) return;
          const body = await response.json().catch(() => undefined);
          if (body === undefined || abort.signal.aborted) return;
          let state: KindState;
          try {
            state = { items: readHubListing(kind, body) };
          } catch {
            state = { error: "This listing is unavailable. Try again later." };
          }
          setKinds((current) => ({ ...current, [kind]: state }));
        })
        .catch(() => undefined);
    return () => abort.abort();
  }, []);
  return kinds;
}

function HubKindPanel({
  kind,
  label,
  state,
}: {
  kind: HubListingKind;
  label: string;
  state: KindState;
}) {
  const [query, setQuery] = useState("");
  const noun = label.replace(/^[A-Z][a-z]/, (m) => m.toLowerCase());
  if ("error" in state)
    return (
      <div className="public-hub-empty" role="alert">
        <h2>Listing unavailable</h2>
        <p>{state.error}</p>
      </div>
    );
  const visible = filterHubItems(state.items, query);
  return (
    <>
      <div className="public-hub-toolbar">
        <label className="public-hub-search">
          <Search size={17} />
          <span className="sr-only">Search published {noun}</span>
          <input
            aria-label={`Search published ${noun}`}
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            placeholder="Search name, description or tag"
          />
        </label>
      </div>
      <div role="status" aria-live="polite" className="public-hub-count">
        {`${visible.length} published ${noun}`}
      </div>
      {!state.items.length ? (
        <div className="public-hub-empty">
          <h2>No {noun} published yet</h2>
          <p>
            The operator has not shared any. Private inventory remains private.
          </p>
        </div>
      ) : !visible.length ? (
        <div className="public-hub-empty">
          <h2>No matching published {noun}</h2>
          <p>Try a different search.</p>
        </div>
      ) : (
        <PublicHubListingCards kind={kind} items={visible} />
      )}
    </>
  );
}

export function PublicHubPage() {
  const [tab, setTab] = useState<HubTab>("models");
  const kinds = useHubKinds();
  const tabs = hubKinds.filter(({ kind }) => kinds[kind]);
  const [models, setModels] = useState<PublicHubModel[] | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(true);
  const [revision, setRevision] = useState(0);
  const [query, setQuery] = useState("");
  const [capability, setCapability] = useState("");
  useEffect(() => {
    const abort = new AbortController();
    setModels(null);
    setError("");
    setBusy(true);
    void fetch("/v1/hub/models", {
      signal: abort.signal,
      credentials: "omit",
      cache: "no-store",
      headers: { Accept: "application/json" },
    })
      .then(async (response) => {
        if (!response.ok)
          throw new Error(
            response.status === 404
              ? "This public model hub is disabled."
              : "The public model hub is unavailable. Try again later.",
          );
        return readPublicHub(await response.json());
      })
      .then((data) => {
        if (!abort.signal.aborted) setModels(data);
      })
      .catch((reason) => {
        if (!abort.signal.aborted)
          setError(
            reason instanceof Error && reason.message.startsWith("This public")
              ? reason.message
              : "The public model hub is unavailable. Try again later.",
          );
      })
      .finally(() => {
        if (!abort.signal.aborted) setBusy(false);
      });
    return () => abort.abort();
  }, [revision]);
  const capabilities = useMemo(
    () =>
      [
        ...new Set((models || []).flatMap((model) => model.capabilities)),
      ].sort(),
    [models],
  );
  const visible = filterPublicHub(models || [], query, capability);
  function reload() {
    setModels(null);
    setRevision((value) => value + 1);
  }
  return (
    <main className="public-model-hub">
      <header className="public-hub-header">
        <a
          className="public-hub-brand"
          href="/hub"
          aria-label="Public model hub"
        >
          <Boxes size={22} />
          <span>
            m7gtw <small>MODEL HUB</small>
          </span>
        </a>
        <span className="public-hub-disclosure">
          <ShieldCheck size={16} /> Published metadata only
        </span>
      </header>
      <section className="public-hub-intro">
        <div className="eyebrow violet">
          {tab === "models"
            ? "DISCOVER / AVAILABLE MODELS"
            : `DISCOVER / ${hubKinds.find((k) => k.kind === tab)?.label.toUpperCase()}`}
        </div>
        <h1>
          {tab === "models"
            ? "Find your next model."
            : `Find ${hubKinds.find((k) => k.kind === tab)?.label}.`}
        </h1>
        <p>
          Explore what this gateway&apos;s operator explicitly shared.
          Publication does not grant access: requests still require an
          authorized key, scope, team access and applicable plan rights.
        </p>
      </section>
      {!!tabs.length && (
        <nav
          className="public-hub-tabs"
          role="tablist"
          aria-label="Hub sections"
        >
          {[{ kind: "models" as HubTab, label: "Models" }, ...tabs].map(
            ({ kind, label }) => (
              <button
                key={kind}
                type="button"
                role="tab"
                aria-selected={tab === kind}
                onClick={() => setTab(kind)}
              >
                {label}
              </button>
            ),
          )}
        </nav>
      )}
      {tab !== "models" && kinds[tab] && (
        <section
          className="public-hub-content"
          aria-label={`Published ${hubKinds.find((k) => k.kind === tab)?.label}`}
        >
          <HubKindPanel
            key={tab}
            kind={tab}
            label={hubKinds.find((k) => k.kind === tab)?.label || ""}
            state={kinds[tab]}
          />
        </section>
      )}
      <section
        hidden={tab !== "models"}
        className="public-hub-content"
        aria-label="Published model catalog"
      >
        <div className="public-hub-toolbar">
          <label className="public-hub-search">
            <Search size={17} />
            <span className="sr-only">Search published models</span>
            <input
              aria-label="Search published models"
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              placeholder="Search model, description or tag"
            />
          </label>
          <select
            aria-label="Published capability"
            value={capability}
            onChange={(event) => setCapability(event.target.value)}
          >
            <option value="">All capabilities</option>
            {capabilities.map((value) => (
              <option key={value} value={value}>
                {value.replaceAll("_", " ")}
              </option>
            ))}
          </select>
          <button
            type="button"
            className="identity-button"
            disabled={busy}
            onClick={reload}
          >
            <RefreshCw size={15} /> Reload
          </button>
        </div>
        <div role="status" aria-live="polite" className="public-hub-count">
          {busy
            ? "Loading published models…"
            : error
              ? "Catalog unavailable"
              : `${visible.length} published ${visible.length === 1 ? "model" : "models"}`}
        </div>
        {error ? (
          <div className="public-hub-empty" role="alert">
            <h2>Catalog unavailable</h2>
            <p>{error}</p>
          </div>
        ) : busy ? null : !models?.length ? (
          <div className="public-hub-empty">
            <Boxes size={30} />
            <h2>No models published yet</h2>
            <p>
              The operator has not shared any enabled models. Private inventory
              remains private.
            </p>
          </div>
        ) : !visible.length ? (
          <div className="public-hub-empty">
            <h2>No matching published models</h2>
            <p>Try a different search or capability.</p>
          </div>
        ) : (
          <div className="public-hub-grid">
            {visible.map((model) => (
              <article className="public-hub-card" key={model.id}>
                <div className="public-hub-card-heading">
                  <span className="public-hub-model-icon">
                    <Boxes size={21} />
                  </span>
                  <span className="public-hub-published">Published</span>
                </div>
                <h2>{model.title || model.id}</h2>
                <code className="public-hub-model-id">{model.id}</code>
                {model.description && <p>{model.description}</p>}
                <div className="public-hub-capabilities">
                  {model.capabilities.map((value) => (
                    <span key={value}>{value.replaceAll("_", " ")}</span>
                  ))}
                </div>
                {!!model.tags.length && (
                  <div className="public-hub-tags" aria-label="Published tags">
                    {model.tags.map((tag) => (
                      <span key={tag}>{tag}</span>
                    ))}
                  </div>
                )}
              </article>
            ))}
          </div>
        )}
      </section>
      <footer className="public-hub-footer">
        Model availability and authorization are checked when you make a
        request. This page contains no provider credentials, server addresses,
        team grants or routing configuration.
      </footer>
    </main>
  );
}
