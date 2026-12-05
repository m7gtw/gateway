import { inferenceTarget } from "./playgroundAuth.ts";
import { optionHeaders } from "./playgroundOptionsWire.ts";
import { validInferenceCredential } from "./inferenceCredential.ts";
import {
  PlaygroundError,
  playgroundLimits,
  reportedCount,
} from "./playgroundProtocol.ts";
import { readPlaygroundStream } from "./playgroundStream.ts";
import { base64Bytes, pcm16ToWav, type AudioVoice } from "./playgroundAudio.ts";
import type { StructuredCheck } from "./playgroundStructured.ts";
import { costFromHeader } from "./playgroundCost.ts";
import {
  chatToolFields,
  parseToolCalls,
  toolLimits,
  type ToolCall,
  type ToolChoice,
  type ToolSpec,
} from "./playgroundToolSpec.ts";
export { PlaygroundError, playgroundLimits } from "./playgroundProtocol.ts";
export type PlaygroundMessage = {
  role: "user" | "assistant" | "tool";
  content: string;
  // image is a data URI attached to a user turn (playground_images).
  image?: string;
  // toolCalls are the calls an assistant turn requested; its
  // content may then be empty.
  toolCalls?: ToolCall[];
  // toolCallID and toolName tie a tool turn to the call it answers.
  toolCallID?: string;
  toolName?: string;
  // audioURL is a blob URL of a spoken answer, kept for playback only; the
  // transcript is the content sent in later turns.
  audioURL?: string;
  // structured is the browser's reading of a JSON answer.
  structured?: StructuredCheck;
  // replay: Responses reasoning items returned with this turn's tool calls,
  // sent back as they came (store false).
  replay?: Record<string, unknown>[];
};

export const playgroundImageMaxBytes = 512 * 1024;
const imageURI = /^data:image\/(png|jpeg|webp);base64,[A-Za-z0-9+/]+=*$/;

// imageBytes estimates decoded bytes of a base64 data URI.
export function imageBytes(uri: string): number {
  const data = uri.slice(uri.indexOf(",") + 1);
  return Math.floor((data.length * 3) / 4);
}

// wireMessages renders an image turn as OpenAI content parts; text-only turns
// keep the plain string form.
export function wireMessages(messages: PlaygroundMessage[]) {
  return messages.map((m) =>
    m.role === "tool"
      ? { role: "tool", tool_call_id: m.toolCallID, content: m.content }
      : m.toolCalls?.length
        ? {
            role: "assistant",
            content: m.content || null,
            tool_calls: m.toolCalls.map((c) => ({
              id: c.id,
              type: "function",
              function: { name: c.name, arguments: c.arguments },
            })),
          }
        : m.image
          ? {
              role: m.role,
              content: [
                { type: "text", text: m.content },
                { type: "image_url", image_url: { url: m.image } },
              ],
            }
          : { role: m.role, content: m.content },
  );
}
export type PlaygroundReply = {
  content: string;
  model: string;
  requestID: string;
  traceID?: string;
  inputTokens?: number;
  outputTokens?: number;
  toolsRequested: boolean;
  completed?: boolean;
  finishReason?: "stop" | "length" | "content_filter" | "tool_calls";
  // The gateway's valued cost (X-Gateway-Cost-USD), only when it sent one.
  costHeader?: string;
  // Tool calls the model requested from the offered tools.
  toolCalls?: ToolCall[];
  // A spoken answer: WAV bytes and the transcript.
  audio?: { transcript: string; wav: Uint8Array };
  // A stream's in-band cost (server.response_headers.stream_cost).
  costInBand?: string;
  // Responses reasoning items to keep with the tool-call turn.
  replay?: Record<string, unknown>[];
};

// validTurns checks the tool turns: each tool turn answers a call of the
// nearest assistant turn before it, once.
export function validTurns(messages: PlaygroundMessage[]): boolean {
  let open = new Set<string>();
  for (const m of messages) {
    if (m.role === "tool") {
      if (!m.toolCallID || !open.has(m.toolCallID)) return false;
      open.delete(m.toolCallID);
      continue;
    }
    if (open.size) return false;
    if (m.toolCalls?.length) {
      if (m.role !== "assistant" || m.image) return false;
      open = new Set(m.toolCalls.map((c) => c.id));
    } else if (m.toolCallID) return false;
  }
  return true;
}
// checkTurnInput refuses a turn the Playground would never send: the key,
// alias, sizes, tool turns and image bounds of every dialect.
export function checkTurnInput(input: {
  key: string;
  model: string;
  messages: PlaygroundMessage[];
  maxTokens: number;
  requestID: string;
  system?: string;
  temperature?: number | null;
}) {
  if (
    !validInferenceCredential(input.key) ||
    !/^[A-Za-z0-9._:-]{1,128}$/.test(input.requestID) ||
    !input.model.trim() ||
    input.model.length > 256 ||
    /[\r\n\x00]/.test(input.model) ||
    !Number.isInteger(input.maxTokens) ||
    input.maxTokens < 16 ||
    input.maxTokens > 512 ||
    input.messages.length === 0 ||
    input.messages.length > playgroundLimits.messages ||
    !validTurns(input.messages) ||
    input.messages.some(
      (m) =>
        !["user", "assistant", "tool"].includes(m.role) ||
        (!m.content.trim() && !m.toolCalls?.length) ||
        m.content.length >
          (m.role === "tool"
            ? toolLimits.resultCharacters
            : playgroundLimits.promptCharacters) ||
        (m.image !== undefined &&
          (m.role !== "user" ||
            !imageURI.test(m.image) ||
            imageBytes(m.image) > playgroundImageMaxBytes)),
    ) ||
    input.messages.reduce((n, m) => n + (m.image ? 1 : 0), 0) > 1 ||
    (input.system ?? "").length > playgroundLimits.promptCharacters ||
    (input.temperature !== undefined &&
      input.temperature !== null &&
      !(
        Number.isFinite(input.temperature) &&
        input.temperature >= 0 &&
        input.temperature <= 2
      ))
  )
    throw new PlaygroundError(
      "Review the key, alias, message size and output limit.",
    );
}

export async function sendPlaygroundChat(
  input: {
    key: string;
    model: string;
    messages: PlaygroundMessage[];
    maxTokens: number;
    requestID: string;
    signal: AbortSignal;
    stream?: boolean;
    onProgress?: (content: string) => void;
    // Playground optionals: system instruction and temperature 0–2.
    system?: string;
    temperature?: number | null;
    // Wire fields already validated by parameterBody (playground_parameters).
    parameters?: Record<string, unknown>;
    // Validated tool set (playground_tools); empty sends no tools.
    tools?: ToolSpec[];
    toolChoice?: ToolChoice;
    // X-Gateway-Add-Guardrails and X-Gateway-Tags, only these.
    headers?: Record<string, string>;
    // Tool calls and audio may come
    // in the stream, and the answer may be spoken (modalities text+audio).
    streamContent?: boolean;
    audioVoice?: AudioVoice;
  },
  fetcher: typeof fetch = fetch,
): Promise<PlaygroundReply> {
  checkTurnInput(input);
  input.signal.throwIfAborted();
  const target = inferenceTarget("/v1/chat/completions", input.key);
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
    },
    body: JSON.stringify({
      model: input.model,
      messages: [
        ...(input.system?.trim()
          ? [{ role: "system", content: input.system.trim() }]
          : []),
        ...wireMessages(input.messages),
      ],
      max_completion_tokens: input.maxTokens,
      ...(input.temperature !== undefined && input.temperature !== null
        ? { temperature: input.temperature }
        : {}),
      ...parameterFields(input.parameters),
      ...chatToolFields(input.tools ?? [], input.toolChoice ?? "auto"),
      ...(input.audioVoice
        ? {
            modalities: ["text", "audio"],
            // A streamed answer comes as raw PCM16 chunks; a whole one as WAV.
            audio: {
              voice: input.audioVoice,
              format: input.stream === true ? "pcm16" : "wav",
            },
          }
        : {}),
      stream: input.stream === true,
      ...(input.stream === true
        ? { stream_options: { include_usage: true } }
        : {}),
      store: false,
    }),
  });
  // Provider error bodies may contain sensitive diagnostics. Never render them.
  if (!response.ok) {
    await response.body?.cancel();
    const messages: Record<number, string> = {
      401: "The gateway key is invalid, expired or revoked.",
      403: "This key or its team policy does not allow the selected model and chat route.",
      404: "The model alias or chat route is unavailable.",
      413: "The request exceeds the gateway input limit.",
      422: "The gateway refused a parameter or option this alias does not support, before any provider call.",
      429: "A request limit was reached. Wait before trying again.",
      503: "The gateway or configured provider is temporarily unavailable.",
    };
    throw new PlaygroundError(
      messages[response.status] ??
        `The request failed (HTTP ${response.status}). Review its request ID in logs.`,
    );
  }
  if (input.stream === true) {
    const streamed = await readPlaygroundStream(
      response,
      input.signal,
      input.onProgress,
      {
        tools: Boolean(input.streamContent && input.tools?.length),
        audio: Boolean(input.streamContent && input.audioVoice),
      },
    );
    const { audio, costInBand, ...text } = streamed;
    // Only a gateway that writes the member (and strips an upstream one)
    // says so; otherwise a provider's own member is never trusted.
    const inBand =
      response.headers.get("X-Gateway-Stream-Cost") === "gateway_cost_usd"
        ? costInBand
        : undefined;
    return {
      ...text,
      ...(audio
        ? {
            audio: {
              transcript: audio.transcript,
              wav: pcm16ToWav(audio.pcm16),
            },
          }
        : {}),
      ...(inBand ? { costInBand: inBand } : {}),
      model: streamed.model ?? input.model,
      ...responseJourney(response, input.requestID),
      toolsRequested: false,
    };
  }
  if (
    !response.body ||
    !response.headers
      .get("Content-Type")
      ?.toLowerCase()
      .includes("application/json")
  ) {
    await response.body?.cancel();
    throw new PlaygroundError(
      "The provider returned an unsupported response format.",
    );
  }
  const reader = response.body.getReader();
  const chunks: Uint8Array[] = [];
  let size = 0;
  try {
    for (;;) {
      const part = await reader.read();
      if (part.done) break;
      size += part.value.byteLength;
      if (size > playgroundLimits.responseBytes) {
        await reader.cancel();
        throw new PlaygroundError(
          "The response exceeded the playground display limit.",
        );
      }
      chunks.push(part.value);
    }
  } finally {
    reader.releaseLock();
  }
  const body = new Uint8Array(size);
  let offset = 0;
  for (const chunk of chunks) {
    body.set(chunk, offset);
    offset += chunk.byteLength;
  }
  let value: Record<string, any>;
  try {
    value = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(body));
  } catch {
    throw new PlaygroundError(
      "The provider returned an invalid JSON response.",
    );
  }
  const message = value?.choices?.[0]?.message;
  const toolsRequested =
    Array.isArray(message?.tool_calls) && message.tool_calls.length > 0;
  // With tools offered, the calls become a turn the user answers.
  const toolCalls = input.tools?.length
    ? parseToolCalls(message?.tool_calls)
    : undefined;
  // A spoken answer: WAV bytes and their transcript.
  const audioData =
    input.audioVoice && typeof message?.audio?.data === "string"
      ? base64Bytes(message.audio.data)
      : null;
  const transcript =
    audioData && typeof message.audio.transcript === "string"
      ? message.audio.transcript.slice(0, playgroundLimits.streamTextCharacters)
      : "";
  const content =
    typeof message?.content === "string" && (message.content || !toolCalls)
      ? message.content
      : audioData
        ? transcript
        : typeof message?.refusal === "string"
          ? message.refusal
          : toolCalls
            ? ""
            : toolsRequested
              ? "The provider requested a tool. This text playground does not execute tools."
              : undefined;
  if (
    content === undefined ||
    (!content && !toolCalls && !audioData) ||
    content.length > playgroundLimits.responseBytes
  ) {
    throw new PlaygroundError(
      "The provider did not return a supported text answer.",
    );
  }
  return {
    content,
    model:
      typeof value.model === "string" ? value.model.slice(0, 256) : input.model,
    ...responseJourney(response, input.requestID),
    inputTokens: reportedCount(value?.usage?.prompt_tokens),
    outputTokens: reportedCount(value?.usage?.completion_tokens),
    toolsRequested: toolsRequested && !toolCalls,
    ...(toolCalls ? { toolCalls } : {}),
    ...(audioData ? { audio: { transcript, wav: audioData } } : {}),
    costHeader: costFromHeader(response.headers.get("X-Gateway-Cost-USD")),
  };
}

// Only the parameter names the Playground offers may reach the body; the
// fixed fields (model, messages, stream, store) are never overridden.
const parameterNames = [
  "top_p",
  "stop",
  "seed",
  "reasoning_effort",
  "response_format",
];
function parameterFields(parameters?: Record<string, unknown>) {
  const out: Record<string, unknown> = {};
  for (const name of parameterNames)
    if (parameters && parameters[name] !== undefined)
      out[name] = parameters[name];
  return out;
}

export function responseJourney(response: Response, fallbackID: string) {
  const traceparent = response.headers.get("traceparent") ?? "";
  const traceID = /^00-([0-9a-f]{32})-[0-9a-f]{16}-[0-9a-f]{2}$/.exec(
    traceparent,
  )?.[1];
  const returnedID = response.headers.get("X-Request-Id") ?? "";
  return {
    requestID: /^[A-Za-z0-9._:-]{1,128}$/.test(returnedID)
      ? returnedID
      : fallbackID,
    traceID,
  };
}
