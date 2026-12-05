import { rawPromptObject } from "./promptRegistry.ts";
import type {
  PromptDetail,
  PromptEntry,
  PromptInventory,
  PromptRevision,
  PromptVersion,
} from "./promptRegistry";
const object = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const text = (v: unknown, max = 262144): v is string =>
  typeof v === "string" && v.length <= max;
function isPromptEntry(v: unknown): v is PromptEntry {
  return (
    object(v) &&
    text(v.id, 64) &&
    text(v.team, 128) &&
    text(v.name, 200) &&
    (v.description === undefined || text(v.description, 2048)) &&
    typeof v.version === "number" &&
    Number.isInteger(v.current_revision) &&
    typeof v.owner_active === "boolean" &&
    typeof v.disabled === "boolean" &&
    typeof v.deleted === "boolean" &&
    typeof v.base_changed === "boolean" &&
    text(v.base_fingerprint, 64) &&
    ["yaml", "console"].includes(String(v.source))
  );
}
function isDefinition(v: unknown, id: string, team: string): boolean {
  if (
    !object(v) ||
    v.id !== id ||
    v.team !== team ||
    !text(v.name, 200) ||
    !(v.description === undefined || text(v.description, 2048)) ||
    !["flat_strings_v1", "json_schema_v1"].includes(String(v.schema_profile)) ||
    typeof v.disabled !== "boolean" ||
    !Array.isArray(v.messages) ||
    v.messages.length < 1 ||
    v.messages.length > 32 ||
    (v.variables !== undefined &&
      v.variables !== null &&
      !object(v.variables)) ||
    (object(v.variables) && Object.keys(v.variables).length > 64)
  )
    return false;
  if (v.schema_profile === "json_schema_v1") {
    if (
      !object(v.input_schema) ||
      (object(v.variables) && Object.keys(v.variables).length)
    )
      return false;
    try {
      rawPromptObject(JSON.stringify(v.input_schema), true);
    } catch {
      return false;
    }
  } else if (v.input_schema !== undefined) return false;
  return (
    v.messages.every(
      (m) =>
        object(m) &&
        ["system", "user", "assistant"].includes(String(m.role)) &&
        text(m.content),
    ) &&
    Object.values(v.variables ?? {}).every(
      (variable) =>
        object(variable) &&
        typeof variable.required === "boolean" &&
        typeof variable.max_length === "number" &&
        Number.isInteger(variable.max_length) &&
        variable.max_length >= 1 &&
        variable.max_length <= 8192 &&
        (variable.min_length === undefined ||
          typeof variable.min_length === "number") &&
        (variable.enum === undefined ||
          (Array.isArray(variable.enum) &&
            variable.enum.length <= 100 &&
            variable.enum.every((value) => text(value, 8192)))),
    )
  );
}
export function isPromptInventory(v: unknown): v is PromptInventory {
  if (!object(v) || !Array.isArray(v.items)) return false;
  // The page's items are the prompts[] of the YAML, one entry each.
  const prompts: unknown[] = v.items;
  return (
    prompts.length <= 50 &&
    prompts.every(isPromptEntry) &&
    typeof v.has_more === "boolean" &&
    Number.isInteger(v.next_offset) &&
    Number(v.next_offset) >= 0 &&
    Number(v.next_offset) <= 1000
  );
}
export function isPromptDetail(v: unknown, id: string): v is PromptDetail {
  return (
    object(v) &&
    isPromptEntry(v.entry) &&
    v.entry.id === id &&
    isDefinition(v.prompt, id, v.entry.team)
  );
}
function isPromptRevision(v: unknown): v is PromptRevision {
  return (
    object(v) &&
    Number.isInteger(v.revision) &&
    Number(v.revision) >= 1 &&
    Number(v.revision) <= 100 &&
    text(v.content_hash, 64) &&
    text(v.base_fingerprint, 64) &&
    text(v.source, 20) &&
    text(v.created_at, 64) &&
    (v.actor === undefined || text(v.actor, 256)) &&
    (v.request_id === undefined || text(v.request_id, 256))
  );
}
export function isPromptVersion(
  v: unknown,
  id: string,
  team: string,
  revision: number,
): v is PromptVersion {
  return (
    isPromptRevision(v) &&
    v.revision === revision &&
    object(v) &&
    isDefinition((v as unknown as Record<string, unknown>).prompt, id, team)
  );
}
export function isPromptHistory(
  v: unknown,
  id: string,
  team: string,
): v is { items: PromptRevision[]; entry: PromptEntry } {
  return (
    object(v) &&
    isPromptEntry(v.entry) &&
    v.entry.id === id &&
    v.entry.team === team &&
    Array.isArray(v.items) &&
    v.items.length <= 100 &&
    v.items.every(isPromptRevision)
  );
}
