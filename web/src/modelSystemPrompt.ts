import {
  matchingParameterCatalog,
  type SystemPromptDefinition,
} from "./parameterCatalog.ts";
import type { Model, SystemPromptPolicy } from "./api";
const record = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
export function systemPromptDefinition(
  v: unknown,
): SystemPromptDefinition | null {
  if (
    !record(v) ||
    (v.version !== 20 &&
      v.version !== 21 &&
      v.version !== 22 &&
      v.version !== 23 &&
      v.version !== 24 &&
      v.version !== 25 &&
      v.version !== 26 &&
      v.version !== 27) ||
    !matchingParameterCatalog(v) ||
    !Array.isArray(v.parameters)
  )
    return null;
  const p = v.parameters.find(
    (p) => record(p) && p.kind === "enforced_system_prompt",
  );
  return p ? (structuredClone(p) as SystemPromptDefinition) : null;
}
export function systemPromptAccess(v: unknown): boolean {
  return record(v) && Object.keys(v).length === 1 && v.write === true;
}
export function systemPromptError(
  v: unknown,
  d: SystemPromptDefinition | null,
): string {
  if (v === undefined) return "";
  if (!d)
    return "System prompt metadata is unavailable; reload before saving this policy.";
  if (
    !record(v) ||
    Object.keys(v).some(
      (k) => !["prompt_id", "owner_team", "revision", "position"].includes(k),
    ) ||
    typeof v.prompt_id !== "string" ||
    new RegExp(d.prompt_id.pattern).exec(v.prompt_id)?.[0] !== v.prompt_id ||
    typeof v.owner_team !== "string" ||
    !v.owner_team ||
    new TextEncoder().encode(v.owner_team).length > d.owner_team.max_bytes ||
    /[\p{Cc}\uD800-\uDFFF]/u.test(v.owner_team) ||
    !Number.isSafeInteger(v.revision) ||
    Number(v.revision) < d.revision.minimum ||
    Number(v.revision) > d.revision.maximum ||
    (Object.hasOwn(v, "position") &&
      !d.position.values.includes(v.position as never))
  )
    return "Provide an exact prompt ID, owner team, current published revision and supported position.";
  return "";
}
export function equalSystemPrompt(
  a: SystemPromptPolicy | undefined,
  b: SystemPromptPolicy | undefined,
  d: SystemPromptDefinition | null,
): boolean {
  if (a === undefined || b === undefined)
    return a === undefined && b === undefined;
  if (systemPromptError(a, d) || systemPromptError(b, d) || !d) return false;
  return (
    a.prompt_id === b.prompt_id &&
    a.owner_team === b.owner_team &&
    a.revision === b.revision &&
    (a.position ?? d.position.default) === (b.position ?? d.position.default)
  );
}

export function modelPolicySource(
  model: Model | undefined,
  models: readonly Model[],
): Model | undefined {
  // A moving alias is governed by the model it resolves to now.
  const canonical =
    model?.alias_of || (model?.follows && model.follow_resolution?.model);
  return canonical
    ? models.find((m) => m.id === canonical && !m.alias_of && !m.follows) ||
        model
    : model;
}

export function configuredModelPolicy(
  name: string,
  models: readonly Model[],
): Model | undefined {
  const exact = models.find((m) => m.id === name);
  if (exact) return modelPolicySource(exact, models);
  let best: Model | undefined;
  for (const m of models) {
    if (m.alias_of || m.follows || !m.id.endsWith("/*") || m.id.length <= 2)
      continue;
    const prefix = m.id.slice(0, -1);
    if (!name.startsWith(prefix)) continue;
    const suffix = name.slice(prefix.length),
      match = /^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,199}$/.exec(suffix);
    if (!match || match[0] !== suffix || suffix.includes("..")) continue;
    if (!best || m.id.length > best.id.length) best = m;
  }
  return best;
}
