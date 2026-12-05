import { useEffect, useRef, useState } from "react";
import { Link2, Unlink } from "lucide-react";
import { api, time, type Config } from "./api";
import { Empty } from "./components";
import { MCPCredentialReuse } from "./MCPCredentialReuse";
import { MCPUserCredentials } from "./MCPUserCredentials";
import "./mcpConnections.css";

type Tone = "ok" | "info" | "error";

type Connection = {
  server_id: string;
  status: "active" | "needs_reauth" | "not_connected";
  expires_at?: string;
  updated_at?: string;
};

export type MCPNotice =
  | { kind: "result"; ok: boolean }
  | { kind: "connect"; server: string };

// readMCPNotice reads the fixed fragments the gateway uses after the OAuth
// callback (#mcp-oauth=) and in mcp_auth_required errors (#mcp-connect=), and
// clears them from the address bar.
export function readMCPNotice(): MCPNotice | null {
  const hash = window.location.hash;
  let notice: MCPNotice | null = null;
  if (hash === "#mcp-oauth=connected" || hash === "#mcp-oauth=failed")
    notice = { kind: "result", ok: hash.endsWith("connected") };
  const connect = /^#mcp-connect=([A-Za-z0-9_.-]{1,128})$/.exec(hash);
  if (connect) notice = { kind: "connect", server: connect[1] };
  if (notice)
    window.history.replaceState(
      null,
      "",
      window.location.pathname + window.location.search,
    );
  return notice;
}

// Each user connects their own account on MCP servers declared
// per_user_oauth. Calls to those servers use only that user's
// token, through keys the user owns; there is no team fallback.
export function MCPConnectionsPage({
  config,
  csrf,
  notice,
}: {
  config: Config;
  csrf: string;
  notice: MCPNotice | null;
}) {
  const [items, setItems] = useState<Connection[]>([]);
  const [message, setMessageState] = useState<{ text: string; tone: Tone }>(
    () =>
      !notice
        ? { text: "", tone: "info" }
        : notice.kind === "result"
          ? notice.ok
            ? { text: "Account connected.", tone: "ok" }
            : {
                text: "Connection failed or was cancelled. Try again.",
                tone: "error",
              }
          : {
              text: `Connect your account on ${notice.server} to use its tools.`,
              tone: "info",
            },
  );
  const setMessage = (text: string, tone: Tone = "error") =>
    setMessageState({ text, tone });
  const [busy, setBusy] = useState("");
  const request = useRef(0);
  async function load() {
    const id = ++request.current;
    try {
      const result = await api<{ data: Connection[] }>(
        "/mcp/oauth/connections",
      );
      if (id === request.current) setItems(result.data);
    } catch (e) {
      if (id === request.current) setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  async function connect(server: string) {
    setBusy(server);
    setMessage("");
    try {
      const result = await api<{ authorize_url: string }>(
        `/mcp/servers/${encodeURIComponent(server)}/oauth/connect`,
        { method: "POST" },
        csrf,
      );
      // The provider's own page asks for consent; it returns to the gateway.
      if (/^https?:\/\//.test(result.authorize_url))
        window.location.assign(result.authorize_url);
    } catch (e) {
      setMessage((e as Error).message);
      setBusy("");
    }
  }
  async function disconnect(server: string) {
    if (!window.confirm(`Disconnect your account from ${server}?`)) return;
    setBusy(server);
    setMessage("");
    try {
      const result = await api<{ revoked_at_provider: boolean }>(
        `/mcp/servers/${encodeURIComponent(server)}/oauth`,
        { method: "DELETE" },
        csrf,
      );
      setMessage(
        result.revoked_at_provider
          ? `Disconnected from ${server}; the provider revoked the grant.`
          : `Disconnected from ${server}. The provider does not offer revocation; remove the app from your account there too.`,
        result.revoked_at_provider ? "ok" : "info",
      );
      await load();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy("");
    }
  }
  const label = (c: Connection) =>
    c.status === "active"
      ? "Connected"
      : c.status === "needs_reauth"
        ? "Reconnect needed"
        : "Not connected";
  return (
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">DEVELOPER / MCP</div>
          <h1>MCP connections</h1>
          <p>
            Connect your own account on MCP servers that act as you. Tools on
            those servers run with your token, through keys you own; nobody
            else's key uses it.
          </p>
        </div>
        <span className="count-pill">
          {items.length} server{items.length === 1 ? "" : "s"}
        </span>
      </div>
      {message.text && (
        <div
          className={
            message.tone === "ok"
              ? "success-banner"
              : message.tone === "info"
                ? "mcp-info-note"
                : "identity-message"
          }
          role="status"
        >
          {message.text}
        </div>
      )}
      {!items.length ? (
        <Empty label="No MCP server requires your own account" />
      ) : (
        <div className="panel identity-list" aria-label="MCP connections">
          <div className="identity-list-head">
            <span>SERVER</span>
            <span>STATUS</span>
            <span>TOKEN EXPIRES</span>
            <span>UPDATED</span>
            <span></span>
          </div>
          {items.map((c) => (
            <div className="identity-row" key={c.server_id}>
              <div>
                <strong>{c.server_id}</strong>
              </div>
              <span
                className={c.status === "active" ? "status-on" : "status-off"}
              >
                {label(c)}
              </span>
              <span>
                {c.expires_at ? time(c.expires_at) : "No token issued"}
              </span>
              <span>
                {c.updated_at
                  ? `Updated ${time(c.updated_at)}`
                  : "Never connected"}
              </span>
              <span>
                {c.status !== "active" && (
                  <button
                    className="identity-link"
                    disabled={!!busy}
                    aria-label={`Connect ${c.server_id}`}
                    onClick={() => void connect(c.server_id)}
                  >
                    <Link2 size={14} /> Connect
                  </button>
                )}
                {c.status !== "not_connected" && (
                  <button
                    className="identity-link danger"
                    disabled={!!busy}
                    aria-label={`Disconnect ${c.server_id}`}
                    onClick={() => void disconnect(c.server_id)}
                  >
                    <Unlink size={14} /> Disconnect
                  </button>
                )}
              </span>
            </div>
          ))}
        </div>
      )}
      <MCPUserCredentials
        enabled={Boolean(config.features.mcp_user_static_credentials)}
        csrf={csrf}
        version={config.version}
      />
      <MCPCredentialReuse
        enabled={Boolean(config.features.mcp_credential_reuse)}
        csrf={csrf}
        version={config.version}
      />
    </>
  );
}
