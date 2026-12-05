import type { Config } from "./api";

// Native console MFA policy (admin.local_mfa): the typed reader
// and client-side validation that mirror the server bounds. The server
// remains authoritative and answers 422 invalid_local_mfa on its own.

export const localMFARoles = [
  "admin",
  "viewer",
  "operator",
  "user",
  "team_viewer",
  "team_admin",
] as const;
export type LocalMFARole = (typeof localMFARoles)[number];
export type LocalMFATOTP = {
  issuer: string;
  algorithm: "SHA1" | "SHA256" | "SHA512";
  digits: 6 | 8;
  period_seconds: number;
  skew_steps: number;
};
export type LocalMFAPolicy = {
  required_roles: LocalMFARole[];
  protect_bootstrap: boolean;
  protect_shared_viewer: boolean;
  challenge_ttl: string;
  fresh_proof_ttl: string;
  enrollment_ticket_ttl: string;
  max_attempts: number;
  attempt_window: string;
  lockout_duration: string;
  max_pending_per_principal: number;
  max_pending_total: number;
  max_passkeys: number;
  recovery_code_count: number;
  totp: LocalMFATOTP;
};
export const durationFields = [
  "challenge_ttl",
  "fresh_proof_ttl",
  "enrollment_ticket_ttl",
  "attempt_window",
  "lockout_duration",
] as const;
export type DurationField = (typeof durationFields)[number];
export const countFields = [
  "max_attempts",
  "max_pending_per_principal",
  "max_pending_total",
  "max_passkeys",
  "recovery_code_count",
] as const;
export type CountField = (typeof countFields)[number];
export type LocalMFALimits = {
  required_roles: string[];
  totp_algorithm: string[];
  totp_digits: number[];
  totp_period_seconds: [number, number];
  totp_skew_steps: [number, number];
  totp_issuer_bytes: number;
} & Record<DurationField, [string, string]> &
  Record<CountField, [number, number]>;
export type LocalMFACatalog = {
  version: number;
  base_fingerprint: string;
  stored_base_fingerprint: string;
  base_mismatch: boolean;
  source: "default" | "yaml" | "console";
  declared: LocalMFAPolicy;
  override: LocalMFAPolicy | null;
  effective: LocalMFAPolicy;
  defaults: LocalMFAPolicy;
  limits: LocalMFALimits;
  features: {
    local_mfa: boolean;
    local_totp: boolean;
    local_webauthn: boolean;
    local_mfa_recovery: boolean;
  };
  webauthn: {
    rp_id: string;
    origins: string[];
    display_name: string;
    configured: boolean;
    source: "yaml";
    restart_required: true;
  };
  encryption_key_available: boolean;
  restart_required: false;
};

const object = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const keys = (v: Record<string, unknown>, k: readonly string[]) =>
  Object.keys(v).length === k.length && k.every((n) => Object.hasOwn(v, n));
const int = (v: unknown, min = 0, max = Number.MAX_SAFE_INTEGER) =>
  typeof v === "number" && Number.isSafeInteger(v) && v >= min && v <= max;
const fingerprint = (v: unknown) =>
  typeof v === "string" && /^[a-f0-9]{64}$/.test(v);
const policyKeys = [
  "required_roles",
  "protect_bootstrap",
  "protect_shared_viewer",
  ...durationFields,
  ...countFields,
  "totp",
] as const;
const totpKeys = [
  "issuer",
  "algorithm",
  "digits",
  "period_seconds",
  "skew_steps",
] as const;

// Go duration text as the server writes and accepts it for these fields:
// hours, minutes and (whole or fractional) seconds, e.g. "5m0s", "90s".
// Returns seconds, or null when the text is not a duration.
export function durationSeconds(value: string): number | null {
  if (typeof value !== "string" || value.length === 0 || value.length > 32)
    return null;
  if (value === "0") return 0;
  const m = /^(?:(\d+)h)?(?:(\d+)m(?!s))?(?:(\d+(?:\.\d+)?)s)?$/.exec(value);
  if (!m || (!m[1] && !m[2] && !m[3])) return null;
  return Number(m[1] ?? 0) * 3600 + Number(m[2] ?? 0) * 60 + Number(m[3] ?? 0);
}

export function durationText(seconds: number): string {
  const h = Math.floor(seconds / 3600),
    m = Math.floor((seconds % 3600) / 60),
    s = seconds % 60;
  const parts = [h && `${h} h`, m && `${m} min`, s && `${s} s`].filter(Boolean);
  return parts.length ? parts.join(" ") : "0 s";
}

const durationLabels: Record<DurationField, string> = {
  challenge_ttl: "Challenge lifetime",
  fresh_proof_ttl: "Fresh proof lifetime",
  enrollment_ticket_ttl: "Enrollment ticket lifetime",
  attempt_window: "Attempt window",
  lockout_duration: "Lockout duration",
};
const countLabels: Record<CountField, string> = {
  max_attempts: "Maximum attempts",
  max_pending_per_principal: "Pending sign-ins per identity",
  max_pending_total: "Pending sign-ins in total",
  max_passkeys: "Maximum passkeys",
  recovery_code_count: "Recovery codes per set",
};
export const fieldLabel = (f: DurationField | CountField) =>
  (durationLabels as Record<string, string>)[f] ??
  (countLabels as Record<string, string>)[f];

function readLimits(raw: unknown): LocalMFALimits | null {
  if (!object(raw)) return null;
  const range = (v: unknown, lo = 0) =>
    Array.isArray(v) && v.length === 2 && int(v[0], lo) && int(v[1], v[0]);
  const spans = durationFields.every((f) => {
    const v = raw[f];
    if (!Array.isArray(v) || v.length !== 2) return false;
    const lo = durationSeconds(v[0]),
      hi = durationSeconds(v[1]);
    return lo !== null && hi !== null && lo <= hi;
  });
  if (
    !spans ||
    !countFields.every((f) => range(raw[f])) ||
    !Array.isArray(raw.required_roles) ||
    !raw.required_roles.every((r) =>
      (localMFARoles as readonly string[]).includes(r),
    ) ||
    !Array.isArray(raw.totp_algorithm) ||
    raw.totp_algorithm.length === 0 ||
    !raw.totp_algorithm.every((a) =>
      ["SHA1", "SHA256", "SHA512"].includes(a),
    ) ||
    !Array.isArray(raw.totp_digits) ||
    raw.totp_digits.length === 0 ||
    !raw.totp_digits.every((d) => d === 6 || d === 8) ||
    !range(raw.totp_period_seconds, 1) ||
    !range(raw.totp_skew_steps) ||
    !int(raw.totp_issuer_bytes, 1, 1024)
  )
    return null;
  return raw as unknown as LocalMFALimits;
}

// Shape check of a canonical policy object (every field present).
export function readLocalMFAPolicy(raw: unknown): LocalMFAPolicy | null {
  if (!object(raw) || !keys(raw, policyKeys)) return null;
  if (
    !Array.isArray(raw.required_roles) ||
    !raw.required_roles.every((r) =>
      (localMFARoles as readonly string[]).includes(r),
    ) ||
    typeof raw.protect_bootstrap !== "boolean" ||
    typeof raw.protect_shared_viewer !== "boolean" ||
    !durationFields.every((f) => typeof raw[f] === "string") ||
    !countFields.every((f) => int(raw[f])) ||
    !object(raw.totp) ||
    !keys(raw.totp, totpKeys) ||
    typeof raw.totp.issuer !== "string" ||
    typeof raw.totp.algorithm !== "string" ||
    !int(raw.totp.digits) ||
    !int(raw.totp.period_seconds) ||
    !int(raw.totp.skew_steps)
  )
    return null;
  return raw as unknown as LocalMFAPolicy;
}

export function localMFAPolicyError(
  p: LocalMFAPolicy,
  l: LocalMFALimits,
): string {
  if (
    new Set(p.required_roles).size !== p.required_roles.length ||
    !p.required_roles.every((r) => l.required_roles.includes(r))
  )
    return "Required roles must be distinct built-in roles.";
  for (const f of durationFields) {
    const v = durationSeconds(p[f]),
      lo = durationSeconds(l[f][0])!,
      hi = durationSeconds(l[f][1])!;
    if (v === null || !Number.isInteger(v) || v < lo || v > hi)
      return `${durationLabels[f]} must be whole seconds between ${l[f][0]} and ${l[f][1]} (for example 90s or 5m).`;
  }
  for (const f of countFields) {
    const [lo, hi] = l[f];
    if (!Number.isSafeInteger(p[f]) || p[f] < lo || p[f] > hi)
      return `${countLabels[f]} must be a whole number between ${lo} and ${hi}.`;
  }
  const t = p.totp;
  const issuerBytes = new TextEncoder().encode(t.issuer).length;
  if (
    issuerBytes < 1 ||
    issuerBytes > l.totp_issuer_bytes ||
    t.issuer.includes(":") ||
    /\p{Cc}/u.test(t.issuer)
  )
    return `The authenticator issuer needs 1 to ${l.totp_issuer_bytes} bytes, without control characters or ":".`;
  if (!l.totp_algorithm.includes(t.algorithm))
    return "Choose a supported TOTP algorithm.";
  if (!l.totp_digits.includes(t.digits))
    return `TOTP codes have ${l.totp_digits.join(" or ")} digits.`;
  const [plo, phi] = l.totp_period_seconds,
    [slo, shi] = l.totp_skew_steps;
  if (
    !Number.isSafeInteger(t.period_seconds) ||
    t.period_seconds < plo ||
    t.period_seconds > phi
  )
    return `The TOTP period must be between ${plo} and ${phi} seconds.`;
  if (
    !Number.isSafeInteger(t.skew_steps) ||
    t.skew_steps < slo ||
    t.skew_steps > shi
  )
    return `Accepted clock skew must be between ${slo} and ${shi} steps.`;
  return "";
}

export function readLocalMFACatalog(raw: unknown): LocalMFACatalog | null {
  if (
    !object(raw) ||
    !keys(raw, [
      "version",
      "base_fingerprint",
      "stored_base_fingerprint",
      "base_mismatch",
      "source",
      "declared",
      "override",
      "effective",
      "defaults",
      "limits",
      "features",
      "webauthn",
      "encryption_key_available",
      "restart_required",
    ])
  )
    return null;
  if (
    !int(raw.version) ||
    !fingerprint(raw.base_fingerprint) ||
    !(
      raw.stored_base_fingerprint === "" ||
      fingerprint(raw.stored_base_fingerprint)
    ) ||
    typeof raw.base_mismatch !== "boolean" ||
    !["default", "yaml", "console"].includes(raw.source as string) ||
    typeof raw.encryption_key_available !== "boolean" ||
    raw.restart_required !== false
  )
    return null;
  const limits = readLimits(raw.limits);
  const declared = readLocalMFAPolicy(raw.declared),
    effective = readLocalMFAPolicy(raw.effective),
    defaults = readLocalMFAPolicy(raw.defaults),
    override = raw.override === null ? null : readLocalMFAPolicy(raw.override);
  if (!limits || !declared || !effective || !defaults) return null;
  if (raw.override !== null && !override) return null;
  // An override is what the console stored; without one nothing can drift.
  if (override === null && (raw.base_mismatch || raw.source === "console"))
    return null;
  if (override !== null && raw.source !== "console") return null;
  const f = raw.features;
  if (
    !object(f) ||
    !keys(f, [
      "local_mfa",
      "local_totp",
      "local_webauthn",
      "local_mfa_recovery",
    ]) ||
    !Object.values(f).every((v) => typeof v === "boolean")
  )
    return null;
  const w = raw.webauthn;
  if (
    !object(w) ||
    !keys(w, [
      "rp_id",
      "origins",
      "display_name",
      "configured",
      "source",
      "restart_required",
    ]) ||
    typeof w.rp_id !== "string" ||
    !Array.isArray(w.origins) ||
    !w.origins.every((o) => typeof o === "string") ||
    typeof w.display_name !== "string" ||
    typeof w.configured !== "boolean" ||
    w.source !== "yaml" ||
    w.restart_required !== true
  )
    return null;
  return raw as unknown as LocalMFACatalog;
}

export const cloneLocalMFAPolicy = (p: LocalMFAPolicy): LocalMFAPolicy =>
  structuredClone(p);

// Duration text compares by value: "5m" and "5m0s" are the same policy.
export function sameLocalMFAPolicy(a: LocalMFAPolicy, b: LocalMFAPolicy) {
  const norm = (p: LocalMFAPolicy) =>
    JSON.stringify({
      ...p,
      required_roles: [...p.required_roles].sort(),
      ...Object.fromEntries(
        durationFields.map((f) => [f, durationSeconds(p[f]) ?? p[f]]),
      ),
    });
  return norm(a) === norm(b);
}

// The complete canonical payload: every field, in the documented order.
export function localMFAPayload(p: LocalMFAPolicy): LocalMFAPolicy {
  return {
    required_roles: localMFARoles.filter((r) => p.required_roles.includes(r)),
    protect_bootstrap: p.protect_bootstrap,
    protect_shared_viewer: p.protect_shared_viewer,
    challenge_ttl: p.challenge_ttl,
    fresh_proof_ttl: p.fresh_proof_ttl,
    enrollment_ticket_ttl: p.enrollment_ticket_ttl,
    max_attempts: p.max_attempts,
    attempt_window: p.attempt_window,
    lockout_duration: p.lockout_duration,
    max_pending_per_principal: p.max_pending_per_principal,
    max_pending_total: p.max_pending_total,
    max_passkeys: p.max_passkeys,
    recovery_code_count: p.recovery_code_count,
    totp: {
      issuer: p.totp.issuer,
      algorithm: p.totp.algorithm,
      digits: p.totp.digits,
      period_seconds: p.totp.period_seconds,
      skew_steps: p.totp.skew_steps,
    },
  };
}

export function localMFAAuthority(c: Config, csrf: string) {
  return JSON.stringify([
    c.version,
    c.admin_user_id,
    c.admin_role,
    c.custom_role_id,
    c.permissions,
    c.features.local_mfa,
    c.license,
    c.feature_access,
    csrf,
  ]);
}

export const roleLabels: Record<LocalMFARole, string> = {
  admin: "Administrator",
  viewer: "Global viewer",
  operator: "Operator",
  user: "Team member",
  team_viewer: "Team viewer",
  team_admin: "Team administrator",
};
