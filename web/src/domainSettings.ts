import {
  applicationPolicy,
  applicationIntegerPolicy,
  applicationVectorPolicy,
  realtimeMapPolicy,
} from "./applicationPolicy.ts";
import { matchingParameterCatalog } from "./parameterCatalog.ts";
import type { DomainBootSetting as BootSetting } from "./api";
import { bootDurationNanoseconds } from "./bootSettings.ts";

export type DomainPolicy = { enabled: boolean; settings: BootSetting[] };
export type IntegrationPolicy = {
  secret_manager: {
    enabled: boolean;
    configured: boolean | null;
    kind: string | null;
    settings: BootSetting[];
  };
  log_destinations: {
    enabled: boolean;
    configured_count: number | null;
    entries: { type: string | null; settings: BootSetting[] }[];
  };
};

const labels = {
  realtime: [
    ["max_session", "Maximum session duration"],
    ["max_sessions_per_key", "Default sessions per key"],
    ["key_session_limits", "Per-key overrides (count only)"],
    ["default_max_output_tokens", "Default maximum output tokens"],
  ],
  vector_stores: [
    ["max_stores_per_team", "Stores per team"],
    ["max_documents", "Documents per store"],
    ["max_bytes", "Bytes per store"],
    ["max_chunks", "Chunks per store"],
    ["chunk_chars", "Characters per chunk"],
    ["chunk_overlap", "Overlapping characters"],
  ],
  secret_manager: [["refresh_seconds", "Secret refresh interval (seconds)"]],
  log_destinations: [
    ["flush_seconds", "Flush interval (seconds)"],
    ["max_batch", "Maximum records per batch"],
  ],
} as const;
function makeSpecs(group: keyof typeof labels) {
  return labels[group].map(([key, label]) => {
    if (key === "key_session_limits")
      return [key, label, "0", 0, realtimeMapPolicy().maximum_entries] as const;
    const path =
      group === "log_destinations"
        ? `log_destinations[].${key}`
        : `${group}.${key}`;
    const d = applicationPolicy(path);
    if (d.kind === "managed_duration")
      return [
        key,
        label,
        d.default,
        Number(bootDurationNanoseconds(d.minimum)! / 1000000000n),
        Number(bootDurationNanoseconds(d.maximum)! / 1000000000n),
      ] as const;
    const i = applicationIntegerPolicy(path);
    return [
      key,
      label,
      i.default,
      Number(i.minimum),
      Number(i.maximum),
    ] as const;
  });
}
export const domainSpecs = {
  realtime: makeSpecs("realtime"),
  vector_stores: makeSpecs("vector_stores"),
  secret_manager: makeSpecs("secret_manager"),
  log_destinations: makeSpecs("log_destinations"),
};
export type DomainGroup = keyof typeof domainSpecs;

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
function scalar(
  value: unknown,
  duration: boolean,
  min: number,
  max: number,
): boolean {
  if (typeof value !== "string") return false;
  if (duration) {
    const n = bootDurationNanoseconds(value);
    return (
      n !== null &&
      n >= BigInt(min) * 1000000000n &&
      n <= BigInt(max) * 1000000000n
    );
  }
  return (
    /^(0|[1-9][0-9]*)$/.test(value) &&
    Number.isSafeInteger(Number(value)) &&
    Number(value) >= min &&
    Number(value) <= max
  );
}
function rows(group: DomainGroup, input: unknown): BootSetting[] | null {
  const specs = domainSpecs[group];
  if (!Array.isArray(input) || input.length !== specs.length) return null;
  const out: BootSetting[] = [];
  for (const [key, , fallback, min, max] of specs) {
    const matches = input.filter(
      (row) =>
        fields(row, [
          "key",
          "group",
          "default",
          "value",
          "source",
          "restart_required",
        ]) && row.key === `${group}.${key}`,
    );
    if (matches.length !== 1) return null;
    const row = matches[0];
    if (
      row.group !== group ||
      row.default !== fallback ||
      row.restart_required !== true
    )
      return null;
    if (row.value === null && row.source === null) {
      out.push(row as BootSetting);
      continue;
    }
    if (
      !["default", "yaml"].includes(row.source) ||
      !scalar(row.value, key === "max_session", min, max)
    )
      return null;
    if (
      row.source === "default" &&
      row.value !== fallback &&
      !(
        key === "max_session" &&
        bootDurationNanoseconds(row.value) === bootDurationNanoseconds(fallback)
      )
    )
      return null;
    out.push(row as BootSetting);
  }
  if (
    group === "vector_stores" &&
    out[4].value !== null &&
    out[5].value !== null &&
    Number(out[5].value) >=
      Math.floor(
        Number(out[4].value) /
          applicationVectorPolicy("vector_stores.chunk_overlap")
            .maximum_divisor!,
      )
  )
    return null;
  return out;
}
export function readDomainPolicy(
  group: "realtime" | "vector_stores",
  input: unknown,
  catalog?: unknown,
): DomainPolicy | null {
  if (!matchingParameterCatalog(catalog)) return null;
  if (
    !fields(input, ["enabled", "settings"]) ||
    typeof input.enabled !== "boolean"
  )
    return null;
  const settings = rows(group, input.settings);
  return settings ? { enabled: input.enabled, settings } : null;
}
export function readIntegrationPolicy(
  input: unknown,
  catalog?: unknown,
): IntegrationPolicy | null {
  if (!matchingParameterCatalog(catalog)) return null;
  if (!fields(input, ["secret_manager", "log_destinations"])) return null;
  const secret = input.secret_manager,
    logs = input.log_destinations;
  if (
    !fields(secret, ["enabled", "configured", "kind", "settings"]) ||
    typeof secret.enabled !== "boolean" ||
    !(secret.configured === null || typeof secret.configured === "boolean") ||
    !(
      secret.kind === null ||
      (typeof secret.kind === "string" &&
        [
          "hashicorp_vault",
          "cyberark_conjur",
          "aws_secrets_manager",
          "gcp_secret_manager",
          "azure_key_vault",
        ].includes(secret.kind))
    )
  )
    return null;
  if (
    (secret.configured === false && secret.kind !== null) ||
    (secret.configured === null && secret.kind !== null) ||
    (secret.configured === true && secret.kind === null)
  )
    return null;
  const settings = rows("secret_manager", secret.settings);
  if (
    !settings ||
    !fields(logs, ["enabled", "configured_count", "entries"]) ||
    typeof logs.enabled !== "boolean" ||
    !(
      logs.configured_count === null ||
      (Number.isInteger(logs.configured_count) &&
        Number(logs.configured_count) >= 0 &&
        Number(logs.configured_count) <= 10)
    ) ||
    !Array.isArray(logs.entries) ||
    logs.entries.length > 10 ||
    (logs.configured_count !== null &&
      logs.configured_count !== logs.entries.length)
  )
    return null;
  const entries = [];
  for (const entry of logs.entries) {
    if (
      !fields(entry, ["type", "settings"]) ||
      !(
        entry.type === null ||
        (typeof entry.type === "string" &&
          ["s3", "gcs", "azure_blob", "langfuse", "datadog", "http"].includes(
            entry.type,
          ))
      )
    )
      return null;
    const settings = rows("log_destinations", entry.settings);
    if (!settings) return null;
    entries.push({ type: entry.type as string | null, settings });
  }
  return {
    secret_manager: {
      enabled: secret.enabled,
      configured: secret.configured as boolean | null,
      kind: secret.kind as string | null,
      settings,
    },
    log_destinations: {
      enabled: logs.enabled,
      configured_count: logs.configured_count as number | null,
      entries,
    },
  };
}
