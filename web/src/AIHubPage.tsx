import { useRecordColumns } from "./DataResourceList";
import { RowMenu } from "./RowMenu";
import { DataList } from "./DataList";
import { PageTitle } from "./PageTitle";
import { Help } from "./Help";
import { useCallback, useEffect, useRef, useState } from "react";
import { Copy, ExternalLink } from "lucide-react";
import { api, can, type Config } from "./api";
import {
  hubKinds,
  defaultHubCachePolicy,
  effectiveHubCachePolicy,
  readHubCachePolicy,
  type HubCachePolicy,
  readHubListing,
  toggleHubListing,
  type HubListingKind,
  type HubListings,
  type PublicHubItem,
} from "./publicHubListings";
import { readPublicHub, type PublicHubModel } from "./publicModelHub";
import { PublicHubListingCards } from "./PublicHubListingCards";
import "./publicModelHub.css";

type Candidate = { id: string; name: string; status: string };
type HubView = {
  version: number;
  source: "default" | "yaml" | "console";
  listings: HubListings;
  cache_defaults?: HubCachePolicy;
  features: Record<HubListingKind, boolean>;
  candidates: Record<HubListingKind, Candidate[]>;
  candidate_notes?: Partial<
    Record<
      HubListingKind,
      { reason: string; total: number; truncated: boolean }
    >
  >;
  preview: Record<HubListingKind, PublicHubItem[]>;
};
type Tab = "models" | HubListingKind;

function readView(value: unknown): HubView {
  const v = value as HubView;
  if (
    !v ||
    typeof v.version !== "number" ||
    !["default", "yaml", "console"].includes(v.source) ||
    !v.listings ||
    !v.features ||
    !v.candidates ||
    !v.preview
  )
    throw new Error("Unexpected AI hub response");
  // The preview passes the same allowlist reader as the public page.
  const preview = {} as HubView["preview"];
  for (const { kind } of hubKinds)
    preview[kind] = readHubListing(kind, { data: v.preview[kind] || [] });
  const defaults = v.cache_defaults
    ? readHubCachePolicy(v.cache_defaults)
    : defaultHubCachePolicy;
  if (v.listings.cache !== undefined) {
    if (
      !v.listings.cache ||
      typeof v.listings.cache !== "object" ||
      Array.isArray(v.listings.cache)
    )
      throw new Error("Unexpected public hub cache policy");
    readHubCachePolicy({ ...defaults, ...v.listings.cache });
  }
  return { ...v, preview };
}

const sourceLabel = {
  default: "Default (nothing listed)",
  yaml: "From YAML",
  console: "Console override",
};

export function AIHubPage({ config, csrf }: { config: Config; csrf: string }) {
  const writable =
    can(config, "models:manage") &&
    ["admin", "operator"].includes(config.admin_role);
  const allowed =
    ["admin", "viewer", "operator"].includes(config.admin_role) &&
    can(config, "config:read") &&
    !!config.features.public_model_hub;
  const authority = JSON.stringify([
    csrf,
    config.admin_user_id,
    config.admin_role,
    config.permissions,
    allowed,
  ]);
  const current = useRef(authority);
  current.current = authority;
  const [viewState, setView] = useState<{
    context: string;
    value: HubView;
  } | null>(null);
  const [modelState, setModels] = useState<{
    context: string;
    value: PublicHubModel[];
  } | null>(null);
  const view =
    allowed && viewState?.context === authority ? viewState.value : null;
  const models =
    allowed && modelState?.context === authority ? modelState.value : null;
  const [tab, setTab] = useState<Tab>("models");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const abort = useRef<AbortController | null>(null);
  const mutation = useRef<AbortController | null>(null);
  const load = useCallback(
    (clearError = true) => {
      abort.current?.abort();
      if (!allowed) {
        setView(null);
        setModels(null);
        return;
      }
      const controller = new AbortController();
      abort.current = controller;
      if (clearError) setError("");
      api<unknown>("/hub/listings", { signal: controller.signal })
        .then((value) => {
          if (!controller.signal.aborted && current.current === authority)
            setView({ context: authority, value: readView(value) });
        })
        .catch((reason) => {
          if (!controller.signal.aborted && current.current === authority)
            setError(
              reason instanceof Error
                ? reason.message
                : "The AI hub settings are unavailable.",
            );
        });
      void fetch("/v1/hub/models", {
        signal: controller.signal,
        credentials: "omit",
        cache: "no-store",
        headers: { Accept: "application/json" },
      })
        .then(async (response) =>
          response.ok ? readPublicHub(await response.json()) : [],
        )
        .then((data) => {
          if (!controller.signal.aborted && current.current === authority)
            setModels({ context: authority, value: data });
        })
        .catch(() => {
          if (!controller.signal.aborted && current.current === authority)
            setModels({ context: authority, value: [] });
        });
    },
    [authority, allowed],
  );
  useEffect(() => {
    setBusy(false);
    setError("");
    setNotice("");
    load();
    return () => {
      abort.current?.abort();
      mutation.current?.abort();
    };
  }, [load, config.version]);

  async function save(next: HubListings | null, message: string) {
    if (!view || !writable || !allowed || busy) return false;
    const context = authority;
    mutation.current?.abort();
    const controller = new AbortController();
    mutation.current = controller;
    setBusy(true);
    setError("");
    setNotice("");
    let accepted = false;
    try {
      await api(
        "/hub/listings",
        {
          method: next ? "PUT" : "DELETE",
          signal: controller.signal,
          body: JSON.stringify(
            next
              ? { version: view.version, listings: next }
              : { version: view.version },
          ),
        },
        csrf,
      );
      if (controller.signal.aborted || current.current !== context)
        return false;
      accepted = true;
      setNotice(message);
    } catch (reason) {
      if (controller.signal.aborted || current.current !== context)
        return false;
      setError(
        (reason as { status?: number }).status === 409
          ? "Configuration changed elsewhere. The latest state was reloaded; review it and try again."
          : reason instanceof Error
            ? reason.message
            : "The hub listing could not be saved.",
      );
    } finally {
      if (!controller.signal.aborted && current.current === context) {
        setBusy(false);
        load(false);
      }
    }
    return accepted;
  }

  const hubURL = `${window.location.origin}/hub`;
  const viewer = config.admin_user_id || config.admin_role;
  const modelColumns = useRecordColumns(viewer, "hub-models", [
    "Capabilities",
    "Status",
  ]);
  const tabs: { id: Tab; label: string }[] = [
    { id: "models", label: "Models" },
    ...hubKinds.map(({ kind, label }) => ({ id: kind as Tab, label })),
  ];
  return (
    <>
      <div className="page-heading">
        <PageTitle title="AI hub">
          Choose which models, MCP servers, agents and skills appear on the
          public hub. Listing is discovery only: access still needs an
          authorized key, scope and team grant. Publish a model from its Public
          hub fields in the Model catalog.
        </PageTitle>
        <a
          className="identity-button primary"
          href="/hub"
          target="_blank"
          rel="noopener noreferrer"
        >
          <ExternalLink size={15} /> Open public hub
        </a>
      </div>
      <div className="page-tabs" role="tablist" aria-label="AI hub sections">
        {tabs.map((t) => (
          <button
            key={t.id}
            role="tab"
            aria-selected={tab === t.id}
            className={tab === t.id ? "active" : ""}
            onClick={() => setTab(t.id)}
          >
            {t.label}
          </button>
        ))}
      </div>
      {error && (
        <div className="error-banner" role="alert">
          {error}
        </div>
      )}
      {notice && (
        <div className="ai-hub-notice" role="status">
          {notice}
        </div>
      )}
      {tab === "models" ? (
        <section aria-label="Published models" data-records>
          {models?.length ? (
            <>
              <div className="list-toolbar">{modelColumns.menu}</div>
              <DataList
                label="Models"
                columns={[
                  { label: "Model", width: "2.5fr" },
                  { label: "Capabilities", width: "1.5fr" },
                  { label: "Status", width: "7rem" },
                ].filter((column) => modelColumns.visible(column.label))}
              >
                {models.map((m) => (
                  <div className="identity-row" key={m.id}>
                    <div>
                      <strong title={m.id}>{m.title || m.id}</strong>
                      <small>
                        {m.id}
                        {m.description ? ` · ${m.description}` : ""}
                      </small>
                    </div>
                    {modelColumns.visible("Capabilities") && (
                      <span>
                        {m.capabilities
                          .map((value) => value.replaceAll("_", " "))
                          .join(", ")}
                      </span>
                    )}
                    {modelColumns.visible("Status") && (
                      <span className="status-on">Published</span>
                    )}
                  </div>
                ))}
              </DataList>
            </>
          ) : (
            <div className="panel list-empty">
              {models ? "No published models." : "Loading models…"}
            </div>
          )}
        </section>
      ) : view ? (
        <KindPanel
          key={tab}
          viewer={viewer}
          kind={tab}
          view={view}
          writable={writable}
          busy={busy}
          onToggle={(id, published) =>
            void save(
              toggleHubListing(view.listings, tab, id, published),
              `${id} ${published ? "published to" : "removed from"} the hub.`,
            )
          }
          onRevert={() => void save(null, "Hub listings reverted to YAML.")}
        />
      ) : (
        !error && <div className="panel ai-hub-panel">Loading…</div>
      )}
      <details className="feature-group">
        <summary>Hub settings and links</summary>
        <div className="identity-actions ai-hub-tools">
          {view && (
            <span className="count-pill">{sourceLabel[view.source]}</span>
          )}
          <button
            type="button"
            className="identity-button"
            onClick={() =>
              void navigator.clipboard?.writeText(hubURL).then(
                () => setNotice("Public hub URL copied."),
                () => setNotice(hubURL),
              )
            }
          >
            <Copy size={15} /> Copy URL
          </button>
        </div>
        {view && (
          <HubCacheEditor
            key={authority}
            policy={effectiveHubCachePolicy(
              view.listings.cache,
              view.cache_defaults ?? defaultHubCachePolicy,
            )}
            source={view.listings.cache ? sourceLabel[view.source] : "Default"}
            declared={view.listings.cache}
            writable={writable}
            busy={busy}
            onSave={(cache) =>
              save(
                { ...view.listings, cache },
                "Skill listing cache policy saved.",
              )
            }
          />
        )}
      </details>
    </>
  );
}

function KindPanel({
  kind,
  viewer,
  view,
  writable,
  busy,
  onToggle,
  onRevert,
}: {
  kind: HubListingKind;
  viewer: string;
  view: HubView;
  writable: boolean;
  busy: boolean;
  onToggle: (id: string, published: boolean) => void;
  onRevert: () => void;
}) {
  const label = hubKinds.find((k) => k.kind === kind)?.label || kind;
  const listed = new Map(view.listings[kind].map((l) => [l.id, l]));
  const shown = new Set(view.preview[kind].map((item) => item.id));
  const rows: Candidate[] = [...view.candidates[kind]];
  for (const l of view.listings[kind])
    if (!rows.some((r) => r.id === l.id))
      rows.push({ id: l.id, name: l.title || l.id, status: "missing" });
  rows.sort((a, b) => a.id.localeCompare(b.id));
  const columns = useRecordColumns(viewer, `hub-${kind}`, [
    "Registry",
    "Public hub",
  ]);
  const reason = (row: Candidate) => {
    if (!listed.get(row.id)?.published) return "Private";
    if (!view.features[kind]) return "Published; flag off, not listed";
    if (shown.has(row.id)) return "Listed publicly";
    if (row.status === "missing") return "Published; not in the registry";
    if (row.status === "disabled") return "Published; disabled in the registry";
    if (row.status === "not_executable")
      return "Published; no MCP execution trust, not listed";
    if (kind === "skills") return "Published; needs a published revision";
    return "Published; not listed";
  };
  return (
    <section
      className="panel ai-hub-panel"
      aria-label={`${label} publication`}
      data-records
    >
      <div className="panel-head">
        <div className="heading-with-help">
          <h2>{label}</h2>
          {!view.features[kind] && (
            <Help label={`About ${label} publication`}>
              The <code>{`public_hub_${kind}`}</code> flag is off. Publication
              choices are retained until the flag is enabled.
            </Help>
          )}
        </div>
        <span className={view.features[kind] ? "status-on" : "status-off"}>
          {view.features[kind] ? "Public listing on" : "Public listing off"}
        </span>
      </div>
      {view.candidate_notes?.[kind]?.reason ===
        "skills_unreadable_for_role" && (
        <p className="ai-hub-hint" role="note">
          Your role cannot read the skill registry, so its skills are not listed
          here. Published listings below still apply.
        </p>
      )}
      {view.candidate_notes?.[kind]?.reason === "skills_unavailable" && (
        <p className="ai-hub-hint" role="note">
          The skill registry is unavailable right now.
        </p>
      )}
      {view.candidate_notes?.[kind]?.truncated && (
        <p className="ai-hub-hint" role="note">
          Showing the first {view.candidates[kind].length} of{" "}
          {view.candidate_notes[kind]?.total} {label.toLowerCase()}.
        </p>
      )}
      {!rows.length ? (
        <div className="list-empty">
          No {label.toLowerCase()} in the registry.
        </div>
      ) : (
        <>
          <div className="list-toolbar">{columns.menu}</div>
          <DataList
            label={`${label} listings`}
            columns={[
              { label, width: "1.8fr" },
              { label: "Registry", width: "0.8fr" },
              { label: "Public hub", width: "1.3fr" },
              { label: "", width: "6rem" },
            ].filter((column) => columns.visible(column.label))}
          >
            {rows.map((row) => {
              const published = !!listed.get(row.id)?.published;
              return (
                <div className="identity-row" key={row.id}>
                  <div>
                    <strong>{row.name || row.id}</strong>
                    <small>{row.id}</small>
                  </div>
                  {columns.visible("Registry") && (
                    <span>
                      <span
                        className={
                          row.status === "active" || row.status === "published"
                            ? "status-on"
                            : "status-off"
                        }
                      >
                        {row.status}
                      </span>
                    </span>
                  )}
                  {columns.visible("Public hub") && <span>{reason(row)}</span>}
                  <div>
                    {writable && (
                      <RowMenu label={`Manage ${row.id}`}>
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => onToggle(row.id, !published)}
                        >
                          {published ? "Unpublish" : "Publish"}
                        </button>
                      </RowMenu>
                    )}
                  </div>
                </div>
              );
            })}
          </DataList>
        </>
      )}
      <details className="feature-group">
        <summary>Public preview</summary>
        {view.preview[kind].length ? (
          <div className="ai-hub-preview">
            <PublicHubListingCards kind={kind} items={view.preview[kind]} />
          </div>
        ) : (
          <div className="list-empty">
            Nothing of this kind is public right now.
          </div>
        )}
      </details>
      {view.source === "console" && writable && (
        <details className="feature-group">
          <summary>Publication source</summary>
          <button
            type="button"
            className="identity-button"
            disabled={busy}
            onClick={onRevert}
          >
            Revert to YAML
          </button>
        </details>
      )}
    </section>
  );
}

function HubCacheEditor({
  policy,
  source,
  declared,
  writable,
  busy,
  onSave,
}: {
  policy: HubCachePolicy;
  source: string;
  declared?: Partial<HubCachePolicy>;
  writable: boolean;
  busy: boolean;
  onSave: (policy: HubCachePolicy) => Promise<boolean | undefined>;
}) {
  const [draft, setDraft] = useState<HubCachePolicy>(policy);
  const [dirty, setDirty] = useState(false);
  useEffect(() => {
    if (!dirty) setDraft(policy);
  }, [policy.ttl, policy.error_ttl, policy.read_timeout, dirty]);
  return (
    <section
      className="panel ai-hub-panel ai-hub-cache"
      aria-label="Skill listing cache policy"
    >
      <div className="panel-head">
        <h2 aria-label="Skill listing cache">
          Skill listing cache
          <Help>
            Per-replica cache for anonymous discovery. Applies to new reads
            without restart. Publication controls and authenticated access
            remain separate.
          </Help>
        </h2>
        <span className="count-pill">{source}</span>
      </div>

      <form
        onSubmit={async (event) => {
          event.preventDefault();
          if (writable && !busy && (await onSave(draft))) setDirty(false);
        }}
      >
        <div className="identity-grid ai-hub-cache-fields">
          {(
            [
              ["ttl", "Cache TTL", "1s–5m; default 30s"],
              ["error_ttl", "Error cache TTL", "0s–30s; default 5s"],
              ["read_timeout", "Read timeout", "100ms–30s; default 5s"],
            ] as const
          ).map(([key, label, help]) => (
            <div key={key} className="field-with-help">
              <label>
                <span id={`hub-cache-${key}-label`}>{label}</span>
                <input
                  aria-labelledby={`hub-cache-${key}-label`}
                  aria-describedby={`hub-cache-${key}-help`}
                  required
                  maxLength={64}
                  value={draft[key]}
                  disabled={!writable || busy}
                  onChange={(event) => {
                    setDirty(true);
                    setDraft({ ...draft, [key]: event.target.value });
                  }}
                />
              </label>
              <Help>
                <span id={`hub-cache-${key}-help`} className="help-paragraph">
                  {help} · {declared?.[key] ? source : "Default"}
                </span>
              </Help>
            </div>
          ))}
        </div>
        {writable && (
          <button
            type="submit"
            className="identity-button primary"
            disabled={busy || !dirty}
          >
            Save cache policy
          </button>
        )}
      </form>
    </section>
  );
}
