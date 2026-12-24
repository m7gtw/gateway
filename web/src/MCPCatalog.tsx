import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api } from "./api";

// Discover: the official MCP Registry, read live by the gateway.
// "Use" fills the new-server form; nothing is saved until the admin saves
// the draft, and nothing runs before review, as for any added server.

type Header = {
  name: string;
  description?: string;
  required: boolean;
  secret: boolean;
};
export type CatalogEntry = {
  name: string;
  title: string;
  description: string;
  version: string;
  repository?: string;
  remotes: { transport: string; url: string; headers: Header[] }[];
  packages: string[];
  local_only: boolean;
};

export function MCPCatalog({
  onUse,
}: {
  onUse: (entry: CatalogEntry) => void;
}) {
  const [query, setQuery] = useState("");
  const [search, setSearch] = useState("");
  const [cursor, setCursor] = useState("");
  const [state, setState] = useState<{
    servers: CatalogEntry[];
    next?: string;
    error?: string;
    loading: boolean;
  }>({ servers: [], loading: true });
  const latest = useRef(0);
  useEffect(() => {
    const id = ++latest.current;
    setState((s) => ({ ...s, loading: true, error: undefined }));
    const params = new URLSearchParams({ limit: "20" });
    if (search) params.set("search", search);
    if (cursor) params.set("cursor", cursor);
    api<{ servers: CatalogEntry[]; next_cursor?: string }>(
      `/mcp/catalog?${params}`,
    )
      .then(
        (page) =>
          id === latest.current &&
          setState((s) => ({
            servers: cursor ? [...s.servers, ...page.servers] : page.servers,
            next: page.next_cursor,
            loading: false,
          })),
      )
      .catch(
        (e: Error) =>
          id === latest.current &&
          setState((s) => ({ ...s, error: e.message, loading: false })),
      );
  }, [search, cursor]);
  return (
    <div className="panel identity-form" aria-label="MCP catalog">
      <div className="panel-head">
        <h3 aria-label="Discover servers">
          Discover servers
          <Help>Live from registry.modelcontextprotocol.io</Help>
        </h3>
      </div>
      <form
        className="identity-grid"
        onSubmit={(e) => {
          e.preventDefault();
          setCursor("");
          setSearch(query.trim());
        }}
      >
        <label className="identity-wide">
          Search the registry
          <input
            aria-label="Search the MCP registry"
            value={query}
            maxLength={100}
            placeholder="github, postgres, slack…"
            onChange={(e) => setQuery(e.target.value)}
          />
        </label>
      </form>
      {state.error && (
        <p className="identity-message" role="alert">
          {state.error}
        </p>
      )}
      <div className="identity-list" aria-label="MCP catalog results">
        {state.servers.map((s) => (
          <div className="identity-row" key={s.name}>
            <div>
              <strong>{s.title}</strong>
              <small>
                {s.name} · v{s.version}
              </small>
              {s.description && <small>{s.description}</small>}
              <small>
                {s.local_only
                  ? `Runs locally only (${s.packages.join(", ") || "package"}); the gateway connects to remote servers`
                  : `${s.remotes[0].transport.replace("_", " ")}${
                      s.remotes[0].headers.length
                        ? ` · needs ${s.remotes[0].headers
                            .map((h) => h.name + (h.secret ? " (secret)" : ""))
                            .join(", ")}`
                        : ""
                    }`}
              </small>
            </div>
            <span>
              {!s.local_only && (
                <button
                  className="identity-link"
                  aria-label={`Use ${s.name}`}
                  onClick={() => onUse(s)}
                >
                  Use
                </button>
              )}
            </span>
          </div>
        ))}
        {!state.loading && !state.servers.length && !state.error && (
          <p className="muted">No server matches.</p>
        )}
      </div>
      {state.next && !state.loading && (
        <button
          className="identity-button"
          onClick={() => setCursor(state.next || "")}
        >
          More
        </button>
      )}
      {state.loading && <p className="muted">Loading the registry…</p>}
    </div>
  );
}

// A registry name such as io.github.acme/tickets becomes the ID "tickets".
export function catalogServerID(entry: CatalogEntry) {
  const last = entry.name.split("/").pop() || entry.title;
  return last
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 64);
}
