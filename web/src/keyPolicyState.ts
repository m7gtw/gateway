import {
  matchingParameterCatalog,
  parameterDefinitions,
  type KeyPolicyDefinition,
  type KeyLifecycleDefinition,
} from "./parameterCatalog.ts";
import { managedDurationNanoseconds } from "./managedPolicy.ts";
import { validKeyMetadataToken } from "./keyMetadata.ts";
export type KeyPolicy = {
  max_expiring_lifetime: string;
  require_owner: boolean;
  required_tags: string[];
};
export type KeyLifecycle = {
  interval: string;
  state_timeout: string;
  batch_size: number;
  warning_before: string[];
};
export type KeySecurity = {
  key_policy: KeyPolicy;
  key_lifecycle: KeyLifecycle;
};
export type KeyPolicyState = {
  version: number;
  base_fingerprint: string;
  stored_base_fingerprint: string;
  base_mismatch: boolean;
  source: "default" | "yaml" | "console";
  override: KeySecurity | null;
  effective: KeySecurity;
  defaults: KeySecurity;
  enabled: { key_policies: boolean; key_expiry_warnings: boolean };
  access: { write: boolean };
  restart_required: false;
  applies_to: "new_managed_issuance_rotation_and_metadata_changes";
};
const record = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const exact = (v: unknown, keys: string[]) =>
  record(v) &&
  Object.keys(v).length === keys.length &&
  keys.every((k) => Object.hasOwn(v, k));
export function keyPolicyDefinitions(
  value: unknown,
): { policy: KeyPolicyDefinition; lifecycle: KeyLifecycleDefinition } | null {
  if (
    !record(value) ||
    (value.version !== 24 &&
      value.version !== 25 &&
      value.version !== 26 &&
      value.version !== 27) ||
    !matchingParameterCatalog(value) ||
    !Array.isArray(value.parameters)
  )
    return null;
  const policy = value.parameters.find(
      (v) => record(v) && v.kind === "managed_key_policy",
    ),
    lifecycle = value.parameters.find(
      (v) => record(v) && v.kind === "key_lifecycle",
    );
  return policy && lifecycle
    ? {
        policy: structuredClone(policy) as KeyPolicyDefinition,
        lifecycle: structuredClone(lifecycle) as KeyLifecycleDefinition,
      }
    : null;
}
export function keyDurationSeconds(raw: unknown, zero = false): bigint | null {
  if (
    typeof raw !== "string" ||
    raw.trim() !== raw ||
    !new RegExp(
      zero ? "^(0|[1-9][0-9]*)[smhdw]$" : "^[1-9][0-9]*[smhdw]$",
    ).test(raw)
  )
    return null;
  return (
    BigInt(raw.slice(0, -1)) *
    (
      { s: 1n, m: 60n, h: 3600n, d: 86400n, w: 604800n } as Record<
        string,
        bigint
      >
    )[raw.slice(-1)]
  );
}
export function keySecurityError(
  value: unknown,
  d: ReturnType<typeof keyPolicyDefinitions>,
): string {
  if (!d || !exact(value, ["key_policy", "key_lifecycle"]))
    return "Complete typed key policies are required.";
  const p = (value as KeySecurity).key_policy,
    l = (value as KeySecurity).key_lifecycle;
  if (
    !exact(p, ["max_expiring_lifetime", "require_owner", "required_tags"]) ||
    typeof p.require_owner !== "boolean" ||
    !Array.isArray(p.required_tags) ||
    p.required_tags.length > d.policy.tags.max_items ||
    new Set(p.required_tags).size !== p.required_tags.length ||
    p.required_tags.some(
      (x) => typeof x !== "string" || !validKeyMetadataToken(x),
    )
  )
    return "Use unique admitted required tag names and an optional owner policy.";
  const maximum = keyDurationSeconds(p.max_expiring_lifetime, true);
  if (maximum === null || maximum > BigInt(d.policy.maximum_lifetime_seconds))
    return "Use 0s for no optional lifetime maximum, or a bounded integer duration.";
  if (
    !exact(l, ["interval", "state_timeout", "batch_size", "warning_before"]) ||
    !Number.isSafeInteger(l.batch_size) ||
    l.batch_size < d.lifecycle.batch_size.minimum ||
    l.batch_size > d.lifecycle.batch_size.maximum ||
    !Array.isArray(l.warning_before) ||
    l.warning_before.length > d.lifecycle.warning_before.maximum_items
  )
    return "Use bounded lifecycle settings.";
  for (const key of ["interval", "state_timeout"] as const) {
    const n = managedDurationNanoseconds(l[key]),
      lo = managedDurationNanoseconds(d.lifecycle[key].minimum),
      hi = managedDurationNanoseconds(d.lifecycle[key].maximum);
    if (
      n === null ||
      lo === null ||
      hi === null ||
      n < lo ||
      n > hi ||
      n % 1000000n !== 0n
    )
      return "Lifecycle durations use bounded whole milliseconds.";
  }
  const seen = new Set<string>();
  for (const raw of l.warning_before) {
    const n = keyDurationSeconds(raw, true);
    if (
      n === null ||
      n > BigInt(d.lifecycle.warning_before.maximum_seconds) ||
      seen.has(String(n))
    )
      return "Warning thresholds must be unique bounded durations; 0s enables an expired notice.";
    seen.add(String(n));
  }
  return "";
}
function normalizedKeySecurity(
  value: unknown,
  d: NonNullable<ReturnType<typeof keyPolicyDefinitions>>,
): KeySecurity | null {
  if (!exact(value, ["key_policy", "key_lifecycle"])) return null;
  const raw = value as KeySecurity,
    p = raw.key_policy,
    l = raw.key_lifecycle;
  if (
    !exact(p, ["max_expiring_lifetime", "require_owner", "required_tags"]) ||
    !exact(l, ["interval", "state_timeout", "batch_size", "warning_before"])
  )
    return null;
  const normalized = {
    key_policy: {
      max_expiring_lifetime:
        p.max_expiring_lifetime === ""
          ? d.policy.default.max_expiring_lifetime
          : p.max_expiring_lifetime,
      require_owner: p.require_owner,
      required_tags: Array.isArray(p.required_tags)
        ? [...p.required_tags].sort()
        : p.required_tags,
    },
    key_lifecycle: {
      interval: l.interval === "" ? d.lifecycle.interval.default : l.interval,
      state_timeout:
        l.state_timeout === ""
          ? d.lifecycle.state_timeout.default
          : l.state_timeout,
      batch_size: l.batch_size,
      warning_before: l.warning_before,
    },
  };
  return keySecurityError(normalized, d) ? null : normalized;
}
export function readKeyPolicyState(
  value: unknown,
  catalog: unknown,
): KeyPolicyState | null {
  const d = keyPolicyDefinitions(catalog);
  if (
    !d ||
    !exact(value, [
      "version",
      "base_fingerprint",
      "stored_base_fingerprint",
      "base_mismatch",
      "source",
      "override",
      "effective",
      "defaults",
      "enabled",
      "access",
      "restart_required",
      "applies_to",
    ])
  )
    return null;
  const v = value as unknown as KeyPolicyState;
  if (
    !Number.isSafeInteger(v.version) ||
    v.version < 0 ||
    !/^[a-f0-9]{64}$/.test(v.base_fingerprint) ||
    typeof v.stored_base_fingerprint !== "string" ||
    (v.stored_base_fingerprint !== "" &&
      !/^[a-f0-9]{64}$/.test(v.stored_base_fingerprint)) ||
    typeof v.base_mismatch !== "boolean" ||
    !["default", "yaml", "console"].includes(v.source) ||
    v.restart_required !== false ||
    v.applies_to !== "new_managed_issuance_rotation_and_metadata_changes" ||
    keySecurityError(v.effective, d) ||
    keySecurityError(v.defaults, d) ||
    (v.override !== null && !normalizedKeySecurity(v.override, d))
  )
    return null;
  if (
    !exact(v.enabled, ["key_policies", "key_expiry_warnings"]) ||
    typeof v.enabled.key_policies !== "boolean" ||
    typeof v.enabled.key_expiry_warnings !== "boolean" ||
    !exact(v.access, ["write"]) ||
    typeof v.access.write !== "boolean"
  )
    return null;
  const expected = {
    key_policy: d.policy.default,
    key_lifecycle: {
      interval: d.lifecycle.interval.default,
      state_timeout: d.lifecycle.state_timeout.default,
      batch_size: d.lifecycle.batch_size.default,
      warning_before: d.lifecycle.warning_before.default,
    },
  };
  if (
    JSON.stringify(v.defaults) !== JSON.stringify(expected) ||
    v.base_mismatch !==
      (v.override !== null &&
        v.stored_base_fingerprint !== v.base_fingerprint) ||
    (v.source === "console" && v.override === null) ||
    (v.override !== null && v.source !== "console")
  )
    return null;
  if (
    v.override !== null &&
    JSON.stringify(normalizedKeySecurity(v.override, d)) !==
      JSON.stringify(v.effective)
  )
    return null;
  return structuredClone(v);
}

// Scoped callers receive only the applicable prospective policy, never host
// lifecycle configuration or a new write grant. Missing means a legacy server.
export function readApplicableKeyPolicy(
  value: unknown,
): { policy: KeyPolicy; enabled: boolean } | null {
  if (
    !exact(value, ["policy", "enabled"]) ||
    !record(value) ||
    typeof value.enabled !== "boolean"
  )
    return null;
  const policy = parameterDefinitions("security").find(
      (d) => d.kind === "managed_key_policy",
    ),
    lifecycle = parameterDefinitions("security").find(
      (d) => d.kind === "key_lifecycle",
    );
  if (
    !policy ||
    policy.kind !== "managed_key_policy" ||
    !lifecycle ||
    lifecycle.kind !== "key_lifecycle"
  )
    return null;
  const full = {
    key_policy: value.policy,
    key_lifecycle: {
      interval: lifecycle.interval.default,
      state_timeout: lifecycle.state_timeout.default,
      batch_size: lifecycle.batch_size.default,
      warning_before: lifecycle.warning_before.default,
    },
  };
  if (keySecurityError(full, { policy, lifecycle })) return null;
  return {
    policy: structuredClone(value.policy) as KeyPolicy,
    enabled: value.enabled,
  };
}
export function keyPolicyViewAvailable(value: unknown): boolean {
  return value === undefined || readApplicableKeyPolicy(value) !== null;
}
