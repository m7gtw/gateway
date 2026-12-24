import { playgroundTraceparent } from "./playgroundProtocol.ts";
import { inferenceTarget } from "./playgroundAuth.ts";
import { validInferenceCredential } from "./inferenceCredential.ts";
export type MCPTool = {
  name: string;
  description?: string;
  inputSchema: Record<string, unknown>;
};
export class MCPExecutionError extends Error {}
export async function mcpOperation(
  input: {
    serverID: string;
    key: string;
    signal: AbortSignal;
    tool?: string;
    arguments?: string;
  },
  fetcher: typeof fetch = fetch,
): Promise<{ tools?: MCPTool[]; result?: unknown; requestID: string }> {
  if (
    !/^[A-Za-z0-9_.-]{1,128}$/.test(input.serverID) ||
    input.serverID === "." ||
    input.serverID === ".." ||
    !validInferenceCredential(input.key)
  )
    throw new MCPExecutionError("Review the server and gateway inference key.");
  let body: string | undefined;
  if (input.tool !== undefined) {
    if (!/^[A-Za-z0-9_.-]{1,128}$/.test(input.tool))
      throw new MCPExecutionError("Select a valid tool.");
    const raw = input.arguments || "{}";
    if (new TextEncoder().encode(raw).length > 65536)
      throw new MCPExecutionError("Arguments exceed 64 KiB.");
    let args: unknown;
    try {
      args = JSON.parse(raw);
    } catch {
      throw new MCPExecutionError("Arguments must be a JSON object.");
    }
    if (!args || typeof args !== "object" || Array.isArray(args))
      throw new MCPExecutionError("Arguments must be a JSON object.");
    body = JSON.stringify({ name: input.tool, arguments: args });
  }
  input.signal.throwIfAborted();
  const target = inferenceTarget(
    `/v1/mcp/servers/${encodeURIComponent(input.serverID)}/tools${body ? "/call" : ""}`,
    input.key,
  );
  const response = await fetcher(target.url, {
    method: body ? "POST" : "GET",
    credentials: target.credentials,
    cache: "no-store",
    redirect: "error",
    referrerPolicy: "no-referrer",
    signal: input.signal,
    headers: {
      ...target.headers,
      "Content-Type": "application/json",
      "X-Request-Id": crypto.randomUUID(),
      traceparent: playgroundTraceparent(),
    },
    body,
  });
  if (!response.ok) {
    await response.body?.cancel();
    throw new MCPExecutionError(
      response.status === 400
        ? "Arguments do not match the supported schema."
        : response.status === 401 || response.status === 403
          ? "This gateway key is invalid or lacks MCP permissions."
          : response.status === 404
            ? "Server or tool unavailable for this key and boot trust."
            : "MCP operation failed. A tool call is never retried automatically.",
    );
  }
  if (
    !response.headers.get("Content-Type")?.startsWith("application/json") ||
    !response.body
  ) {
    await response.body?.cancel();
    throw new MCPExecutionError("MCP returned an unsupported response.");
  }
  const reader = response.body.getReader();
  const chunks: Uint8Array[] = [];
  let bytes = 0;
  try {
    for (;;) {
      input.signal.throwIfAborted();
      const next = await reader.read();
      if (next.done) break;
      bytes += next.value.length;
      if (bytes > 2 << 20)
        throw new MCPExecutionError("MCP response exceeded its display limit.");
      chunks.push(next.value);
    }
  } finally {
    await reader.cancel().catch(() => {});
    reader.releaseLock();
  }
  const raw = new Uint8Array(bytes);
  let offset = 0;
  for (const chunk of chunks) {
    raw.set(chunk, offset);
    offset += chunk.length;
  }
  let data: { protocol_version?: unknown; data?: unknown; result?: unknown };
  try {
    data = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(raw));
  } catch {
    throw new MCPExecutionError("MCP returned invalid JSON.");
  }
  if (data.protocol_version !== "2025-11-25")
    throw new MCPExecutionError("MCP protocol profile mismatch.");
  if (body) {
    if (!data.result || typeof data.result !== "object")
      throw new MCPExecutionError("MCP result is unavailable.");
    return {
      result: data.result,
      requestID: response.headers.get("X-Request-Id") || "",
    };
  }
  if (
    !Array.isArray(data.data) ||
    data.data.length > 256 ||
    data.data.some(
      (tool: MCPTool) =>
        !tool ||
        typeof tool.name !== "string" ||
        !/^[A-Za-z0-9_.-]{1,128}$/.test(tool.name) ||
        !tool.inputSchema ||
        typeof tool.inputSchema !== "object" ||
        Array.isArray(tool.inputSchema),
    )
  )
    throw new MCPExecutionError("MCP tool list is invalid.");
  return {
    tools: data.data as MCPTool[],
    requestID: response.headers.get("X-Request-Id") || "",
  };
}
