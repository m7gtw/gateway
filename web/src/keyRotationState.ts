import { managedDurationNanoseconds } from "./managedPolicy.ts";

type ProviderRotationStatus = {
  enabled: boolean;
  current_configured: boolean;
  previous_configured: boolean;
  previous_read_enabled: boolean;
  source: "default" | "yaml";
  restart_required: true;
};
type SessionRotationStatus = {
  enabled: boolean;
  current_configured: boolean;
  previous_configured: boolean;
  previous_valid_until: string | null;
  previous_verification_active: boolean;
  source: "default" | "yaml";
  restart_required: true;
};
export type KeyRotationStatus = {
  provider: ProviderRotationStatus;
  session: SessionRotationStatus;
  reencrypt: {
    page_size: number;
    timeout: string;
    max_ciphertext_mib: number;
    source: "default" | "yaml";
    restart_required: false;
    requires_offline: true;
  };
};
function object(v: unknown, keys: string[]): v is Record<string, unknown> {
  return (
    !!v &&
    typeof v === "object" &&
    !Array.isArray(v) &&
    Object.keys(v).length === keys.length &&
    keys.every((key) => Object.hasOwn(v, key))
  );
}
function source(v: unknown) {
  return v === "default" || v === "yaml";
}
function flags(v: Record<string, unknown>, keys: string[]) {
  return keys.every((key) => typeof v[key] === "boolean");
}
export function readKeyRotationStatus(v: unknown): KeyRotationStatus | null {
  if (!object(v, ["provider", "session", "reencrypt"])) return null;
  const p = v.provider,
    s = v.session,
    r = v.reencrypt;
  if (
    !object(p, [
      "enabled",
      "current_configured",
      "previous_configured",
      "previous_read_enabled",
      "source",
      "restart_required",
    ]) ||
    !flags(p, [
      "enabled",
      "current_configured",
      "previous_configured",
      "previous_read_enabled",
    ]) ||
    !source(p.source) ||
    p.restart_required !== true ||
    (p.previous_read_enabled &&
      (!p.enabled || !p.current_configured || !p.previous_configured))
  )
    return null;
  if (
    !object(s, [
      "enabled",
      "current_configured",
      "previous_configured",
      "previous_valid_until",
      "previous_verification_active",
      "source",
      "restart_required",
    ]) ||
    !flags(s, [
      "enabled",
      "current_configured",
      "previous_configured",
      "previous_verification_active",
    ]) ||
    !source(s.source) ||
    s.restart_required !== true ||
    (s.previous_valid_until !== null &&
      (typeof s.previous_valid_until !== "string" ||
        !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/.test(
          s.previous_valid_until,
        ) ||
        !Number.isFinite(Date.parse(s.previous_valid_until)))) ||
    s.previous_configured !== (s.previous_valid_until !== null) ||
    (s.previous_verification_active &&
      (!s.enabled || !s.current_configured || !s.previous_configured))
  )
    return null;
  if (
    !object(r, [
      "page_size",
      "timeout",
      "max_ciphertext_mib",
      "source",
      "restart_required",
      "requires_offline",
    ]) ||
    !Number.isSafeInteger(r.page_size) ||
    (r.page_size as number) < 1 ||
    (r.page_size as number) > 1000 ||
    !Number.isSafeInteger(r.max_ciphertext_mib) ||
    (r.max_ciphertext_mib as number) < 1 ||
    (r.max_ciphertext_mib as number) > 1024 ||
    typeof r.timeout !== "string" ||
    (managedDurationNanoseconds(r.timeout) ?? 0n) < 1_000_000_000n ||
    (managedDurationNanoseconds(r.timeout) ?? 0n) > 1_800_000_000_000n ||
    (managedDurationNanoseconds(r.timeout) ?? 1n) % 1_000_000n !== 0n ||
    !source(r.source) ||
    r.restart_required !== false ||
    r.requires_offline !== true
  )
    return null;
  return {
    provider: { ...p },
    session: { ...s },
    reencrypt: { ...r },
  } as KeyRotationStatus;
}
