// Structured output of the Playground: an answer requested as a
// JSON object or a JSON schema is parsed and checked in the browser. The
// check is a reading aid (type, required and property types, bounded
// depth), not a full JSON Schema validator; the provider owns strictness.

export type StructuredCheck =
  | { state: "valid"; pretty: string }
  | { state: "mismatch"; pretty: string; reason: string }
  | { state: "invalid"; reason: string };

function typeOf(value: unknown): string {
  if (value === null) return "null";
  if (Array.isArray(value)) return "array";
  if (typeof value === "number")
    return Number.isInteger(value) ? "integer" : "number";
  return typeof value;
}

function matches(type: unknown, value: unknown): boolean {
  const actual = typeOf(value);
  const types = Array.isArray(type) ? type : [type];
  return types.some(
    (t) =>
      t === actual ||
      (t === "number" && actual === "integer") ||
      typeof t !== "string",
  );
}

function check(
  schema: unknown,
  value: unknown,
  path: string,
  depth: number,
): string {
  if (
    depth > 8 ||
    !schema ||
    typeof schema !== "object" ||
    Array.isArray(schema)
  )
    return "";
  const s = schema as Record<string, any>;
  if (s.type !== undefined && !matches(s.type, value))
    return `${path || "the answer"} is ${typeOf(value)}, not ${Array.isArray(s.type) ? s.type.join(" or ") : s.type}`;
  if (
    Array.isArray(s.enum) &&
    !s.enum.some((e: unknown) => JSON.stringify(e) === JSON.stringify(value))
  )
    return `${path || "the answer"} is not one of its allowed values`;
  if (typeOf(value) === "object") {
    const object = value as Record<string, unknown>;
    if (Array.isArray(s.required))
      for (const name of s.required)
        if (typeof name === "string" && !(name in object))
          return `${path ? path + "." : ""}${name} is missing`;
    if (s.properties && typeof s.properties === "object")
      for (const [name, sub] of Object.entries(s.properties))
        if (name in object) {
          const r = check(
            sub,
            object[name],
            `${path ? path + "." : ""}${name}`,
            depth + 1,
          );
          if (r) return r;
        }
  }
  if (typeOf(value) === "array" && s.items)
    for (const [i, item] of (value as unknown[]).entries()) {
      const r = check(s.items, item, `${path}[${i}]`, depth + 1);
      if (r) return r;
      if (i > 256) break;
    }
  return "";
}

export function checkStructured(
  content: string,
  responseFormat: unknown,
): StructuredCheck | null {
  const format = responseFormat as Record<string, any> | undefined;
  if (
    !format ||
    (format.type !== "json_object" && format.type !== "json_schema")
  )
    return null;
  let value: unknown;
  try {
    value = JSON.parse(content);
  } catch {
    return { state: "invalid", reason: "The answer is not valid JSON." };
  }
  const pretty = JSON.stringify(value, null, 2);
  if (format.type === "json_object") {
    return typeOf(value) === "object"
      ? { state: "valid", pretty }
      : {
          state: "mismatch",
          pretty,
          reason: "The answer is not a JSON object.",
        };
  }
  const reason = check(format.json_schema?.schema, value, "", 0);
  return reason
    ? {
        state: "mismatch",
        pretty,
        reason: `Does not match the schema: ${reason}.`,
      }
    : { state: "valid", pretty };
}
