import { inferenceTarget } from "./playgroundAuth.ts";
import { validInferenceCredential } from "./inferenceCredential.ts";
import {
  PlaygroundError,
  playgroundLimits,
  reportedCount,
} from "./playgroundProtocol.ts";
import { costFromHeader } from "./playgroundCost.ts";

// Decisions tab of the Playground (playground_decisions): typed
// questions about one shared input, sent to the gateway's existing decision
// route of the alias's format with the session key. Nothing here converts
// between formats; the gateway's own routes and translation rules apply.

export type DecisionFormat = "systemone" | "gemini_decisions" | "decisions";

export const decisionFormats: {
  id: DecisionFormat;
  label: string;
  path: string;
  // Image types the format accepts in this tab; empty means text only.
  images: string[];
}[] = [
  {
    id: "systemone",
    label: "System One",
    path: "/v1/systemone",
    images: ["image/png", "image/jpeg"],
  },
  {
    id: "gemini_decisions",
    label: "Gemini Decisions",
    path: "/v1beta/decisions",
    images: ["image/png", "image/jpeg", "image/webp"],
  },
  {
    id: "decisions",
    label: "OpenAI Decisions",
    path: "/v1/decisions",
    images: [],
  },
];

export type DecisionKind = "yesno" | "choice" | "score" | "box";

// One attached file: its type and base64 bytes.
export type DecisionMedia = { mime: string; data: string; name?: string };

// What each format takes in this tab. Without playground_decision_media the
// Profile holds: one image, System One and Gemini only.
export function mediaProfile(format: DecisionFormat, extended: boolean) {
  const spec = decisionFormats.find((f) => f.id === format)!;
  if (!extended)
    return {
      types: spec.images,
      max: spec.images.length ? 1 : 0,
      fileBytes: decisionLimits.imageBytes,
      totalBytes: decisionLimits.imageBytes,
    };
  const types =
    format === "systemone"
      ? ["image/png", "image/jpeg"]
      : format === "decisions"
        ? ["image/png", "image/jpeg", "image/webp", "image/gif"]
        : [
            "image/png",
            "image/jpeg",
            "image/webp",
            "audio/wav",
            "audio/mpeg",
            "audio/ogg",
            "audio/flac",
            "audio/aac",
            "audio/webm",
            "video/mp4",
            "video/webm",
            "video/quicktime",
            "application/pdf",
          ];
  return {
    types,
    max: decisionLimits.mediaFiles,
    fileBytes: decisionLimits.mediaFileBytes,
    totalBytes: decisionLimits.mediaTotalBytes,
  };
}

// asMedia accepts the single image data URI as well as a list.
export function asMedia(media: string | DecisionMedia[]): DecisionMedia[] {
  if (Array.isArray(media)) return media;
  if (!media) return [];
  const match =
    /^data:([a-z]+\/[A-Za-z0-9.+-]+);base64,([A-Za-z0-9+/]*=*)$/.exec(media);
  return match
    ? [{ mime: match[1], data: match[2] }]
    : [{ mime: "", data: "" }];
}

export function mediaBytes(m: DecisionMedia) {
  return Math.floor((m.data.length * 3) / 4);
}

function geminiBlock(mime: string) {
  return mime === "application/pdf"
    ? "document"
    : mime.startsWith("audio/")
      ? "audio"
      : mime.startsWith("video/")
        ? "video"
        : "image";
}

export type DecisionQuestion = {
  name: string;
  kind: DecisionKind;
  instructions: string;
  // Choice option IDs, or score levels from lowest to highest, one per line.
  options: string;
};

export const decisionLimits = {
  questions: 16,
  inputCharacters: playgroundLimits.promptCharacters,
  instructionCharacters: 2000,
  choiceOptions: 32,
  scoreLevels: 10,
  optionCharacters: 128,
  imageBytes: 512 * 1024,
  // (playground_decision_media).
  mediaFiles: 16,
  mediaFileBytes: 4 * 1024 * 1024,
  mediaTotalBytes: 5 * 1024 * 1024,
};

const questionName = /^[A-Za-z0-9_-]{1,64}$/;

export function decisionOptions(q: DecisionQuestion): string[] {
  return q.options
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "");
}

// validateDecision names the first problem of the form, or returns "".
export function validateDecision(
  format: DecisionFormat,
  input: string,
  questions: DecisionQuestion[],
  image: string | DecisionMedia[],
  extended = false,
): string {
  if (!input.trim()) return "Write the shared input the questions are about.";
  if (input.length > decisionLimits.inputCharacters)
    return `The shared input is limited to ${decisionLimits.inputCharacters} characters.`;
  if (!questions.length || questions.length > decisionLimits.questions)
    return `Ask 1 to ${decisionLimits.questions} questions.`;
  const names = new Set<string>();
  for (const q of questions) {
    if (!questionName.test(q.name))
      return "Question names use 1 to 64 letters, digits, underscores or hyphens.";
    if (names.has(q.name)) return `The question name ${q.name} is repeated.`;
    names.add(q.name);
    if (!q.instructions.trim()) return `Write the instructions of ${q.name}.`;
    if (q.instructions.length > decisionLimits.instructionCharacters)
      return `Instructions are limited to ${decisionLimits.instructionCharacters} characters.`;
    if (q.kind === "box" && (format !== "systemone" || !extended))
      return "Box questions are System One (TypeSafe) only.";
    if (q.kind === "yesno" || q.kind === "box") continue;
    const options = decisionOptions(q);
    const max =
      q.kind === "choice"
        ? decisionLimits.choiceOptions
        : decisionLimits.scoreLevels;
    if (options.length < 2 || options.length > max)
      return `${q.name} needs 2 to ${max} ${q.kind === "choice" ? "options" : "levels"}, one per line.`;
    if (new Set(options).size !== options.length)
      return `${q.name} repeats an option.`;
    if (
      options.some(
        (o) =>
          o.length > decisionLimits.optionCharacters ||
          /[\x00-\x1f\x7f]/.test(o),
      )
    )
      return `Options of ${q.name} are limited to ${decisionLimits.optionCharacters} characters.`;
  }
  const media = asMedia(image);
  if (media.length) {
    const spec = decisionFormats.find((f) => f.id === format)!;
    const profile = mediaProfile(format, extended);
    if (media.length > profile.max)
      return profile.max
        ? `${spec.label} in this tab takes up to ${profile.max} ${profile.max === 1 ? "file" : "files"}.`
        : `${spec.label} in this tab accepts text only.`;
    let total = 0;
    for (const m of media) {
      if (!profile.types.includes(m.mime) || !/^[A-Za-z0-9+/]+=*$/.test(m.data))
        return extended
          ? `${spec.label} in this tab does not accept ${m.mime || "this file"}.`
          : `${spec.label} in this tab accepts ${spec.images.length ? spec.images.map((t) => t.slice(6).toUpperCase()).join(", ") + " images" : "text only"}.`;
      if (mediaBytes(m) > profile.fileBytes)
        return extended
          ? "Files are limited to 4 MiB each."
          : "Images are limited to 512 KiB.";
      total += mediaBytes(m);
    }
    if (total > profile.totalBytes)
      return "Attachments are limited to 5 MiB in all.";
  }
  return "";
}

// decisionBody is the exact request of the alias's format. imageData
// replaces the base64 payload (Get code shows a placeholder instead of the
// bytes).
export function decisionBody(
  format: DecisionFormat,
  model: string,
  input: string,
  questions: DecisionQuestion[],
  image: string | DecisionMedia[],
  imageData?: string,
): Record<string, unknown> {
  const media = asMedia(image);
  const data = (m: DecisionMedia) => imageData ?? m.data;
  if (format === "decisions")
    return {
      model,
      // An image goes as an input_image part of a user message.
      input: media.length
        ? [
            {
              role: "user",
              content: [
                { type: "input_text", text: input },
                ...media.map((m) => ({
                  type: "input_image",
                  image_url: `data:${m.mime};base64,${data(m)}`,
                })),
              ],
            },
          ]
        : input,
      questions: questions.map((q) =>
        q.kind === "yesno"
          ? { type: "predicate", name: q.name, instructions: q.instructions }
          : q.kind === "choice"
            ? {
                type: "choice",
                name: q.name,
                instructions: q.instructions,
                choices: decisionOptions(q).map((value) => ({ value })),
              }
            : {
                type: "score",
                name: q.name,
                instructions: q.instructions,
                levels: decisionOptions(q).map((label) => ({ label })),
              },
      ),
    };
  const keyed: Record<string, unknown> = {};
  for (const q of questions) {
    const options = decisionOptions(q);
    keyed[q.name] =
      q.kind === "box"
        ? { type: "box", instructions: q.instructions }
        : q.kind === "yesno"
          ? { type: "noul", instructions: q.instructions }
          : q.kind === "choice"
            ? {
                type: "choice",
                instructions: q.instructions,
                // System One criteria describe each option in text; Gemini
                // accepts null for an option with no description.
                criteria: Object.fromEntries(
                  options.map((o) => [o, format === "systemone" ? o : null]),
                ),
              }
            : {
                type: "score",
                instructions: q.instructions,
                criteria: options,
              };
  }
  if (format === "systemone")
    return {
      model,
      state: media.length
        ? `${input}\n${media.map((_, i) => `{img${i + 1}}`).join("\n")}`
        : input,
      ...(media.length
        ? {
            assets: Object.fromEntries(
              media.map((m, i) => [
                `{img${i + 1}}`,
                {
                  type: "image",
                  format: m.mime === "image/png" ? "png" : "jpeg",
                  data_base64: data(m),
                },
              ]),
            ),
          }
        : {}),
      questions: keyed,
    };
  return {
    model,
    input: media.length
      ? [
          { type: "text", text: input },
          ...media.map((m) => ({
            type: geminiBlock(m.mime),
            data: data(m),
            mime_type: m.mime,
          })),
        ]
      : input,
    questions: keyed,
  };
}

// decisionHeaders are the extra headers the format needs: TypeSafe reads
// images only with its opt-in header, which the gateway forwards to
// TypeSafe targets alone.
export function decisionHeaders(
  format: DecisionFormat,
  image: string | DecisionMedia[],
  questions: DecisionQuestion[] = [],
): Record<string, string> {
  return format === "systemone" &&
    (asMedia(image).length || questions.some((q) => q.kind === "box"))
    ? { "TypeSafe-Danger-Zone-Images": "true" }
    : {};
}

export type DecisionAnswer = {
  name: string;
  kind: DecisionKind;
  // yes/no: "yes" or "no" with the probability of yes; choice: the chosen
  // option; score: the expected level.
  answer?: string;
  probability?: number;
  score?: number;
  confidence?: number;
  probabilities: { label: string; probability: number }[];
  // A box question's answer: edges as fractions of the image.
  box?: { top: number; bottom: number; left: number; right: number };
};

export type DecisionResult = {
  requestID: string;
  traceID?: string;
  model?: string;
  inputTokens?: number;
  outputTokens?: number;
  costHeader?: string;
  answers: DecisionAnswer[];
};

function unit(value: unknown): number | undefined {
  return typeof value === "number" &&
    Number.isFinite(value) &&
    value >= 0 &&
    value <= 1
    ? value
    : undefined;
}

function finite(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value)
    ? value
    : undefined;
}

function text(value: unknown): string | undefined {
  return typeof value === "string" || typeof value === "boolean"
    ? String(value).slice(0, 256)
    : undefined;
}

// parseDecisionAnswers reads the answers in question order. A value the
// provider did not report stays undefined; nothing is inferred.
export function parseDecisionAnswers(
  format: DecisionFormat,
  questions: DecisionQuestion[],
  value: Record<string, any>,
): DecisionAnswer[] {
  const answers = value?.answers;
  if (
    format === "decisions"
      ? !Array.isArray(answers)
      : !answers || typeof answers !== "object" || Array.isArray(answers)
  )
    throw new PlaygroundError("The provider returned no decision answers.");
  return questions.map((q) => {
    const options = decisionOptions(q);
    const raw: Record<string, any> | undefined =
      format === "decisions"
        ? (answers as any[]).find((a) => a?.name === q.name)
        : Object.prototype.hasOwnProperty.call(answers, q.name)
          ? answers[q.name]
          : undefined;
    const out: DecisionAnswer = {
      name: q.name,
      kind: q.kind,
      probabilities: [],
    };
    const expected =
      q.kind === "yesno"
        ? format === "decisions"
          ? "predicate"
          : "noul"
        : q.kind;
    if (
      !raw ||
      typeof raw !== "object" ||
      (raw.type !== undefined && raw.type !== expected)
    )
      return out;
    out.confidence = unit(raw.confidence);
    if (q.kind === "box") {
      const b = raw.box;
      const edges = b && {
        top: unit(b.top),
        bottom: unit(b.bottom),
        left: unit(b.left),
        right: unit(b.right),
      };
      if (
        edges &&
        Object.values(edges).every((v) => v !== undefined) &&
        edges.top! <= edges.bottom! &&
        edges.left! <= edges.right!
      ) {
        out.box = edges as DecisionAnswer["box"];
        out.answer = `top ${edges.top!.toFixed(2)} · bottom ${edges.bottom!.toFixed(2)} · left ${edges.left!.toFixed(2)} · right ${edges.right!.toFixed(2)}`;
      }
      return out;
    }
    if (q.kind === "yesno") {
      out.probability = unit(
        format === "decisions" ? raw.probability : raw.noul,
      );
      if (out.probability !== undefined) {
        out.answer = out.probability >= 0.5 ? "yes" : "no";
        out.probabilities = [
          { label: "yes", probability: out.probability },
          { label: "no", probability: 1 - out.probability },
        ];
      }
      return out;
    }
    if (q.kind === "choice") {
      const chosen = text(raw.choice);
      out.answer =
        chosen !== undefined && options.includes(chosen) ? chosen : undefined;
    } else {
      out.score = finite(raw.score);
      if (out.score !== undefined) {
        const level = options[Math.round(out.score)];
        out.answer = level === undefined ? undefined : level;
      }
    }
    const probs = raw.probabilities;
    if (Array.isArray(probs)) {
      for (const p of probs.slice(0, 255)) {
        const n = unit(p?.probability);
        const label =
          q.kind === "score"
            ? (text(p?.label) ??
              (typeof p?.value === "number" ? options[p.value] : undefined))
            : text(p?.value);
        if (n !== undefined && label !== undefined)
          out.probabilities.push({ label, probability: n });
      }
    } else if (probs && typeof probs === "object") {
      for (const [key, p] of Object.entries(probs).slice(0, 255)) {
        const n = unit(p);
        const label =
          q.kind === "score" && /^\d+$/.test(key)
            ? (options[Number(key)] ?? key)
            : key.slice(0, 256);
        if (n !== undefined) out.probabilities.push({ label, probability: n });
      }
    }
    out.probabilities.sort((a, b) => b.probability - a.probability);
    return out;
  });
}

const failures: Record<number, string> = {
  400: "The gateway or provider rejected the decision request. Review the questions and their options.",
  401: "The gateway key is invalid, expired or revoked.",
  403: "This key or its team policy does not allow the selected alias and decision route.",
  404: "The model alias or decision route is unavailable.",
  413: "The request exceeds the gateway input limit.",
  422: "The gateway refused the request before any call (an option, media or translation this alias does not support).",
  429: "A request limit was reached. Wait before trying again.",
  503: "The gateway or configured provider is temporarily unavailable.",
};

async function readBounded(response: Response): Promise<Uint8Array> {
  if (!response.body) return new Uint8Array();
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
  const out = new Uint8Array(size);
  let offset = 0;
  for (const c of chunks) {
    out.set(c, offset);
    offset += c.byteLength;
  }
  return out;
}

export async function sendPlaygroundDecision(
  input: {
    key: string;
    format: DecisionFormat;
    model: string;
    text: string;
    questions: DecisionQuestion[];
    image: string | DecisionMedia[];
    requestID: string;
    signal: AbortSignal;
    // The extended media profile and box questions.
    extended?: boolean;
  },
  fetcher: typeof fetch = fetch,
): Promise<DecisionResult> {
  const spec = decisionFormats.find((f) => f.id === input.format);
  if (
    !spec ||
    !validInferenceCredential(input.key) ||
    !/^[A-Za-z0-9._:-]{1,128}$/.test(input.requestID) ||
    !input.model.trim() ||
    input.model.length > 256 ||
    /[\r\n\x00]/.test(input.model)
  )
    throw new PlaygroundError("Review the key and the model alias.");
  const invalid = validateDecision(
    input.format,
    input.text,
    input.questions,
    input.image,
    input.extended,
  );
  if (invalid) throw new PlaygroundError(invalid);
  input.signal.throwIfAborted();
  const target = inferenceTarget(spec.path, input.key);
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
      ...decisionHeaders(input.format, input.image, input.questions),
    },
    body: JSON.stringify(
      decisionBody(
        input.format,
        input.model,
        input.text,
        input.questions,
        input.image,
      ),
    ),
  });
  if (!response.ok) {
    // Provider error bodies may contain sensitive diagnostics.
    await response.body?.cancel();
    throw new PlaygroundError(
      failures[response.status] ??
        `The request failed (HTTP ${response.status}). Review its request ID in logs.`,
    );
  }
  if (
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
  let value: Record<string, any>;
  try {
    value = JSON.parse(
      new TextDecoder("utf-8", { fatal: true }).decode(
        await readBounded(response),
      ),
    );
  } catch (e) {
    if (e instanceof PlaygroundError) throw e;
    throw new PlaygroundError(
      "The provider returned an invalid JSON response.",
    );
  }
  if (!value || typeof value !== "object" || Array.isArray(value))
    throw new PlaygroundError("The provider returned an unreadable answer.");
  const traceparent = response.headers.get("traceparent") ?? "";
  const returnedID = response.headers.get("X-Request-Id") ?? "";
  const usage = value.usage ?? {};
  return {
    requestID: /^[A-Za-z0-9._:-]{1,128}$/.test(returnedID)
      ? returnedID
      : input.requestID,
    traceID: /^00-([0-9a-f]{32})-[0-9a-f]{16}-[0-9a-f]{2}$/.exec(
      traceparent,
    )?.[1],
    model:
      typeof value.model === "string" ? value.model.slice(0, 256) : undefined,
    inputTokens: reportedCount(usage.input_tokens ?? usage.total_input_tokens),
    outputTokens: reportedCount(
      usage.output_tokens ?? usage.total_output_tokens,
    ),
    costHeader: costFromHeader(response.headers.get("X-Gateway-Cost-USD")),
    answers: parseDecisionAnswers(input.format, input.questions, value),
  };
}
