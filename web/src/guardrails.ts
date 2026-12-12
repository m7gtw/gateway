import { policyEnum } from "./policyConstraints.ts";
export type GuardrailPattern = { name: string; regex: string };
type GuardrailProvider = {
  type:
    | "azure_content_safety"
    | "presidio"
    | "moderation"
    | "bedrock_guardrail"
    | "generic_api"
    | "lakera_guard"
    | "extension"
    | "judge";
  endpoint: string;
  // Moderation guardrail: the gateway moderations alias.
  model?: string;
  // Bedrock Guardrails: a bedrock connection of the gateway.
  connection?: string;
  guardrail_id?: string;
  guardrail_version?: string;
  // Generic guardrail API: additional_provider_specific_params.
  params?: Record<string, string>;
  // Apply GUARDRAIL_INTERVENED texts instead of treating them as
  // advice (default false).
  apply_redactions?: boolean;
  // Lakera Guard: project whose policy applies.
  project_id?: string;
  // Extension_guardrails: the sandboxed plugin a type: extension
  // guardrail runs; its manifest carries the limits and the deadline.
  extension?: string;
  // Presidio analyzer.
  entities?: string[];
  language?: string;
  score_threshold?: number;
  api_key_env?: string;
  categories?: string[];
  severity_threshold?: number;
  prompt_shields?: boolean;
  on_error?: "block" | "allow";
  // Deadline of one check, 100ms-30s; empty is 5s.
  timeout?: string;
  // Judge_guardrails: the evaluator whose published version
  // judges the checked text, and the judge's bounds.
  evaluator?: string;
  max_tokens?: number;
  max_input_chars?: number;
};
export type Guardrail = {
  id: string;
  name: string;
  // monitor records what monitor_action would do and changes
  // nothing; it is accepted beyond the frozen parameter catalog values.
  mode: "mask" | "block" | "monitor";
  monitor_action?: "block" | "mask";
  sample_percent?: number;
  detectors: string[];
  patterns?: GuardrailPattern[];
  models?: string[];
  stages?: ("input" | "output")[];
  provider?: GuardrailProvider;
  // Replaces an answer the guardrail blocks at output.
  refusal?: string;
  // With guardrail_streaming on, inspect (default) checks streamed
  // answers in windows; refuse keeps answering streams with 400.
  stream?: "inspect" | "refuse";
  // Input stage of a local guardrail: whether it reads the assistant's
  // earlier tool calls in the history. Absent: block reads, mask ignores.
  tool_calls?: "read" | "ignore";
  // A mask at the input stage that writes numbered placeholders the
  // gateway puts back in the answer (guardrail_reversible_masking).
  reversible?: boolean;
  disabled: boolean;
  // false: runs only where a policy adds it.
  default_on?: boolean;
  // Teams (or *) whose keys may add it to one request.
  selectable_teams?: string[];
};

// checkTimeoutError explains a guardrail timeout the server would refuse:
// one number of ms or s, from 100ms to 30s. Empty keeps the 5s default.
export function checkTimeoutError(value: string | undefined): string {
  if (!value) return "";
  const m = /^([0-9]+(?:\.[0-9]+)?)(ms|s)$/.exec(value);
  const ms = m ? Number(m[1]) * (m[2] === "s" ? 1000 : 1) : NaN;
  if (!(ms >= 100 && ms <= 30000))
    return "Use a duration from 100ms to 30s, such as 2s or 500ms";
  return "";
}

// parsePatterns reads one "name=regex" per line. The server compiles the RE2
// expression; this only checks shape so the editor can point at the line.
// parseParams reads name=value lines for a generic guardrail API.
export function parseParams(text: string): {
  params: Record<string, string>;
  error: string;
} {
  const params: Record<string, string> = {};
  const lines = text.split("\n").map((l) => l.trim());
  for (let i = 0; i < lines.length; i++) {
    if (!lines[i]) continue;
    const at = lines[i].indexOf("=");
    const name = at > 0 ? lines[i].slice(0, at).trim() : "";
    if (!/^[A-Za-z_][A-Za-z0-9_.-]{0,63}$/.test(name))
      return { params, error: `Line ${i + 1}: use name=value` };
    params[name] = lines[i].slice(at + 1).trim();
  }
  if (Object.keys(params).length > 16)
    return { params, error: "At most 16 parameters" };
  return { params, error: "" };
}

export function parsePatterns(text: string): {
  patterns: GuardrailPattern[];
  error: string;
} {
  const patterns: GuardrailPattern[] = [];
  const lines = text.split("\n").map((l) => l.trim());
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (!line) continue;
    const at = line.indexOf("=");
    const name = at > 0 ? line.slice(0, at).trim() : "";
    const regex = at > 0 ? line.slice(at + 1).trim() : "";
    if (!/^[a-z][a-z0-9_]{0,31}$/.test(name) || !regex)
      return {
        patterns,
        error: `Line ${i + 1}: use name=regex with a lowercase name`,
      };
    patterns.push({ name, regex });
  }
  if (patterns.length > 8) return { patterns, error: "At most 8 patterns" };
  return { patterns, error: "" };
}

// The modes the console offers: the parameter catalog's (mask, block) and
// monitor, which the released catalogs predate.
export function guardrailModes(): Guardrail["mode"][] {
  const modes = policyEnum("guardrails[].mode").values as Guardrail["mode"][];
  return modes.includes("monitor") ? modes : [...modes, "monitor"];
}

// Whether a provider's findings can be masked in place: only the Presidio
// analyzer contract answers offsets.
export function providerMasks(provider: Guardrail["provider"]): boolean {
  return provider?.type === "presidio";
}

// Whether a guardrail may be reversible: a mask, local or Presidio, that
// runs on the request.
export function canReverse(
  g: Pick<Guardrail, "mode" | "stages" | "provider">,
): boolean {
  return (
    g.mode === "mask" &&
    (!g.stages?.length || g.stages.includes("input")) &&
    (!g.provider || providerMasks(g.provider))
  );
}

export function guardrailPayload(g: Guardrail) {
  if (!guardrailModes().includes(g.mode))
    throw new Error("Unsupported guardrail mode");
  if (
    g.provider?.on_error &&
    !policyEnum("guardrails[].provider.on_error").values.includes(
      g.provider.on_error,
    )
  )
    throw new Error("Unsupported guardrail failure policy");
  const out: Guardrail = {
    id: g.id,
    name: g.name.trim(),
    mode: g.mode,
    detectors: g.detectors,
    disabled: g.disabled,
  };
  if (g.default_on === false) out.default_on = false;
  // Teams whose keys may add it per request; omitted when none.
  if (g.selectable_teams?.length) out.selectable_teams = g.selectable_teams;
  // Scope to aliases applies to external checks too.
  if (g.models?.length) out.models = g.models;
  // Input-only is the default and is omitted.
  if (g.stages?.length && !(g.stages.length === 1 && g.stages[0] === "input"))
    out.stages = g.stages;
  if (g.provider) {
    // An external check only blocks (or monitors what it would block),
    // with no local detectors; it may check answers too. Presidio answers
    // offsets, so it may also mask (guardrail_presidio_mask).
    out.provider = g.provider;
    out.mode =
      g.mode === "monitor"
        ? "monitor"
        : g.mode === "mask" && providerMasks(g.provider)
          ? "mask"
          : "block";
    out.detectors = [];
  } else if (g.patterns?.length) out.patterns = g.patterns;
  if (out.mode === "monitor") {
    const action =
      g.provider && !providerMasks(g.provider)
        ? "block"
        : g.monitor_action || "block";
    // block is the default and is omitted.
    if (action !== "block") out.monitor_action = action;
    if (
      typeof g.sample_percent === "number" &&
      Number.isInteger(g.sample_percent) &&
      g.sample_percent >= 0 &&
      g.sample_percent < 100
    )
      out.sample_percent = g.sample_percent;
  }
  // A refusal only applies to a guardrail that blocks answers, or a
  // monitor that would, so switching it to block is one field.
  const refusal = g.refusal?.trim();
  const blocks =
    out.mode === "block" ||
    (out.mode === "monitor" && (out.monitor_action || "block") === "block");
  if (refusal && blocks && out.stages?.includes("output"))
    out.refusal = refusal;
  // inspect is the default and is omitted; the field needs the output stage.
  if (g.stream === "refuse" && out.stages?.includes("output"))
    out.stream = "refuse";
  if (g.reversible && canReverse(out)) out.reversible = true;
  // The mode's default is omitted; the field needs a local input guardrail.
  // A reversible mask always reads the tool calls: the server refuses ignore.
  const inputStage = !out.stages || out.stages.includes("input");
  if (g.tool_calls && inputStage && !out.provider && !out.reversible) {
    const action =
      out.mode === "monitor" ? out.monitor_action || "block" : out.mode;
    const fallback = action === "block" ? "read" : "ignore";
    if (g.tool_calls !== fallback) out.tool_calls = g.tool_calls;
  }
  return out;
}

// The boot window settings of streaming inspection, as the
// guardrail list reports them.
export type GuardrailStreaming = {
  enabled: boolean;
  window_bytes: number;
  holdback_bytes: number;
  boundary: "sentence" | "bytes";
  max_held_bytes: number;
  // Guardrail_stream_responses_mask (absent on an older gateway).
  responses_mask?: boolean;
};

export function streamingSummary(
  guardrail_streaming: GuardrailStreaming | null,
): string {
  if (!guardrail_streaming) return "";
  if (!guardrail_streaming.enabled)
    return "Streaming inspection is off (feature guardrail_streaming): provider guardrails refuse streams and local ones do not see them.";
  const boundary =
    guardrail_streaming.boundary === "sentence"
      ? ", released at a sentence end"
      : "";
  const responses = guardrail_streaming.responses_mask
    ? " Native Responses streams are masked in place (guardrail_stream_responses_mask)."
    : " A mask finding on a native Responses stream ends it (guardrail_stream_responses_mask is off).";
  return `Checked in windows of ${guardrail_streaming.window_bytes} bytes${boundary}, the last ${guardrail_streaming.holdback_bytes} bytes held back, at most ${guardrail_streaming.max_held_bytes} bytes held (guardrail_streaming in YAML).${responses}`;
}

// Without a refusal of its own, a provider guardrail answers with the
// server's default text and a local one with 502 (the earlier
// contract). The length bound mirrors the server's, in characters.
export const defaultOutputRefusal =
  "This answer was withheld by a content policy.";
export const maxRefusalLength = 500;

// judgeBoundsError explains a judge guardrail bound the server would
// refuse: max_tokens 16-600, max_input_chars 100-100000.
export function judgeBoundsError(
  maxTokens: number | undefined,
  maxInputChars: number | undefined,
): string {
  if (
    maxTokens !== undefined &&
    !(Number.isInteger(maxTokens) && maxTokens >= 16 && maxTokens <= 600)
  )
    return "Judge output tokens must be 16-600";
  if (
    maxInputChars !== undefined &&
    !(
      Number.isInteger(maxInputChars) &&
      maxInputChars >= 100 &&
      maxInputChars <= 100000
    )
  )
    return "Characters the judge reads must be 100-100000";
  return "";
}
