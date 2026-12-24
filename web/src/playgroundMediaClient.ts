import { responseJourney } from "./playgroundClient.ts";
import { costFromHeader, type PlaygroundCost } from "./playgroundCost.ts";
import { optionHeaders } from "./playgroundOptionsWire.ts";
import { readBounded } from "./playgroundBearer.ts";
import { testCallMarker } from "./testCallHint.ts";
import { inferenceTarget, isSessionCredential } from "./playgroundAuth.ts";
import type { SpeechVoice } from "./modelSpeech.ts";
import { validInferenceCredential } from "./inferenceCredential.ts";
import {
  PlaygroundError,
  playgroundFailures,
  unsupportedPlaygroundResponse,
} from "./playgroundProtocol.ts";

// Media modes of the Playground: images, speech, transcription
// and embeddings through the gateway's own /v1 routes, with the same rules as
// chat: the key stays in memory, provider error bodies are never rendered and
// every answer is size-bounded before it is parsed.

export type MediaMode =
  | "images"
  | "speech"
  | "transcription"
  | "embeddings"
  | "video"
  | "rerank"
  | "moderations";

export const mediaLimits = {
  promptCharacters: 4000,
  embeddingInputs: 8,
  audioUploadBytes: 10 << 20,
  responseBytes: 16 << 20,
};

export type MediaResult = {
  requestID: string;
  status: number;
  traceID?: string;
  cost?: PlaygroundCost;
  model?: string;
  images?: { src?: string; url?: string; revisedPrompt?: string }[];
  audio?: Blob;
  text?: string;
  vectors?: { index: number; dimensions: number; head: number[] }[];
  similarity?: number[][];
  inputTokens?: number;
  json?: string;
  videoJob?: { id: string; state: string; version: number };
  links?: string[];
};

const failures: Record<number, string> = {
  ...playgroundFailures,
  400: "The provider rejected the request. Review the input and the model's options.",
  403: "This key or its team policy does not allow the selected model and route.",
  404: "The model alias or route is unavailable.",
  409: "The video job or provider connection changed. Check the request ID in logs.",
  415: "The file type is not accepted for transcription.",
  422: "The gateway refused the request (a guardrail or an unsupported option).",
};

function check(key: string, model: string, requestID: string) {
  if (
    !validInferenceCredential(key) ||
    !/^[A-Za-z0-9._:-]{1,128}$/.test(requestID) ||
    !model.trim() ||
    model.length > 256 ||
    /[\r\n\x00]/.test(model)
  )
    throw new PlaygroundError("Review the key and the model alias.");
}

async function call(
  path: string,
  key: string,
  requestID: string,
  body: BodyInit,
  signal: AbortSignal,
  json: boolean,
  fetcher: typeof fetch,
  extraHeaders?: Record<string, string>,
) {
  signal.throwIfAborted();
  const target = inferenceTarget(path, key);
  const headers: Record<string, string> = {
    ...target.headers,
    ...extraHeaders,
    "X-Request-Id": requestID,
  };
  if (json) headers["Content-Type"] = "application/json";
  const mark = testCallMarker();
  mark(requestID);
  const response = await fetcher(target.url, {
    method: "POST",
    credentials: target.credentials,
    cache: "no-store",
    redirect: "error",
    referrerPolicy: "no-referrer",
    signal,
    headers,
    body,
  });
  const returnedID = response.headers.get("X-Request-Id");
  if (!signal.aborted && returnedID) mark(returnedID, requestID);
  if (!response.ok) {
    // Provider error bodies may contain sensitive diagnostics.
    await response.body?.cancel();
    throw new PlaygroundError(
      failures[response.status] ??
        `The request failed (HTTP ${response.status}). Review its request ID in logs.`,
    );
  }
  return response;
}

export async function readMediaJSON(
  response: Response,
): Promise<Record<string, any>> {
  if (
    !response.headers
      .get("Content-Type")
      ?.toLowerCase()
      .includes("application/json")
  ) {
    await response.body?.cancel();
    throw new PlaygroundError(unsupportedPlaygroundResponse);
  }
  try {
    const value = JSON.parse(
      new TextDecoder().decode(
        await readBounded(response, mediaLimits.responseBytes),
      ),
    );
    if (value && typeof value === "object" && !Array.isArray(value))
      return value;
  } catch (e) {
    if (e instanceof PlaygroundError) throw e;
  }
  throw new PlaygroundError("The provider returned an unreadable answer.");
}

// The format comes from the bytes, not from the provider's word for it.
function imageType(b64: string): string {
  if (b64.startsWith("iVBORw0KGgo")) return "png";
  if (b64.startsWith("/9j/")) return "jpeg";
  if (b64.startsWith("UklGR")) return "webp";
  return "";
}

export async function generateImage(
  input: {
    key: string;
    model: string;
    prompt: string;
    size: string;
    quality?: string;
    count?: number | null;
    headers?: Record<string, string>;
    requestID: string;
    signal: AbortSignal;
  },
  fetcher: typeof fetch = fetch,
): Promise<MediaResult> {
  check(input.key, input.model, input.requestID);
  if (
    !input.prompt.trim() ||
    input.prompt.length > mediaLimits.promptCharacters
  )
    throw new PlaygroundError("Describe the image in up to 4000 characters.");
  const response = await call(
    "/v1/images/generations",
    input.key,
    input.requestID,
    JSON.stringify({
      model: input.model,
      prompt: input.prompt,
      ...(input.count === null ? {} : { n: input.count ?? 1 }),
      ...(input.quality ? { quality: input.quality } : {}),
      ...(input.size !== "auto" ? { size: input.size } : {}),
    }),
    input.signal,
    true,
    fetcher,
    optionHeaders(input.headers),
  );
  const value = await readMediaJSON(response);
  return {
    ...mediaResponse(response, input.requestID),
    images: mediaImages(value),
  };
}

export function mediaImages(
  value: Record<string, unknown>,
): NonNullable<MediaResult["images"]> {
  const images = (Array.isArray(value.data) ? value.data : [])
    .slice(0, 4)
    .map((item: any) => {
      const b64 = typeof item?.b64_json === "string" ? item.b64_json : "";
      const url = typeof item?.url === "string" ? item.url : "";
      return {
        // Only inline data is displayed; a remote URL is offered as a link,
        // since the console's CSP keeps images same-origin.
        src:
          /^[A-Za-z0-9+/]+=*$/.test(b64) && imageType(b64)
            ? `data:image/${imageType(b64)};base64,${b64}`
            : undefined,
        url: /^https:\/\//.test(url) ? url : undefined,
        revisedPrompt:
          typeof item?.revised_prompt === "string"
            ? item.revised_prompt.slice(0, 2000)
            : undefined,
      };
    })
    .filter((i: { src?: string; url?: string }) => i.src || i.url);
  if (!images.length)
    throw new PlaygroundError("The provider returned no image.");
  return images;
}

// The voices of one speech alias from voice discovery (speech_voices).
// It needs a typed key: the console session route serves inference only.
// Any failure is an empty list, and the form keeps its built-in voices.
export async function listSpeechVoices(
  input: { key: string; model: string; signal: AbortSignal },
  fetcher: typeof fetch = fetch,
): Promise<SpeechVoice[]> {
  if (isSessionCredential(input.key) || !validInferenceCredential(input.key))
    return [];
  try {
    const response = await fetcher(
      "/v1/audio/voices?model=" + encodeURIComponent(input.model),
      {
        method: "GET",
        credentials: "omit",
        cache: "no-store",
        redirect: "error",
        referrerPolicy: "no-referrer",
        signal: input.signal,
        headers: { Authorization: `Bearer ${input.key}` },
      },
    );
    if (!response.ok) {
      await response.body?.cancel();
      return [];
    }
    const body = await readMediaJSON(response);
    return Array.isArray(body.data)
      ? body.data
          .filter(
            (v: any) =>
              v && typeof v.id === "string" && speechVoicePattern.test(v.id),
          )
          .slice(0, 2000)
      : [];
  } catch {
    return [];
  }
}

// The voice names every speech provider of the gateway uses fit this form:
// OpenAI names, ElevenLabs IDs, Polly IDs and Azure short names.
export const speechVoicePattern = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/;

export async function synthesizeSpeech(
  input: {
    key: string;
    model: string;
    text: string;
    voice: string;
    // Gemini returns PCM only; the form asks it for wav.
    format?: "mp3" | "wav" | "opus" | "flac" | null;
    speed?: number;
    headers?: Record<string, string>;
    requestID: string;
    signal: AbortSignal;
  },
  fetcher: typeof fetch = fetch,
): Promise<MediaResult> {
  check(input.key, input.model, input.requestID);
  if (!input.text.trim() || input.text.length > mediaLimits.promptCharacters)
    throw new PlaygroundError("Write up to 4000 characters to speak.");
  if (!speechVoicePattern.test(input.voice))
    throw new PlaygroundError("Choose a voice.");
  const response = await call(
    "/v1/audio/speech",
    input.key,
    input.requestID,
    JSON.stringify({
      model: input.model,
      input: input.text,
      voice: input.voice,
      ...(input.format === null
        ? {}
        : { response_format: input.format || "mp3" }),
      ...(input.speed === undefined ? {} : { speed: input.speed }),
    }),
    input.signal,
    true,
    fetcher,
    optionHeaders(input.headers),
  );
  const type = response.headers.get("Content-Type")?.toLowerCase() || "";
  if (
    !type.startsWith("audio/") &&
    !type.startsWith("application/octet-stream")
  ) {
    await response.body?.cancel();
    throw new PlaygroundError("The provider did not return audio.");
  }
  const bytes = await readBounded(response, mediaLimits.responseBytes);
  if (!bytes.byteLength)
    throw new PlaygroundError("The provider returned no audio.");
  return {
    ...mediaResponse(response, input.requestID),
    audio: new Blob([bytes as BlobPart], {
      type: type.startsWith("audio/") ? type.split(";")[0] : "audio/mpeg",
    }),
  };
}

export async function transcribeAudio(
  input: {
    key: string;
    model: string;
    file: File;
    language: string;
    format?: "json" | "text" | "srt" | "vtt" | "verbose_json" | null;
    headers?: Record<string, string>;
    requestID: string;
    signal: AbortSignal;
  },
  fetcher: typeof fetch = fetch,
): Promise<MediaResult> {
  check(input.key, input.model, input.requestID);
  if (!input.file.size || input.file.size > mediaLimits.audioUploadBytes)
    throw new PlaygroundError("Choose an audio file of up to 10 MiB.");
  if (
    input.language &&
    !/^[a-z]{2}(?:-[A-Za-z0-9]{2,7})?$/.test(input.language)
  )
    throw new PlaygroundError("Enter a language code, such as pt.");
  const form = new FormData();
  form.set("model", input.model);
  form.set("file", input.file, input.file.name.slice(-100) || "audio");
  if (input.language) form.set("language", input.language);
  if (input.format !== null)
    form.set("response_format", input.format || "json");
  const response = await call(
    "/v1/audio/transcriptions",
    input.key,
    input.requestID,
    form,
    input.signal,
    false,
    fetcher,
    optionHeaders(input.headers),
  );
  if (input.format && ["text", "srt", "vtt"].includes(input.format)) {
    return {
      ...mediaResponse(response, input.requestID),
      text: new TextDecoder()
        .decode(await readBounded(response, mediaLimits.responseBytes))
        .slice(0, 200000),
    };
  }
  const value = await readMediaJSON(response);
  if (typeof value.text !== "string")
    throw new PlaygroundError("The provider returned no transcript.");
  return {
    ...mediaResponse(response, input.requestID),
    text: value.text.slice(0, 200000),
  };
}

function cosine(a: number[], b: number[]): number {
  let dot = 0;
  let na = 0;
  let nb = 0;
  for (let i = 0; i < Math.min(a.length, b.length); i++) {
    dot += a[i] * b[i];
    na += a[i] * a[i];
    nb += b[i] * b[i];
  }
  return na && nb ? dot / Math.sqrt(na * nb) : 0;
}

export async function embedTexts(
  input: {
    key: string;
    model: string;
    texts: string[];
    dimensions?: number;
    encoding?: "float" | "base64";
    headers?: Record<string, string>;
    requestID: string;
    signal: AbortSignal;
  },
  fetcher: typeof fetch = fetch,
): Promise<MediaResult> {
  check(input.key, input.model, input.requestID);
  const texts = input.texts.map((t) => t.trim()).filter(Boolean);
  if (
    !texts.length ||
    texts.length > mediaLimits.embeddingInputs ||
    texts.some((t) => t.length > mediaLimits.promptCharacters)
  )
    throw new PlaygroundError(
      "Enter one to eight lines of up to 4000 characters.",
    );
  const response = await call(
    "/v1/embeddings",
    input.key,
    input.requestID,
    JSON.stringify({
      model: input.model,
      input: texts,
      ...(input.dimensions === undefined
        ? {}
        : { dimensions: input.dimensions }),
      ...(input.encoding ? { encoding_format: input.encoding } : {}),
    }),
    input.signal,
    true,
    fetcher,
    optionHeaders(input.headers),
  );
  const value = await readMediaJSON(response);
  const rows = (Array.isArray(value.data) ? value.data : [])
    .map((row: any) => {
      if (input.encoding !== "base64" || typeof row?.embedding !== "string")
        return row;
      try {
        const bytes = Uint8Array.from(atob(row.embedding), (c) =>
          c.charCodeAt(0),
        );
        if (bytes.length % 4 !== 0 || bytes.length > 4 * 65536) return null;
        const floats = new DataView(bytes.buffer);
        return {
          ...row,
          embedding: Array.from({ length: bytes.length / 4 }, (_, i) =>
            floats.getFloat32(i * 4, true),
          ),
        };
      } catch {
        return null;
      }
    })
    .filter(
      (d: any) =>
        Array.isArray(d?.embedding) &&
        d.embedding.every(
          (x: unknown) => typeof x === "number" && Number.isFinite(x),
        ),
    )
    .sort((a: any, b: any) => (a.index ?? 0) - (b.index ?? 0));
  if (rows.length !== texts.length)
    throw new PlaygroundError(
      "The provider returned an unexpected number of vectors.",
    );
  const full: number[][] = rows.map((d: any) => d.embedding as number[]);
  const tokens = value.usage?.prompt_tokens;
  return {
    ...mediaResponse(response, input.requestID),
    model:
      typeof value.model === "string" ? value.model.slice(0, 256) : undefined,
    vectors: full.map((v, index) => ({
      index,
      dimensions: v.length,
      head: v.slice(0, 6),
    })),
    similarity:
      full.length > 1
        ? full.map((a) => full.map((b) => cosine(a, b)))
        : undefined,
    inputTokens:
      typeof tokens === "number" && Number.isSafeInteger(tokens)
        ? tokens
        : undefined,
  };
}

export function moderationInput(text: string): string | string[] {
  const lines = text
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);
  return lines.length > 1 ? lines : text;
}

export function mediaResponse(response: Response, requestID: string) {
  const amountUSD = costFromHeader(response.headers.get("X-Gateway-Cost-USD"));
  const cost: PlaygroundCost | undefined = amountUSD
    ? {
        state: "known",
        amountUSD,
        source: "header",
        estimated: response.headers.get("X-Gateway-Cost-State") === "estimated",
      }
    : undefined;
  return {
    ...responseJourney(response, requestID),
    status: response.status,
    cost,
  };
}

export async function runPlaygroundMediaJSON(input: {
  key: string;
  model: string;
  mode: "video" | "rerank" | "moderations";
  text: string;
  documents: string[];
  protocol: string;
  duration?: number;
  size?: string;
  job?: NonNullable<MediaResult["videoJob"]>;
  headers?: Record<string, string>;
  requestID: string;
  signal: AbortSignal;
}): Promise<MediaResult> {
  check(input.key, input.model, input.requestID);
  const runway = input.protocol === "runway";
  const paths = {
    video: input.job
      ? `/v1/video-jobs/${input.job.id}/refresh`
      : "/v1/videos/generations",
    rerank: "/v1/rerank",
    moderations: "/v1/moderations",
  };
  const videoBody = runway
    ? { promptText: input.text, duration: input.duration, ratio: input.size }
    : { prompt: input.text, duration: input.duration, size: input.size };
  const payloads = {
    video: videoBody,
    rerank: { query: input.text, documents: input.documents },
    moderations: { input: moderationInput(input.text) },
  };
  const response = await call(
    paths[input.mode],
    input.key,
    input.requestID,
    JSON.stringify(
      input.job
        ? { version: input.job.version }
        : { model: input.model, ...payloads[input.mode] },
    ),
    input.signal,
    true,
    fetch,
    input.job
      ? undefined
      : {
          ...optionHeaders(input.headers),
          ...(input.mode === "video"
            ? { "Idempotency-Key": input.requestID }
            : {}),
        },
  );
  const body = await readMediaJSON(response);
  const meta = mediaResponse(response, input.requestID);
  const jobID = response.headers.get("X-Gateway-Video-Job") ?? body.id;
  if (
    input.mode === "video" &&
    runway &&
    typeof jobID === "string" &&
    /^[a-f0-9]{32}$/.test(jobID) &&
    Number.isSafeInteger(body.version) &&
    body.version > 0
  ) {
    return {
      ...meta,
      videoJob: {
        id: jobID,
        state: typeof body.state === "string" ? body.state : "",
        version: body.version,
      },
      links: (Array.isArray(body.outputs) ? body.outputs : [])
        .filter(
          (url: unknown): url is string =>
            typeof url === "string" && /^https:\/\//.test(url),
        )
        .slice(0, 4),
    };
  }
  return {
    ...meta,
    json: JSON.stringify(body, null, 2).slice(0, 12000),
  };
}
