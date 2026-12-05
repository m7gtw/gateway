export type UsageTagPolicy = {
  allowed_values: Record<string, string[]>;
  defaults_by_team?: Record<string, Record<string, string>>;
  // Defaults per model alias and per key (usage_tag_scoped_defaults).
  defaults_by_model?: Record<string, Record<string, string>>;
  defaults_by_key?: Record<string, Record<string, string>>;
};
export type UsageTagSnapshot = {
  version: number;
  source: "yaml" | "console";
  effective: UsageTagPolicy;
  base_fingerprint: string;
};
const token = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/;
const scopeID = /^[A-Za-z0-9][A-Za-z0-9_.:/@-]{0,127}$/;
// A bounded flat JSON scanner detects duplicate decoded names before JSON.parse
// can discard them. This matches the gateway's explicit header/filter profile.
export function parseUsageTagFilter(text: string): Record<string, string> {
  if (new TextEncoder().encode(text).length > 2048)
    throw new Error("Tag filters exceed 2 KiB");
  let index = 0;
  const result: Record<string, string> = Object.create(null);
  const space = () => {
    while (/[ \t\r\n]/.test(text[index] || "x")) index++;
  };
  function string() {
    space();
    const re = /"(?:[^"\\\u0000-\u001f]|\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}))*"/y;
    re.lastIndex = index;
    const found = re.exec(text);
    if (!found) throw new Error("Tag filters must be a JSON object of strings");
    index = re.lastIndex;
    const value: string = JSON.parse(found[0]);
    if (!token.test(value))
      throw new Error("Use ASCII slug names and values of 1–64 characters");
    return value;
  }
  space();
  if (text[index++] !== "{")
    throw new Error("Tag filters must be a JSON object");
  space();
  if (text[index] !== "}")
    for (;;) {
      const name = string();
      if (Object.hasOwn(result, name))
        throw new Error("Duplicate tag filter name");
      space();
      if (text[index++] !== ":") throw new Error("Invalid tag filter JSON");
      result[name] = string();
      if (Object.keys(result).length > 4)
        throw new Error("Use at most four exact tag filters");
      space();
      if (text[index] !== ",") break;
      index++;
    }
  if (text[index++] !== "}") throw new Error("Invalid tag filter JSON");
  space();
  if (index !== text.length)
    throw new Error("Tag filters require one JSON object");
  return result;
}
export function appendUsageTagQuery(
  query: URLSearchParams,
  tags = "",
  dimension = "",
) {
  if (tags) query.set("tags", JSON.stringify(parseUsageTagFilter(tags)));
  if (dimension) {
    if (!token.test(dimension))
      throw new Error("Enter a valid exact tag dimension");
    query.set("tag_dimension", dimension);
  }
}
export function validUsageTagSnapshot(
  value: unknown,
): value is UsageTagSnapshot {
  if (!value || typeof value !== "object") return false;
  const candidate = value as UsageTagSnapshot;
  const allowed = candidate.effective?.allowed_values;
  if (
    !Number.isSafeInteger(candidate.version) ||
    candidate.version < 0 ||
    !["yaml", "console"].includes(candidate.source) ||
    !/^[a-f0-9]{64}$/.test(candidate.base_fingerprint) ||
    !allowed ||
    typeof allowed !== "object" ||
    Array.isArray(allowed) ||
    Object.keys(allowed).length > 16
  )
    return false;
  const permittedTags = (tags: unknown) =>
    !!tags &&
    typeof tags === "object" &&
    !Array.isArray(tags) &&
    Object.keys(tags).length >= 1 &&
    Object.keys(tags).length <= 8 &&
    Object.entries(tags).every(
      ([name, value]) =>
        token.test(name) &&
        typeof value === "string" &&
        token.test(value) &&
        Object.hasOwn(allowed, name) &&
        Array.isArray(allowed[name]) &&
        allowed[name].includes(value),
    );
  for (const [scoped, max] of [
    [candidate.effective.defaults_by_model, 128],
    [candidate.effective.defaults_by_key, 256],
  ] as const)
    if (
      scoped !== undefined &&
      (!scoped ||
        typeof scoped !== "object" ||
        Array.isArray(scoped) ||
        Object.keys(scoped).length > max ||
        !Object.entries(scoped).every(
          ([id, tags]) => scopeID.test(id) && permittedTags(tags),
        ))
    )
      return false;
  const defaults = candidate.effective.defaults_by_team;
  if (
    defaults !== undefined &&
    (!defaults ||
      typeof defaults !== "object" ||
      Array.isArray(defaults) ||
      Object.keys(defaults).length > 128 ||
      !Object.entries(defaults).every(
        ([team, tags]) =>
          /^[a-z][a-z0-9_-]{1,63}$/.test(team) &&
          !!tags &&
          typeof tags === "object" &&
          !Array.isArray(tags) &&
          Object.keys(tags).length >= 1 &&
          Object.keys(tags).length <= 8 &&
          Object.entries(tags).every(
            ([name, value]) =>
              token.test(name) &&
              typeof value === "string" &&
              token.test(value) &&
              Object.hasOwn(allowed, name) &&
              Array.isArray(allowed[name]) &&
              allowed[name].includes(value),
          ),
      ))
  )
    return false;
  return (
    Object.entries(allowed).every(
      ([name, values]) =>
        token.test(name) &&
        Array.isArray(values) &&
        values.length > 0 &&
        values.length <= 32 &&
        new Set(values).size === values.length &&
        values.every((value) => typeof value === "string" && token.test(value)),
    ) &&
    new TextEncoder().encode(JSON.stringify(candidate.effective)).length <=
      16384
  );
}
