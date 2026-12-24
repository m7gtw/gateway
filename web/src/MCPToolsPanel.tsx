import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import {
  mcpOperation,
  MCPExecutionError,
  type MCPTool,
} from "./mcpExecutionClient";
import "./mcpExecution.css";
export function MCPToolsPanel({
  servers,
  enabled,
}: {
  servers: { id: string; name: string; disabled?: boolean }[];
  enabled: boolean;
}) {
  const [server, setServer] = useState("");
  const [key, setKey] = useState("");
  const [tools, setTools] = useState<MCPTool[]>([]);
  const [tool, setTool] = useState("");
  const [args, setArgs] = useState("{}");
  const [consent, setConsent] = useState(false);
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  const [result, setResult] = useState("");
  const [requestID, setRequestID] = useState("");
  const active = useRef<AbortController | null>(null);
  const generation = useRef(0);
  function reset() {
    generation.current++;
    active.current?.abort();
    active.current = null;
    setBusy(false);
    setTools([]);
    setTool("");
    setConsent(false);
    setResult("");
    setRequestID("");
    setMessage("");
  }
  useEffect(
    () => () => {
      generation.current++;
      active.current?.abort();
    },
    [],
  );
  useEffect(() => {
    reset();
  }, [enabled]);
  useEffect(() => {
    if (server && !servers.some((s) => s.id === server && !s.disabled)) {
      reset();
      setServer("");
    }
  }, [servers, server]);
  async function run(call: boolean) {
    if (busy || !enabled || (call && !consent)) return;
    const controller = new AbortController();
    active.current = controller;
    const current = ++generation.current;
    setBusy(true);
    setMessage("");
    setResult("");
    setConsent(false);
    const timer = setTimeout(() => controller.abort(), 35000);
    try {
      const reply = await mcpOperation({
        serverID: server,
        key,
        signal: controller.signal,
        ...(call ? { tool, arguments: args } : {}),
      });
      if (generation.current !== current) return;
      setRequestID(reply.requestID);
      if (call) {
        const text = JSON.stringify(reply.result, null, 2);
        setResult(
          text.length > 16000
            ? text.slice(0, 16000) +
                "\n… Display truncated; response exceeded 16,000 characters."
            : text,
        );
      } else {
        setTools(reply.tools || []);
        setTool(reply.tools?.[0]?.name || "");
        if (!reply.tools?.length)
          setMessage(
            "No authorized tools with supported schemas were returned.",
          );
      }
    } catch (error) {
      if (generation.current === current)
        setMessage(
          controller.signal.aborted
            ? "Operation cancelled. An upstream side effect may already have occurred; inspect it before calling again."
            : error instanceof MCPExecutionError
              ? error.message
              : "MCP operation failed. Review connectivity and permissions.",
        );
    } finally {
      clearTimeout(timer);
      if (generation.current === current) {
        active.current = null;
        setBusy(false);
      }
    }
  }
  if (!enabled) return null;
  const selected = tools.find((item) => item.name === tool);
  return (
    <section className="panel mcp-execution" aria-label="MCP tool execution">
      <div className="mcp-execution-heading">
        <div>
          <div className="eyebrow violet">TOOLS / EXPLICIT EXECUTION</div>
          <h2 aria-label="MCP tools">
            MCP tools
            <Help>
              <span className="help-paragraph">
                Legacy Streamable HTTP · 2025-11-25. Your inference key and
                operator grants authorize each tool.
              </span>
              <span className="help-paragraph">
                Key kept only in this page’s memory. Listing tools makes an
                upstream connection. Registry access alone does not grant
                execution.
              </span>
            </Help>
          </h2>
        </div>
        <button
          type="button"
          className="identity-button"
          onClick={() => {
            reset();
            setKey("");
            setArgs("{}");
          }}
        >
          Clear session
        </button>
      </div>
      <div className="mcp-execution-grid">
        <label>
          MCP server
          <select
            aria-label="MCP server"
            value={server}
            onChange={(e) => {
              reset();
              setServer(e.target.value);
            }}
          >
            <option value="">Select server</option>
            {servers
              .filter((s) => !s.disabled)
              .map((s) => (
                <option key={s.id} value={s.id}>
                  {s.name} · {s.id}
                </option>
              ))}
          </select>
        </label>
        <label>
          MCP gateway inference key
          <input
            type="password"
            autoComplete="off"
            spellCheck={false}
            maxLength={16384}
            value={key}
            onChange={(e) => {
              reset();
              setKey(e.target.value);
            }}
            placeholder="Key with mcp:read + mcp:execute"
          />
        </label>
      </div>

      <div className="identity-actions">
        <button
          type="button"
          className="identity-button"
          disabled={busy || !server || key.length < 16}
          onClick={() => void run(false)}
        >
          List authorized tools
        </button>
        {busy && (
          <button
            type="button"
            className="identity-button"
            onClick={(e) => {
              e.preventDefault();
              generation.current++;
              active.current?.abort();
              active.current = null;
              setBusy(false);
              setConsent(false);
              setMessage(
                "Operation cancelled. Upstream side effects may already have occurred.",
              );
            }}
          >
            Cancel MCP operation
          </button>
        )}
      </div>
      {tools.length > 0 && (
        <div className="mcp-execution-grid mcp-execution-workspace">
          <div>
            <label>
              Authorized tool
              <select
                aria-label="Authorized tool"
                value={tool}
                onChange={(e) => {
                  setTool(e.target.value);
                  setConsent(false);
                  setResult("");
                }}
              >
                {tools.map((item) => (
                  <option key={item.name}>{item.name}</option>
                ))}
              </select>
            </label>
            <p>{selected?.description}</p>
            <label>
              Tool arguments (JSON)
              <textarea
                aria-label="Tool arguments (JSON)"
                value={args}
                maxLength={65536}
                onChange={(e) => {
                  setArgs(e.target.value);
                  setConsent(false);
                }}
                rows={9}
                spellCheck={false}
              />
            </label>
            <label className="mcp-execution-consent">
              <input
                type="checkbox"
                checked={consent}
                disabled={busy}
                onChange={(e) => setConsent(e.target.checked)}
              />
              I reviewed the tool and arguments and authorize this one call,
              including possible side effects.
            </label>
            <button
              type="button"
              className="identity-button primary"
              disabled={busy || !consent || !tool}
              onClick={() => void run(true)}
            >
              Execute tool once
            </button>
          </div>
          <details>
            <summary>Supported input schema</summary>
            <pre>{JSON.stringify(selected?.inputSchema, null, 2)}</pre>
          </details>
        </div>
      )}
      {message && (
        <div className="identity-message" role="status">
          {message}
        </div>
      )}
      {requestID && (
        <p className="mcp-execution-note">
          Request ID: <code>{requestID}</code>
        </p>
      )}
      {result && (
        <div>
          <h3>Tool result</h3>
          <pre className="mcp-execution-result">{result}</pre>
          <p className="mcp-execution-note">
            Tool output is untrusted data. Links, resources, HTML and embedded
            images are never executed or fetched.
          </p>
        </div>
      )}
    </section>
  );
}
