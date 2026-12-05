import {
  parameterDefinitions,
  type SchemaEnumDefinition,
} from "./parameterCatalog.ts";
const keys = [
  "keys[].kind",
  "keys[].owner.kind",
  "mcp_servers[].transport",
  "prompts[].schema_profile",
] as const;
export type EntityKey = (typeof keys)[number];
const definitions = [
  ...parameterDefinitions("identity"),
  ...parameterDefinitions("mcp"),
  ...parameterDefinitions("prompts"),
]
  .filter(
    (d): d is SchemaEnumDefinition =>
      d.kind === "schema_enum" && keys.includes(d.key as EntityKey),
  )
  .map((d) =>
    Object.freeze({
      ...d,
      sources: Object.freeze([...d.sources]),
      values: Object.freeze([...d.values]),
    }),
  );
export function entityEnum(key: EntityKey): SchemaEnumDefinition {
  const d = definitions.find((d) => d.key === key);
  if (!d) throw new Error("Unknown entity constraint");
  return d;
}
