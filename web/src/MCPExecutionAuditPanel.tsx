import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { api, time, type MCPExecutionView } from "./api";
import "./mcpExecution.css";

// Durable MCP execution trail: metadata only. The gateway never
// stores arguments, results or credentials; a dispatched call whose process
// never recorded the outcome reads as uncertain.

type Execution = {
  id: string;
  request_id: string;
  surface: "rest" | "mcp";
  operation: "tools/list" | "tools/call";
  server_id: string;
  server_kind: string;
  tool_name?: string;
  key_id: string;
  team_id: string;
  user_id?: string;
  credential_source: string;
  session_id?: string;
  subject?: string;
  subject_issuer?: string;
  idempotent: boolean;
  arguments_bytes: number;
  result_bytes?: number;
  state: string;
  sent: boolean;
  http_status?: number;
  error_code?: string;
  tool_error?: boolean;
  started_at: string;
  duration_ms?: number;
};
type Reply = {
  data: Execution[];
  next_cursor?: string;
  retention_days: number;
};

const states = [
  "",
  "succeeded",
  "failed",
  "refused",
  "uncertain",
  "dispatched",
  "started",
];

export function MCPExecutionAuditPanel({
  enabled,
  mcp_execution,
}: {
  enabled: boolean;
  mcp_execution?: MCPExecutionView;
}) {
  // The mcp_execution.audit boot block: how long the trail is kept and
  // whether a call needs its record first. Read-only.
  const audit = mcp_execution?.audit;
  const [rows, setRows] = useState<Execution[]>([]);
  const [next, setNext] = useState("");
  const [retention, setRetention] = useState(0);
  const [server, setServer] = useState("");
  const [state, setState] = useState("");
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const active = useRef<AbortController | null>(null);
  useEffect(() => () => active.current?.abort(), []);
  if (!enabled) return null;
  async function load(cursor?: string) {
    if (busy) return;
    active.current?.abort();
    const controller = new AbortController();
    active.current = controller;
    setBusy(true);
    setMessage("");
    const params = new URLSearchParams({ limit: "50" });
    if (server.trim()) params.set("server_id", server.trim());
    if (state) params.set("state", state);
    if (cursor) params.set("cursor", cursor);
    try {
      const reply = await api<Reply>(`/mcp/executions?${params}`, {
        signal: controller.signal,
      });
      setRows(cursor ? (current) => [...current, ...reply.data] : reply.data);
      setNext(reply.next_cursor || "");
      setRetention(reply.retention_days);
      if (!cursor && reply.data.length === 0)
        setMessage("No MCP executions match these filters.");
    } catch (e) {
      if (!controller.signal.aborted)
        setMessage(
          (e as { status?: number }).status === 403
            ? "This console role cannot read the MCP execution trail."
            : (e as Error).message,
        );
    } finally {
      if (active.current === controller) {
        active.current = null;
        setBusy(false);
      }
    }
  }
  return (
    <section className="panel mcp-execution" aria-label="MCP execution trail">
      <div className="mcp-execution-heading">
        <div>
          <div className="eyebrow violet">MCP / EXECUTION TRAIL</div>
          <h2 aria-label="Execution trail">
            Execution trail
            <Help>
              One record per authorized tool listing and call, written before
              anything is sent. Arguments, results and credentials are never
              stored. An uncertain call was sent without a recorded outcome.
              {(audit?.retention_days || retention) > 0 &&
                ` Kept ${audit?.retention_days || retention} days (boot setting).`}
            </Help>
          </h2>
          {audit && (
            <p>
              {audit.require_record
                ? "A call is refused when its record cannot be written first."
                : "A call is sent even when its record cannot be written; the gap is logged."}
            </p>
          )}
        </div>
      </div>
      <div className="mcp-execution-grid">
        <label>
          Server ID
          <input
            value={server}
            maxLength={128}
            onChange={(e) => setServer(e.target.value)}
            placeholder="Any server"
          />
        </label>
        <label>
          State
          <select value={state} onChange={(e) => setState(e.target.value)}>
            {states.map((s) => (
              <option key={s} value={s}>
                {s || "Any state"}
              </option>
            ))}
          </select>
        </label>
      </div>
      <div className="identity-actions">
        <button
          type="button"
          className="identity-button"
          disabled={busy}
          onClick={() => void load()}
        >
          Load executions
        </button>
      </div>
      {message && (
        <div className="identity-message" role="status">
          {message}
        </div>
      )}
      {rows.length > 0 && (
        <div className="mcp-search-results">
          <table className="data-table" aria-label="MCP executions">
            <thead>
              <tr>
                <th>Started</th>
                <th>Operation</th>
                <th>Caller</th>
                <th>Outcome</th>
                <th>Request</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((e) => (
                <tr key={e.id}>
                  <td>
                    {time(e.started_at)}
                    {e.duration_ms !== undefined && (
                      <div>{e.duration_ms} ms</div>
                    )}
                  </td>
                  <td>
                    <code>
                      {e.server_id}
                      {e.tool_name ? ` / ${e.tool_name}` : ""}
                    </code>
                    <div>
                      {e.operation} · {e.surface === "mcp" ? "MCP" : "REST"} ·{" "}
                      {e.server_kind}
                    </div>
                  </td>
                  <td>
                    {e.key_id} · {e.team_id || "no team"}
                    <div>credential: {e.credential_source}</div>
                    {e.subject && <div>for {e.subject}</div>}
                  </td>
                  <td>
                    <span className={`mcp-audit-state ${e.state}`}>
                      {e.state}
                    </span>
                    <div>
                      {e.sent ? "sent" : "not sent"}
                      {e.http_status ? ` · ${e.http_status}` : ""}
                      {e.error_code ? ` · ${e.error_code}` : ""}
                      {e.tool_error ? " · tool error" : ""}
                    </div>
                  </td>
                  <td>
                    <code>{e.request_id}</code>
                    <div>
                      {e.id}
                      {e.idempotent ? " · idempotent" : ""}
                    </div>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {next && (
        <div className="identity-actions">
          <button
            type="button"
            className="identity-link"
            disabled={busy}
            onClick={() => void load(next)}
          >
            Load more
          </button>
        </div>
      )}
    </section>
  );
}
