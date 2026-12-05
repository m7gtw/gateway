import type { MCPExecutionView } from "./api.ts";
import "./mcpExecution.css";

// The boot values of the mcp_execution block that no other MCP panel shows:
// the upstream protocol policy, the OpenAPI source bounds, the
// scheduled-check defaults and the per-server protocol, authentication and
// scheduling choices. Read-only: a configuration rollout changes them. The
// trust half of the block (endpoint URLs, OAuth, token exchange, tool
// grants, credential names) is never served, so it is not here.
export function MCPExecutionSettingsPanel({
  mcp_execution,
  openapi_enabled,
  schedule_enabled,
}: {
  mcp_execution?: MCPExecutionView;
  openapi_enabled: boolean;
  schedule_enabled: boolean;
}) {
  if (!mcp_execution) return null;
  const openapi = mcp_execution.openapi;
  const scheduled_health = mcp_execution.scheduled_health;
  const servers = mcp_execution.servers;
  return (
    <section
      className="panel mcp-execution"
      aria-label="MCP execution boot settings"
    >
      <div className="mcp-execution-heading">
        <div>
          <div className="eyebrow violet">MCP / BOOT SETTINGS</div>
          <h2>Execution settings</h2>
          <p>
            Upstream protocol policy {mcp_execution.protocol_version}{" "}
            (mcp_execution.protocol_version). Restart required to change.
          </p>
        </div>
      </div>
      {openapi_enabled && (
        <p className="mcp-execution-note" aria-label="OpenAPI source limits">
          OpenAPI sources: a document up to {openapi.max_spec_bytes} bytes and{" "}
          {openapi.max_operations} operations; a call answer up to{" "}
          {openapi.max_response_bytes} bytes within{" "}
          {openapi.request_timeout_seconds} s (mcp_execution.openapi).
        </p>
      )}
      {schedule_enabled && (
        <p className="mcp-execution-note" aria-label="Scheduled check settings">
          Scheduled checks: {scheduled_health.default_enabled ? "on" : "off"} by
          default, every {scheduled_health.interval_seconds} s with up to{" "}
          {scheduled_health.jitter_seconds} s of jitter,{" "}
          {scheduled_health.timeout_seconds} s per check and at most{" "}
          {scheduled_health.max_per_tick} servers per pass
          (mcp_execution.scheduled_health).
        </p>
      )}
      {servers.length > 0 && (
        <div className="mcp-search-results">
          <table className="data-table" aria-label="MCP boot servers">
            <thead>
              <tr>
                <th>Server</th>
                <th>Authentication</th>
                <th>Protocol</th>
                <th>User credential</th>
                <th>Scheduled</th>
              </tr>
            </thead>
            <tbody>
              {servers.map((s) => (
                <tr key={s.id}>
                  <td>
                    <code>{s.id}</code>
                  </td>
                  <td>{s.auth || "boot or team credential"}</td>
                  <td>{s.protocol_version || "inherits"}</td>
                  <td>{s.allow_user_credential ? "allowed" : "no"}</td>
                  <td>
                    {s.scheduled_health === undefined
                      ? "inherits"
                      : s.scheduled_health
                        ? "on"
                        : "off"}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}
