import { bearerFailure, bearerJSON } from "./playgroundBearer.ts";
import { PlaygroundError } from "./playgroundProtocol.ts";

// Tools in the Playground Chat (playground_tools). The Playground
// never runs a tool on its own: the model's tool calls are shown, and each
// result is either typed by the user or fetched from the gateway's MCP or
// code-mode routes when the user clicks Run.

export const toolLimits = {
  tools: 16,
  userTools: 8,
  description: 1024,
  schemaBytes: 16 * 1024,
  argumentsBytes: 64 * 1024,
  resultCharacters: 32 * 1024,
  calls: 8,
  program: 16 * 1024,
};

export const toolNamePattern = /^[A-Za-z0-9_-]{1,64}$/;

// Where a tool's result comes from when the model calls it.
export type ToolOrigin =
  | { kind: "function" }
  | { kind: "mcp"; server: string; tool: string }
  | { kind: "code_mode" };

export type ToolSpec = {
  name: string;
  description: string;
  parameters: Record<string, unknown>;
  origin: ToolOrigin;
};

// A user-defined function as typed in the form; validated by functionTool.
export type ToolDraft = { name: string; description: string; schema: string };
export const emptyToolDraft: ToolDraft = {
  name: "",
  description: "",
  schema: '{"type": "object", "properties": {}}',
};

export type ToolChoice = "auto" | "none" | "required";

export type ToolCall = { id: string; name: string; arguments: string };

function plainObject(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

export function functionTool(
  draft: ToolDraft,
): { ok: true; tool: ToolSpec } | { ok: false; error: string } {
  const name = draft.name.trim();
  if (!toolNamePattern.test(name))
    return {
      ok: false,
      error: "A tool name has 1-64 letters, digits, _ or -.",
    };
  if (draft.description.length > toolLimits.description)
    return {
      ok: false,
      error: `Tool ${name}: the description is limited to ${toolLimits.description} characters.`,
    };
  if (new TextEncoder().encode(draft.schema).length > toolLimits.schemaBytes)
    return {
      ok: false,
      error: `Tool ${name}: the JSON schema is limited to 16 KiB.`,
    };
  let schema: unknown;
  try {
    schema = JSON.parse(draft.schema || "{}");
  } catch {
    return { ok: false, error: `Tool ${name}: the schema is not valid JSON.` };
  }
  if (!plainObject(schema))
    return {
      ok: false,
      error: `Tool ${name}: the schema must be a JSON object.`,
    };
  return {
    ok: true,
    tool: {
      name,
      description: draft.description.trim(),
      parameters: schema,
      origin: { kind: "function" },
    },
  };
}

// toolSet validates the whole set: names are unique and the count bounded.
export function toolSet(
  drafts: ToolDraft[],
  extra: ToolSpec[],
): { ok: true; tools: ToolSpec[] } | { ok: false; error: string } {
  if (drafts.length > toolLimits.userTools)
    return {
      ok: false,
      error: `Up to ${toolLimits.userTools} function tools.`,
    };
  const tools: ToolSpec[] = [];
  for (const d of drafts) {
    const r = functionTool(d);
    if (!r.ok) return r;
    tools.push(r.tool);
  }
  tools.push(...extra);
  if (tools.length > toolLimits.tools)
    return { ok: false, error: `Up to ${toolLimits.tools} tools in all.` };
  const names = new Set<string>();
  for (const t of tools) {
    if (names.has(t.name))
      return { ok: false, error: `Two tools are named ${t.name}.` };
    names.add(t.name);
  }
  return { ok: true, tools };
}

// The Chat Completions shape of a tool set and its choice.
export function chatToolFields(tools: ToolSpec[], choice: ToolChoice) {
  if (!tools.length) return {};
  return {
    tools: tools.map((t) => ({
      type: "function",
      function: {
        name: t.name,
        ...(t.description ? { description: t.description } : {}),
        parameters: t.parameters,
      },
    })),
    tool_choice: choice,
  };
}

// mcpToolName maps an MCP server tool to a model-visible function name,
// unique within taken.
export function mcpToolName(
  server: string,
  tool: string,
  taken: Set<string>,
): string {
  const base = `mcp_${server}_${tool}`.replace(/[^A-Za-z0-9_-]/g, "_");
  let name = base.slice(0, 64);
  for (let n = 2; taken.has(name); n++) {
    const suffix = `_${n}`;
    name = base.slice(0, 64 - suffix.length) + suffix;
  }
  return name;
}

// The code-mode tool: the model writes a program that the gateway runs in
// its sandbox, with only the authorized MCP tools reachable.
export const codeModeTool: ToolSpec = {
  name: "code_mode",
  description:
    "Run a short JavaScript function body in the gateway sandbox. It can call tools.search(query, limit), tools.schema(server_id, tool) and tools.call(server_id, tool, args) for the MCP tools this key may use, and returns a JSON value.",
  parameters: {
    type: "object",
    properties: {
      program: {
        type: "string",
        description: "JavaScript function body; return the result.",
      },
    },
    required: ["program"],
  },
  origin: { kind: "code_mode" },
};

// parseToolCalls reads a Chat Completions tool_calls array, bounded.
export function parseToolCalls(value: unknown): ToolCall[] | undefined {
  if (!Array.isArray(value) || !value.length) return undefined;
  if (value.length > toolLimits.calls)
    throw new PlaygroundError(
      `The model requested more than ${toolLimits.calls} tool calls.`,
    );
  return value.map((call) => {
    if (
      !plainObject(call) ||
      call.type !== "function" ||
      typeof call.id !== "string" ||
      !/^[A-Za-z0-9_.:-]{1,128}$/.test(call.id) ||
      !plainObject(call.function) ||
      typeof call.function.name !== "string" ||
      !toolNamePattern.test(call.function.name) ||
      typeof call.function.arguments !== "string" ||
      call.function.arguments.length > toolLimits.argumentsBytes
    )
      throw new PlaygroundError("The model returned an invalid tool call.");
    return {
      id: call.id,
      name: call.function.name,
      arguments: call.function.arguments,
    };
  });
}

export type MCPServer = { id: string; name: string };

// listMCPServers lists the MCP servers this key may use (GET /v1/mcp/servers);
// the gateway filters them by the key's scopes and approvals.
export async function listMCPServers(
  key: string,
  signal: AbortSignal,
  fetcher: typeof fetch = fetch,
): Promise<MCPServer[]> {
  const r = await bearerJSON("/v1/mcp/servers", { key, signal }, fetcher);
  if (r.status !== 200)
    throw new PlaygroundError(bearerFailure(r.status, "MCP servers"));
  const data = r.data?.data;
  if (!Array.isArray(data) || data.length > 256)
    throw new PlaygroundError("The MCP server list is invalid.");
  return data
    .filter(
      (s: any) =>
        plainObject(s) &&
        typeof s.id === "string" &&
        /^[a-z][a-z0-9_-]{0,63}$/.test(s.id) &&
        !s.disabled,
    )
    .map((s: any) => ({
      id: s.id,
      name: typeof s.name === "string" ? s.name.slice(0, 128) : s.id,
    }));
}

// runCodeMode sends one program to POST /v1/mcp/code/execute and returns the
// run's outcome as the text handed back to the model.
export async function runCodeMode(
  key: string,
  args: string,
  signal: AbortSignal,
  fetcher: typeof fetch = fetch,
): Promise<{ text: string; requestID: string }> {
  let program: unknown;
  try {
    program = JSON.parse(args)?.program;
  } catch {
    program = undefined;
  }
  if (typeof program !== "string" || !program.trim())
    throw new PlaygroundError("The code-mode call has no program.");
  if (new TextEncoder().encode(program).length > toolLimits.program)
    throw new PlaygroundError("Code-mode programs are limited to 16 KiB.");
  const r = await bearerJSON(
    "/v1/mcp/code/execute",
    { key, signal, method: "POST", body: { program } },
    fetcher,
  );
  if (r.status !== 200)
    throw new PlaygroundError(bearerFailure(r.status, "code mode"));
  const d = r.data ?? {};
  const outcome: Record<string, unknown> = {
    status: typeof d.status === "string" ? d.status : "unknown",
  };
  if (d.result !== undefined) outcome.result = d.result;
  if (typeof d.error === "string") outcome.error = d.error.slice(0, 2000);
  return {
    text: boundedResult(JSON.stringify(outcome)),
    requestID: r.requestID,
  };
}

export function boundedResult(text: string): string {
  return text.length > toolLimits.resultCharacters
    ? text.slice(0, toolLimits.resultCharacters)
    : text;
}
