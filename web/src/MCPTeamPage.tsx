import { Modal } from "./Modal";
import { More } from "./Help";
import { useAccessColumns } from "./AccessListTools";
import { useTeamNames } from "./teamNames";
import { RowMenu } from "./RowMenu";
import { PageTitle } from "./PageTitle";
import { useEffect, useRef, useState } from "react";
import { Send, XCircle } from "lucide-react";
import { api, can, time, type Config } from "./api";
import "./mcpServers.css";
import "./mcpExecution.css";

// Delegated MCP administration. Team administrators propose MCP
// servers for a team they administer (a global reviewer tests and approves
// them, for that team only) and every role sees the MCP ingress sessions of
// its teams; administrators end them. The server checks every action again.

type Submission = {
  id: string;
  name: string;
  endpoint_url: string;
  status: "draft" | "pending_review" | "active" | "rejected" | "disabled";
  submitted_team: string;
  submitted_by: string;
  review_notes?: string;
  created_at: string;
  version: number;
  team_tools: string[];
};
type Session = {
  id: string;
  key_id: string;
  team_id: string;
  server_id?: string;
  client_name?: string;
  client_version?: string;
  created_at: string;
  last_seen_at: string;
  expires_at: string;
  terminated_at?: string;
  termination_reason?: string;
};

const statusLabel: Record<Submission["status"], string> = {
  draft: "Draft",
  pending_review: "Waiting for review",
  active: "Approved",
  rejected: "Rejected",
  disabled: "Disabled",
};

export function MCPTeamPage({
  config,
  csrf,
}: {
  config: Config;
  csrf: string;
}) {
  const teamNames = useTeamNames();
  const proposalColumns = useAccessColumns(
    config.admin_user_id || "",
    "team-mcp-proposals",
    ["Approved tools"],
  );
  const sessionColumns = useAccessColumns(
    config.admin_user_id || "",
    "team-mcp-sessions",
    ["Owner", "Activity"],
  );
  const [proposing, setProposing] = useState(false);
  const submissionsOn =
    Boolean(config.features.mcp_submissions) &&
    can(config, "mcp_submissions:submit");
  const sessionsOn =
    Boolean(config.features.mcp_session_management) &&
    can(config, "mcp_sessions:read");
  const canEnd = can(config, "mcp_sessions:manage");
  const teams =
    config.admin_role === "admin"
      ? []
      : config.admin_team_ids?.length
        ? config.admin_team_ids
        : config.viewer_team_ids || [];
  const [submissions, setSubmissions] = useState<Submission[]>([]);
  const [sessions, setSessions] = useState<Session[]>([]);
  const [message, setMessage] = useState({ text: "", ok: true });
  const [busy, setBusy] = useState(false);
  const [draft, setDraft] = useState({
    id: "",
    name: "",
    endpoint_url: "",
    team_id: teams[0] || "",
    notes: "",
  });
  const request = useRef(0);
  async function load() {
    const id = ++request.current;
    try {
      const [sub, ses] = await Promise.all([
        submissionsOn
          ? api<{ data: Submission[] }>("/mcp/submissions")
          : Promise.resolve({ data: [] as Submission[] }),
        sessionsOn
          ? api<{ data: Session[] }>("/mcp/sessions?open=true&limit=100")
          : Promise.resolve({ data: [] as Session[] }),
      ]);
      if (id !== request.current) return;
      setSubmissions(sub.data);
      setSessions(ses.data);
    } catch (e) {
      if (id === request.current)
        setMessage({ text: (e as Error).message, ok: false });
    }
  }
  useEffect(() => {
    void load();
  }, [config.version, submissionsOn, sessionsOn]);
  async function run(action: () => Promise<unknown>, done: string) {
    setBusy(true);
    setMessage({ text: "", ok: true });
    try {
      await action();
      setMessage({ text: done, ok: true });
      await load();
    } catch (e) {
      setMessage({ text: (e as Error).message, ok: false });
    } finally {
      setBusy(false);
    }
  }
  const send = (path: string, method: string, body: unknown) =>
    api(path, { method, body: JSON.stringify(body) }, csrf);
  return (
    <div className="mcp-servers-page mcp-managed-page">
      <div className="page-heading">
        <div>
          <PageTitle title="Team MCP">
            Propose MCP servers for your team and review the MCP sessions your
            team&apos;s keys hold. A proposal never runs before a gateway
            reviewer tests it and approves tools for your team.
          </PageTitle>
        </div>
        {submissionsOn && (
          <button
            className="identity-button primary"
            onClick={() => setProposing(true)}
          >
            Propose a server
          </button>
        )}
      </div>
      {message.text && (
        <div
          className={message.ok ? "identity-message" : "identity-message error"}
          role="status"
        >
          {message.text}
        </div>
      )}
      {submissionsOn && (
        <section
          className="panel mcp-execution"
          aria-label="MCP submissions"
          data-records
        >
          {proposing && (
            <Modal
              title="Propose a server"
              onClose={() => setProposing(false)}
              busy={busy}
            >
              {!message.ok && message.text && (
                <p role="alert">{message.text}</p>
              )}
              <div className="mcp-execution-grid">
                <label>
                  Server ID
                  <input
                    value={draft.id}
                    maxLength={64}
                    onChange={(e) => setDraft({ ...draft, id: e.target.value })}
                    placeholder="lowercase-id"
                  />
                </label>
                <label>
                  Name
                  <input
                    value={draft.name}
                    maxLength={80}
                    onChange={(e) =>
                      setDraft({ ...draft, name: e.target.value })
                    }
                  />
                </label>
                <label>
                  Endpoint URL
                  <input
                    value={draft.endpoint_url}
                    maxLength={2048}
                    onChange={(e) =>
                      setDraft({ ...draft, endpoint_url: e.target.value })
                    }
                    placeholder="https://mcp.example.com/mcp"
                  />
                </label>
                <label>
                  Team
                  {teams.length ? (
                    <select
                      value={draft.team_id}
                      onChange={(e) =>
                        setDraft({ ...draft, team_id: e.target.value })
                      }
                    >
                      {teams.map((t) => (
                        <option key={t} value={t}>
                          {teamNames[t] || t}
                        </option>
                      ))}
                    </select>
                  ) : (
                    <input
                      value={draft.team_id}
                      maxLength={128}
                      onChange={(e) =>
                        setDraft({ ...draft, team_id: e.target.value })
                      }
                      placeholder="Team ID"
                    />
                  )}
                </label>
              </div>
              <More summary="Reviewer notes">
                <label>
                  Notes for the reviewer
                  <input
                    value={draft.notes}
                    maxLength={500}
                    onChange={(e) =>
                      setDraft({ ...draft, notes: e.target.value })
                    }
                  />
                </label>
              </More>
              <div className="identity-actions">
                <button
                  type="button"
                  className="identity-button"
                  disabled={
                    busy ||
                    !draft.id ||
                    !draft.name ||
                    !draft.endpoint_url ||
                    !draft.team_id
                  }
                  onClick={() =>
                    void run(async () => {
                      await send("/mcp/submissions", "POST", draft);
                      setDraft({
                        id: "",
                        name: "",
                        endpoint_url: "",
                        team_id: draft.team_id,
                        notes: "",
                      });
                      setProposing(false);
                    }, `${draft.id} submitted for review`)
                  }
                >
                  <Send size={15} /> Submit for review
                </button>
                <button
                  className="identity-button"
                  disabled={busy}
                  onClick={() => setProposing(false)}
                >
                  Cancel
                </button>
              </div>
            </Modal>
          )}
          {!!submissions.length && (
            <div className="list-toolbar">{proposalColumns.menu}</div>
          )}
          {submissions.length === 0 ? (
            <p className="table-note">No proposals yet.</p>
          ) : (
            <div className="mcp-search-results">
              <table className="data-table" aria-label="Team MCP submissions">
                <thead>
                  <tr>
                    <th>Server</th>
                    <th>Status</th>
                    <th hidden={proposalColumns.hide(0)}>Approved tools</th>
                    <th></th>
                  </tr>
                </thead>
                <tbody>
                  {submissions.map((m) => (
                    <tr key={m.id}>
                      <td>
                        <strong>{m.name}</strong>
                        <div>
                          {m.id} · {m.endpoint_url} ·{" "}
                          <span title={m.submitted_team}>
                            {teamNames[m.submitted_team] || m.submitted_team}
                          </span>
                        </div>
                      </td>
                      <td>
                        <span
                          className={
                            m.status === "active" ? "status-on" : "status-off"
                          }
                        >
                          {statusLabel[m.status]}
                        </span>
                        {m.review_notes && (
                          <div>Reviewer: {m.review_notes}</div>
                        )}
                      </td>
                      <td hidden={proposalColumns.hide(0)}>
                        {m.team_tools.length ? m.team_tools.join(", ") : "None"}
                      </td>
                      <td>
                        <RowMenu label={`Manage ${m.id}`}>
                          {m.status !== "active" && (
                            <button
                              className="identity-link"
                              disabled={busy}
                              aria-label={`Withdraw ${m.id}`}
                              onClick={() =>
                                void run(
                                  () =>
                                    send(
                                      `/mcp/submissions/${encodeURIComponent(m.id)}`,
                                      "DELETE",
                                      { version: m.version },
                                    ),
                                  `${m.id} withdrawn`,
                                )
                              }
                            >
                              Withdraw
                            </button>
                          )}
                        </RowMenu>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      )}
      {sessionsOn && (
        <section
          className="panel mcp-execution"
          aria-label="MCP sessions"
          data-records={!submissionsOn || undefined}
        >
          <h2>Open MCP sessions</h2>
          {!!sessions.length && (
            <div className="list-toolbar">{sessionColumns.menu}</div>
          )}
          {sessions.length === 0 ? (
            <p className="table-note">No open MCP sessions.</p>
          ) : (
            <div className="mcp-search-results">
              <table className="data-table" aria-label="Open MCP sessions">
                <thead>
                  <tr>
                    <th>Session</th>
                    <th hidden={sessionColumns.hide(0)}>Owner</th>
                    <th hidden={sessionColumns.hide(1)}>Activity</th>
                    <th></th>
                  </tr>
                </thead>
                <tbody>
                  {sessions.map((x) => (
                    <tr key={x.id}>
                      <td>
                        <code>{x.id}</code>
                        <div>
                          {x.server_id ? `server ${x.server_id}` : "composed"}
                          {x.client_name
                            ? ` · ${x.client_name} ${x.client_version || ""}`
                            : ""}
                        </div>
                      </td>
                      <td hidden={sessionColumns.hide(0)}>
                        {x.key_id} ·{" "}
                        <span title={x.team_id}>
                          {teamNames[x.team_id] || x.team_id}
                        </span>
                      </td>
                      <td hidden={sessionColumns.hide(1)}>
                        since {time(x.created_at)}
                        <div>last {time(x.last_seen_at)}</div>
                      </td>
                      <td>
                        <RowMenu label={`Manage ${x.id}`}>
                          {canEnd && !x.terminated_at && (
                            <button
                              className="identity-link"
                              disabled={busy}
                              aria-label={`End ${x.id}`}
                              onClick={() =>
                                void run(
                                  () =>
                                    send(
                                      `/mcp/sessions/${encodeURIComponent(x.id)}/terminate`,
                                      "POST",
                                      {},
                                    ),
                                  `${x.id} ended`,
                                )
                              }
                            >
                              <XCircle size={14} /> End
                            </button>
                          )}
                        </RowMenu>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </section>
      )}
    </div>
  );
}
