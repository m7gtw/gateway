import { Modal } from "./Modal";
import { useAccessColumns, useAccessSelection } from "./AccessListTools";
import { useTeamNames } from "./teamNames";
import { RowMenu } from "./RowMenu";
import { PageTitle } from "./PageTitle";
import { Help, More } from "./Help";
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
  const version = useRef(0);
  const [writing, setWriting] = useState(false);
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
  const columns = useAccessColumns(config.admin_user_id || "", "agents", [
    "Protocol",
    "Teams",
  ]);
  const teams = useTeamNames();
  const [setup, setSetup] = useState("");
  const protocols = availableAgentProtocols(config);
  const origin = window.location.origin;
  async function load() {
    try {
      const r = await api<{ version: number; data: Agent[] }>("/agents");
      setAgents(Array.isArray(r?.data) ? r.data : []);
      version.current = Math.max(version.current, r?.version || 0);
    } catch (e) {
      setError((e as Error).message);
    }
  }
  useEffect(() => {
    void load();
  }, [config.version]);
  function invalidateResult(id: string) {
    changes.current[id] = (changes.current[id] ?? 0) + 1;
    setResults((current) => {
      const kept = { ...current };
      delete kept[id];
      return kept;
    });
  }
  async function act(id: string, fn: () => Promise<unknown>) {
    setWriting(true);
    setError("");
    try {
      await fn();
      invalidateResult(id);
      await load();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setWriting(false);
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
          body: JSON.stringify(
            agentSaveBody(version.current, d, replaceHidden),
          ),
        },
        csrf,
      );
      setDraft(null);
    });
  async function setDisabled(a: Agent, disabled: boolean) {
    const response = await api<{ version: number }>(
      `/agents/${encodeURIComponent(a.id)}/kill_switch`,
      {
        method: "POST",
        body: JSON.stringify({ version: version.current, disabled }),
      },
      csrf,
    );
    version.current = Math.max(version.current, response?.version || 0);
    invalidateResult(a.id);
  }
  const selection = useAccessSelection({
    rows: agents ?? [],
    authority: JSON.stringify([canManage, csrf]),
    disabling: "These agents stop answering immediately.",
    eligible: () => canManage,
    isDisabled: (a) => !!a.disabled,
    busy: writing || !!draft,
    run: setDisabled,
    refresh: load,
  });
  const locked = writing || selection.running;
  async function killSwitch(a: Agent) {
    setWriting(true);
    setError("");
    try {
      await setDisabled(a, !a.disabled);
      await load();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setWriting(false);
    }
  }
  const remove = (a: Agent) =>
    window.confirm(
      a.declared ? `Revert ${a.name} to YAML?` : `Remove ${a.name}?`,
    ) &&
    act(a.id, () =>
      api(
        `/agents/${encodeURIComponent(a.id)}`,
        {
          method: "DELETE",
          body: JSON.stringify({ version: version.current }),
        },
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
    <div className="agents-registry">
      <div className="page-heading">
        <div>
          <PageTitle title="Agents">
            Remote agents served behind this gateway: A2A agents at{" "}
            <code>/a2a/{"{id}"}</code> and AG-UI agents at{" "}
            <code>/ag-ui/{"{id}"}</code>. A key needs the{" "}
            <code>agents:invoke</code> scope and a team the agent allows; the
            agent's own credential stays on the server.
          </PageTitle>
        </div>
        {canManage && (
          <button
            className="identity-button primary"
            disabled={locked || !!draft}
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
        <div className="agents-off" role="status">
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
        <Modal
          title={isNew ? "New agent" : "Edit agent"}
          onClose={() => setDraft(null)}
          busy={locked}
        >
          {error && (
            <p role="alert" className="identity-message">
              {error}
            </p>
          )}
          <form
            className="identity-form"
            onSubmit={(e) => {
              e.preventDefault();
              if (valid) void save(draft);
            }}
          >
            <div className="panel-head">
              <div className="panel-head-actions">
                <button
                  className="identity-button"
                  type="submit"
                  disabled={!valid || locked}
                >
                  Save agent
                </button>
                <button
                  className="identity-link"
                  type="button"
                  onClick={() => setDraft(null)}
                >
                  Cancel
                </button>
              </div>
            </div>
            <div className="identity-grid">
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
                <p className="table-note identity-wide" role="note">
                  {draftProtocol.label} is off: the agent will be saved and will
                  not answer until <code>{draftProtocol.flag}</code> is on.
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
                  <label className="identity-check-inline identity-wide">
                    <input
                      type="checkbox"
                      checked={replaceHidden}
                      onChange={(e) => setReplaceHidden(e.target.checked)}
                    />{" "}
                    Remove hidden URL parameters
                    <Help>
                      Saving the displayed URL keeps its hidden query or
                      fragment unless you select this option. Changing the URL
                      replaces the hidden part.
                    </Help>
                  </label>
                </>
              )}
            </div>
            <More summary="Card, credentials and team access">
              <div className="identity-grid">
                {draft.protocol === "a2a" && (
                  <div className="field-with-help">
                    <label>
                      Agent card URL
                      <input
                        aria-label="Agent card URL (optional; default: agent-card.json under the URL's origin)"
                        value={draft.card_url || ""}
                        placeholder="https://agents.example.com/.well-known/agent-card.json"
                        onChange={(e) =>
                          setDraft({ ...draft, card_url: e.target.value })
                        }
                      />
                    </label>
                    <Help>
                      Defaults to agent-card.json under the URL’s origin.
                    </Help>
                  </div>
                )}
                <div className="field-with-help">
                  <label>
                    Credential environment variable
                    <input
                      aria-label="Credential environment variable (optional; a new one starts with AGENT_CREDENTIAL_)"
                      value={draft.secret_env || ""}
                      onChange={(e) =>
                        setDraft({ ...draft, secret_env: e.target.value })
                      }
                    />
                  </label>
                  <Help>
                    Optional. A new variable starts with AGENT_CREDENTIAL_.
                  </Help>
                </div>
                <div className="field-with-help">
                  <label>
                    Credential header
                    <input
                      aria-label="Credential header (default Authorization, sent as Bearer)"
                      value={draft.auth_header || ""}
                      placeholder="Authorization"
                      disabled={!draft.secret_env?.trim()}
                      onChange={(e) =>
                        setDraft({ ...draft, auth_header: e.target.value })
                      }
                    />
                  </label>
                  <Help>Defaults to Authorization, sent as Bearer.</Help>
                </div>

                <label>
                  Teams (comma separated; empty = nobody)
                  <input
                    value={draft.teamsText}
                    onChange={(e) =>
                      setDraft({ ...draft, teamsText: e.target.value })
                    }
                  />
                </label>
              </div>
            </More>
          </form>
        </Modal>
      )}
      {agents && agents.length === 0 && (
        <p className="table-note" data-records>
          No agents configured.
          {canManage ? " Choose Add agent to get started." : ""}
        </p>
      )}
      {!!agents?.length && (
        <div className="list-toolbar">
          {columns.menu}
          {canManage && selection.tools}
          {selection.progress && (
            <span role="status">{selection.progress}</span>
          )}
        </div>
      )}
      {!!agents?.length && (
        <div className="panel identity-list agents-list" data-records>
          <div className="identity-list-head">
            <span>AGENT</span>
            <span hidden={columns.hide(0)}>PROTOCOL</span>
            <span hidden={columns.hide(1)}>TEAMS</span>
            <span>STATUS</span>
            <span>ACTIONS</span>
          </div>
          {agents?.map((a) => {
            const result = results[a.id];
            const protocol = protocolOf(a);
            const blocker = agentBlocker(a);
            const gatewayURL = agentGatewayURL(origin, a);
            return (
              <div
                className="identity-row"
                key={a.id}
                role="group"
                aria-label={`Agent ${a.id}`}
              >
                <div>
                  {selection.checkbox(a)}
                  <button
                    className="identity-link"
                    title={a.id}
                    aria-expanded={setup === a.id}
                    onClick={() => setSetup(setup === a.id ? "" : a.id)}
                  >
                    {a.name}
                  </button>
                  <small>{a.description || a.url}</small>
                  {selection.result(a) && (
                    <small role="status">{selection.result(a)}</small>
                  )}
                  {result && (
                    <small
                      role={result.ok ? "status" : "alert"}
                      aria-label={
                        protocol.id === "ag_ui"
                          ? `Connection of ${a.id}`
                          : `Card of ${a.id}`
                      }
                    >
                      {agentTestSummary(result)}
                    </small>
                  )}
                </div>
                <span hidden={columns.hide(0)}>
                  {protocol.label} ·{" "}
                  {a.source === "console" ? "Console" : "YAML"}
                </span>
                <span hidden={columns.hide(1)}>
                  {a.teams.length
                    ? a.teams.map((id, i) => (
                        <span key={id} title={id}>
                          {i > 0 && ", "}
                          {teams[id] || id}
                        </span>
                      ))
                    : "No teams"}
                </span>
                <span
                  className={a.disabled || blocker ? "status-off" : "status-on"}
                  title={blocker || undefined}
                >
                  {a.disabled
                    ? "Disabled"
                    : blocker
                      ? "Unavailable"
                      : "Enabled"}
                </span>
                <RowMenu label={`Manage ${a.id}`}>
                  <button
                    className="identity-link"
                    onClick={() => setSetup(a.id)}
                  >
                    Client setup
                  </button>
                  {canCopy && (
                    <button
                      className="identity-link"
                      onClick={() => copy(a.id + ":url", gatewayURL)}
                    >
                      {copied === a.id + ":url" ? "Copied" : "Copy URL"}
                    </button>
                  )}
                  {canManage && (
                    <>
                      <button
                        className="identity-button"
                        onClick={() => void test(a.id)}
                      >
                        {agentTestLabel(a)}
                      </button>
                      <button
                        className="identity-link"
                        disabled={locked}
                        onClick={() => void killSwitch(a)}
                      >
                        {a.disabled ? "Enable" : "Disable (kill switch)"}
                      </button>
                      <button
                        className="identity-link"
                        disabled={locked}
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
                          disabled={locked}
                          onClick={() => void remove(a)}
                        >
                          {a.declared ? "Revert to YAML" : "Remove"}
                        </button>
                      )}
                    </>
                  )}
                </RowMenu>
                {setup === a.id && (
                  <div className="agent-setup">
                    <small>
                      Upstream: <code>{a.url}</code>
                    </small>
                    <small>
                      Clients call: <code>{gatewayURL}</code>
                    </small>
                    <small>
                      {a.credential_configured
                        ? "Credential configured"
                        : "No credential"}
                    </small>
                    {blocker && <small>{blocker}</small>}
                    <pre aria-label={`Client setup for ${a.id}`}>
                      <code>{agentClientSnippet(origin, a)}</code>
                    </pre>
                    {canCopy && (
                      <button
                        className="identity-link"
                        onClick={() =>
                          copy(a.id + ":snippet", agentClientSnippet(origin, a))
                        }
                      >
                        {copied === a.id + ":snippet" ? "Copied" : "Copy setup"}
                      </button>
                    )}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
