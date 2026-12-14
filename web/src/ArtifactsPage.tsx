import { useEffect, useRef, useState } from "react";
import { Check, Copy, Search, X } from "lucide-react";
import { api, can, type Config } from "./api";
import { RowMenu } from "./RowMenu";
import "./artifacts.css";

// Artifacts (artifacts): pages agents publish through the gateway's own MCP
// server. Laid out like Virtual keys: a page heading, section tabs, a list
// toolbar, a list of rows with a Manage menu per row, and settings forms
// of label, source badge and value. A page opens in the sandboxed viewer
// (/artifacts/view/{id}) in its own tab, never inside the console. Owners
// share and delete; administrators restrict and delete what they manage,
// look after the object store's objects and edit the settings.

type Artifact = {
  id: string;
  title: string;
  format: string;
  visibility: string;
  owner_name: string;
  owner_user_id: string;
  updated_at: string;
  size_bytes: number;
  invites?: string[];
  invitees?: { id: string; name: string }[];
  public_url?: string;
  over_cap: boolean;
  link: string;
};
type Policy = {
  public_links: boolean;
  max_content_bytes: number;
  max_title_chars: number;
  max_per_user: number;
  max_invites: number;
  max_audience: string;
  audience_caps: {
    organizations: Record<string, string>;
    teams: Record<string, string>;
  };
  calls_per_minute: number;
  public_views_per_minute: number;
  max_concurrent_large_publishes: number;
  max_large_publishes_per_key: number;
};
type Settings = {
  version: number;
  artifacts: Policy;
  override: Policy | null;
  sources: Record<string, string>;
  storage: { location: string; engine: string; store?: string };
  // Only for the operator (features:manage), with storage.store.
  objects?: {
    pending: number;
    failed: number;
    orphaned: number;
    other_store_pages: number;
  };
  endpoint: string;
};
type StoredObject = {
  name: string;
  store: string;
  size_bytes: number | null;
  since: string;
  state: string;
};
type Objects = {
  objects: StoredObject[];
  store: string;
  other_stores: { store: string; pages: number; objects: number }[];
  next: string | null;
};

const audiences = ["none", "users", "team", "organization", "public"];
// The number settings: label, bounds.
const numbers: Partial<Record<keyof Policy, [string, number, number]>> = {
  max_content_bytes: ["Largest page (bytes)", 1024, 10485760],
  max_title_chars: ["Longest title (characters)", 1, 1000],
  max_per_user: ["Pages per user", 1, 100000],
  max_invites: ["Invited users per page", 0, 1000],
  calls_per_minute: ["Tool calls per key per minute", 1, 10000],
  public_views_per_minute: ["Public views per address per minute", 1, 100000],
  max_concurrent_large_publishes: [
    "Large publishes at once per replica",
    1,
    64,
  ],
  max_large_publishes_per_key: ["Large publishes at once per key", 1, 32],
};
const views: [string, string][] = [
  ["mine", "Mine"],
  ["shared", "Shared with me"],
  ["managed", "Organization"],
];

// caps renders a cap map as "id=audience" lines, and parses them back.
const capsText = (m: Record<string, string>) =>
  Object.entries(m)
    .map(([k, v]) => `${k}=${v}`)
    .join("\n");
const capsOf = (s: string) =>
  Object.fromEntries(
    s
      .split("\n")
      .map((l) => l.split("=").map((p) => p.trim()))
      .filter((p) => p.length === 2 && p[0]),
  );
const count = (n: number, one: string) => `${n} ${one}${n === 1 ? "" : "s"}`;
const bytes = (n: number | null) =>
  n === null
    ? "size unknown"
    : n < 1024
      ? `${n} B`
      : `${Math.ceil(n / 1024)} KiB`;
const when = (at: string) => new Date(at).toLocaleString();

// Copy-paste setup of the four coding clients, with the endpoint filled.
function connectSnippets(endpoint: string): [string, string][] {
  return [
    [
      "Claude Code",
      `claude mcp add --transport http m7gtw ${endpoint} --header "Authorization: Bearer $M7GTW_KEY"`,
    ],
    [
      "Codex",
      `codex mcp add m7gtw --url ${endpoint} --bearer-token-env-var M7GTW_KEY`,
    ],
    [
      "Cursor (~/.cursor/mcp.json)",
      `{"mcpServers":{"m7gtw":{"url":"${endpoint}","headers":{"Authorization":"Bearer \${env:M7GTW_KEY}"}}}}`,
    ],
    [
      "OpenCode (opencode.json)",
      `{"mcp":{"m7gtw":{"type":"remote","url":"${endpoint}","headers":{"Authorization":"Bearer {env:M7GTW_KEY}"}}}}`,
    ],
  ];
}

export function ArtifactsPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const admin = can(config, "config:read");
  // The objects span every organization: only the operator who edits the
  // settings (features:manage) lists them.
  const operator = can(config, "features:manage");
  const sections: [string, string][] = admin
    ? [
        ["library", "Library"],
        ...(operator ? [["objects", "Objects"] as [string, string]] : []),
        ["settings", "Settings"],
      ]
    : [["library", "Library"]];
  const [section, setSection] = useState("library");
  return (
    <section className="page artifacts-page" aria-label="Artifacts">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">MCP / ARTIFACTS</div>
          <h1>Artifacts</h1>
          <p>
            Pages your agents publish with the artifact tools. A page opens in
            its own sandboxed tab: it cannot reach the network, your session or
            this console.
          </p>
        </div>
      </div>
      <div className="page-tabs" role="tablist" aria-label="Artifacts">
        {sections.map(([id, label], at) => (
          <button
            key={id}
            id={`artifacts-tab-${id}`}
            type="button"
            role="tab"
            aria-selected={section === id}
            aria-controls={`artifacts-section-${id}`}
            tabIndex={section === id ? 0 : -1}
            className={section === id ? "active" : ""}
            onClick={() => setSection(id)}
            onKeyDown={(e) => {
              const step =
                e.key === "ArrowRight" ? 1 : e.key === "ArrowLeft" ? -1 : 0;
              if (!step) return;
              const next =
                sections[(at + step + sections.length) % sections.length][0];
              setSection(next);
              document.getElementById(`artifacts-tab-${next}`)?.focus();
            }}
          >
            {label}
          </button>
        ))}
      </div>
      <div
        id={`artifacts-section-${section}`}
        role="tabpanel"
        aria-labelledby={`artifacts-tab-${section}`}
      >
        {section === "library" && (
          <Library config={config} csrf={csrf} admin={admin} />
        )}
        {section === "objects" && (
          <ArtifactObjects config={config} csrf={csrf} />
        )}
        {section === "settings" && (
          <ArtifactSettings config={config} csrf={csrf} />
        )}
      </div>
    </section>
  );
}

function Library({
  config,
  csrf,
  admin,
}: {
  config: Config;
  csrf: string;
  admin: boolean;
}) {
  const manager = can(config, "artifacts:manage");
  const [view, setView] = useState("mine");
  const [query, setQuery] = useState("");
  const [items, setItems] = useState<Artifact[] | null>(null);
  const [message, setMessage] = useState("");
  const [failed, setFailed] = useState("");
  const [reload, setReload] = useState(0);
  const [sharing, setSharing] = useState<Artifact | null>(null);
  // The Manage button of the row whose dialog is open gets the focus back.
  const shareFrom = useRef<HTMLElement | null>(null);
  useEffect(() => {
    const controller = new AbortController();
    const timer = setTimeout(() => {
      const q = query.trim()
        ? `q=${encodeURIComponent(query.trim())}&view=${view === "mine" ? "all" : view}`
        : `view=${view}`;
      api<{ artifacts: Artifact[] }>(`/artifacts?${q}`, {
        signal: controller.signal,
      })
        .then((r) => {
          setItems(r.artifacts);
          setFailed("");
        })
        .catch((e: Error) => {
          if (e.name !== "AbortError") setFailed(e.message);
        });
    }, 250);
    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  }, [view, query, reload]);
  const remove = (a: Artifact) => {
    if (!window.confirm(`Delete "${a.title}"? Its link stops working.`)) return;
    api(`/artifacts/${a.id}`, { method: "DELETE" }, csrf)
      .then(() => {
        setMessage(`Deleted "${a.title}".`);
        setReload((n) => n + 1);
      })
      .catch((e: Error) => setFailed(e.message));
  };
  return (
    <>
      <div className="list-toolbar" role="search" aria-label="Pages filters">
        <label className="list-search">
          <Search size={16} aria-hidden="true" />
          <input
            type="search"
            aria-label="Search titles"
            placeholder="Search titles…"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
        </label>
        <select
          aria-label="Pages to list"
          value={view}
          onChange={(e) => setView(e.target.value)}
        >
          {views
            .filter(([id]) => id !== "managed" || manager)
            .map(([id, label]) => (
              <option key={id} value={id}>
                {label}
              </option>
            ))}
        </select>
        <span className="list-count" role="status">
          {items ? count(items.length, "page") : "Loading pages"}
        </span>
      </div>
      {failed && (
        <p className="error-banner" role="alert">
          {failed}
        </p>
      )}
      {message && (
        <p className="artifacts-message" role="status">
          {message}
        </p>
      )}
      {items && items.length === 0 && (
        <div className="panel artifacts-empty">
          <strong>No pages yet</strong>
          <p>
            {admin
              ? "Connect an agent from Settings and ask it to publish one with artifact_publish."
              : "Ask an administrator for a key with mcp:artifacts, then ask your agent to publish one with artifact_publish."}
          </p>
        </div>
      )}
      {items && items.length > 0 && (
        <div
          className="panel identity-list artifacts-list"
          role="table"
          aria-label="Pages"
        >
          <div className="identity-list-head" role="row">
            <span role="columnheader">TITLE</span>
            <span role="columnheader">OWNER</span>
            <span role="columnheader">VISIBILITY</span>
            <span role="columnheader">UPDATED</span>
            <span role="columnheader">
              <span className="artifacts-hidden">Actions</span>
            </span>
          </div>
          {items.map((a) => (
            <div className="identity-row" role="row" key={a.id}>
              <div role="cell" className="artifacts-title">
                <a
                  href={`/artifacts/view/${a.id}`}
                  target="_blank"
                  rel="noopener noreferrer"
                  title={a.title}
                >
                  {a.title}
                </a>
                <small>
                  {a.format} · {bytes(a.size_bytes)}
                </small>
              </div>
              <span role="cell">{a.owner_name}</span>
              <span role="cell">
                <span
                  className={
                    a.visibility === "private" ? "status-off" : "status-on"
                  }
                >
                  {a.visibility}
                </span>
                {a.over_cap && <small>Over its cap: closed to others</small>}
              </span>
              <span role="cell">{when(a.updated_at)}</span>
              <span role="cell" className="artifacts-actions">
                {a.invites !== undefined && (
                  <RowMenu label={`Manage ${a.title}`}>
                    <button
                      type="button"
                      className="identity-link"
                      onClick={() => {
                        shareFrom.current = document.querySelector(
                          `[aria-label="${CSS.escape(`Manage ${a.title}`)}"]`,
                        );
                        setSharing(a);
                      }}
                    >
                      Share
                    </button>
                    <button
                      type="button"
                      className="identity-link"
                      onClick={() => remove(a)}
                    >
                      Delete
                    </button>
                  </RowMenu>
                )}
              </span>
            </div>
          ))}
        </div>
      )}
      {sharing && (
        <ShareDialog
          artifact={sharing}
          csrf={csrf}
          onDone={(note) => {
            shareFrom.current?.focus();
            setSharing(null);
            if (note) setMessage(note);
            setReload((n) => n + 1);
          }}
        />
      )}
    </>
  );
}

// ShareDialog is a modal: focus moves into it, Escape, Close and Cancel
// close it, and onDone gives the focus back to the row that opened it.
function ShareDialog({
  artifact,
  csrf,
  onDone,
}: {
  artifact: Artifact;
  csrf: string;
  onDone: (note: string) => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const note = useRef("");
  const [visibility, setVisibility] = useState(artifact.visibility);
  const [add, setAdd] = useState("");
  const [removed, setRemoved] = useState<string[]>([]);
  const [error, setError] = useState("");
  useEffect(() => {
    const element = dialog.current;
    if (element && !element.open) element.showModal();
  }, []);
  const invitees =
    artifact.invitees ??
    (artifact.invites || []).map((id) => ({ id, name: id }));
  const close = () => dialog.current?.close();
  return (
    <dialog
      ref={dialog}
      className="artifacts-dialog"
      aria-labelledby="artifacts-share-title"
      onClose={() => onDone(note.current)}
    >
      <form
        onSubmit={(e) => {
          e.preventDefault();
          api<Artifact>(
            `/artifacts/${artifact.id}/sharing`,
            {
              method: "PUT",
              body: JSON.stringify({
                visibility,
                add_users: add
                  .split(/[\s,]+/)
                  .map((v) => v.trim())
                  .filter(Boolean),
                remove_users: removed,
              }),
            },
            csrf,
          )
            .then((a) => {
              note.current = a.public_url
                ? `Shared. Public link: ${location.origin}${a.public_url.replace(/^https?:\/\/[^/]+/, "")}`
                : "Shared.";
              close();
            })
            .catch((e: Error) => setError(e.message));
        }}
      >
        <div className="artifacts-dialog-head">
          <h2 id="artifacts-share-title" title={artifact.title}>
            Share “{artifact.title}”
          </h2>
          <button
            type="button"
            className="artifacts-close"
            aria-label="Close"
            onClick={close}
          >
            <X size={18} aria-hidden="true" />
          </button>
        </div>
        <label className="artifacts-field">
          <span>Visibility</span>
          <select
            value={visibility}
            onChange={(e) => setVisibility(e.target.value)}
          >
            <option value="private">Private: you and invited people</option>
            <option value="team">Team</option>
            <option value="organization">Organization</option>
            <option value="public">Public link (if allowed)</option>
          </select>
        </label>
        <label className="artifacts-field">
          <span>Invite people</span>
          <input
            value={add}
            placeholder="E-mails or user IDs, separated by commas"
            onChange={(e) => setAdd(e.target.value)}
          />
        </label>
        <div className="artifacts-field">
          <span id="artifacts-invited">Invited</span>
          {invitees.length === 0 ? (
            <p className="muted">Nobody is invited yet.</p>
          ) : (
            <ul
              className="artifacts-invitees"
              aria-labelledby="artifacts-invited"
            >
              {invitees.map((u) => {
                const gone = removed.includes(u.id);
                const who = u.name || u.id;
                return (
                  <li key={u.id} className={gone ? "removed" : ""}>
                    <span title={who}>
                      {who}
                      {gone && <small> (removed when you save)</small>}
                    </span>
                    <button
                      type="button"
                      className="identity-button"
                      aria-label={`${gone ? "Keep" : "Remove"} ${who}`}
                      onClick={() =>
                        setRemoved((r) =>
                          gone ? r.filter((x) => x !== u.id) : [...r, u.id],
                        )
                      }
                    >
                      {gone ? "Keep" : "Remove"}
                    </button>
                  </li>
                );
              })}
            </ul>
          )}
        </div>
        {error && (
          <p className="error-banner" role="alert">
            {error}
          </p>
        )}
        <div className="artifacts-actions-row">
          <button type="button" className="identity-button" onClick={close}>
            Cancel
          </button>
          <button type="submit" className="identity-button primary">
            Save
          </button>
        </div>
      </form>
    </dialog>
  );
}

// A command or a file to paste, with its Copy button.
function Snippet({ label, text }: { label: string; text: string }) {
  const [copied, setCopied] = useState("");
  return (
    <div className="artifacts-snippet">
      <div>
        <span>{label}</span>
        <button
          type="button"
          className="identity-button"
          aria-label={`Copy ${label}`}
          onClick={() => {
            if (!navigator.clipboard) {
              setCopied("Select it to copy");
              return;
            }
            void navigator.clipboard
              .writeText(text)
              .then(() => setCopied("Copied"))
              .catch(() => setCopied("Select it to copy"));
          }}
        >
          {copied === "Copied" ? (
            <Check size={14} aria-hidden="true" />
          ) : (
            <Copy size={14} aria-hidden="true" />
          )}
          {copied === "Copied" ? "Copied" : "Copy"}
        </button>
      </div>
      {copied && copied !== "Copied" && <small role="status">{copied}</small>}
      <pre tabIndex={0} aria-label={label}>
        {text}
      </pre>
    </div>
  );
}

function ArtifactSettings({ config, csrf }: { config: Config; csrf: string }) {
  const [settings, setSettings] = useState<Settings | null>(null);
  const [draft, setDraft] = useState<Policy | null>(null);
  const [orgCaps, setOrgCaps] = useState("");
  const [teamCaps, setTeamCaps] = useState("");
  const [message, setMessage] = useState("");
  const [reload, setReload] = useState(0);
  const editable = can(config, "features:manage");
  useEffect(() => {
    api<Settings>("/artifacts/settings")
      .then((s) => {
        setSettings(s);
        setDraft(structuredClone(s.artifacts));
        setOrgCaps(capsText(s.artifacts.audience_caps.organizations));
        setTeamCaps(capsText(s.artifacts.audience_caps.teams));
      })
      .catch((e: Error) => setMessage(e.message));
  }, [reload]);
  if (!settings || !draft)
    return message ? (
      <p className="error-banner" role="alert">
        {message}
      </p>
    ) : null;
  const save = (revert: boolean) => {
    const policy = {
      ...draft,
      audience_caps: {
        organizations: capsOf(orgCaps),
        teams: capsOf(teamCaps),
      },
    };
    api<void>(
      "/artifacts/settings",
      {
        method: revert ? "DELETE" : "PUT",
        body: JSON.stringify(
          revert
            ? { version: settings.version }
            : { version: settings.version, artifacts: policy },
        ),
      },
      csrf,
    )
      .then(() => {
        setMessage(
          revert
            ? "Reverted to YAML."
            : "Saved; applies from the next request.",
        );
        setReload((n) => n + 1);
      })
      .catch((e: Error & { status?: number }) => {
        setMessage(
          e.status === 409
            ? "Changed elsewhere; reloaded. Save again."
            : e.message,
        );
        if (e.status === 409) setReload((n) => n + 1);
      });
  };
  // A setting's name and where its value comes from, on one row.
  const head = (label: string, key: string) => (
    <span className="artifacts-label">
      <span>{label}</span>
      {settings.sources[key] && (
        <span className="count-pill">{settings.sources[key]}</span>
      )}
    </span>
  );
  return (
    <>
      <div className="panel artifacts-panel">
        <h2>Connect an agent</h2>
        <p className="muted">
          A key with an owner and the scopes mcp:read, mcp:execute and
          mcp:artifacts connects an agent to the endpoint below. Export the key
          as M7GTW_KEY, then run the line for your client.
        </p>
        <Snippet label="Endpoint" text={settings.endpoint} />
        {connectSnippets(settings.endpoint).map(([client, snippet]) => (
          <Snippet key={client} label={client} text={snippet} />
        ))}
      </div>
      <form
        className="panel artifacts-panel"
        aria-label="Artifact settings"
        onSubmit={(e) => {
          e.preventDefault();
          save(false);
        }}
      >
        <h2>Policy</h2>
        <p className="muted">
          {settings.override
            ? "A console override is in force."
            : "The YAML artifacts block is in force."}{" "}
          A change applies from the next request.
          {!editable && " Changing it needs features:manage."}
        </p>
        <fieldset disabled={!editable}>
          <label className="artifacts-check">
            <input
              type="checkbox"
              checked={draft.public_links}
              onChange={(e) =>
                setDraft({ ...draft, public_links: e.target.checked })
              }
            />
            <span>Public links</span>
            {settings.sources.public_links && (
              <span className="count-pill">
                {settings.sources.public_links}
              </span>
            )}
          </label>
          <div className="artifacts-grid">
            <label className="artifacts-field">
              {head("Widest audience", "max_audience")}
              <select
                value={draft.max_audience}
                onChange={(e) =>
                  setDraft({ ...draft, max_audience: e.target.value })
                }
              >
                {audiences.map((a) => (
                  <option key={a}>{a}</option>
                ))}
              </select>
            </label>
            {(
              Object.entries(numbers) as [
                keyof Policy,
                [string, number, number],
              ][]
            ).map(([key, [label, min, max]]) => (
              <label key={key} className="artifacts-field">
                {head(label, key)}
                <input
                  type="number"
                  min={min}
                  max={max}
                  value={draft[key] as number}
                  onChange={(e) =>
                    setDraft({
                      ...draft,
                      [key]: Number(e.target.value),
                    } as Policy)
                  }
                />
              </label>
            ))}
          </div>
          <div className="artifacts-grid wide">
            <label className="artifacts-field">
              {head(
                "Organization caps (id=audience, one per line)",
                "audience_caps",
              )}
              <textarea
                value={orgCaps}
                onChange={(e) => setOrgCaps(e.target.value)}
              />
            </label>
            <label className="artifacts-field">
              {head("Team caps (id=audience, one per line)", "audience_caps")}
              <textarea
                value={teamCaps}
                onChange={(e) => setTeamCaps(e.target.value)}
              />
            </label>
          </div>
          <div className="artifacts-actions-row">
            <button
              type="button"
              className="identity-button"
              disabled={!settings.override}
              onClick={() => save(true)}
            >
              Revert to YAML
            </button>
            <button type="submit" className="identity-button primary">
              Save policy
            </button>
          </div>
        </fieldset>
        {message && (
          <p className="artifacts-message" role="status">
            {message}
          </p>
        )}
      </form>
    </>
  );
}

// ArtifactObjects is the object store's side: where content is kept, the
// stores an operator adopts once their objects were copied here, and the
// objects waiting for deletion of every store.
function ArtifactObjects({ config, csrf }: { config: Config; csrf: string }) {
  const [settings, setSettings] = useState<Settings | null>(null);
  const [list, setList] = useState<Objects | null>(null);
  const [rows, setRows] = useState<StoredObject[]>([]);
  const [message, setMessage] = useState("");
  const [reload, setReload] = useState(0);
  const editable = can(config, "features:manage");
  useEffect(() => {
    Promise.all([
      api<Settings>("/artifacts/settings"),
      api<Objects>("/artifacts/objects"),
    ])
      .then(([s, o]) => {
        setSettings(s);
        setList(o);
        setRows(o.objects);
      })
      .catch((e: Error) => setMessage(e.message));
  }, [reload]);
  if (!settings || !list)
    return message ? (
      <p className="error-banner" role="alert">
        {message}
      </p>
    ) : null;
  const { storage } = settings;
  const counts = settings.objects ?? {
    pending: 0,
    failed: 0,
    orphaned: 0,
    other_store_pages: 0,
  };
  const done = (text: string) => {
    setMessage(text);
    setReload((n) => n + 1);
  };
  const adopt = (store: string) => {
    if (
      !window.confirm(
        `Adopt store ${store.slice(0, 12)}? Do it only after copying its objects here: its pages are then read from the store configured now, and its objects waiting for deletion are deleted from it.`,
      )
    )
      return;
    api<{ pages: number; objects: number }>(
      "/artifacts/objects/adopt",
      { method: "POST", body: JSON.stringify({ store }) },
      csrf,
    )
      .then((r) =>
        done(
          `Adopted ${count(r.pages, "page")} and ${count(r.objects, "object")}.`,
        ),
      )
      .catch((e: Error) => setMessage(e.message));
  };
  const remove = (o: StoredObject) =>
    api<{ deleted: boolean }>(
      `/artifacts/objects?name=${encodeURIComponent(o.name)}`,
      { method: "DELETE" },
      csrf,
    )
      .then((r) => done(r.deleted ? "Object deleted." : "Already gone."))
      .catch((e: Error) => setMessage(e.message));
  const where = (store: string) =>
    !store || store === list.store ? "This store" : store.slice(0, 12);
  return (
    <>
      <div className="panel artifacts-panel" aria-label="Storage">
        <h2>Storage</h2>
        <dl className="artifacts-values">
          <div>
            <dt>Location</dt>
            <dd>
              {storage.location}
              {storage.engine && ` (${storage.engine})`}, set in YAML at start
            </dd>
          </div>
          <div>
            <dt>Waiting for deletion</dt>
            <dd>{count(counts.pending, "object")}</dd>
          </div>
          <div>
            <dt>Deletion failed</dt>
            <dd>{count(counts.failed, "object")}</dd>
          </div>
          <div>
            <dt>In a store no longer configured</dt>
            <dd>
              {count(counts.orphaned, "object")},{" "}
              {count(counts.other_store_pages, "page")}
            </dd>
          </div>
        </dl>
        {list.other_stores.length > 0 && (
          <div className="artifacts-orphans">
            <p className="muted">
              Delete the objects of a store this gateway no longer configures in
              that store, or copy them here and adopt the store.
            </p>
            {list.other_stores.map((s) => (
              <div className="setting-row" key={s.store}>
                <div>
                  <strong>
                    Store <code>{s.store.slice(0, 12)}</code>
                  </strong>
                  <small>
                    {count(s.pages, "page")}, {count(s.objects, "object")}
                  </small>
                </div>
                {editable && storage.location === "object_store" && (
                  <button
                    type="button"
                    className="identity-button"
                    aria-label={`Adopt store ${s.store.slice(0, 12)}`}
                    onClick={() => adopt(s.store)}
                  >
                    Adopt
                  </button>
                )}
              </div>
            ))}
          </div>
        )}
      </div>
      {message && (
        <p className="artifacts-message" role="status">
          {message}
        </p>
      )}
      {rows.length === 0 ? (
        <div className="panel artifacts-empty">
          <strong>No object is waiting for deletion</strong>
        </div>
      ) : (
        <div
          className="panel identity-list artifacts-list artifacts-objects"
          role="table"
          aria-label="Objects waiting for deletion"
        >
          <div className="identity-list-head" role="row">
            <span role="columnheader">OBJECT</span>
            <span role="columnheader">STORE</span>
            <span role="columnheader">SINCE</span>
            <span role="columnheader">STATE</span>
            <span role="columnheader">
              <span className="artifacts-hidden">Actions</span>
            </span>
          </div>
          {rows.map((o) => (
            <div className="identity-row" role="row" key={o.name}>
              <div role="cell" className="artifacts-title">
                <code title={o.name}>{o.name}</code>
                <small>{bytes(o.size_bytes)}</small>
              </div>
              <span role="cell">{where(o.store)}</span>
              <span role="cell">{when(o.since)}</span>
              <span role="cell">
                <span
                  className={o.state === "pending" ? "status-on" : "status-off"}
                >
                  {o.state}
                </span>
              </span>
              <span role="cell" className="artifacts-actions">
                {editable && o.state !== "orphaned" && (
                  <button
                    type="button"
                    className="identity-button"
                    aria-label={`Delete object ${o.name}`}
                    onClick={() => remove(o)}
                  >
                    Delete
                  </button>
                )}
              </span>
            </div>
          ))}
        </div>
      )}
      {list.next && (
        <button
          type="button"
          className="identity-button"
          onClick={() =>
            api<Objects>(
              `/artifacts/objects?cursor=${encodeURIComponent(list.next || "")}`,
            )
              .then((o) => {
                setRows((r) => [...r, ...o.objects]);
                setList({ ...list, next: o.next });
              })
              .catch((e: Error) => setMessage(e.message))
          }
        >
          Show more
        </button>
      )}
    </>
  );
}
