import { useEffect, useRef, useState } from "react";
import { Play, Plus, Trash2, Wrench } from "lucide-react";
import type { Config } from "./api";
import { mcpOperation, type MCPTool } from "./mcpExecutionClient";
import { PlaygroundError } from "./playgroundProtocol";
import {
  boundedResult,
  codeModeTool,
  emptyToolDraft,
  listMCPServers,
  mcpToolName,
  runCodeMode,
  toolLimits,
  type MCPServer,
  type ToolCall,
  type ToolChoice,
  type ToolDraft,
  type ToolSpec,
} from "./playgroundToolSpec";

// toolsAvailable: the Tools controls of the Chat tab.
export function toolsAvailable(config: Config) {
  const f = config.features;
  const on = Boolean(f.playground && f.playground_tools);
  return {
    enabled: on,
    mcp: on && Boolean(f.mcp_registry && f.mcp_execution),
    codeMode:
      on &&
      Boolean(
        f.mcp_code_mode &&
          f.mcp_registry &&
          f.mcp_execution &&
          f.extensions &&
          f.extension_javascript,
      ),
  };
}

export function PlaygroundToolsEditor({
  available,
  gatewayKey,
  disabled,
  drafts,
  onDrafts,
  choice,
  onChoice,
  mcpTools,
  onMcpTools,
  codeMode,
  onCodeMode,
  error,
  session,
}: {
  available: ReturnType<typeof toolsAvailable>;
  gatewayKey: string;
  disabled: boolean;
  drafts: ToolDraft[];
  onDrafts: (d: ToolDraft[]) => void;
  choice: ToolChoice;
  onChoice: (c: ToolChoice) => void;
  mcpTools: ToolSpec[];
  onMcpTools: (t: ToolSpec[]) => void;
  codeMode: boolean;
  onCodeMode: (on: boolean) => void;
  error: string;
  session: number;
}) {
  const [servers, setServers] = useState<MCPServer[] | null>(null);
  const [server, setServer] = useState("");
  const [serverTools, setServerTools] = useState<MCPTool[] | null>(null);
  const [mcpError, setMcpError] = useState("");
  const [loading, setLoading] = useState(false);
  const abort = useRef<AbortController | null>(null);
  useEffect(() => {
    // A cleared session or another key forgets what the old key could list.
    abort.current?.abort();
    setServers(null);
    setServer("");
    setServerTools(null);
    setMcpError("");
    setLoading(false);
  }, [session, gatewayKey]);
  useEffect(() => () => abort.current?.abort(), []);
  const update = (i: number, patch: Partial<ToolDraft>) =>
    onDrafts(drafts.map((d, n) => (n === i ? { ...d, ...patch } : d)));
  async function loadServers() {
    abort.current?.abort();
    const a = new AbortController();
    abort.current = a;
    setLoading(true);
    setMcpError("");
    try {
      const list = await listMCPServers(gatewayKey.trim(), a.signal);
      if (a.signal.aborted) return;
      setServers(list);
      setServer(list[0]?.id ?? "");
      setServerTools(null);
    } catch (e) {
      if (!a.signal.aborted)
        setMcpError(
          e instanceof PlaygroundError ? e.message : "MCP servers unavailable.",
        );
    } finally {
      if (!a.signal.aborted) setLoading(false);
    }
  }
  async function loadTools() {
    abort.current?.abort();
    const a = new AbortController();
    abort.current = a;
    setLoading(true);
    setMcpError("");
    try {
      const r = await mcpOperation({
        serverID: server,
        key: gatewayKey.trim(),
        signal: a.signal,
      });
      if (!a.signal.aborted) setServerTools(r.tools ?? []);
    } catch (e) {
      if (!a.signal.aborted)
        setMcpError(e instanceof Error ? e.message : "MCP tools unavailable.");
    } finally {
      if (!a.signal.aborted) setLoading(false);
    }
  }
  function toggle(tool: MCPTool, on: boolean) {
    const others = mcpTools.filter(
      (t) =>
        !(
          t.origin.kind === "mcp" &&
          t.origin.server === server &&
          t.origin.tool === tool.name
        ),
    );
    if (!on) return onMcpTools(others);
    const taken = new Set([
      ...others.map((t) => t.name),
      ...drafts.map((d) => d.name.trim()),
      codeModeTool.name,
    ]);
    onMcpTools([
      ...others,
      {
        name: mcpToolName(server, tool.name, taken),
        description: (tool.description ?? "").slice(0, toolLimits.description),
        parameters: tool.inputSchema,
        origin: { kind: "mcp", server, tool: tool.name },
      },
    ]);
  }
  return (
    <fieldset
      className="playground-parameters playground-tools"
      disabled={disabled}
    >
      <legend>Tools</legend>
      <p className="muted">
        Tools the model may call. Nothing runs by itself: you answer each call
        or run it through the gateway with a click.
      </p>
      {drafts.map((d, i) => (
        <div className="playground-tool" key={i}>
          <label htmlFor={`playground-tool-name-${i}`}>Tool {i + 1} name</label>
          <input
            id={`playground-tool-name-${i}`}
            maxLength={64}
            value={d.name}
            onChange={(e) => update(i, { name: e.target.value })}
            placeholder="get_weather"
          />
          <label htmlFor={`playground-tool-description-${i}`}>
            Tool {i + 1} description
          </label>
          <input
            id={`playground-tool-description-${i}`}
            maxLength={toolLimits.description}
            value={d.description}
            onChange={(e) => update(i, { description: e.target.value })}
          />
          <label htmlFor={`playground-tool-schema-${i}`}>
            Tool {i + 1} parameters (JSON schema)
          </label>
          <textarea
            id={`playground-tool-schema-${i}`}
            rows={4}
            spellCheck={false}
            maxLength={toolLimits.schemaBytes}
            value={d.schema}
            onChange={(e) => update(i, { schema: e.target.value })}
          />
          <button
            type="button"
            className="identity-link danger"
            onClick={() => onDrafts(drafts.filter((_, n) => n !== i))}
          >
            <Trash2 size={13} /> Remove tool {i + 1}
          </button>
        </div>
      ))}
      {drafts.length < toolLimits.userTools && (
        <button
          type="button"
          className="identity-button"
          onClick={() => onDrafts([...drafts, { ...emptyToolDraft }])}
        >
          <Plus size={14} /> Add function tool
        </button>
      )}
      {available.mcp && (
        <div className="playground-tool-mcp">
          <strong>MCP tools</strong>
          <p className="muted">
            Only the servers and tools this inference key may use are listed.
          </p>
          {servers === null ? (
            <button
              type="button"
              className="identity-button"
              disabled={!gatewayKey.trim() || loading}
              onClick={() => void loadServers()}
            >
              Load MCP servers
            </button>
          ) : servers.length === 0 ? (
            <p className="muted" role="status">
              This key may not use any MCP server.
            </p>
          ) : (
            <>
              <label htmlFor="playground-mcp-server">MCP server</label>
              <select
                id="playground-mcp-server"
                value={server}
                onChange={(e) => {
                  setServer(e.target.value);
                  setServerTools(null);
                }}
              >
                {servers.map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.name}
                  </option>
                ))}
              </select>
              <button
                type="button"
                className="identity-button"
                disabled={!server || loading}
                onClick={() => void loadTools()}
              >
                Load tools
              </button>
              {serverTools && !serverTools.length && (
                <p className="muted">No tool on this server for this key.</p>
              )}
              {serverTools?.map((t) => (
                <label key={t.name} className="playground-check">
                  <input
                    type="checkbox"
                    checked={mcpTools.some(
                      (s) =>
                        s.origin.kind === "mcp" &&
                        s.origin.server === server &&
                        s.origin.tool === t.name,
                    )}
                    onChange={(e) => toggle(t, e.target.checked)}
                  />
                  {t.name}
                </label>
              ))}
            </>
          )}
          {mcpTools.length > 0 && (
            <p className="muted">
              Offered: {mcpTools.map((t) => t.name).join(", ")}
            </p>
          )}
          {mcpError && (
            <p className="form-error" role="status">
              {mcpError}
            </p>
          )}
        </div>
      )}
      {available.codeMode && (
        <label className="playground-check">
          <input
            type="checkbox"
            checked={codeMode}
            onChange={(e) => onCodeMode(e.target.checked)}
          />
          Code mode (the model writes a program the gateway runs in its sandbox)
        </label>
      )}
      <label htmlFor="playground-tool-choice">Tool choice</label>
      <select
        id="playground-tool-choice"
        value={choice}
        onChange={(e) => onChoice(e.target.value as ToolChoice)}
      >
        <option value="auto">auto</option>
        <option value="required">required</option>
        <option value="none">none</option>
      </select>
      {error && (
        <p className="form-error" role="status">
          {error}
        </p>
      )}
    </fieldset>
  );
}

// PlaygroundToolCalls shows the calls of the last assistant turn and takes
// one result per call. MCP and code-mode calls can run through the gateway
// on click; a function call's result is typed by the user.
export function PlaygroundToolCalls({
  calls,
  tools,
  gatewayKey,
  disabled,
  onSend,
  session,
}: {
  calls: ToolCall[];
  tools: ToolSpec[];
  gatewayKey: string;
  disabled: boolean;
  onSend: (results: { call: ToolCall; content: string }[]) => void;
  session: number;
}) {
  const [results, setResults] = useState<Record<string, string>>({});
  const [running, setRunning] = useState("");
  const [error, setError] = useState("");
  const abort = useRef<AbortController | null>(null);
  const ids = calls.map((c) => c.id).join(",");
  useEffect(() => {
    abort.current?.abort();
    setResults({});
    setRunning("");
    setError("");
  }, [ids, session]);
  useEffect(() => () => abort.current?.abort(), []);
  async function run(call: ToolCall, spec: ToolSpec) {
    abort.current?.abort();
    const a = new AbortController();
    abort.current = a;
    setRunning(call.id);
    setError("");
    try {
      let text = "";
      if (spec.origin.kind === "code_mode") {
        text = (await runCodeMode(gatewayKey.trim(), call.arguments, a.signal))
          .text;
      } else if (spec.origin.kind === "mcp") {
        const r = await mcpOperation({
          serverID: spec.origin.server,
          tool: spec.origin.tool,
          arguments: call.arguments,
          key: gatewayKey.trim(),
          signal: a.signal,
        });
        text = boundedResult(JSON.stringify(r.result));
      }
      if (!a.signal.aborted) setResults((all) => ({ ...all, [call.id]: text }));
    } catch (e) {
      if (!a.signal.aborted)
        setError(e instanceof Error ? e.message : "The tool call failed.");
    } finally {
      if (!a.signal.aborted) setRunning("");
    }
  }
  const complete = calls.every((c) => (results[c.id] ?? "").trim());
  return (
    <section
      className="playground-tool-calls"
      aria-label="Tool calls to answer"
    >
      <div className="playground-section-title">
        <Wrench size={16} />
        <h3>
          The model called{" "}
          {calls.length === 1 ? "a tool" : `${calls.length} tools`}
        </h3>
      </div>
      {calls.map((call, i) => {
        const spec = tools.find((t) => t.name === call.name);
        const runnable =
          spec &&
          (spec.origin.kind === "mcp" || spec.origin.kind === "code_mode");
        return (
          <article className="playground-tool-call" key={call.id}>
            <strong>{call.name}</strong>
            <pre aria-label={`Arguments of call ${i + 1}`}>
              {prettyJSON(call.arguments)}
            </pre>
            {!spec && (
              <p className="muted">
                This tool was not offered in this session.
              </p>
            )}
            <label htmlFor={`playground-tool-result-${i}`}>
              Result of call {i + 1}
            </label>
            <textarea
              id={`playground-tool-result-${i}`}
              rows={3}
              maxLength={toolLimits.resultCharacters}
              value={results[call.id] ?? ""}
              disabled={disabled || Boolean(running)}
              onChange={(e) =>
                setResults((all) => ({ ...all, [call.id]: e.target.value }))
              }
              placeholder={
                runnable ? "Type a result or run it" : "Type the tool's result"
              }
            />
            {runnable && (
              <button
                type="button"
                className="identity-button"
                disabled={disabled || Boolean(running) || !gatewayKey.trim()}
                onClick={() => void run(call, spec!)}
              >
                <Play size={14} />
                {spec!.origin.kind === "code_mode"
                  ? ` Run call ${i + 1} in code mode`
                  : ` Run call ${i + 1} with MCP`}
              </button>
            )}
          </article>
        );
      })}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <button
        type="button"
        className="primary"
        disabled={disabled || !complete || Boolean(running)}
        onClick={() =>
          onSend(
            calls.map((call) => ({ call, content: results[call.id].trim() })),
          )
        }
      >
        Send tool results
      </button>
    </section>
  );
}

export function prettyJSON(text: string): string {
  try {
    return JSON.stringify(JSON.parse(text), null, 2);
  } catch {
    return text;
  }
}
