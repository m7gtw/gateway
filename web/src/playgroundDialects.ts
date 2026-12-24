import { testCallMarker } from "./testCallHint.ts";
import { inferenceTarget } from "./playgroundAuth.ts";
import { optionHeaders } from "./playgroundOptionsWire.ts";
import {
  checkTurnInput,
  responseJourney,
  type PlaygroundMessage,
  type PlaygroundReply,
} from "./playgroundClient.ts";
import { costFromHeader } from "./playgroundCost.ts";
import { readBounded } from "./playgroundBearer.ts";
import {
  PlaygroundError,
  playgroundLimits,
  reportedCount,
  playgroundFailures,
  unsupportedPlaygroundResponse,
} from "./playgroundProtocol.ts";
import { readSSE } from "./playgroundSSE.ts";
import {
  toolLimits,
  toolNamePattern,
  type ToolCall,
  type ToolChoice,
  type ToolSpec,
} from "./playgroundToolSpec.ts";

// The Responses and Messages dialects of the Playground Chat
// (playground_dialects). The conversation model is the same as for Chat
// Completions; only its wire shape and the answer's parsing change.
export type Dialect = "chat" | "responses" | "messages";
export const dialects: { id: Dialect; label: string; path: string }[] = [
  { id: "chat", label: "Chat Completions", path: "/v1/chat/completions" },
  { id: "responses", label: "Responses", path: "/v1/responses" },
  { id: "messages", label: "Messages", path: "/v1/messages" },
];
export const messagesVersion = "2023-06-01";

function plainObject(value: unknown): value is Record<string, any> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

// Parameters each dialect has: one it lacks blocks the send, never dropped.
export function dialectParameterError(
  dialect: Dialect,
  parameters: Record<string, unknown>,
): string {
  const missing: Record<Dialect, string[]> = {
    chat: [],
    responses: ["stop", "seed"],
    messages: ["seed", "reasoning_effort", "response_format"],
  };
  const names: Record<string, string> = {
    stop: "Stop sequences",
    seed: "Seed",
    reasoning_effort: "Reasoning effort",
    response_format: "Response format",
  };
  const label = dialects.find((d) => d.id === dialect)!.label;
  for (const name of missing[dialect])
    if (parameters[name] !== undefined)
      return `${names[name]} is not part of the ${label} API. Clear it to send.`;
  return "";
}

function imageParts(uri: string) {
  const match = /^data:(image\/(?:png|jpeg|webp));base64,(.*)$/.exec(uri);
  return match ? { mediaType: match[1], data: match[2] } : null;
}

// responsesInput renders the conversation as Responses input items.
export function responsesInput(messages: PlaygroundMessage[]) {
  const items: unknown[] = [];
  for (const m of messages) {
    if (m.role === "tool") {
      items.push({
        type: "function_call_output",
        call_id: m.toolCallID,
        output: m.content,
      });
    } else if (m.role === "user") {
      items.push({
        role: "user",
        content: [
          { type: "input_text", text: m.content },
          ...(m.image ? [{ type: "input_image", image_url: m.image }] : []),
        ],
      });
    } else {
      // A reasoning model's reasoning items go back before its calls, as
      // returned: with store false the provider has no other copy.
      for (const r of m.replay ?? []) items.push(r);
      if (m.content)
        items.push({
          role: "assistant",
          content: [{ type: "output_text", text: m.content }],
        });
      for (const c of m.toolCalls ?? [])
        items.push({
          type: "function_call",
          call_id: c.id,
          name: c.name,
          arguments: c.arguments,
        });
    }
  }
  return items;
}

// messagesInput renders the conversation as Messages turns; the results of
// one assistant turn's tool calls go back in a single user turn.
export function messagesInput(messages: PlaygroundMessage[]) {
  const out: { role: string; content: unknown }[] = [];
  for (const m of messages) {
    if (m.role === "tool") {
      const block = {
        type: "tool_result",
        tool_use_id: m.toolCallID,
        content: m.content,
      };
      const last = out[out.length - 1];
      if (
        last?.role === "user" &&
        Array.isArray(last.content) &&
        last.content.every((b: any) => b.type === "tool_result")
      )
        last.content.push(block);
      else out.push({ role: "user", content: [block] });
    } else if (m.role === "user") {
      const image = m.image ? imageParts(m.image) : null;
      out.push({
        role: "user",
        content: image
          ? [
              { type: "text", text: m.content },
              {
                type: "image",
                source: {
                  type: "base64",
                  media_type: image.mediaType,
                  data: image.data,
                },
              },
            ]
          : m.content,
      });
    } else {
      const blocks: unknown[] = [];
      if (m.content) blocks.push({ type: "text", text: m.content });
      for (const c of m.toolCalls ?? []) {
        let input: unknown = {};
        try {
          input = JSON.parse(c.arguments || "{}");
        } catch {
          input = {};
        }
        blocks.push({ type: "tool_use", id: c.id, name: c.name, input });
      }
      out.push({
        role: "assistant",
        content:
          blocks.length === 1 && m.content && !m.toolCalls?.length
            ? m.content
            : blocks,
      });
    }
  }
  return out;
}

// dialectBody is the request body of one turn in the dialect, as sent and as
// shown in Get code.
export function dialectBody(
  dialect: Exclude<Dialect, "chat">,
  input: {
    model: string;
    system?: string;
    messages: PlaygroundMessage[];
    maxTokens?: number;
    temperature?: number | null;
    parameters?: Record<string, unknown>;
    tools?: ToolSpec[];
    toolChoice?: ToolChoice;
    stream?: boolean;
  },
) {
  const p = input.parameters ?? {};
  const tools = input.tools ?? [];
  const choice = input.toolChoice ?? "auto";
  const temperature =
    input.temperature !== undefined && input.temperature !== null
      ? { temperature: input.temperature }
      : {};
  if (dialect === "responses") {
    const format = p.response_format as Record<string, any> | undefined;
    return {
      model: input.model,
      ...(input.system?.trim() ? { instructions: input.system.trim() } : {}),
      input: responsesInput(input.messages),
      max_output_tokens: input.maxTokens,
      ...temperature,
      ...(p.top_p !== undefined ? { top_p: p.top_p } : {}),
      ...(p.reasoning_effort !== undefined
        ? {
            reasoning: { effort: p.reasoning_effort },
            // With store false, a later tool-result turn needs the
            // reasoning back, which comes only encrypted.
            include: ["reasoning.encrypted_content"],
          }
        : {}),
      ...(format
        ? {
            text: {
              format:
                format.type === "json_schema"
                  ? { type: "json_schema", ...format.json_schema }
                  : { type: "json_object" },
            },
          }
        : {}),
      ...(tools.length
        ? {
            tools: tools.map((t) => ({
              type: "function",
              name: t.name,
              ...(t.description ? { description: t.description } : {}),
              parameters: t.parameters,
            })),
            tool_choice: choice,
          }
        : {}),
      ...(input.stream ? { stream: true } : {}),
      store: false,
    };
  }
  return {
    model: input.model,
    ...(input.system?.trim() ? { system: input.system.trim() } : {}),
    messages: messagesInput(input.messages),
    max_tokens: input.maxTokens,
    ...temperature,
    ...(p.top_p !== undefined ? { top_p: p.top_p } : {}),
    ...(p.stop !== undefined ? { stop_sequences: p.stop } : {}),
    ...(tools.length
      ? {
          tools: tools.map((t) => ({
            name: t.name,
            ...(t.description ? { description: t.description } : {}),
            input_schema: t.parameters,
          })),
          tool_choice: { type: choice === "required" ? "any" : choice },
        }
      : {}),
    ...(input.stream ? { stream: true } : {}),
  };
}

function boundedText(value: string, total: { n: number }): string {
  total.n += value.length;
  if (total.n > playgroundLimits.streamTextCharacters)
    throw new PlaygroundError(
      "The response exceeded the playground display limit.",
    );
  return value;
}

function checkedCall(id: unknown, name: unknown, args: unknown): ToolCall {
  if (
    typeof id !== "string" ||
    !/^[A-Za-z0-9_.:-]{1,128}$/.test(id) ||
    typeof name !== "string" ||
    !toolNamePattern.test(name) ||
    typeof args !== "string" ||
    args.length > toolLimits.argumentsBytes
  )
    throw new PlaygroundError("The model returned an invalid tool call.");
  return { id, name, arguments: args };
}

type Parsed = {
  costInBand?: string;
  // Responses reasoning items to send back with the tool results.
  replay?: Record<string, unknown>[];
  content: string;
  model?: string;
  toolCalls?: ToolCall[];
  inputTokens?: number;
  outputTokens?: number;
  finishReason: "stop" | "length" | "content_filter" | "tool_calls";
};

// parseResponsesAnswer reads a whole Responses object.
export function parseResponsesAnswer(value: unknown, tools: boolean): Parsed {
  const reasoning: Record<string, unknown>[] = [];
  let reasoningBytes = 0;
  if (!plainObject(value) || !Array.isArray(value.output))
    throw new PlaygroundError(
      "The provider did not return a supported answer.",
    );
  const total = { n: 0 };
  let content = "";
  const calls: ToolCall[] = [];
  for (const item of value.output) {
    if (!plainObject(item)) continue;
    if (item.type === "message" && Array.isArray(item.content)) {
      for (const part of item.content) {
        if (
          plainObject(part) &&
          part.type === "output_text" &&
          typeof part.text === "string"
        )
          content += boundedText(part.text, total);
        else if (
          plainObject(part) &&
          part.type === "refusal" &&
          typeof part.refusal === "string"
        )
          content += boundedText(part.refusal, total);
      }
    } else if (item.type === "function_call") {
      if (!tools)
        throw new PlaygroundError(
          "The provider requested a tool. This playground does not execute tools.",
        );
      calls.push(checkedCall(item.call_id, item.name, item.arguments));
    } else if (item.type === "reasoning") {
      // Kept, bounded, to send back with the tool results (store: false).
      const size = JSON.stringify(item).length;
      if (reasoning.length < 16 && reasoningBytes + size <= 256 * 1024) {
        reasoning.push(item);
        reasoningBytes += size;
      }
    }
  }
  if (calls.length > toolLimits.calls)
    throw new PlaygroundError(
      `The model requested more than ${toolLimits.calls} tool calls.`,
    );
  const status = value.status;
  if (status !== "completed" && status !== "incomplete")
    throw new PlaygroundError("The provider did not complete the answer.");
  const reason = value.incomplete_details?.reason;
  const finishReason: Parsed["finishReason"] =
    status === "incomplete"
      ? reason === "content_filter"
        ? "content_filter"
        : "length"
      : calls.length
        ? "tool_calls"
        : "stop";
  if (!content && !calls.length && finishReason === "stop")
    throw new PlaygroundError(
      "The provider did not return a supported text answer.",
    );
  return {
    content,
    model:
      typeof value.model === "string" ? value.model.slice(0, 256) : undefined,
    ...(calls.length ? { toolCalls: calls } : {}),
    ...(calls.length && reasoning.length ? { replay: reasoning } : {}),
    inputTokens: reportedCount(value.usage?.input_tokens),
    outputTokens: reportedCount(value.usage?.output_tokens),
    finishReason,
  };
}

// parseMessagesAnswer reads a whole Messages object.
export function parseMessagesAnswer(value: unknown, tools: boolean): Parsed {
  if (!plainObject(value) || !Array.isArray(value.content))
    throw new PlaygroundError(
      "The provider did not return a supported answer.",
    );
  const total = { n: 0 };
  let content = "";
  const calls: ToolCall[] = [];
  for (const block of value.content) {
    if (!plainObject(block)) continue;
    if (block.type === "text" && typeof block.text === "string")
      content += boundedText(block.text, total);
    else if (block.type === "tool_use") {
      if (!tools)
        throw new PlaygroundError(
          "The provider requested a tool. This playground does not execute tools.",
        );
      calls.push(
        checkedCall(block.id, block.name, JSON.stringify(block.input ?? {})),
      );
    }
  }
  if (calls.length > toolLimits.calls)
    throw new PlaygroundError(
      `The model requested more than ${toolLimits.calls} tool calls.`,
    );
  return {
    content,
    model:
      typeof value.model === "string" ? value.model.slice(0, 256) : undefined,
    ...(calls.length ? { toolCalls: calls } : {}),
    inputTokens: reportedCount(value.usage?.input_tokens),
    outputTokens: reportedCount(value.usage?.output_tokens),
    finishReason: messagesFinish(value.stop_reason, calls.length > 0, content),
  };
}

function messagesFinish(
  reason: unknown,
  calls: boolean,
  content: string,
): Parsed["finishReason"] {
  if (reason === "tool_use" && calls) return "tool_calls";
  if (reason === "max_tokens") return "length";
  if (reason === "refusal") return "content_filter";
  if (
    (reason === "end_turn" || reason === "stop_sequence") &&
    (content || calls)
  )
    return calls ? "tool_calls" : "stop";
  throw new PlaygroundError("The provider did not complete the answer.");
}

// streamResponses follows a Responses stream: text deltas for progress, and
// the terminal response.completed or response.incomplete for the answer.
async function streamResponses(
  response: Response,
  signal: AbortSignal,
  tools: boolean,
  progress: (text: string) => void,
): Promise<Parsed> {
  let text = "";
  let parsed: Parsed | undefined;
  const total = { n: 0 };
  await readSSE(response, signal, (_name, data) => {
    let event: any;
    try {
      event = JSON.parse(data);
    } catch {
      throw new PlaygroundError(
        "The provider returned an invalid stream event.",
      );
    }
    if (!plainObject(event) || typeof event.type !== "string")
      throw new PlaygroundError(
        "The provider returned an invalid stream event.",
      );
    if (event.type === "error" || event.type === "response.failed")
      throw new PlaygroundError(
        "The provider stream ended with an error. No turn was saved.",
      );
    if (
      event.type === "response.output_text.delta" &&
      typeof event.delta === "string"
    ) {
      text += boundedText(event.delta, total);
      progress(text);
    }
    if (
      event.type === "response.completed" ||
      event.type === "response.incomplete"
    ) {
      parsed = {
        ...parseResponsesAnswer(event.response, tools),
        costInBand: costFromHeader(event.gateway_cost_usd),
      };
      return true;
    }
    return false;
  });
  return parsed!;
}

// streamMessages follows a Messages stream block by block until message_stop.
async function streamMessages(
  response: Response,
  signal: AbortSignal,
  tools: boolean,
  progress: (text: string) => void,
): Promise<Parsed> {
  let text = "",
    model: string | undefined,
    inputTokens: number | undefined,
    outputTokens: number | undefined,
    costInBand: string | undefined,
    stop: unknown;
  const total = { n: 0 };
  const blocks: { type: string; id?: string; name?: string; json: string }[] =
    [];
  await readSSE(response, signal, (_name, data) => {
    let event: any;
    try {
      event = JSON.parse(data);
    } catch {
      throw new PlaygroundError(
        "The provider returned an invalid stream event.",
      );
    }
    if (!plainObject(event) || typeof event.type !== "string")
      throw new PlaygroundError(
        "The provider returned an invalid stream event.",
      );
    switch (event.type) {
      case "error":
        throw new PlaygroundError(
          "The provider stream ended with an error. No turn was saved.",
        );
      case "message_start":
        if (typeof event.message?.model === "string")
          model = event.message.model.slice(0, 256);
        inputTokens = reportedCount(event.message?.usage?.input_tokens);
        break;
      case "content_block_start": {
        const b = event.content_block;
        if (
          !plainObject(b) ||
          event.index !== blocks.length ||
          blocks.length >= 64
        )
          throw new PlaygroundError(
            "The provider returned an invalid stream event.",
          );
        if (b.type === "tool_use" && !tools)
          throw new PlaygroundError(
            "The provider requested a tool. This playground does not execute tools.",
          );
        blocks.push({ type: String(b.type), id: b.id, name: b.name, json: "" });
        if (b.type === "text" && typeof b.text === "string" && b.text) {
          text += boundedText(b.text, total);
          progress(text);
        }
        break;
      }
      case "content_block_delta": {
        const b = blocks[event.index];
        const d = event.delta;
        if (!b || !plainObject(d))
          throw new PlaygroundError(
            "The provider returned an invalid stream event.",
          );
        if (d.type === "text_delta" && typeof d.text === "string") {
          text += boundedText(d.text, total);
          progress(text);
        } else if (
          d.type === "input_json_delta" &&
          typeof d.partial_json === "string"
        ) {
          b.json += d.partial_json;
          if (b.json.length > toolLimits.argumentsBytes)
            throw new PlaygroundError(
              "The model returned an invalid tool call.",
            );
        }
        break;
      }
      case "message_delta":
        costInBand = costFromHeader(event.gateway_cost_usd) ?? costInBand;
        if (event.delta?.stop_reason != null) stop = event.delta.stop_reason;
        if (event.usage?.output_tokens !== undefined)
          outputTokens = reportedCount(event.usage.output_tokens);
        break;
      case "message_stop":
        return true;
    }
    return false;
  });
  const calls = blocks
    .filter((b) => b.type === "tool_use")
    .map((b) => checkedCall(b.id, b.name, b.json || "{}"));
  if (calls.length > toolLimits.calls)
    throw new PlaygroundError(
      `The model requested more than ${toolLimits.calls} tool calls.`,
    );
  return {
    content: text,
    model,
    ...(calls.length ? { toolCalls: calls } : {}),
    inputTokens,
    outputTokens,
    costInBand,
    finishReason: messagesFinish(stop, calls.length > 0, text),
  };
}

const failures: Record<number, string> = {
  ...playgroundFailures,
  403: "This key or its team policy does not allow the selected model and route.",
  404: "The model alias or route is unavailable. The alias must declare this API's capability.",
  422: "The gateway refused a parameter or option this alias does not support, before any provider call.",
};

// sendPlaygroundDialect sends one turn in the Responses or Messages dialect
// with the key typed in, never the console cookie.
export async function sendPlaygroundDialect(
  dialect: Exclude<Dialect, "chat">,
  input: {
    key: string;
    model: string;
    messages: PlaygroundMessage[];
    maxTokens?: number;
    requestID: string;
    signal: AbortSignal;
    stream?: boolean;
    onProgress?: (content: string) => void;
    system?: string;
    temperature?: number | null;
    parameters?: Record<string, unknown>;
    tools?: ToolSpec[];
    toolChoice?: ToolChoice;
    // Streamed tool calls need playground_stream_content.
    streamContent?: boolean;
    // X-Gateway-Add-Guardrails and X-Gateway-Tags, only these.
    headers?: Record<string, string>;
  },
  fetcher: typeof fetch = fetch,
): Promise<PlaygroundReply> {
  checkTurnInput(input);
  const parameterError = dialectParameterError(dialect, input.parameters ?? {});
  if (parameterError) throw new PlaygroundError(parameterError);
  input.signal.throwIfAborted();
  const path = dialects.find((d) => d.id === dialect)!.path;
  const target = inferenceTarget(path, input.key);
  const mark = testCallMarker();
  mark(input.requestID);
  const response = await fetcher(target.url, {
    method: "POST",
    credentials: target.credentials,
    cache: "no-store",
    redirect: "error",
    referrerPolicy: "no-referrer",
    signal: input.signal,
    headers: {
      ...target.headers,
      "Content-Type": "application/json",
      "X-Request-Id": input.requestID,
      ...optionHeaders(input.headers),
      ...(dialect === "messages"
        ? { "anthropic-version": messagesVersion }
        : {}),
    },
    body: JSON.stringify(
      dialectBody(dialect, { ...input, stream: input.stream === true }),
    ),
  });
  const returnedID = response.headers.get("X-Request-Id");
  if (!input.signal.aborted && returnedID) mark(returnedID, input.requestID);
  if (!response.ok) {
    await response.body?.cancel();
    throw new PlaygroundError(
      failures[response.status] ??
        `The request failed (HTTP ${response.status}). Review its request ID in logs.`,
    );
  }
  const tools = Boolean(input.tools?.length);
  let parsed: Parsed;
  if (input.stream === true) {
    const progress = (text: string) => input.onProgress?.(text);
    const streamTools = tools && Boolean(input.streamContent);
    parsed =
      dialect === "responses"
        ? await streamResponses(response, input.signal, streamTools, progress)
        : await streamMessages(response, input.signal, streamTools, progress);
  } else {
    if (
      !response.body ||
      !response.headers
        .get("Content-Type")
        ?.toLowerCase()
        .includes("application/json")
    ) {
      await response.body?.cancel();
      throw new PlaygroundError(unsupportedPlaygroundResponse);
    }
    const raw = await readBounded(response, playgroundLimits.responseBytes);
    let value: unknown;
    try {
      value = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(raw));
    } catch {
      throw new PlaygroundError(
        "The provider returned an invalid JSON response.",
      );
    }
    parsed =
      dialect === "responses"
        ? parseResponsesAnswer(value, tools)
        : parseMessagesAnswer(value, tools);
  }
  const completed =
    parsed.finishReason === "stop" || parsed.finishReason === "tool_calls";
  return {
    content: parsed.content,
    model: parsed.model ?? input.model,
    ...responseJourney(response, input.requestID),
    inputTokens: parsed.inputTokens,
    outputTokens: parsed.outputTokens,
    toolsRequested: false,
    ...(parsed.toolCalls ? { toolCalls: parsed.toolCalls } : {}),
    ...(parsed.replay ? { replay: parsed.replay } : {}),
    ...(input.stream === true
      ? { completed, finishReason: parsed.finishReason }
      : completed
        ? {}
        : { completed: false, finishReason: parsed.finishReason }),
    costHeader: costFromHeader(response.headers.get("X-Gateway-Cost-USD")),
    costState: response.headers.get("X-Gateway-Cost-State") ?? undefined,
    ...(parsed.costInBand &&
    response.headers.get("X-Gateway-Stream-Cost") === "gateway_cost_usd"
      ? { costInBand: parsed.costInBand }
      : {}),
  };
}
