import { Help } from "./Help";
import { useState } from "react";
import type { MCPExecutionView } from "./api.ts";
import "./mcpExecution.css";

// MCP ingress: the gateway is an MCP server (2025-11-25,
// Streamable HTTP) per execution-trusted server, and with composition
// one endpoint over the approved servers. This panel only shows
// endpoints and a client configuration with a key placeholder: it never
// holds a key and never connects.

type Server = { id: string; name: string; execution_trusted?: boolean };

export function MCPIngressPanel({
  enabled,
  composed,
  apps_enabled,
  servers,
  mcp_execution,
  protocol,
}: {
  enabled: boolean;
  composed: boolean;
  // The mcp_apps flag: the policy line shows only when it is on.
  apps_enabled: boolean;
  servers: Server[];
  mcp_execution?: MCPExecutionView;
  // Served revisions: 2025-11-25 alone unless the
  // mcp_protocol_2026_07_28 flag is on.
  protocol?: { ingress_versions: string[]; upstream_default: string };
}) {
  const [chosen, setChosen] = useState("");
  // The mcp_execution.ingress and .composition boot blocks, read-only.
  const ingress = mcp_execution?.ingress;
  const composition = mcp_execution?.composition;
  const apps = apps_enabled ? mcp_execution?.apps : undefined;
  if (!enabled) return null;
  const versions = protocol?.ingress_versions?.length
    ? protocol.ingress_versions
    : ["2025-11-25"];
  const origin = ingress?.public_url?.replace(/\/$/, "") || location.origin;
  const trusted = servers.filter((s) => s.execution_trusted);
  const options = [
    ...(composed ? [{ id: "", name: "All approved servers (composed)" }] : []),
    ...trusted,
  ];
  const current = options.find((o) => o.id === chosen) || options[0];
  const path = !current
    ? ""
    : current.id
      ? `/v1/mcp/servers/${encodeURIComponent(current.id)}/mcp`
      : "/v1/mcp";
  const name = current?.id || "m7gtw";
  const snippet = JSON.stringify(
    {
      mcpServers: {
        [name]: {
          type: "http",
          url: origin + path,
          headers: {
            Authorization: "Bearer <gateway key with mcp:read and mcp:execute>",
          },
        },
      },
    },
    null,
    2,
  );
  return (
    <section className="panel mcp-execution" aria-label="MCP ingress">
      <div className="mcp-execution-heading">
        <div>
          <div className="eyebrow violet">MCP / INGRESS</div>
          <h2 aria-label="Connect an MCP client">
            Connect an MCP client
            <Help>
              Any MCP client speaking protocol {versions.join(" or ")} over
              Streamable HTTP can use the tools its gateway key may run. Tools
              only: no resources, prompts or sampling.{" "}
              {versions.includes("2025-11-25") && (
                <>
                  2025-11-25 sessions belong to the key that opened them and
                  expire after {ingress?.session_ttl_seconds || 3600} s idle; at
                  most {ingress?.max_sessions_per_key || 16} open per key.{" "}
                </>
              )}
              {versions.includes("2026-07-28") &&
                "2026-07-28 requests are stateless: each is authorized and audited on its own."}
            </Help>
          </h2>
          {protocol && (
            <p
              className="mcp-execution-note"
              aria-label="MCP protocol revisions"
            >
              Ingress revisions: {versions.join(", ")} · upstream policy:{" "}
              {protocol.upstream_default}
            </p>
          )}
        </div>
      </div>
      {options.length === 0 ? (
        <p className="mcp-execution-note">No server has execution trust yet.</p>
      ) : (
        <>
          <label className="mcp-ingress-choice">
            Endpoint
            <select
              value={current?.id ?? ""}
              onChange={(e) => setChosen(e.target.value)}
            >
              {options.map((o) => (
                <option key={o.id || "composed"} value={o.id}>
                  {o.name}
                  {o.id ? ` (${o.id})` : ""}
                </option>
              ))}
            </select>
          </label>
          <p className="mcp-execution-note">
            <code>{origin + path}</code>
          </p>
          {current && !current.id && (
            <p className="mcp-execution-note">
              Composes{" "}
              {composition?.servers.length
                ? composition.servers.join(", ")
                : "no server yet (mcp_execution.composition.servers)"}
              . Tools are named server__tool and each call keeps that
              server&apos;s grants; a server slower than{" "}
              {composition?.discovery_timeout_seconds || 10} s is left out of
              the listing, and a listing page holds{" "}
              {composition?.page_size || 100} tools.
            </p>
          )}
          {ingress && (
            <p className="mcp-execution-note" aria-label="MCP ingress settings">
              Configured revisions {ingress.protocol_versions.join(", ")};
              closed sessions are kept {ingress.session_retention_days} days
              (mcp_execution.ingress, restart required to change).
            </p>
          )}
          {apps && (
            <p className="mcp-execution-note" aria-label="MCP Apps policy">
              MCP Apps (mcp_apps): max_resource_bytes {apps.max_resource_bytes},
              allowed_domains {apps.allowed_domains.join(", ") || "none"},
              permissions {apps.permissions}, composed_app_only_tools{" "}
              {apps.composed_app_only_tools} (mcp_execution.apps; edited below,
              applies from the next request).
            </p>
          )}
          <pre
            className="mcp-ingress-snippet"
            aria-label="MCP client configuration"
          >
            {snippet}
          </pre>
        </>
      )}
    </section>
  );
}
