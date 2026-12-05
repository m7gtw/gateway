import type { CachePolicySetting, CacheSettings } from "./api";
import { managedDurationNanoseconds } from "./managedPolicy.ts";
import { matchingParameterCatalog } from "./parameterCatalog.ts";
import {
  cacheDurationPolicy,
  cacheIntegerPolicy,
  cacheEnumPolicy,
} from "./cachePolicy.ts";

const policyLabels = [
  ["cache_backend.timeout", "Operation timeout"],
  ["cache_backend.max_entries", "Entry ceiling"],
  ["cache_backend.max_bytes", "Byte budget"],
  ["cache_backend.max_response_bytes", "Response byte limit"],
  ["cache_backend.max_concurrency", "Remote concurrency"],
] as const;
export const cachePolicySpecs = policyLabels.map(([key, label], index) => {
  const d = index === 0 ? cacheDurationPolicy(key) : cacheIntegerPolicy(key);
  return {
    key,
    label,
    default: d.default!,
    min:
      index === 0 ? managedDurationNanoseconds(d.minimum)! : BigInt(d.minimum),
    max:
      index === 0 ? managedDurationNanoseconds(d.maximum)! : BigInt(d.maximum),
  };
});

function object(
  value: unknown,
  keys: string[],
): value is Record<string, unknown> {
  return (
    !!value &&
    typeof value === "object" &&
    !Array.isArray(value) &&
    Object.keys(value).length === keys.length &&
    keys.every((key) => Object.hasOwn(value, key))
  );
}
function backend(
  value: unknown,
): value is "memory" | "redis" | "memcached" | null {
  return (
    value === null ||
    (typeof value === "string" &&
      cacheEnumPolicy("cache_backend.backend").values.includes(value))
  );
}
function scalar(value: unknown, index: number): bigint | null {
  if (index === 0) return managedDurationNanoseconds(value);
  return typeof value === "string" && /^(0|[1-9][0-9]{0,8})$/.test(value)
    ? BigInt(value)
    : null;
}
function rows(
  value: unknown,
  kind: CacheSettings["configured"]["backend"],
  installed: boolean,
): CachePolicySetting[] | null {
  if (!Array.isArray(value) || value.length !== 5) return null;
  const result: CachePolicySetting[] = [];
  for (const [index, spec] of cachePolicySpecs.entries()) {
    const matching = value.filter(
      (row) => row && typeof row === "object" && row.key === spec.key,
    );
    if (matching.length !== 1) return null;
    const row = matching[0];
    const applicable =
      kind !== null && (kind !== "memory" || (index !== 0 && index !== 4));
    if (
      !object(row, [
        "key",
        "group",
        "value",
        "default",
        "source",
        "restart_required",
        "applicable",
      ]) ||
      row.group !== "cache" ||
      row.default !== spec.default ||
      row.applicable !== applicable ||
      typeof row.restart_required !== "boolean"
    )
      return null;
    if (row.value === null && row.source === null) {
      if (
        row.restart_required !== true &&
        !(installed && kind === "memory" && !applicable)
      )
        return null;
    } else {
      const parsed = scalar(row.value, index);
      if (
        !kind ||
        parsed === null ||
        parsed < spec.min ||
        parsed > spec.max ||
        !["default", "yaml", "console"].includes(row.source as string) ||
        row.restart_required !== (row.source !== "console") ||
        (row.source === "default" && parsed !== scalar(spec.default, index)) ||
        (installed && !applicable)
      )
        return null;
    }
    result.push({
      key: spec.key,
      group: "cache",
      value: row.value as string | null,
      default: spec.default,
      source: row.source as CachePolicySetting["source"],
      restart_required: row.restart_required,
      applicable,
    });
  }
  if (kind !== null && kind !== "memory") {
    const bytes = result[2].value;
    const body = result[3].value;
    if (
      bytes !== null &&
      body !== null &&
      BigInt(bytes) / (BigInt(body) + 1024n) < 1n
    )
      return null;
  }
  return result;
}

// This parser accepts only the safe five-policy projection, never the private
// connection editor response. It neither probes services nor invents defaults.
export function readCacheSettings(
  value: unknown,
  catalog?: unknown,
): CacheSettings | null {
  if (!matchingParameterCatalog(catalog)) return null;
  if (
    !object(value, ["configured", "process"]) ||
    !object(value.configured, ["backend", "settings"]) ||
    !object(value.process, ["backend", "enabled", "state", "settings"]) ||
    !backend(value.configured.backend) ||
    !backend(value.process.backend) ||
    typeof value.process.enabled !== "boolean" ||
    !["constructed", "pending_retry", "invalid", "unavailable"].includes(
      value.process.state as string,
    )
  )
    return null;
  if (
    (value.process.state === "invalid" ||
      value.process.state === "unavailable") &&
    (value.process.backend !== null || value.process.enabled)
  )
    return null;
  if (
    (value.process.state === "constructed" ||
      value.process.state === "pending_retry") &&
    value.process.backend === null
  )
    return null;
  const configured = rows(
    value.configured.settings,
    value.configured.backend,
    false,
  );
  const process = rows(value.process.settings, value.process.backend, true);
  if (!configured || !process) return null;
  return {
    configured: { backend: value.configured.backend, settings: configured },
    process: {
      backend: value.process.backend,
      enabled: value.process.enabled,
      state: value.process.state as CacheSettings["process"]["state"],
      settings: process,
    },
  };
}

export type Draft = {
  backend: "memory" | "redis" | "memcached";
  namespace: string;
  addresses: string;
  timeout: string;
  max_entries: number;
  max_bytes: number;
  max_response_bytes: number;
  max_concurrency: number;
  allow_insecure: boolean;
  tls_enabled: boolean;
  tls_server_name: string;
  tls_ca_pem: string;
  url: string;
  rotate_content_key: boolean;
};

// Builds the exact PUT body. Remote-only fields are omitted for memory so a
// switch back to per-process memory never carries stale connection data.
export function cacheBackendPayload(draft: Draft, version: number) {
  const body: Record<string, unknown> = {
    version,
    backend: draft.backend,
    max_entries: draft.max_entries,
    max_bytes: draft.max_bytes,
    max_response_bytes: draft.max_response_bytes,
  };
  if (draft.backend === "memory") return body;
  Object.assign(body, {
    namespace: draft.namespace.trim(),
    timeout: draft.timeout.trim(),
    max_entries: draft.max_entries,
    max_bytes: draft.max_bytes,
    max_response_bytes: draft.max_response_bytes,
    max_concurrency: draft.max_concurrency,
    allow_insecure: draft.allow_insecure,
    tls_enabled: draft.tls_enabled,
    tls_server_name: draft.tls_server_name.trim(),
    tls_ca_pem: draft.tls_ca_pem.trim(),
    rotate_content_key: draft.rotate_content_key,
  });
  if (draft.backend === "memcached")
    body.addresses = draft.addresses
      .split(",")
      .map((x) => x.trim())
      .filter(Boolean);
  if (draft.backend === "redis" && draft.url.trim())
    body.url = draft.url.trim();
  return body;
}
