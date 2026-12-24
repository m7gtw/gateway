import { managedDurationNanoseconds } from "./managedPolicy.ts";
import type { Config } from "./api";

export const managedKeyCachePath = "/security/managed-key-cache";
export const managedKeyCacheFields = [
  "ttl",
  "stale_on_database_error",
  "max_entries",
  "max_bytes_mib",
] as const;
export type ManagedKeyCachePolicy = {
  ttl: string;
  stale_on_database_error: string;
  max_entries: number;
  max_bytes_mib: number;
};
export type ManagedKeyCacheDraft = Record<
  (typeof managedKeyCacheFields)[number],
  string
>;
export const managedKeyCacheReasons = {
  feature_disabled: "The operational feature flag is disabled.",
  zero_windows: "Both acceptance windows are zero; managed keys stay live.",
  attribution_requirements:
    "Attribution requirements need current key and team proof from PostgreSQL.",
  quota_identity:
    "Budgets and token limits need current project and owner identity.",
  identity_ownership:
    "Financial ownership needs current owner proof from PostgreSQL.",
  mcp_user_oauth:
    "MCP user OAuth needs current key owner proof from PostgreSQL.",
  source_ip_controls:
    "Source IP controls require live managed key CIDR policy from PostgreSQL.",
  base_mismatch:
    "The YAML base changed. Review and save or revert before caching resumes.",
} as const;
export type ManagedKeyCacheReason = keyof typeof managedKeyCacheReasons;
export type ManagedKeyCacheState = {
  version: number;
  base_fingerprint: string;
  stored_base_fingerprint: string;
  base_mismatch: boolean;
  source: "default" | "yaml" | "console";
  override: ManagedKeyCachePolicy | null;
  effective: ManagedKeyCachePolicy;
  enabled: boolean;
  active: boolean;
  bypass_reasons: ManagedKeyCacheReason[];
  restart_required: false;
  applies_to: "new_managed_bearer_lookups";
  cache: {
    entries: number;
    bytes: number;
    hits: number;
    misses: number;
    stale_hits: number;
    evictions: number;
  };
};
function closed(
  v: unknown,
  keys: readonly string[],
): v is Record<string, unknown> {
  return (
    !!v &&
    typeof v === "object" &&
    !Array.isArray(v) &&
    Object.keys(v).length === keys.length &&
    keys.every((k) => Object.hasOwn(v, k))
  );
}
function duration(v: unknown, maximum: bigint, raw: boolean) {
  if (raw && v === "") return true;
  const n = managedDurationNanoseconds(v);
  return n !== null && n >= 0n && n <= maximum && n % 1_000_000n === 0n;
}
export function readManagedKeyCachePolicy(
  v: unknown,
  raw = false,
): ManagedKeyCachePolicy | null {
  if (
    !closed(v, managedKeyCacheFields) ||
    !duration(v.ttl, 60_000_000_000n, raw) ||
    !duration(v.stale_on_database_error, 300_000_000_000n, raw) ||
    !Number.isSafeInteger(v.max_entries) ||
    (v.max_entries as number) < (raw ? 0 : 1) ||
    (v.max_entries as number) > 65536 ||
    !Number.isSafeInteger(v.max_bytes_mib) ||
    (v.max_bytes_mib as number) < (raw ? 0 : 1) ||
    (v.max_bytes_mib as number) > 64
  )
    return null;
  return { ...v } as ManagedKeyCachePolicy;
}
export function managedKeyCacheDraft(
  p: ManagedKeyCachePolicy,
): ManagedKeyCacheDraft {
  return {
    ttl: p.ttl,
    stale_on_database_error: p.stale_on_database_error,
    max_entries: String(p.max_entries),
    max_bytes_mib: String(p.max_bytes_mib),
  };
}
export function parseManagedKeyCacheDraft(
  d: ManagedKeyCacheDraft,
): ManagedKeyCachePolicy | null {
  if (
    ![d.max_entries, d.max_bytes_mib].every((s) => /^(0|[1-9][0-9]*)$/.test(s))
  )
    return null;
  return readManagedKeyCachePolicy(
    {
      ...d,
      max_entries: Number(d.max_entries),
      max_bytes_mib: Number(d.max_bytes_mib),
    },
    true,
  );
}
export function readManagedKeyCacheState(
  v: unknown,
): ManagedKeyCacheState | null {
  const root = [
    "version",
    "base_fingerprint",
    "stored_base_fingerprint",
    "base_mismatch",
    "source",
    "override",
    "effective",
    "enabled",
    "active",
    "bypass_reasons",
    "restart_required",
    "applies_to",
    "cache",
  ];
  if (
    !closed(v, root) ||
    !Number.isSafeInteger(v.version) ||
    (v.version as number) < 0 ||
    typeof v.base_fingerprint !== "string" ||
    !/^[a-f0-9]{64}$/.test(v.base_fingerprint) ||
    typeof v.stored_base_fingerprint !== "string" ||
    !/^(?:[a-f0-9]{64})?$/.test(v.stored_base_fingerprint) ||
    typeof v.base_mismatch !== "boolean" ||
    !["default", "yaml", "console"].includes(v.source as string) ||
    typeof v.enabled !== "boolean" ||
    typeof v.active !== "boolean" ||
    v.restart_required !== false ||
    v.applies_to !== "new_managed_bearer_lookups" ||
    !Array.isArray(v.bypass_reasons) ||
    v.bypass_reasons.length > 7 ||
    new Set(v.bypass_reasons).size !== v.bypass_reasons.length ||
    v.bypass_reasons.some(
      (r) => typeof r !== "string" || !Object.hasOwn(managedKeyCacheReasons, r),
    ) ||
    !closed(v.cache, [
      "entries",
      "bytes",
      "hits",
      "misses",
      "stale_hits",
      "evictions",
    ]) ||
    Object.values(v.cache).some(
      (n) => !Number.isSafeInteger(n) || (n as number) < 0,
    )
  )
    return null;
  const effective = readManagedKeyCachePolicy(v.effective);
  const override =
    v.override === null ? null : readManagedKeyCachePolicy(v.override, true);
  const hasReason = (reason: string) =>
    (v.bypass_reasons as string[]).includes(reason);
  if (
    !effective ||
    (v.override !== null && !override) ||
    (v.source === "console") !== (override !== null) ||
    (override === null &&
      (v.stored_base_fingerprint !== "" || v.base_mismatch)) ||
    (override !== null &&
      v.base_mismatch !== (v.base_fingerprint !== v.stored_base_fingerprint)) ||
    hasReason("feature_disabled") !== !v.enabled ||
    hasReason("zero_windows") !==
      (managedDurationNanoseconds(effective.ttl) === 0n &&
        managedDurationNanoseconds(effective.stale_on_database_error) === 0n) ||
    hasReason("base_mismatch") !== v.base_mismatch ||
    v.active !== (v.enabled && v.bypass_reasons.length === 0)
  )
    return null;
  return {
    ...v,
    effective,
    override,
    bypass_reasons: [...v.bypass_reasons],
    cache: { ...v.cache },
  } as ManagedKeyCacheState;
}
export function canReadManagedKeyCache(config: Config | null | undefined) {
  return (
    !!config &&
    config.features.ui === true &&
    ["admin", "viewer", "operator"].includes(config.admin_role) &&
    config.permissions.includes("features:read")
  );
}
