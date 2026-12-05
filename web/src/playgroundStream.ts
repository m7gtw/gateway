import {
  PlaygroundError,
  playgroundLimits,
  reportedCount,
} from "./playgroundProtocol.ts";

import type { ToolCall } from "./playgroundToolSpec.ts";
import { costFromHeader } from "./playgroundCost.ts";
import { toolLimits, toolNamePattern } from "./playgroundToolSpec.ts";

export type StreamAudio = { transcript: string; pcm16: Uint8Array };
type StreamResult = {
  content: string;
  model?: string;
  inputTokens?: number;
  outputTokens?: number;
  finishReason: "stop" | "length" | "content_filter" | "tool_calls";
  completed: boolean;
  // Streamed tool calls and audio.
  toolCalls?: ToolCall[];
  audio?: StreamAudio;
  // The gateway's in-band cost on the final usage chunk.
  costInBand?: string;
};
// What a stream may carry beyond text.
export type StreamOptions = { tools?: boolean; audio?: boolean };
export const streamAudioMaxBytes = 8 << 20;
const invalid = () =>
  new PlaygroundError(
    "The provider returned an unsupported or incomplete text stream. No turn was saved.",
  );
function object(value: unknown): value is Record<string, any> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

// A single-choice, text-only Chat Completions profile. This is deliberately not
// a universal SSE/Responses parser and never executes data supplied by a server.
class TextChatStream {
  content = "";
  model: string | undefined;
  inputTokens: number | undefined;
  outputTokens: number | undefined;
  finishReason: StreamResult["finishReason"] | undefined;
  done = false;
  private id: string | undefined;
  private refusal = false;
  private text = false;
  private usageSeen = false;
  private events = 0;
  private progress: (content: string) => void;
  private options: StreamOptions;
  private calls: { id: string; name: string; arguments: string }[] = [];
  private transcript = "";
  private audioChunks: Uint8Array[] = [];
  private audioBytes = 0;
  private audioSeen = false;
  private costInBand: string | undefined;
  constructor(
    progress: (content: string) => void,
    options: StreamOptions = {},
  ) {
    this.progress = progress;
    this.options = options;
  }
  private shown() {
    return this.content || this.transcript;
  }
  event(data: string) {
    if (++this.events > playgroundLimits.streamEvents) throw invalid();
    if (data === "[DONE]") {
      if (
        !this.finishReason ||
        (!this.content && !this.calls.length && !this.audioSeen)
      )
        throw invalid();
      if (
        this.calls.some(
          (c) =>
            !toolNamePattern.test(c.name) ||
            c.arguments.length > toolLimits.argumentsBytes,
        )
      )
        throw invalid();
      this.done = true;
      return;
    }
    let value: unknown;
    try {
      value = JSON.parse(data);
    } catch {
      throw invalid();
    }
    if (
      !object(value) ||
      value.error != null ||
      value.errors != null ||
      value.object !== "chat.completion.chunk" ||
      !Array.isArray(value.choices) ||
      value.choices.length > 1
    )
      throw invalid();
    if (
      typeof value.id !== "string" ||
      !value.id ||
      value.id.length > 256 ||
      typeof value.model !== "string" ||
      !value.model ||
      value.model.length > 256
    )
      throw invalid();
    if (
      (this.id !== undefined && this.id !== value.id) ||
      (this.model !== undefined && this.model !== value.model)
    )
      throw invalid();
    this.id = value.id;
    this.model = value.model;
    if (value.usage != null) {
      if (
        !this.finishReason ||
        value.choices.length ||
        this.usageSeen ||
        !object(value.usage)
      )
        throw invalid();
      this.usageSeen = true;
      this.inputTokens = reportedCount(value.usage.prompt_tokens);
      this.outputTokens = reportedCount(value.usage.completion_tokens);
      // server.response_headers.stream_cost: the trailer's value, in band.
      this.costInBand = costFromHeader(value.gateway_cost_usd);
    }
    if (!value.choices.length) {
      if (!this.usageSeen || value.usage == null) throw invalid();
      return;
    }
    if (this.finishReason || this.usageSeen) throw invalid();
    const choice = value.choices[0];
    if (!object(choice) || choice.index !== 0 || !object(choice.delta))
      throw invalid();
    const delta = choice.delta;
    const allowed = ["role", "content", "refusal"];
    if (this.options.tools) allowed.push("tool_calls");
    if (this.options.audio) allowed.push("audio");
    if (
      Object.entries(delta).some(
        ([key, field]) => !allowed.includes(key) && field != null,
      )
    )
      throw invalid();
    if (delta.tool_calls != null) this.toolDelta(delta.tool_calls);
    if (delta.audio != null) this.audioDelta(delta.audio);
    if (delta.role != null && delta.role !== "assistant") throw invalid();
    for (const field of ["content", "refusal"] as const) {
      if (delta[field] == null) continue;
      if (typeof delta[field] !== "string") throw invalid();
      if (!delta[field]) continue;
      if (
        (field === "content" && this.refusal) ||
        (field === "refusal" && this.text)
      )
        throw invalid();
      this.refusal ||= field === "refusal";
      this.text ||= field === "content";
      if (
        this.content.length + delta[field].length >
        playgroundLimits.streamTextCharacters
      )
        throw new PlaygroundError(
          "The response exceeded the playground display limit. No turn was saved.",
        );
      this.content += delta[field];
      this.progress(this.shown());
    }
    if (choice.finish_reason != null) {
      const reasons = ["stop", "length", "content_filter"];
      if (this.options.tools) reasons.push("tool_calls");
      if (!reasons.includes(choice.finish_reason)) throw invalid();
      if (choice.finish_reason === "tool_calls" && !this.calls.length)
        throw invalid();
      this.finishReason = choice.finish_reason;
    }
  }
  // toolDelta accumulates streamed tool calls by index; the first fragment
  // of a call names its id and function.
  private toolDelta(value: unknown) {
    if (!Array.isArray(value)) throw invalid();
    for (const part of value) {
      if (!object(part) || !Number.isInteger(part.index) || part.index < 0)
        throw invalid();
      if (part.index > this.calls.length || part.index >= toolLimits.calls)
        throw invalid();
      if (part.index === this.calls.length) {
        if (
          typeof part.id !== "string" ||
          !/^[A-Za-z0-9_.:-]{1,128}$/.test(part.id) ||
          (part.type != null && part.type !== "function")
        )
          throw invalid();
        this.calls.push({ id: part.id, name: "", arguments: "" });
      } else if (part.id != null && part.id !== this.calls[part.index].id)
        throw invalid();
      const call = this.calls[part.index];
      const fn = part.function;
      if (fn == null) continue;
      if (!object(fn)) throw invalid();
      if (fn.name != null) {
        if (typeof fn.name !== "string" || (call.name && fn.name !== call.name))
          throw invalid();
        call.name = fn.name;
      }
      if (fn.arguments != null) {
        if (typeof fn.arguments !== "string") throw invalid();
        call.arguments += fn.arguments;
        if (call.arguments.length > toolLimits.argumentsBytes) throw invalid();
      }
    }
    this.progress(this.shown());
  }
  // audioDelta accumulates the transcript and the base64 PCM16 chunks of a
  // streamed audio answer (modalities text and audio).
  private audioDelta(value: unknown) {
    if (!object(value)) throw invalid();
    this.audioSeen = true;
    if (value.transcript != null) {
      if (typeof value.transcript !== "string") throw invalid();
      if (
        this.transcript.length + value.transcript.length >
        playgroundLimits.streamTextCharacters
      )
        throw invalid();
      this.transcript += value.transcript;
    }
    if (value.data != null) {
      if (
        typeof value.data !== "string" ||
        !/^[A-Za-z0-9+/]*={0,2}$/.test(value.data)
      )
        throw invalid();
      const bytes = Uint8Array.from(atob(value.data), (c) => c.charCodeAt(0));
      this.audioBytes += bytes.byteLength;
      if (this.audioBytes > streamAudioMaxBytes)
        throw new PlaygroundError(
          "The audio exceeded the playground limit. No turn was saved.",
        );
      this.audioChunks.push(bytes);
    }
    this.progress(this.shown());
  }
  result(): StreamResult {
    if (!this.done || !this.finishReason) throw invalid();
    const pcm16 = new Uint8Array(this.audioBytes);
    let offset = 0;
    for (const chunk of this.audioChunks) {
      pcm16.set(chunk, offset);
      offset += chunk.byteLength;
    }
    return {
      ...(this.calls.length
        ? { toolCalls: this.calls.map((c) => ({ ...c })) }
        : {}),
      ...(this.audioSeen
        ? { audio: { transcript: this.transcript, pcm16 } }
        : {}),
      ...(this.costInBand ? { costInBand: this.costInBand } : {}),
      content: this.content || (this.calls.length ? "" : this.transcript),
      model: this.model,
      inputTokens: this.inputTokens,
      outputTokens: this.outputTokens,
      finishReason: this.finishReason,
      completed:
        this.finishReason === "stop" || this.finishReason === "tool_calls",
    };
  }
}

export async function readPlaygroundStream(
  response: Response,
  signal: AbortSignal,
  onProgress: (content: string) => void = () => {},
  options: StreamOptions = {},
): Promise<StreamResult> {
  if (
    !response.body ||
    response.headers
      .get("Content-Type")
      ?.split(";", 1)[0]
      .trim()
      .toLowerCase() !== "text/event-stream"
  ) {
    await response.body?.cancel();
    throw new PlaygroundError(
      "The provider returned an unsupported response format.",
    );
  }
  signal.throwIfAborted();
  const reader = response.body.getReader();
  const decoder = new TextDecoder("utf-8", { fatal: true });
  const stream = new TextChatStream(onProgress, options);
  // Audio chunks are base64 in JSON: allow for that expansion.
  const byteLimit = options.audio
    ? streamAudioMaxBytes * 2
    : playgroundLimits.responseBytes;
  let bytes = 0,
    line = "",
    event = "",
    pendingCR = false,
    timedOut = false;
  const cancel = () => {
    void reader.cancel().catch(() => {});
  };
  const timer = setTimeout(() => {
    timedOut = true;
    cancel();
  }, playgroundLimits.timeoutMS);
  signal.addEventListener("abort", cancel, { once: true });
  function dispatchLine() {
    if (line === "") {
      if (event) stream.event(event.slice(0, -1));
      event = "";
    } else if (line.startsWith("data:")) {
      const value = line.slice(5).replace(/^ /, "");
      if (
        event.length + value.length + 1 >
        playgroundLimits.streamEventCharacters
      )
        throw invalid();
      event += `${value}\n`;
    } else if (
      line.startsWith("event:") &&
      !["message", ""].includes(line.slice(6).trim())
    ) {
      // Error event names and other protocol families never become text.
      throw invalid();
    }
    line = "";
  }
  function consume(text: string) {
    for (const character of text) {
      if (stream.done) return;
      if (pendingCR) {
        pendingCR = false;
        if (character === "\n") continue;
      }
      if (character === "\r" || character === "\n") {
        dispatchLine();
        pendingCR = character === "\r";
      } else {
        if (
          character === "\0" ||
          line.length + character.length > playgroundLimits.streamLineCharacters
        )
          throw invalid();
        line += character;
      }
    }
  }
  try {
    for (;;) {
      signal.throwIfAborted();
      const part = await reader.read();
      signal.throwIfAborted();
      if (timedOut)
        throw new PlaygroundError(
          "The text stream timed out. No turn was saved.",
        );
      if (part.done) {
        consume(decoder.decode());
        // Unterminated SSE events are never dispatched at EOF.
        return stream.result();
      }
      bytes += part.value.byteLength;
      if (bytes > byteLimit)
        throw new PlaygroundError(
          "The response exceeded the playground display limit. No turn was saved.",
        );
      consume(decoder.decode(part.value, { stream: true }));
      if (stream.done) return stream.result();
    }
  } catch (failure) {
    if (signal.aborted) signal.throwIfAborted();
    if (failure instanceof PlaygroundError) throw failure;
    throw invalid();
  } finally {
    clearTimeout(timer);
    signal.removeEventListener("abort", cancel);
    // Do not wait for a remote producer to acknowledge cancellation.
    cancel();
    reader.releaseLock();
  }
}
