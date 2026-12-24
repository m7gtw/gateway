export type ToolSchema = {
  type?: string | string[];
  title?: string;
  description?: string;
  properties?: Record<string, ToolSchema>;
  required?: string[];
  enum?: unknown[];
};

type Field = {
  name: string;
  label: string;
  description?: string;
  required: boolean;
  kind:
    | "enum"
    | "string"
    | "number"
    | "integer"
    | "boolean"
    | "object"
    | "array"
    | "json";
  options?: unknown[];
};

export function toolFields(schema: ToolSchema | undefined): Field[] {
  return Object.entries(schema?.properties ?? {}).map(([name, property]) => {
    const type = property?.type;
    const kind =
      type === "string" ||
      type === "number" ||
      type === "integer" ||
      type === "boolean" ||
      type === "object" ||
      type === "array"
        ? type
        : "json";
    return {
      name,
      label: property?.title || name,
      description: property?.description,
      required: schema?.required?.includes(name) ?? false,
      kind: property?.enum?.length ? "enum" : kind,
      options: property?.enum,
    };
  });
}

export function toolArguments(
  fields: Field[],
  values: Record<string, string>,
  raw: string,
): Record<string, unknown> {
  if (!fields.length) {
    const value = JSON.parse(raw || "{}");
    if (!value || typeof value !== "object" || Array.isArray(value))
      throw new Error("Tool arguments must be a JSON object.");
    return value;
  }
  // Preserve literal schema property names, including names on Object.prototype.
  return Object.fromEntries(
    fields.flatMap<[string, unknown]>((field) => {
      const { name, label, required, kind, options } = field;
      const value = Object.hasOwn(values, name) ? values[name] : undefined;
      if (value === undefined || (kind !== "string" && !value.trim())) {
        if (required) throw new Error(`Enter ${label}.`);
        return [];
      }
      if (kind === "string") return [[name, value]];
      if (kind === "enum") {
        const index = Number(value);
        if (options && Object.hasOwn(options, index))
          return [[name, options[index]]];
      }
      if (kind === "boolean" && (value === "true" || value === "false"))
        return [[name, value === "true"]];
      if (kind === "integer" || kind === "number") {
        const number = Number(value);
        if (
          Number.isFinite(number) &&
          (kind !== "integer" || Number.isSafeInteger(number))
        )
          return [[name, number]];
      }
      if (kind === "object" || kind === "array" || kind === "json") {
        try {
          const json = JSON.parse(value);
          if (
            kind === "json" ||
            (kind === "array" && Array.isArray(json)) ||
            (kind === "object" &&
              json &&
              typeof json === "object" &&
              !Array.isArray(json))
          )
            return [[name, json]];
        } catch {
          // Report the field name instead of echoing tool arguments.
        }
      }
      throw new Error(`Enter a valid value for ${label}.`);
    }),
  );
}
