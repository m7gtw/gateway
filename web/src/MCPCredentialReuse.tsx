import { useEffect, useRef, useState } from "react";
import { api, time } from "./api";

// Consented credential reuse: a server that declares reuse of
// another server's grant can use your connection there once you allow it.
// Allowing records the binding (source, issuer, client, audience, scopes);
// a changed declaration needs a new allowance; revoking one leaves the
// source connection. The token itself never reaches this page.

type Offer = {
  server_id: string;
  endpoint: string;
  source_server_id: string;
  audience: string;
  scopes: string[];
  source_connected: boolean;
  current: boolean;
  consent?: { created_at: string; issuer: string };
};

export function MCPCredentialReuse({
  enabled,
  csrf,
  version,
}: {
  enabled: boolean;
  csrf: string;
  version: number;
}) {
  const [offers, setOffers] = useState<Offer[]>([]);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState("");
  const request = useRef(0);
  async function load() {
    const id = ++request.current;
    try {
      const r = await api<{ data: Offer[] }>("/mcp/oauth/reuse");
      if (id === request.current) setOffers(r.data);
    } catch (e) {
      if (id === request.current) setMessage((e as Error).message);
    }
  }
  useEffect(() => {
    if (enabled) void load();
  }, [enabled, version]);
  if (!enabled || offers.length === 0) return null;
  async function act(o: Offer, method: "POST" | "DELETE") {
    setBusy(o.server_id);
    setMessage("");
    try {
      await api(
        `/mcp/servers/${encodeURIComponent(o.server_id)}/oauth/reuse`,
        { method },
        csrf,
      );
      setMessage(
        method === "POST"
          ? `${o.server_id} now uses your ${o.source_server_id} connection.`
          : `${o.server_id} no longer uses your ${o.source_server_id} connection.`,
      );
      await load();
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy("");
    }
  }
  return (
    <section className="panel identity-list" aria-label="Reuse MCP connections">
      <div className="identity-list-head">
        <span>SERVER</span>
        <span>USES</span>
        <span>SCOPES</span>
        <span>ALLOWED</span>
        <span></span>
      </div>
      {offers.map((o) => (
        <div className="identity-row" key={o.server_id}>
          <div>
            <strong>{o.server_id}</strong>
            <small>
              sends to {o.endpoint} · audience {o.audience}
            </small>
          </div>
          <span>
            your {o.source_server_id} connection
            {!o.source_connected && " (not connected)"}
          </span>
          <span>{o.scopes.join(" ")}</span>
          <span>
            {o.consent
              ? o.current
                ? `Since ${time(o.consent.created_at)}`
                : "Declaration changed; allow again"
              : "Not allowed"}
          </span>
          <span>
            {(!o.consent || !o.current) && (
              <button
                className="identity-link"
                disabled={!!busy || !o.source_connected}
                aria-label={`Allow ${o.server_id} to use ${o.source_server_id}`}
                onClick={() => void act(o, "POST")}
              >
                Allow
              </button>
            )}
            {o.consent && (
              <button
                className="identity-link danger"
                disabled={!!busy}
                aria-label={`Revoke ${o.server_id}`}
                onClick={() => void act(o, "DELETE")}
              >
                Revoke
              </button>
            )}
          </span>
        </div>
      ))}
      {message && (
        <div className="mcp-info-note" role="status">
          {message}
        </div>
      )}
    </section>
  );
}
