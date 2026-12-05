import {
  matchingParameterCatalog,
  type TargetWhenDefinition,
} from "./parameterCatalog.ts";
import type { TargetWhen } from "./api";
const record = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
export function targetWhenDefinition(v: unknown): TargetWhenDefinition | null {
  if (
    !record(v) ||
    (v.version !== 19 &&
      v.version !== 20 &&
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
  const row = v.parameters.find((p) => record(p) && p.kind === "target_when");
  return row ? (structuredClone(row) as TargetWhenDefinition) : null;
}
export function targetConditionAccess(v: unknown): boolean {
  return record(v) && Object.keys(v).length === 1 && v.write === true;
}
const bytes = (v: string) => new TextEncoder().encode(v).length;
export function targetWhenError(
  v: unknown,
  d: TargetWhenDefinition | null,
): string {
  if (v === undefined) return "";
  if (!d)
    return "Conditional target metadata is unavailable; reload before editing.";
  if (
    !record(v) ||
    Object.keys(v).length === 0 ||
    Object.keys(v).some((k) => !d.fields.includes(k as never))
  )
    return "Use only nonempty key IDs, team IDs or admitted tag alternatives.";
  for (const key of ["key_ids", "team_ids"]) {
    if (!Object.hasOwn(v, key)) continue;
    const ids = v[key];
    if (
      !Array.isArray(ids) ||
      ids.length < 1 ||
      ids.length > d.id_max_items ||
      new Set(ids).size !== ids.length ||
      ids.some(
        (id) =>
          typeof id !== "string" ||
          !id ||
          id.trim() !== id ||
          bytes(id) > d.id_max_bytes ||
          /[\p{Cc}\uD800-\uDFFF]/u.test(id),
      )
    )
      return `Each identity list needs 1–${d.id_max_items} unique exact IDs of at most ${d.id_max_bytes} UTF-8 bytes, without whitespace padding or controls.`;
  }
  if (Object.hasOwn(v, "tags")) {
    const tags = v.tags,
      token = new RegExp(
        `^[A-Za-z0-9][A-Za-z0-9_.-]{0,${d.tag_token_max_bytes - 1}}$`,
      );
    if (
      !record(tags) ||
      Object.keys(tags).length < 1 ||
      Object.keys(tags).length > d.tag_max_keys
    )
      return `Provide 1–${d.tag_max_keys} admitted tag names.`;
    for (const [name, values] of Object.entries(tags)) {
      if (
        !token.test(name) ||
        !Array.isArray(values) ||
        values.length < 1 ||
        values.length > d.tag_max_values ||
        new Set(values).size !== values.length ||
        values.some((value) => typeof value !== "string" || !token.test(value))
      )
        return `Each tag needs 1–${d.tag_max_values} unique exact permitted values.`;
    }
  }
  // Go's canonical JSON escapes these characters even inside identity literals.
  const raw = JSON.stringify(v).replace(
    /[<>&\u2028\u2029]/g,
    (c) => `\\u${c.charCodeAt(0).toString(16).padStart(4, "0")}`,
  );
  if (bytes(raw) > d.max_bytes)
    return `Combined condition exceeds ${d.max_bytes} canonical JSON bytes.`;
  return "";
}
export function targetWhenPresent(
  targets: readonly { when?: TargetWhen }[] | undefined,
): boolean {
  return !!targets?.some((t) => t.when !== undefined);
}
