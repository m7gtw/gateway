import type {
  DatabaseBootSetting,
  DatabaseBootSettings,
  DatabaseSessionDefault,
} from "./api";
import { bootstrapEnum } from "./bootstrapPolicy.ts";
import { bootDurationNanoseconds } from "./bootSettings.ts";
import {
  parameterDefinitions,
  matchingParameterCatalog,
  type DurationParameterDefinition,
} from "./parameterCatalog.ts";

const durationLabels = {
  "storage.database.max_connection_lifetime": "Maximum connection lifetime",
  "storage.database.max_connection_idle_time": "Maximum idle time",
  "storage.database.health_check_period": "Pool maintenance interval",
  "storage.database.connect_timeout": "Connection timeout",
  "storage.database.acquire_timeout": "Acquire timeout",
  "storage.database.startup_timeout": "Startup timeout",
  "storage.database.migration_timeout": "Migration timeout",
  "storage.database.statement_timeout": "Statement timeout fallback",
  "storage.database.idle_in_transaction_timeout":
    "Idle transaction timeout fallback",
  "storage.database.admission_timeout": "Request admission timeout",
} as const;
type DatabaseDurationKey = keyof typeof durationLabels;
const durationDefinitions = parameterDefinitions("database").filter(
  (d): d is DurationParameterDefinition =>
    d.kind === "duration" && Object.hasOwn(durationLabels, d.key),
);
const durationSetting = (d: DurationParameterDefinition) =>
  Object.freeze({
    ...d,
    key: d.key as DatabaseDurationKey,
    label: durationLabels[d.key as DatabaseDurationKey],
    sources: Object.freeze([...d.sources]),
  });
// admission_timeout (catalog V26) is the server's twelfth row, after
// auto_migrate; the console keeps the server's order.
const admissionKey = "storage.database.admission_timeout";
// GATEWAY_DATABASE_MIGRATION_TIMEOUT sets this row; like auto_migrate, its
// source may then be the environment.
const migrationTimeoutKey = "storage.database.migration_timeout";
export const databaseBootSettings = Object.freeze([
  ...durationDefinitions
    .filter((d) => d.key !== admissionKey)
    .map(durationSetting),
  Object.freeze({
    key: "storage.database.tls.mode" as const,
    kind: "enum" as const,
    label: "TLS policy",
    default: bootstrapEnum("storage.database.tls.mode").default!,
  }),
  // Whether this process could apply migrations; false means it only
  // verified the schema (a separate `gateway migrate` step owns upgrades).
  Object.freeze({
    key: "storage.database.auto_migrate" as const,
    kind: "boolean" as const,
    label: "Apply migrations at startup",
    default: "true",
  }),
  ...durationDefinitions
    .filter((d) => d.key === admissionKey)
    .map(durationSetting),
]);

export const databaseSessionDefaults = [
  { key: "statement_timeout", label: "Statement timeout" },
  { key: "idle_in_transaction_timeout", label: "Idle transaction timeout" },
] as const;

function fields(
  value: unknown,
  keys: readonly string[],
): value is Record<string, unknown> {
  return (
    !!value &&
    typeof value === "object" &&
    !Array.isArray(value) &&
    Object.keys(value).length === keys.length &&
    keys.every((key) => Object.hasOwn(value, key))
  );
}

// Only the bounded, captured policy and two selected client startup parameters.
// Connection strings and live SHOW/session/TLS state are deliberately absent.
export function readDatabaseBootSettings(
  value: unknown,
  catalog?: unknown,
): DatabaseBootSettings | null {
  if (!matchingParameterCatalog(catalog)) return null;
  if (
    !fields(value, ["configured", "session_defaults", "restart_required"]) ||
    value.restart_required !== true ||
    !Array.isArray(value.configured) ||
    value.configured.length !== databaseBootSettings.length ||
    !fields(value.session_defaults, [
      "statement_timeout",
      "idle_in_transaction_timeout",
    ])
  )
    return null;
  const configured: DatabaseBootSetting[] = [];
  for (const spec of databaseBootSettings) {
    const matches = value.configured.filter(
      (row) =>
        fields(row, [
          "key",
          "group",
          "value",
          "default",
          "source",
          "restart_required",
        ]) && row.key === spec.key,
    );
    if (matches.length !== 1) return null;
    const row = matches[0];
    if (row.group !== "database" || row.restart_required !== true) return null;
    const tls = spec.kind === "enum";
    const flag = spec.kind === "boolean";
    if (
      tls || flag
        ? row.default !== spec.default
        : bootDurationNanoseconds(row.default) !==
          bootDurationNanoseconds(spec.default)
    )
      return null;
    if (!(row.value === null && row.source === null)) {
      if (
        typeof row.value !== "string" ||
        (row.source !== "default" &&
          row.source !== "yaml" &&
          !(
            (flag || spec.key === migrationTimeoutKey) &&
            row.source === "environment"
          ))
      )
        return null;
      if (flag) {
        if (
          (row.value !== "true" && row.value !== "false") ||
          (row.source === "default" && row.value !== spec.default)
        )
          return null;
      } else if (tls) {
        if (
          !bootstrapEnum("storage.database.tls.mode").values.includes(
            row.value,
          ) ||
          (row.source === "default" && row.value !== spec.default)
        )
          return null;
      } else {
        const ns = bootDurationNanoseconds(row.value);
        if (
          ns === null ||
          (!(ns === 0n && spec.zero_is_unlimited === true) &&
            ns < bootDurationNanoseconds(spec.minimum)!) ||
          ns > bootDurationNanoseconds(spec.maximum)! ||
          (row.source === "default" &&
            ns !== bootDurationNanoseconds(spec.default))
        )
          return null;
      }
    }
    configured.push({
      key: spec.key,
      group: "database",
      value: row.value,
      default: spec.default,
      source: row.source,
      restart_required: true,
    });
  }
  const selected: DatabaseSessionDefault[] = [];
  for (const spec of databaseSessionDefaults) {
    const row = value.session_defaults[spec.key];
    if (!fields(row, ["value", "source"])) return null;
    if (!(row.value === null && row.source === null)) {
      const ns = bootDurationNanoseconds(row.value);
      if (
        typeof row.value !== "string" ||
        (row.source !== "policy" && row.source !== "connection") ||
        ns === null ||
        ns < 0n ||
        ns > 86_400_000_000_000n ||
        ns % 1_000_000n !== 0n
      )
        return null;
    }
    selected.push({
      value: row.value as string | null,
      source: row.source as DatabaseSessionDefault["source"],
    });
  }
  return {
    configured,
    session_defaults: {
      statement_timeout: selected[0],
      idle_in_transaction_timeout: selected[1],
    },
    restart_required: true,
  };
}
