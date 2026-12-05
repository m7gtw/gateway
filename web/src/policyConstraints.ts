import {
  parameterDefinitions,
  type SchemaEnumDefinition,
  type QuotaSettingDefinition,
} from "./parameterCatalog.ts";
const keys = [
  "quotas.settings.max_input_tokens",
  "quotas.settings.max_items",
  "quotas.settings.max_tools",
  "quotas.settings.max_content_parts",
  "quotas.settings.overrun_alert_tolerance_percent",
  "quotas.settings.overrun_alert_dedupe_seconds",
  "models[].routing_strategy",
  "models[].auto_route.strategy",
  "guardrails[].mode",
  "guardrails[].provider.on_error",
];
const definitions = [
  ...parameterDefinitions("quota"),
  ...parameterDefinitions("routing"),
  ...parameterDefinitions("guardrails"),
]
  .filter((d) => keys.includes(d.key))
  .map((d) =>
    Object.freeze({
      ...d,
      sources: Object.freeze([...d.sources]),
      ...("values" in d ? { values: Object.freeze([...d.values]) } : {}),
    }),
  );
export function quotaConstraint(key: string): QuotaSettingDefinition {
  const k = key.startsWith("quotas.") ? key : "quotas.settings." + key;
  const d = definitions.find((d) => d.key === k);
  if (!d || d.group !== "quota") throw new Error("Unknown quota setting");
  return d as QuotaSettingDefinition;
}
export function policyEnum(key: string): SchemaEnumDefinition {
  const d = definitions.find((d) => d.key === key);
  if (!d || d.kind !== "schema_enum") throw new Error("Unknown policy enum");
  return d as SchemaEnumDefinition;
}
