import { useEffect, useRef, useState } from "react";
import { Plus, Share2, X } from "lucide-react";
import { api, can, time, type Config, type Team } from "./api";
import { Empty } from "./components";
import "./mcpServers.css";
import "./vectorStores.css";

type Store = {
  id: string;
  team: string;
  name: string;
  embedding_model: string;
  dimensions?: number;
  shared_with: string[];
  source: "api" | "console" | "config";
  created_by: string;
  document_count: number;
  bytes: number;
  chunk_count: number;
  version: number;
  created_at: string;
};
type Limits = {
  max_stores_per_team: number;
  max_documents: number;
  max_bytes: number;
  max_chunks: number;
  chunk_chars: number;
  chunk_overlap: number;
  ocr_model: string;
};
type Doc = {
  id: string;
  title: string;
  usage_bytes: number;
  chunk_count: number;
  created_at: number;
  file_id?: string;
};

const sourceLabel: Record<Store["source"], string> = {
  api: "created by a key",
  console: "created in the console",
  config: "declared in YAML",
};

function size(bytes: number) {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1 << 20) return `${(bytes / 1024).toFixed(1)} KiB`;
  return `${(bytes / (1 << 20)).toFixed(1)} MiB`;
}

// Team vector stores. The console manages ownership, sharing and
// cleanup; documents are added and searched with a key of the owning team, so
// every embedding is charged to that key through /v1/embeddings.
export function VectorStoresPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const canManage = can(config, "vector_stores:manage");
  const [items, setItems] = useState<Store[]>([]);
  const [limits, setLimits] = useState<Limits | null>(null);
  const [teams, setTeams] = useState<Team[]>([]);
  const [message, setMessageState] = useState({ text: "", ok: true });
  const setMessage = (text: string, ok = false) =>
    setMessageState({ text, ok });
  const [busy, setBusy] = useState(false);
  const [draft, setDraft] = useState<{
    team: string;
    name: string;
    embedding_model: string;
  } | null>(null);
  const [sharing, setSharing] = useState<{
    store: Store;
    teams: string[];
  } | null>(null);
  const [open, setOpen] = useState<{ store: Store; docs: Doc[] } | null>(null);
  const request = useRef(0);
  const embeddingModels = config.models.filter(
    (m) => !m.disabled && m.capabilities?.includes("embeddings"),
  );
  async function load() {
    const id = ++request.current;
    try {
      const [v, t] = await Promise.all([
        api<{ stores: Store[]; vector_stores: Limits }>("/vector-stores"),
        api<{ data: Team[] }>("/teams"),
      ]);
      if (id !== request.current) return;
      setItems(v.stores);
      setLimits(v.vector_stores);
      setTeams(t.data);
    } catch (e) {
      if (id === request.current) setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  async function run<T>(action: () => Promise<T>, done: (r: T) => string) {
    setBusy(true);
    setMessage("");
    try {
      const result = await action();
      setMessage(done(result), true);
      await load();
      return result;
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  const send = (path: string, method: string, body?: unknown) =>
    api(
      path,
      { method, ...(body === undefined ? {} : { body: JSON.stringify(body) }) },
      csrf,
    );
  const teamName = (id: string) => teams.find((t) => t.id === id)?.name || id;
  async function showDocs(store: Store) {
    try {
      const r = await api<{ data: Doc[] }>(
        `/vector-stores/${encodeURIComponent(store.id)}/documents`,
      );
      setOpen({ store, docs: r.data });
    } catch (e) {
      setMessage((e as Error).message);
    }
  }
  return (
    <div className="mcp-servers-page vector-stores-page">
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">DEVELOPER / RETRIEVAL</div>
          <h1>Vector stores</h1>
          <p>
            Each store belongs to one team. Other teams search it only when
            shared, and never write to it. Documents are added and searched with
            a key of the owning team through <code>/v1/vector_stores</code>;
            their embeddings are charged to that key.
          </p>
        </div>
        <span className="count-pill">
          {items.length} store{items.length === 1 ? "" : "s"}
        </span>
      </div>
      {message.text && (
        <div
          className={message.ok ? "success-banner" : "identity-message"}
          role="status"
        >
          {message.text}
        </div>
      )}
      {limits && (
        <p className="mcp-review-hint">
          Limits per store: {limits.max_documents} documents,{" "}
          {size(limits.max_bytes)}, {limits.max_chunks} chunks; up to{" "}
          {limits.max_stores_per_team} stores per team. Chunks of{" "}
          {limits.chunk_chars} characters with {limits.chunk_overlap} overlap.{" "}
          {limits.ocr_model
            ? `PDF and image files are read with ${limits.ocr_model}.`
            : "PDF and image files are refused (no ocr_model)."}{" "}
          Boot settings (vector_stores in the YAML): a change needs a restart.
        </p>
      )}
      {canManage && !draft && (
        <div className="identity-actions">
          <button
            className="identity-button primary"
            disabled={!embeddingModels.length}
            title={
              embeddingModels.length
                ? undefined
                : "No enabled model supports embeddings"
            }
            onClick={() =>
              setDraft({
                team: "",
                name: "",
                embedding_model: embeddingModels[0]?.id || "",
              })
            }
          >
            <Plus size={16} /> New store
          </button>
        </div>
      )}
      {draft && (
        <div className="panel identity-form" aria-label="Vector store form">
          <div className="panel-head">
            <h3>New vector store</h3>
            <button
              className="icon-button"
              aria-label="Close store form"
              onClick={() => setDraft(null)}
            >
              <X size={16} />
            </button>
          </div>
          <div className="identity-grid">
            <label>
              Name
              <input
                value={draft.name}
                maxLength={80}
                onChange={(e) => setDraft({ ...draft, name: e.target.value })}
              />
            </label>
            <label>
              Owner team
              <select
                value={draft.team}
                onChange={(e) => setDraft({ ...draft, team: e.target.value })}
              >
                <option value="">Choose a team</option>
                {teams.map((t) => (
                  <option key={t.id} value={t.id}>
                    {t.name}
                  </option>
                ))}
              </select>
            </label>
            <label>
              Embedding model
              <select
                value={draft.embedding_model}
                onChange={(e) =>
                  setDraft({ ...draft, embedding_model: e.target.value })
                }
              >
                {embeddingModels.map((m) => (
                  <option key={m.id} value={m.id}>
                    {m.id}
                  </option>
                ))}
              </select>
            </label>
          </div>
          <div className="identity-form-foot">
            <span>The embedding model cannot change later</span>
            <button
              className="identity-button primary"
              disabled={busy || !draft.team || !draft.name.trim()}
              onClick={async () => {
                const ok = await run(
                  () =>
                    send("/vector-stores", "POST", {
                      ...draft,
                      name: draft.name.trim(),
                    }) as Promise<Store>,
                  (s) => `${s.name} created (${s.id})`,
                );
                if (ok !== undefined) setDraft(null);
              }}
            >
              Create store
            </button>
          </div>
        </div>
      )}
      {sharing && (
        <div className="panel identity-form" aria-label="Sharing">
          <div className="panel-head">
            <h3>Share {sharing.store.name}</h3>
            <button
              className="icon-button"
              aria-label="Close sharing"
              onClick={() => setSharing(null)}
            >
              <X size={16} />
            </button>
          </div>
          <p className="mcp-review-hint">
            Checked teams can list and search this store with their keys. Only{" "}
            {teamName(sharing.store.team)} adds or removes documents.
          </p>
          <fieldset className="mcp-review-tool">
            <legend>Teams that can search</legend>
            <div className="identity-checks">
              {teams
                .filter((t) => t.id !== sharing.store.team)
                .map((t) => (
                  <label key={t.id}>
                    <input
                      type="checkbox"
                      aria-label={`Share with ${t.name}`}
                      checked={sharing.teams.includes(t.id)}
                      onChange={(e) =>
                        setSharing({
                          ...sharing,
                          teams: e.target.checked
                            ? [...sharing.teams, t.id]
                            : sharing.teams.filter((x) => x !== t.id),
                        })
                      }
                    />
                    {t.name}
                  </label>
                ))}
            </div>
          </fieldset>
          <div className="identity-form-foot">
            <span>Applies to the next search</span>
            <button
              className="identity-button primary"
              disabled={busy}
              onClick={async () => {
                const ok = await run(
                  () =>
                    send(
                      `/vector-stores/${encodeURIComponent(sharing.store.id)}/sharing`,
                      "PUT",
                      {
                        shared_with: sharing.teams,
                        version: sharing.store.version,
                      },
                    ),
                  () =>
                    sharing.teams.length
                      ? `${sharing.store.name} shared with ${sharing.teams.map(teamName).join(", ")}`
                      : `${sharing.store.name} is private to its team`,
                );
                if (ok !== undefined) setSharing(null);
              }}
            >
              <Share2 size={15} /> Save sharing
            </button>
          </div>
        </div>
      )}
      {open && (
        <div className="panel identity-form" aria-label="Documents">
          <div className="panel-head">
            <h3>Documents in {open.store.name}</h3>
            <button
              className="icon-button"
              aria-label="Close documents"
              onClick={() => setOpen(null)}
            >
              <X size={16} />
            </button>
          </div>
          {!open.docs.length ? (
            <p className="mcp-review-hint">
              No documents yet. Add them with a key of{" "}
              {teamName(open.store.team)}:{" "}
              <code>
                POST /v1/vector_stores/{open.store.id}
                /documents
              </code>
            </p>
          ) : (
            <ul className="vector-docs">
              {open.docs.map((d) => (
                <li key={d.id}>
                  <span>
                    <strong>{d.title}</strong>
                    <small>
                      {d.file_id ? `file ${d.file_id} · ` : ""}
                      {size(d.usage_bytes)} · {d.chunk_count} chunk
                      {d.chunk_count === 1 ? "" : "s"} ·{" "}
                      {time(new Date(d.created_at * 1000).toISOString())}
                    </small>
                  </span>
                  {canManage && (
                    <button
                      className="identity-link"
                      disabled={busy}
                      aria-label={`Delete document ${d.title}`}
                      onClick={async () => {
                        await run(
                          () =>
                            send(
                              `/vector-stores/${encodeURIComponent(open.store.id)}/documents/${encodeURIComponent(d.id)}`,
                              "DELETE",
                            ),
                          () => `${d.title} deleted`,
                        );
                        await showDocs(open.store);
                      }}
                    >
                      Delete
                    </button>
                  )}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
      {!items.length ? (
        <Empty label="No vector stores yet" />
      ) : (
        <div className="panel identity-list" aria-label="Vector store results">
          <div className="identity-list-head">
            <span>STORE</span>
            <span>OWNER</span>
            <span>CONTENT</span>
            <span>SHARED WITH</span>
            <span></span>
          </div>
          {items.map((v) => (
            <div className="identity-row" key={v.id}>
              <div>
                <strong>{v.name}</strong>
                <small>
                  {v.id} · {v.embedding_model}
                  {v.dimensions ? ` · ${v.dimensions} dims` : ""} ·{" "}
                  {sourceLabel[v.source]}
                </small>
              </div>
              <span>{teamName(v.team)}</span>
              <span>
                {v.document_count} doc{v.document_count === 1 ? "" : "s"} ·{" "}
                {size(v.bytes)}
                {limits && (
                  <small>
                    {v.chunk_count} of {limits.max_chunks} chunks
                  </small>
                )}
              </span>
              <span className="identity-scopes">
                {v.shared_with.length
                  ? v.shared_with.map(teamName).join(", ")
                  : "Private"}
              </span>
              <span>
                <button
                  className="identity-link"
                  aria-label={`Documents of ${v.name}`}
                  onClick={() => void showDocs(v)}
                >
                  Documents
                </button>
                {canManage && v.source !== "config" && (
                  <button
                    className="identity-link"
                    disabled={busy}
                    aria-label={`Share ${v.name}`}
                    onClick={() =>
                      setSharing({ store: v, teams: [...v.shared_with] })
                    }
                  >
                    Share
                  </button>
                )}
                {canManage && v.source !== "config" && (
                  <button
                    className="identity-link"
                    disabled={busy}
                    aria-label={`Delete ${v.name}`}
                    onClick={() => {
                      if (
                        !window.confirm(
                          `Delete ${v.name} and its ${v.document_count} document(s)?`,
                        )
                      )
                        return;
                      void run(
                        () =>
                          send(
                            `/vector-stores/${encodeURIComponent(v.id)}`,
                            "DELETE",
                            { version: v.version },
                          ),
                        () => `${v.name} deleted`,
                      );
                    }}
                  >
                    Delete
                  </button>
                )}
                {v.source === "config" && (
                  <small title="Change it in YAML">read-only</small>
                )}
              </span>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
