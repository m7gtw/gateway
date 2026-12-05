import { normalizeSourceCIDR } from "./keySourcePolicy.ts";
export type SourceIPStartup = {
  enabled: boolean;
  client_ip_logging_enabled: boolean;
  trusted_proxies: string[];
  // The YAML admin block, read-only: admin.allowed_source_cidrs.
  admin: { allowed_source_cidrs: string[] };
  forwarded_for_max_hops: number;
  forwarded_for_max_bytes: number;
  source: "default" | "yaml";
  restart_required: true;
  client_ip_logging_restart_required: false;
  recording_scope: "stdout_and_otlp_only";
};
export function readSourceIPStartup(value: unknown): SourceIPStartup | null {
  if (!value || typeof value !== "object" || Array.isArray(value)) return null;
  const v = value as Record<string, unknown>,
    fields = [
      "enabled",
      "client_ip_logging_enabled",
      "trusted_proxies",
      "admin",
      "forwarded_for_max_hops",
      "forwarded_for_max_bytes",
      "source",
      "restart_required",
      "client_ip_logging_restart_required",
      "recording_scope",
    ];
  const list = (raw: unknown): raw is string[] =>
    Array.isArray(raw) &&
    raw.length <= 64 &&
    raw.every((s) => typeof s === "string" && normalizeSourceCIDR(s) === s) &&
    new Set(raw).size === raw.length;
  const isAdminBlock = (
    raw: unknown,
  ): raw is { allowed_source_cidrs: string[] } =>
    !!raw &&
    typeof raw === "object" &&
    !Array.isArray(raw) &&
    Object.keys(raw).length === 1 &&
    list((raw as Record<string, unknown>).allowed_source_cidrs);
  if (
    Object.keys(v).length !== fields.length ||
    !fields.every((k) => Object.hasOwn(v, k)) ||
    typeof v.enabled !== "boolean" ||
    typeof v.client_ip_logging_enabled !== "boolean" ||
    (v.client_ip_logging_enabled && !v.enabled) ||
    !list(v.trusted_proxies) ||
    v.trusted_proxies.some((s) => s.endsWith("/0")) ||
    !isAdminBlock(v.admin) ||
    !Number.isSafeInteger(v.forwarded_for_max_hops) ||
    (v.forwarded_for_max_hops as number) < 1 ||
    (v.forwarded_for_max_hops as number) > 128 ||
    !Number.isSafeInteger(v.forwarded_for_max_bytes) ||
    (v.forwarded_for_max_bytes as number) < 64 ||
    (v.forwarded_for_max_bytes as number) > 16384 ||
    !["default", "yaml"].includes(v.source as string) ||
    v.restart_required !== true ||
    v.client_ip_logging_restart_required !== false ||
    v.recording_scope !== "stdout_and_otlp_only"
  )
    return null;
  return {
    ...v,
    trusted_proxies: [...v.trusted_proxies],
    admin: { allowed_source_cidrs: [...v.admin.allowed_source_cidrs] },
  } as SourceIPStartup;
}
