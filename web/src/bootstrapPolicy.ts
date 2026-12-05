import {
  parameterDefinitions,
  type BootstrapDefinition,
  type ProviderAuthDefinition,
  type SchemaEnumDefinition,
} from "./parameterCatalog.ts";
const keys = [
  "storage.database.tls.mode",
  "providers[].protocol",
  "providers[].auth.type",
  "providers[].http_version",
];
const definitions = [
  ...parameterDefinitions("database"),
  ...parameterDefinitions("provider"),
]
  .filter(
    (d): d is BootstrapDefinition =>
      (d.kind === "schema_enum" || d.kind === "provider_auth") &&
      keys.includes(d.key),
  )
  .map(
    (d) =>
      Object.freeze({
        ...d,
        sources: Object.freeze([...d.sources]),
        values: Object.freeze([...d.values]),
        ...(d.kind === "provider_auth"
          ? {
              contexts: Object.freeze(
                d.contexts.map((c) =>
                  Object.freeze({
                    ...c,
                    protocols: Object.freeze([...c.protocols]),
                    options: Object.freeze([...c.options]),
                    credentials: Object.freeze([...c.credentials]),
                    scopes: Object.freeze([...c.scopes]),
                    service_overrides: Object.freeze({
                      ...c.service_overrides,
                    }),
                  }),
                ),
              ),
            }
          : {}),
      }) as BootstrapDefinition,
  );
export function bootstrapPolicy(key: string): BootstrapDefinition {
  const d = definitions.find((x) => x.key === key);
  if (!d) throw new Error("Unknown bootstrap schema");
  return d;
}
export function providerAuthPolicy(): ProviderAuthDefinition {
  const d = bootstrapPolicy("providers[].auth.type");
  if (d.kind !== "provider_auth")
    throw new Error("Unknown provider authentication schema");
  return d;
}
export function bootstrapEnum(key: string): SchemaEnumDefinition {
  const d = bootstrapPolicy(key);
  if (d.kind !== "schema_enum") throw new Error("Not an enum schema");
  return d;
}
