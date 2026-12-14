import { useEffect, useRef, useState } from "react";
import { api, type Config } from "./api";
import {
  agentBlocker,
  agentClientSnippet,
  agentDraftOf,
  agentDraftValid,
  agentGatewayURL,
  agentSaveBody,
  agentProtocols,
  agentTestLabel,
  agentTestSummary,
  availableAgentProtocols,
  blankAgentDraft,
  protocolOf,
  type Agent,
  type AgentDraft,
  type AgentTestResult,
} from "./agents.ts";
import "./agents.css";

// Agents fronted by the gateway, of every protocol it speaks. Clients call
// /a2a/{id} or /ag-ui/{id} with a gateway key; the agent's own credential
// never leaves the server. Console changes are versioned overrides; a YAML
// agent reverts on delete.
export function AgentsPage({ config, csrf }: { config: Config; csrf: string }) {
  const [agents, setAgents] = useState<Agent[] | null>(null);
  const [version, setVersion] = useState(0);
  const [error, setError] = useState("");
  const [results, setResults] = useState<Record<string, AgentTestResult>>({});
  const [draft, setDraft] = useState<AgentDraft | null>(null);
  const [isNew, setIsNew] = useState(false);
  const [replaceHidden, setReplaceHidden] = useState(false);
  const [copied, setCopied] = useState("");
  // Counts the changes made from this page to each agent: a test started
  // before a change to its agent describes the agent as it was, and its
  // result is dropped. Another agent's change leaves it: that agent's
  // endpoint, credential and teams are its own.
  const changes = useRef<Record<string, number>>({});
  const canManage = config.permissions.includes("providers:manage");
  const protocols = availableAgentProtocols(config);
  const origin = window.location.origin;
  async function load() {
    try {
      const r = await api<{ version: number; data: Agent[] }>("/agents");
      setAgents(Array.isArray(r?.data) ? r.data : []);
      setVersion(r?.version || 0);
    } catch (e) {
      setError((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  async function act(id: string, fn: () => Promise<unknown>) {
    setError("");
    try {
      await fn();
      changes.current[id] = (changes.current[id] ?? 0) + 1;
      setResults((r) => {
        const kept = { ...r };
        delete kept[id];
        return kept;
      });
      await load();
    } catch (e) {
      setError((e as Error).message);
    }
  }
  async function test(id: string) {
    const started = changes.current[id];
    const show = (result: AgentTestResult) =>
      started === changes.current[id] &&
      setResults((r) => ({ ...r, [id]: result }));
    try {
      const result = await api<AgentTestResult>(
        `/agents/${encodeURIComponent(id)}/test`,
        { method: "POST" },
        csrf,
      );
      show(result);
    } catch (e) {
      show({ ok: false, error: (e as Error).message });
    }
  }
  const save = (d: AgentDraft) =>
    act(d.id, async () => {
      await api(
        `/agents/${encodeURIComponent(d.id)}`,
        {
          method: "PUT",
          body: JSON.stringify(agentSaveBody(version, d, replaceHidden)),
        },
        csrf,
      );
      setDraft(null);
    });
  const killSwitch = (a: Agent) =>
    act(a.id, () =>
      api(
        `/agents/${encodeURIComponent(a.id)}/kill_switch`,
        {
          method: "POST",
          body: JSON.stringify({ version, disabled: !a.disabled }),
        },
        csrf,
      ),
    );
  const remove = (a: Agent) =>
    window.confirm(
      a.declared ? `Revert ${a.name} to YAML?` : `Remove ${a.name}?`,
    ) &&
    act(a.id, () =>
      api(
        `/agents/${encodeURIComponent(a.id)}`,
        { method: "DELETE", body: JSON.stringify({ version }) },
        csrf,
      ),
    );
  // The clipboard exists only on a secure origin; without it the copy
  // buttons are not offered, and the text stays selectable.
  const canCopy = !!navigator.clipboard;
  const copy = (key: string, text: string) =>
    void navigator.clipboard.writeText(text).then(
      () => setCopied(key),
      () => setCopied(""),
    );
  const valid = agentDraftValid(draft);
  const draftProtocol = draft ? protocolOf(draft) : agentProtocols[0];
  const off = agentProtocols.filter((p) => !protocols.includes(p));
  return (
    <>
      <div className="page-heading">
        <div>
          <div className="eyebrow violet">AGENTS / A2A · AG-UI</div>
          <h1>Agents</h1>
          <p>
            Remote agents served behind this gateway: A2A agents at{" "}
            <code>/a2a/{"{id}"}</code> and AG-UI agents at{" "}
            <code>/ag-ui/{"{id}"}</code>. A key needs the{" "}
            <code>agents:invoke</code> scope and a team the agent allows; the
            agent's own credential stays on the server.
          </p>
        </div>
        {canManage && (
          <button
            className="identity-button"
            onClick={() => {
              setIsNew(true);
              setReplaceHidden(false);
              setDraft(blankAgentDraft((protocols[0] ?? agentProtocols[0]).id));
            }}
          >
            Add agent
          </button>
        )}
      </div>
      {off.length > 0 && (
        <div className="agents-off">
          {off.map((p) => (
            <p key={p.id}>
              {p.label} agents are off. Turn on <code>{p.flag}</code> in
              Settings &amp; sources to serve them.
            </p>
          ))}
        </div>
      )}
      {error && (
        <p className="error-banner" role="alert">
          {error}
        </p>
      )}
      {draft && (
        <form
          className="panel"
          aria-label="Agent form"
          onSubmit={(e) => {
            e.preventDefault();
            if (valid) void save(draft);
          }}
        >
          <label>
            Protocol
            <select
              value={draft.protocol}
              onChange={(e) =>
                setDraft({
                  ...draft,
                  protocol: protocolOf({ protocol: e.target.value }).id,
                })
              }
            >
              {agentProtocols.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.label}
                  {protocols.includes(p) ? "" : " (off)"}
                </option>
              ))}
            </select>
          </label>
          {!protocols.includes(draftProtocol) && (
            <p className="table-note" role="note">
              {draftProtocol.label} is off: the agent will be saved and will not
              answer until <code>{draftProtocol.flag}</code> is on.
            </p>
          )}
          <label>
            ID
            <input
              value={draft.id}
              disabled={!isNew}
              onChange={(e) => setDraft({ ...draft, id: e.target.value })}
            />
          </label>
          <label>
            Name
            <input
              value={draft.name}
              onChange={(e) => setDraft({ ...draft, name: e.target.value })}
            />
          </label>
          <label>
            {draftProtocol.urlLabel}
            <input
              value={draft.url}
              placeholder={draftProtocol.urlPlaceholder}
              onChange={(e) => setDraft({ ...draft, url: e.target.value })}
            />
          </label>
          {!isNew && draft.url_redacted && (
            <>
              <p className="table-note" role="note">
                Part of this agent's URL or card URL (a query string or
                fragment) is stored and not shown. It is kept when you save the
                URL as shown here, and replaced when you change the URL.
              </p>
              <label className="identity-check">
                <input
                  type="checkbox"
                  checked={replaceHidden}
                  onChange={(e) => setReplaceHidden(e.target.checked)}
                />{" "}
                Remove the hidden part: store the URL exactly as written
              </label>
            </>
          )}
          {draft.protocol === "a2a" && (
            <label>
              Agent card URL (optional; default: agent-card.json under the URL's
              origin)
              <input
                value={draft.card_url || ""}
                placeholder="https://agents.example.com/.well-known/agent-card.json"
                onChange={(e) =>
                  setDraft({ ...draft, card_url: e.target.value })
                }
              />
            </label>
          )}
          <label>
            Credential environment variable (optional; a new one starts with
            AGENT_CREDENTIAL_)
            <input
              value={draft.secret_env || ""}
              onChange={(e) =>
                setDraft({ ...draft, secret_env: e.target.value })
              }
            />
          </label>
          <label>
            Credential header (default Authorization, sent as Bearer)
            <input
              value={draft.auth_header || ""}
              placeholder="Authorization"
              disabled={!draft.secret_env?.trim()}
              onChange={(e) =>
                setDraft({ ...draft, auth_header: e.target.value })
              }
            />
          </label>
          <label>
            Teams (comma separated; empty = nobody)
            <input
              value={draft.teamsText}
              onChange={(e) =>
                setDraft({ ...draft, teamsText: e.target.value })
              }
            />
          </label>
          <button className="identity-button" type="submit" disabled={!valid}>
            Save agent
          </button>
          <button
            className="identity-link"
            type="button"
            onClick={() => setDraft(null)}
          >
            Cancel
          </button>
        </form>
      )}
      {agents && agents.length === 0 && (
        <p className="table-note">
          No agents configured.
          {canManage
            ? " Choose Add agent, then give its teams a key with the agents:invoke scope."
            : ""}
        </p>
      )}
      <div className="catalog-grid">
        {agents?.map((a) => {
          const result = results[a.id];
          const protocol = protocolOf(a);
          const blocker = agentBlocker(a);
          const gatewayURL = agentGatewayURL(origin, a);
          return (
            <div
              className="catalog-card agent-card"
              key={a.id}
              role="group"
              aria-label={`Agent ${a.id}`}
            >
              <h3>{a.name}</h3>
              <small>
                {a.id} · {protocol.label} ·{" "}
                {a.source === "console" ? "console" : "YAML"}
                {a.disabled ? " · disabled" : ""}
              </small>
              {a.description && <p>{a.description}</p>}
              <p className="table-note">
                Agent: <code>{a.url}</code>
              </p>
              <p className="table-note">
                Clients call: <code>{gatewayURL}</code>{" "}
                {canCopy && (
                  <button
                    className="identity-link"
                    type="button"
                    onClick={() => copy(a.id + ":url", gatewayURL)}
                  >
                    {copied === a.id + ":url" ? "Copied" : "Copy URL"}
                  </button>
                )}
              </p>
              <details>
                <summary>Client setup</summary>
                <div role="group" aria-label={`Client setup for ${a.id}`}>
                  <pre>
                    <code>{agentClientSnippet(origin, a)}</code>
                  </pre>
                </div>
                {canCopy && (
                  <button
                    className="identity-link"
                    type="button"
                    onClick={() =>
                      copy(a.id + ":snippet", agentClientSnippet(origin, a))
                    }
                  >
                    {copied === a.id + ":snippet" ? "Copied" : "Copy setup"}
                  </button>
                )}
              </details>
              <p className="table-note">
                Teams:{" "}
                {a.teams.length ? a.teams.join(", ") : "none (no access)"}
                {" · "}
                {a.credential_configured
                  ? "credential configured"
                  : "no credential"}
              </p>
              {blocker && (
                <p className="table-note" role="note">
                  {blocker}
                </p>
              )}
              {canManage && (
                <div>
                  <button
                    className="identity-button"
                    onClick={() => void test(a.id)}
                  >
                    {agentTestLabel(a)}
                  </button>
                  <button
                    className="identity-link"
                    onClick={() => void killSwitch(a)}
                  >
                    {a.disabled ? "Enable" : "Disable (kill switch)"}
                  </button>
                  <button
                    className="identity-link"
                    onClick={() => {
                      setIsNew(false);
                      setReplaceHidden(false);
                      setDraft(agentDraftOf(a));
                    }}
                  >
                    Edit
                  </button>
                  {(a.source === "console" || !a.declared) && (
                    <button
                      className="identity-link"
                      onClick={() => void remove(a)}
                    >
                      {a.declared ? "Revert to YAML" : "Remove"}
                    </button>
                  )}
                </div>
              )}
              {result && (
                <p
                  role={result.ok ? "status" : "alert"}
                  aria-label={
                    protocol.id === "ag_ui"
                      ? `Connection of ${a.id}`
                      : `Card of ${a.id}`
                  }
                >
                  {agentTestSummary(result)}
                </p>
              )}
            </div>
          );
        })}
      </div>
    </>
  );
}
