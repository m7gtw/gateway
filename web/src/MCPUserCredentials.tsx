import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, time } from "./api";

// Static per-user MCP credentials (mcp_user_static_credentials): the
// session user stores their own API key for servers that take one. The
// value is write-only: it is sent once on save and never read back.

type Item = {
  server_id: string;
  mode: "required" | "preferred";
  stored: boolean;
  updated_at?: string;
};

export function MCPUserCredentials({
  enabled,
  csrf,
  version,
}: {
  enabled: boolean;
  csrf: string;
  version?: number;
}) {
  const [items, setItems] = useState<Item[]>([]);
  const [drafts, setDrafts] = useState<Record<string, string>>({});
  const [message, setMessage] = useState<{ text: string; ok: boolean }>({
    text: "",
    ok: true,
  });
  const [busy, setBusy] = useState("");
  const request = useRef(0);
  async function load() {
    const id = ++request.current;
    try {
      const result = await api<{ data: Item[] }>("/mcp/user-credentials");
      if (id === request.current) setItems(result.data);
    } catch (e) {
      if (id === request.current)
        setMessage({ text: (e as Error).message, ok: false });
    }
  }
  useEffect(() => {
    if (enabled) void load();
  }, [enabled, version]);
  if (!enabled) return null;
  async function save(server: string) {
    const value = drafts[server] || "";
    setBusy(server);
    setMessage({ text: "", ok: true });
    try {
      await api(
        `/mcp/servers/${encodeURIComponent(server)}/user-credential`,
        { method: "PUT", body: JSON.stringify({ credential: value }) },
        csrf,
      );
      // The value leaves the page once sent.
      setDrafts((d) => ({ ...d, [server]: "" }));
      setMessage({ text: `Credential saved for ${server}.`, ok: true });
      await load();
    } catch (e) {
      setMessage({ text: (e as Error).message, ok: false });
    } finally {
      setBusy("");
    }
  }
  async function remove(server: string) {
    if (!window.confirm(`Delete your credential for ${server}?`)) return;
    setBusy(server);
    setMessage({ text: "", ok: true });
    try {
      await api(
        `/mcp/servers/${encodeURIComponent(server)}/user-credential`,
        { method: "DELETE" },
        csrf,
      );
      setMessage({ text: `Credential deleted for ${server}.`, ok: true });
      await load();
    } catch (e) {
      setMessage({ text: (e as Error).message, ok: false });
    } finally {
      setBusy("");
    }
  }
  return (
    <section
      className="panel identity-list mcp-user-credentials"
      aria-label="My MCP credentials"
    >
      <h2 aria-label="My MCP credentials">
        My MCP credentials
        <Help>
          Some MCP servers take your own API key. It is sent only on calls made
          with keys you own, and is never shown again after you save it.
        </Help>
      </h2>

      {message.text && (
        <div
          className={message.ok ? "success-banner" : "error-banner"}
          role="status"
        >
          {message.text}
        </div>
      )}
      {!items.length ? (
        <p className="mcp-info-note">No MCP server takes a user credential.</p>
      ) : (
        items.map((item) => (
          <form
            className="identity-row mcp-user-credential-row"
            key={item.server_id}
            onSubmit={(e) => {
              e.preventDefault();
              void save(item.server_id);
            }}
          >
            <div>
              <strong>{item.server_id}</strong>
              <small>
                {item.mode === "required"
                  ? "Required: calls without it are refused"
                  : "Preferred over the team credential"}
              </small>
            </div>
            <span className={item.stored ? "status-on" : "status-off"}>
              {item.stored && item.updated_at
                ? `Saved ${time(item.updated_at)}`
                : "Not stored"}
            </span>
            <input
              type="password"
              autoComplete="off"
              aria-label={`Credential for ${item.server_id}`}
              placeholder={item.stored ? "New value to rotate" : "API key"}
              value={drafts[item.server_id] || ""}
              onChange={(e) =>
                setDrafts((d) => ({ ...d, [item.server_id]: e.target.value }))
              }
            />
            <span>
              <button
                className="identity-link"
                type="submit"
                disabled={!!busy || !(drafts[item.server_id] || "").length}
              >
                {item.stored ? "Rotate" : "Save"}
              </button>
              {item.stored && (
                <button
                  className="identity-link danger"
                  type="button"
                  disabled={!!busy}
                  aria-label={`Delete credential for ${item.server_id}`}
                  onClick={() => void remove(item.server_id)}
                >
                  Delete
                </button>
              )}
            </span>
          </form>
        ))
      )}
    </section>
  );
}
