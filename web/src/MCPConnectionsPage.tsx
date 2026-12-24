import { useAccessColumns } from "./AccessListTools";
import { RowMenu } from "./RowMenu";
import { PageTitle } from "./PageTitle";
import { useEffect, useRef, useState } from "react";
import { Link2, Unlink } from "lucide-react";
import { api, time, type Config } from "./api";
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
  { kind: "result"; ok: boolean } | { kind: "connect"; server: string };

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
  const columns = useAccessColumns(
    config.admin_user_id || "",
    "mcp-connections",
    ["Token expires", "Updated"],
  );
  const oauth = Boolean(config.features.mcp_user_oauth);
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
    if (oauth) void load();
  }, [config.version, oauth]);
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
          <PageTitle title="MCP connections">
            Connect your own account on MCP servers that act as you. Tools on
            those servers run with your token, through keys you own; nobody
            else's key uses it.
          </PageTitle>
        </div>
        {oauth && (
          <button
            className="identity-button primary"
            onClick={() => void load()}
          >
            Refresh connections
          </button>
        )}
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
      {oauth && !!items.length && (
        <div className="list-toolbar">{columns.menu}</div>
      )}
      {oauth &&
        (!items.length ? (
          <p className="table-note" data-records>
            No MCP servers require your account.
          </p>
        ) : (
          <div
            className="panel identity-list mcp-connection-list"
            data-records
            aria-label="MCP connections"
          >
            <div className="identity-list-head">
              <span>SERVER</span>
              <span>STATUS</span>
              <span hidden={columns.hide(0)}>TOKEN EXPIRES</span>
              <span hidden={columns.hide(1)}>UPDATED</span>
              <span></span>
            </div>
            {items.map((c) => (
              <div className="identity-row" key={c.server_id}>
                <div>
                  <strong title={c.server_id}>
                    {config.mcp_servers?.find((s) => s.id === c.server_id)
                      ?.name || c.server_id}
                  </strong>
                  <small>{c.server_id}</small>
                </div>
                <span
                  className={c.status === "active" ? "status-on" : "status-off"}
                >
                  {label(c)}
                </span>
                <span hidden={columns.hide(0)}>
                  {c.expires_at ? time(c.expires_at) : "No token issued"}
                </span>
                <span hidden={columns.hide(1)}>
                  {c.updated_at
                    ? `Updated ${time(c.updated_at)}`
                    : "Never connected"}
                </span>
                <span className="mcp-connection-actions">
                  <RowMenu label={`Manage ${c.server_id}`}>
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
                  </RowMenu>
                </span>
              </div>
            ))}
          </div>
        ))}
      {config.features.mcp_user_static_credentials && (
        <details
          className="feature-group"
          open={!oauth || notice?.kind === "connect" || undefined}
        >
          <summary>Personal credentials</summary>
          <MCPUserCredentials
            enabled={Boolean(config.features.mcp_user_static_credentials)}
            csrf={csrf}
            version={config.version}
          />
        </details>
      )}
      {config.features.mcp_credential_reuse && (
        <details className="feature-group">
          <summary>Credential reuse</summary>
          <MCPCredentialReuse
            enabled={Boolean(config.features.mcp_credential_reuse)}
            csrf={csrf}
            version={config.version}
          />
        </details>
      )}
    </>
  );
}
