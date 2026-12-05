// Optional Chat Completions request parameters of the Playground
// (playground_parameters). Each one goes on the wire only when the
// user set it: an empty field means the provider's own default, never a
// value the console picked.

export type ReasoningEffort =
  | ""
  | "none"
  | "minimal"
  | "low"
  | "medium"
  | "high";
export type ResponseFormatKind = "" | "json_object" | "json_schema";

export type PlaygroundParameters = {
  topP: string;
  stop: string;
  seed: string;
  reasoningEffort: ReasoningEffort;
  responseFormat: ResponseFormatKind;
  schemaName: string;
  schema: string;
};

export const emptyParameters: PlaygroundParameters = {
  topP: "",
  stop: "",
  seed: "",
  reasoningEffort: "",
  responseFormat: "",
  schemaName: "",
  schema: "",
};

export const parameterLimits = {
  stopSequences: 4,
  stopCharacters: 64,
  schemaCharacters: 16384,
};

export const reasoningEfforts: ReasoningEffort[] = [
  "none",
  "minimal",
  "low",
  "medium",
  "high",
];

const schemaNamePattern = /^[A-Za-z0-9_-]{1,64}$/;

export type ParameterResult =
  | { ok: true; body: Record<string, unknown> }
  | { ok: false; error: string };

// parameterBody turns the form into the wire fields it sets, or names the
// first invalid field. The result is merged into the Chat Completions body
// and into Get code, so both always show the same request.
export function parameterBody(p: PlaygroundParameters): ParameterResult {
  const body: Record<string, unknown> = {};
  if (p.topP.trim() !== "") {
    const value = Number(p.topP);
    if (!Number.isFinite(value) || value < 0 || value > 1)
      return { ok: false, error: "Top-p must be a number from 0 to 1." };
    body.top_p = value;
  }
  if (p.stop.trim() !== "") {
    const sequences = p.stop
      .split("\n")
      .map((line) => line.replace(/\r$/, ""))
      .filter((line) => line !== "");
    if (
      sequences.length > parameterLimits.stopSequences ||
      sequences.some(
        (s) => s.length > parameterLimits.stopCharacters || /\x00/.test(s),
      )
    )
      return {
        ok: false,
        error: `Use up to ${parameterLimits.stopSequences} stop sequences, one per line, of up to ${parameterLimits.stopCharacters} characters.`,
      };
    body.stop = sequences;
  }
  if (p.seed.trim() !== "") {
    const value = Number(p.seed);
    if (!/^-?\d{1,16}$/.test(p.seed.trim()) || !Number.isSafeInteger(value))
      return { ok: false, error: "Seed must be a whole number." };
    body.seed = value;
  }
  if (p.reasoningEffort !== "") {
    if (!reasoningEfforts.includes(p.reasoningEffort))
      return { ok: false, error: "Choose a listed reasoning effort." };
    body.reasoning_effort = p.reasoningEffort;
  }
  if (p.responseFormat === "json_object") {
    body.response_format = { type: "json_object" };
  } else if (p.responseFormat === "json_schema") {
    if (!schemaNamePattern.test(p.schemaName.trim()))
      return {
        ok: false,
        error:
          "The schema name uses 1 to 64 letters, digits, underscores or hyphens.",
      };
    if (p.schema.length > parameterLimits.schemaCharacters)
      return { ok: false, error: "The JSON schema is limited to 16 KiB." };
    let schema: unknown;
    try {
      schema = JSON.parse(p.schema);
    } catch {
      return { ok: false, error: "The JSON schema is not valid JSON." };
    }
    if (!schema || typeof schema !== "object" || Array.isArray(schema))
      return { ok: false, error: "The JSON schema must be a JSON object." };
    body.response_format = {
      type: "json_schema",
      json_schema: { name: p.schemaName.trim(), schema, strict: true },
    };
  }
  return { ok: true, body };
}

// pythonLiteral renders a JSON value as Python source, for Get code.
export function pythonLiteral(value: unknown, indent = 0): string {
  if (value === null) return "None";
  if (value === true) return "True";
  if (value === false) return "False";
  if (typeof value === "number" || typeof value === "string")
    return JSON.stringify(value);
  const pad = " ".repeat(indent + 4);
  const end = " ".repeat(indent);
  if (Array.isArray(value)) {
    if (!value.length) return "[]";
    return `[\n${value.map((v) => pad + pythonLiteral(v, indent + 4)).join(",\n")}\n${end}]`;
  }
  const entries = Object.entries(value as Record<string, unknown>);
  if (!entries.length) return "{}";
  return `{\n${entries
    .map(
      ([k, v]) => `${pad}${JSON.stringify(k)}: ${pythonLiteral(v, indent + 4)}`,
    )
    .join(",\n")}\n${end}}`;
}
