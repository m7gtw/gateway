export type PromptMessage = {
  role: "system" | "user" | "assistant";
  content: string;
};
type PromptVariable = {
  required: boolean;
  min_length?: number;
  max_length: number;
  enum?: string[];
};
export type PromptDefinition = {
  id: string;
  team: string;
  name: string;
  description: string;
  disabled: boolean;
  schema_profile: "flat_strings_v1" | "json_schema_v1";
  input_schema?: Record<string, unknown>;
  messages: PromptMessage[];
  variables: Record<string, PromptVariable>;
  // What a variable holds, for {{prompt.query}} and
  // {{prompt.context}} in evaluators.
  variable_roles?: Record<string, "query" | "context">;
};
export type PromptEntry = {
  actions?: import("./promptDelegations").PromptActions;
  id: string;
  team: string;
  name: string;
  description: string;
  version: number;
  current_revision: number;
  published_revision: number | null;
  revision_count: number;
  source: "yaml" | "console";
  declared: boolean;
  base_changed: boolean;
  base_fingerprint: string;
  disabled: boolean;
  deleted: boolean;
  owner_active: boolean;
  // Requests of the last seven days (prompt_tracking).
  requests_7d?: number;
};
export type PromptDetail = {
  entry: PromptEntry;
  prompt: PromptDefinition;
  published_revision: number | null;
};
export type PromptRevision = {
  revision: number;
  content_hash: string;
  base_fingerprint: string;
  source: string;
  created_at: string;
  actor: string;
  request_id: string;
};
export type PromptVersion = PromptRevision & { prompt: PromptDefinition };
export type PromptInventory = {
  items: PromptEntry[];
  has_more: boolean;
  next_offset: number;
};
// A prompt is its owner team's: two teams may hold the same ID, so every
// read and write of one prompt names the team too (an empty team is the
// only prompt with the ID). suffix is a sub-route such as "/versions".
export const promptPath = (id: string, team = "", suffix = "") =>
  `/prompts/${encodeURIComponent(id)}${suffix}${team ? `?team=${encodeURIComponent(team)}` : ""}`;
/** The selection of one prompt of the registry: its ID and owner team. */
export type PromptKey = { id: string; team: string };
export const samePrompt = (a: PromptKey | null, b: PromptKey) =>
  !!a && a.id === b.id && a.team === b.team;
export const promptGuard = (entry: PromptEntry) => ({
  version: entry.version,
  expected_base_fingerprint: entry.base_fingerprint,
});
export function newPrompt(): PromptDefinition {
  return {
    id: "",
    team: "",
    name: "",
    description: "",
    disabled: false,
    schema_profile: "flat_strings_v1",
    messages: [{ role: "user", content: "{{input}}" }],
    variables: { input: { required: true, max_length: 8192 } },
  };
}
export function stringVariables(text: string): Record<string, string> {
  const value: unknown = JSON.parse(text);
  if (
    !value ||
    Array.isArray(value) ||
    typeof value !== "object" ||
    Object.values(value).some((v) => typeof v !== "string")
  )
    throw new Error("Variables must be a JSON object containing only strings.");
  return value as Record<string, string>;
}

// JSON.parse is used only for bounded syntax checks. Submit the original text so
// the server sees unsafe numeric lexemes before any binary64 conversion.
export function rawPromptObject(text: string, schema = false): string {
  if (new TextEncoder().encode(text).length > (schema ? 65536 : 262144))
    throw new Error("JSON exceeds the permitted size.");
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch {
    throw new Error("Enter valid JSON.");
  }
  if (!value || Array.isArray(value) || typeof value !== "object")
    throw new Error("Enter a JSON object.");
  let nodes = 0;
  function visit(item: unknown, depth: number) {
    if (++nodes > (schema ? 65536 : 4096) || depth > (schema ? 24 : 5))
      throw new Error("JSON exceeds the permitted complexity.");
    if (typeof item === "string" && !schema && [...item].length > 8192)
      throw new Error("A variable string exceeds 8192 characters.");
    if (Array.isArray(item)) {
      if (!schema && item.length > 64)
        throw new Error("A variable array exceeds 64 items.");
      item.forEach((v) => visit(v, depth + 1));
    } else if (item && typeof item === "object") {
      Object.values(item).forEach((v) => visit(v, depth + 1));
    }
  }
  visit(value, 0);
  return text;
}
export function promptMutationBody(
  prompt: PromptDefinition,
  guard: object,
  schemaJSON?: string,
): string {
  if (prompt.schema_profile !== "json_schema_v1") {
    const { input_schema: _schema, ...definition } = prompt;
    return JSON.stringify({ ...guard, prompt: definition });
  }
  const raw = rawPromptObject(
    schemaJSON ?? JSON.stringify(prompt.input_schema),
    true,
  );
  const {
    input_schema: _schema,
    variables: _variables,
    ...definition
  } = prompt;
  return rawMember(guard, "prompt", rawMember(definition, "input_schema", raw));
}
export function promptRenderBody(
  guard: object,
  variablesJSON: string,
  profile: PromptDefinition["schema_profile"],
): string {
  if (profile === "flat_strings_v1")
    return JSON.stringify({
      ...guard,
      variables: stringVariables(variablesJSON),
    });
  return rawMember(guard, "variables", rawPromptObject(variablesJSON));
}

function rawMember(object: object, name: string, raw: string): string {
  const encoded = JSON.stringify(object);
  return (
    encoded.slice(0, -1) +
    (Object.keys(object).length ? "," : "") +
    JSON.stringify(name) +
    ":" +
    raw +
    "}"
  );
}
