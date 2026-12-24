import { bearerFailure, bearerJSON } from "./playgroundBearer.ts";
import { PlaygroundError } from "./playgroundProtocol.ts";
import { base64Bytes, type AudioVoice } from "./playgroundAudio.ts";

// Realtime and voice in the Playground (playground_realtime). The
// inference key mints a short-lived ephemeral token for one model
// (POST /v1/realtime/client_secrets); only that token reaches the
// WebSocket, in its subprotocol, as browsers cannot set Authorization.

export const realtimeLimits = {
  tokenSeconds: 600,
  turns: 20,
  recordSeconds: 30,
  maxOutputTokens: 256,
  eventCharacters: 1 << 20,
  audioBytes: 8 << 20,
  textCharacters: 32 * 1024,
};

export async function mintRealtimeToken(
  key: string,
  model: string,
  signal: AbortSignal,
  fetcher: typeof fetch = fetch,
): Promise<{ token: string; expiresAt: number; requestID: string }> {
  const r = await bearerJSON(
    "/v1/realtime/client_secrets",
    {
      key,
      signal,
      method: "POST",
      body: {
        expires_after: {
          anchor: "created_at",
          seconds: realtimeLimits.tokenSeconds,
        },
        session: { type: "realtime", model },
      },
    },
    fetcher,
  );
  if (r.status !== 200)
    throw new PlaygroundError(bearerFailure(r.status, "realtime"));
  const token = r.data?.value;
  if (
    typeof token !== "string" ||
    !/^ek_gw1\.[A-Za-z0-9._-]{8,2048}$/.test(token)
  )
    throw new PlaygroundError("The gateway returned an unexpected token.");
  return {
    token,
    expiresAt: Number(r.data?.expires_at) || 0,
    requestID: r.requestID,
  };
}

// sessionUpdate configures the session: text or spoken answers, PCM16 at
// 24 kHz both ways, no server turn detection (push to talk) and a bounded
// output per response.
export function sessionUpdate(input: {
  instructions: string;
  voice: AudioVoice | "";
}) {
  return {
    type: "session.update",
    session: {
      type: "realtime",
      ...(input.instructions.trim()
        ? { instructions: input.instructions.trim() }
        : {}),
      output_modalities: input.voice ? ["audio"] : ["text"],
      max_output_tokens: realtimeLimits.maxOutputTokens,
      audio: {
        input: {
          format: { type: "audio/pcm", rate: 24000 },
          turn_detection: null,
        },
        output: {
          format: { type: "audio/pcm", rate: 24000 },
          ...(input.voice ? { voice: input.voice } : {}),
        },
      },
    },
  };
}

export type RealtimeAnswer = {
  text: string;
  transcript: string;
  audio: Uint8Array[];
  audioBytes: number;
  status?: string;
  requestID?: string;
  traceID?: string;
  inputTokens?: number;
  outputTokens?: number;
};

export type RealtimeHandlers = {
  onOpen: () => void;
  onAnswer: (answer: RealtimeAnswer, done: boolean) => void;
  onError: (message: string) => void;
  onClose: (reason: string) => void;
};

const count = (v: unknown) =>
  typeof v === "number" && Number.isSafeInteger(v) && v >= 0 ? v : undefined;

// RealtimeSocket wraps one WebSocket session. It never runs a server value:
// events are parsed as JSON, bounded, and only known fields are read.
export class RealtimeSocket {
  private ws: WebSocket;
  private answer: RealtimeAnswer | null = null;
  // The event_id of the response.create in flight.
  private pendingEvent = "";
  private closed = false;
  private handlers: RealtimeHandlers;
  responses = 0;
  constructor(
    url: string,
    token: string,
    first: object,
    handlers: RealtimeHandlers,
    Socket: typeof WebSocket = WebSocket,
  ) {
    this.handlers = handlers;
    this.ws = new Socket(url, ["realtime", `openai-insecure-api-key.${token}`]);
    this.ws.onopen = () => {
      this.send(first);
      handlers.onOpen();
    };
    this.ws.onmessage = (e) => this.receive(e.data);
    this.ws.onerror = () => {
      if (!this.closed) handlers.onError("The realtime connection failed.");
    };
    this.ws.onclose = (e) => {
      if (this.closed) return;
      this.closed = true;
      handlers.onClose(
        e.code === 1000 || e.code === 1005
          ? "Session closed."
          : `Session closed by the gateway (code ${e.code}).`,
      );
    };
  }
  get open() {
    return !this.closed && this.ws.readyState === 1;
  }
  get busy() {
    return this.answer !== null;
  }
  private send(event: object) {
    if (this.ws.readyState === 1) this.ws.send(JSON.stringify(event));
  }
  private start() {
    this.answer = { text: "", transcript: "", audio: [], audioBytes: 0 };
    this.responses++;
    this.pendingEvent = `evt_pg_${crypto.randomUUID().replace(/-/g, "")}`;
    this.send({
      type: "response.create",
      // The gateway releases a refused response's reservation by this ID.
      event_id: this.pendingEvent,
    });
  }
  sendText(text: string) {
    if (!this.open || this.busy) return;
    this.send({
      type: "conversation.item.create",
      item: {
        type: "message",
        role: "user",
        content: [{ type: "input_text", text }],
      },
    });
    this.start();
  }
  appendAudio(base64: string) {
    if (this.open)
      this.send({ type: "input_audio_buffer.append", audio: base64 });
  }
  commitAudio() {
    if (!this.open || this.busy) return;
    this.send({ type: "input_audio_buffer.commit" });
    this.start();
  }
  close() {
    if (this.closed) return;
    this.closed = true;
    try {
      this.ws.close(1000);
    } catch {
      // Already closing.
    }
  }
  private receive(data: unknown) {
    if (
      typeof data !== "string" ||
      data.length > realtimeLimits.eventCharacters
    )
      return;
    let event: any;
    try {
      event = JSON.parse(data);
    } catch {
      return;
    }
    if (!event || typeof event.type !== "string") return;
    const a = this.answer;
    switch (event.type) {
      case "error": {
        const code =
          typeof event.error?.code === "string" ? event.error.code : "";
        // Only the refusal of the response.create in flight ends it; an
        // error about another event leaves the answer running.
        if (a && event.error?.event_id === this.pendingEvent)
          this.answer = null;
        this.handlers.onError(
          code
            ? `The session refused an event (${code.slice(0, 64)}).`
            : "The session reported an error.",
        );
        return;
      }
      case "response.output_text.delta":
      case "response.text.delta":
        if (a && typeof event.delta === "string") {
          a.text = (a.text + event.delta).slice(
            0,
            realtimeLimits.textCharacters,
          );
          this.handlers.onAnswer(a, false);
        }
        return;
      case "response.output_audio_transcript.delta":
      case "response.audio_transcript.delta":
        if (a && typeof event.delta === "string") {
          a.transcript = (a.transcript + event.delta).slice(
            0,
            realtimeLimits.textCharacters,
          );
          this.handlers.onAnswer(a, false);
        }
        return;
      case "response.output_audio.delta":
      case "response.audio.delta": {
        const bytes =
          a && typeof event.delta === "string"
            ? base64Bytes(event.delta)
            : null;
        if (
          a &&
          bytes &&
          a.audioBytes + bytes.byteLength <= realtimeLimits.audioBytes
        ) {
          a.audio.push(bytes);
          a.audioBytes += bytes.byteLength;
        }
        return;
      }
      case "response.done": {
        if (!a) return;
        if (
          typeof event.gateway_request_id === "string" &&
          /^[A-Za-z0-9._:-]{1,128}$/.test(event.gateway_request_id)
        ) {
          a.requestID = event.gateway_request_id;
        }
        if (
          typeof event.gateway_trace_id === "string" &&
          /^[a-f0-9]{32}$/.test(event.gateway_trace_id) &&
          event.gateway_trace_id !== "00000000000000000000000000000000"
        ) {
          a.traceID = event.gateway_trace_id;
        }
        a.status =
          typeof event.response?.status === "string"
            ? event.response.status.slice(0, 32)
            : "unknown";
        a.inputTokens = count(event.response?.usage?.input_tokens);
        a.outputTokens = count(event.response?.usage?.output_tokens);
        this.answer = null;
        this.handlers.onAnswer(a, true);
        return;
      }
    }
  }
}

export function realtimeURL(origin: string, model: string): string {
  const u = new URL("/v1/realtime", origin);
  u.protocol = u.protocol === "https:" ? "wss:" : "ws:";
  u.searchParams.set("model", model);
  return u.toString();
}
