// Pure helpers for native console MFA: response readers, input
// normalization and user-facing messages. Secrets, codes and tickets only
// pass through function arguments here; nothing is stored.

export type MFAMethod = "totp" | "webauthn" | "recovery";
export type EnrollMethod = "totp" | "webauthn";
export type PendingStage = "verify" | "enroll" | "ticket";
export type PendingView = {
  authenticated: false;
  stage: PendingStage;
  purpose: "login";
  methods: MFAMethod[];
  enroll_methods: EnrollMethod[];
  expires_at: string;
  challenge_csrf_token: string;
  principal_kind: "user" | "shared";
};
export type TOTPBegin = {
  factor_id: string;
  secret: string;
  otpauth_uri: string;
  qr_data_uri: string;
  issuer: string;
  account: string;
  algorithm: string;
  digits: number;
  period_seconds: number;
  expires_at: string;
};
export type MFAFactor = {
  id: string;
  kind: "totp" | "webauthn";
  name: string;
  created_at: string;
  confirmed_at?: string | null;
  last_used_at?: string | null;
  algorithm?: string;
  digits?: number;
  period_seconds?: number;
};
export type MFAStatus = {
  enabled: boolean;
  methods: { totp: boolean; webauthn: boolean; recovery: boolean };
  principal_kind: "user" | "shared";
  required: boolean;
  enrolled: boolean;
  session_method: string;
  totp: MFAFactor | null;
  passkeys: MFAFactor[];
  recovery_remaining: number;
  limits: { max_passkeys: number; recovery_code_count: number };
  verify_methods: MFAMethod[];
  enroll_methods: EnrollMethod[];
};
export type UserMFAStatus = {
  user_id: string;
  version: number;
  required: boolean;
  enrolled: boolean;
  // The administrative view only reports presence and counts.
  totp: boolean;
  passkeys: number;
  recovery_remaining: number;
  reset_pending: boolean;
  ticket_expires_at: string | null;
};
// What a completed proof, enrollment or registration may answer.
export type MFAResult = {
  authenticated?: boolean;
  csrf_token?: string;
  mfa_method?: string;
  activated?: boolean;
  recovery_codes?: string[];
  verified?: boolean;
  credit_expires_at?: string;
};

const object = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const str = (v: unknown, max = 4096): v is string =>
  typeof v === "string" && v.length <= max;
const nonEmpty = (v: unknown, max = 4096): v is string =>
  str(v, max) && v.length > 0;
const int = (v: unknown, min = 0, max = Number.MAX_SAFE_INTEGER) =>
  typeof v === "number" && Number.isSafeInteger(v) && v >= min && v <= max;
const stamp = (v: unknown) => nonEmpty(v, 64) && !Number.isNaN(Date.parse(v));
const optionalStamp = (v: unknown) =>
  v === undefined || v === null || v === "" || stamp(v);
const listOf = <T extends string>(v: unknown, allowed: readonly T[]) =>
  Array.isArray(v) &&
  v.every((m) => allowed.includes(m as T)) &&
  new Set(v).size === v.length;

const verifyMethods = ["totp", "webauthn", "recovery"] as const;
const enrollMethods = ["totp", "webauthn"] as const;

export function readPendingView(raw: unknown): PendingView | null {
  if (
    !object(raw) ||
    raw.authenticated !== false ||
    raw.purpose !== "login" ||
    !(
      raw.stage === "verify" ||
      raw.stage === "enroll" ||
      raw.stage === "ticket"
    ) ||
    !listOf(raw.methods ?? [], verifyMethods) ||
    !listOf(raw.enroll_methods ?? [], enrollMethods) ||
    !stamp(raw.expires_at) ||
    !nonEmpty(raw.challenge_csrf_token, 512) ||
    !(raw.principal_kind === "user" || raw.principal_kind === "shared")
  )
    return null;
  return {
    authenticated: false,
    stage: raw.stage,
    purpose: "login",
    methods: [...((raw.methods as MFAMethod[]) ?? [])],
    enroll_methods: [...((raw.enroll_methods as EnrollMethod[]) ?? [])],
    expires_at: raw.expires_at as string,
    challenge_csrf_token: raw.challenge_csrf_token as string,
    principal_kind: raw.principal_kind,
  };
}

export function readTOTPBegin(raw: unknown): TOTPBegin | null {
  if (
    !object(raw) ||
    !nonEmpty(raw.factor_id, 128) ||
    !nonEmpty(raw.secret, 256) ||
    !/^[A-Z2-7]+=*$/.test(raw.secret) ||
    !nonEmpty(raw.otpauth_uri, 2048) ||
    !raw.otpauth_uri.startsWith("otpauth://totp/") ||
    !nonEmpty(raw.qr_data_uri, 200_000) ||
    !raw.qr_data_uri.startsWith("data:image/png;base64,") ||
    !str(raw.issuer, 256) ||
    !str(raw.account, 256) ||
    !["SHA1", "SHA256", "SHA512"].includes(raw.algorithm as string) ||
    !(raw.digits === 6 || raw.digits === 8) ||
    !int(raw.period_seconds, 1, 600) ||
    !stamp(raw.expires_at)
  )
    return null;
  return raw as unknown as TOTPBegin;
}

function readFactor(raw: unknown, kind: "totp" | "webauthn"): MFAFactor | null {
  if (
    !object(raw) ||
    !nonEmpty(raw.id, 256) ||
    raw.kind !== kind ||
    !str(raw.name ?? "", 256) ||
    !stamp(raw.created_at) ||
    !optionalStamp(raw.confirmed_at) ||
    !optionalStamp(raw.last_used_at)
  )
    return null;
  return { ...(raw as unknown as MFAFactor), name: (raw.name as string) ?? "" };
}
function readFactors(raw: unknown): MFAFactor[] | null {
  if (raw === null || raw === undefined) return [];
  if (!Array.isArray(raw) || raw.length > 100) return null;
  const out: MFAFactor[] = [];
  for (const p of raw) {
    const f = readFactor(p, "webauthn");
    if (!f) return null;
    out.push(f);
  }
  return out;
}

export function readMFAStatus(raw: unknown): MFAStatus | null {
  if (
    !object(raw) ||
    typeof raw.enabled !== "boolean" ||
    !object(raw.methods) ||
    typeof raw.methods.totp !== "boolean" ||
    typeof raw.methods.webauthn !== "boolean" ||
    typeof raw.methods.recovery !== "boolean" ||
    !(raw.principal_kind === "user" || raw.principal_kind === "shared") ||
    typeof raw.required !== "boolean" ||
    typeof raw.enrolled !== "boolean" ||
    !str(raw.session_method ?? "", 32) ||
    !int(raw.recovery_remaining, 0, 1000) ||
    !object(raw.limits) ||
    !int(raw.limits.max_passkeys, 0, 1000) ||
    !int(raw.limits.recovery_code_count, 0, 1000) ||
    !listOf(raw.verify_methods ?? [], verifyMethods) ||
    !listOf(raw.enroll_methods ?? [], enrollMethods)
  )
    return null;
  const totp = raw.totp == null ? null : readFactor(raw.totp, "totp");
  const passkeys = readFactors(raw.passkeys);
  if ((raw.totp != null && !totp) || !passkeys) return null;
  return {
    enabled: raw.enabled,
    methods: {
      totp: raw.methods.totp,
      webauthn: raw.methods.webauthn,
      recovery: raw.methods.recovery,
    },
    principal_kind: raw.principal_kind,
    required: raw.required,
    enrolled: raw.enrolled,
    session_method: (raw.session_method as string) ?? "",
    totp,
    passkeys,
    recovery_remaining: raw.recovery_remaining as number,
    limits: {
      max_passkeys: raw.limits.max_passkeys as number,
      recovery_code_count: raw.limits.recovery_code_count as number,
    },
    verify_methods: [...((raw.verify_methods as MFAMethod[]) ?? [])],
    enroll_methods: [...((raw.enroll_methods as EnrollMethod[]) ?? [])],
  };
}

export function readUserMFAStatus(raw: unknown): UserMFAStatus | null {
  if (
    !object(raw) ||
    !nonEmpty(raw.user_id, 256) ||
    !int(raw.version) ||
    typeof raw.required !== "boolean" ||
    typeof raw.enrolled !== "boolean" ||
    !int(raw.recovery_remaining, 0, 1000) ||
    typeof raw.reset_pending !== "boolean" ||
    !optionalStamp(raw.ticket_expires_at)
  )
    return null;
  // Accept presence/count (current server) or the factor-list shape of the
  // self-service view; neither carries secret material.
  const totp =
    typeof raw.totp === "boolean"
      ? raw.totp
      : raw.totp == null
        ? false
        : readFactor(raw.totp, "totp")
          ? true
          : null;
  const passkeys = int(raw.passkeys, 0, 1000)
    ? (raw.passkeys as number)
    : (readFactors(raw.passkeys)?.length ?? null);
  if (totp === null || passkeys === null) return null;
  return {
    user_id: raw.user_id,
    version: raw.version as number,
    required: raw.required,
    enrolled: raw.enrolled,
    totp,
    passkeys,
    recovery_remaining: raw.recovery_remaining as number,
    reset_pending: raw.reset_pending,
    ticket_expires_at: (raw.ticket_expires_at as string) || null,
  };
}

// One-time values shown to a person exactly once: a non-empty list of
// distinct, printable codes.
export function readRecoveryCodes(raw: unknown): string[] | null {
  if (
    !Array.isArray(raw) ||
    raw.length === 0 ||
    raw.length > 100 ||
    !raw.every((c) => nonEmpty(c, 256) && /^[\x21-\x7e]+$/.test(c)) ||
    new Set(raw).size !== raw.length
  )
    return null;
  return [...raw];
}

// Manual entry is easier in groups of four; spaces are ignored by
// authenticator apps.
export const groupSecret = (secret: string) =>
  secret
    .replace(/=+$/, "")
    .replace(/(.{4})(?=.)/g, "$1 ")
    .trim();

export const normalizeTOTPCode = (value: string) => value.replace(/[\s-]/g, "");
export const totpCodeValid = (value: string, digits?: number) =>
  digits === 6 || digits === 8
    ? new RegExp(`^\\d{${digits}}$`).test(value)
    : /^(\d{6}|\d{8})$/.test(value);
export const normalizeRecoveryCode = (value: string) => value.trim();
export const recoveryCodeValid = (value: string) =>
  /^mfar_[A-Za-z0-9_-]{16,128}$/.test(value);
export const normalizeTicket = (value: string) => value.trim();
export const ticketValid = (value: string) =>
  /^mfae_[A-Za-z0-9_-]{16,128}$/.test(value);

// Retry-After carries delta-seconds (or, in theory, an HTTP date).
export function retryAfterSeconds(
  header: string | null | undefined,
  now = Date.now(),
): number | null {
  if (!header) return null;
  const value = header.trim();
  if (/^\d{1,9}$/.test(value)) return Math.max(1, Number(value));
  const at = Date.parse(value);
  if (Number.isNaN(at)) return null;
  return Math.max(1, Math.ceil((at - now) / 1000));
}

export function waitText(seconds: number): string {
  const s = Math.max(0, Math.ceil(seconds));
  const m = Math.floor(s / 60),
    r = s % 60;
  const part = (n: number, unit: string) => `${n} ${unit}${n === 1 ? "" : "s"}`;
  if (m === 0) return part(r, "second");
  return r === 0
    ? part(m, "minute")
    : `${part(m, "minute")} ${part(r, "second")}`;
}

export function recoveryCodesFile(
  codes: string[],
  product: string,
  generatedAt: Date,
): string {
  return [
    `${product} console recovery codes`,
    `Generated ${generatedAt.toISOString()}`,
    "Each code works once. Store this file somewhere private and offline.",
    "",
    ...codes,
    "",
  ].join("\n");
}

export const methodLabel: Record<MFAMethod, string> = {
  totp: "Authenticator app",
  webauthn: "Passkey",
  recovery: "Recovery code",
};

export type MFAProblem = {
  status?: number;
  code?: string;
  message?: string;
  retryAfter?: number | null;
};

// Friendly text for the documented error codes; anything else keeps the
// server's own message.
export function mfaProblemText(p: MFAProblem): string {
  switch (p.code) {
    case "invalid_mfa_proof":
      return "That code or credential was not accepted. Check the code and try again.";
    case "mfa_locked":
      return p.retryAfter
        ? `Too many attempts. Try again in ${waitText(p.retryAfter)}.`
        : "Too many attempts. Wait a few minutes and try again.";
    case "mfa_flow_invalid":
      return "This MFA sign-in expired or was replaced. Sign in again.";
    case "invalid_enrollment_ticket":
      return "That enrollment ticket is invalid, expired or already used. Ask an administrator for a new one.";
    case "fresh_proof_required":
      return "Verify a current factor first, then confirm the change.";
    case "mfa_required":
      return "The security policy requires MFA for this account, so the last factor cannot be removed. Add another factor first.";
    case "totp_exists":
      return "An authenticator app is already registered. Remove it before adding a new one.";
    case "mfa_factor_limit":
      return "The maximum number of passkeys is already registered. Remove one before adding another.";
    case "native_mfa_unavailable":
      return "This identity requires console MFA, but no usable method is enabled. Ask an administrator.";
    case "version_conflict":
      return "This record changed since you loaded it. Review the current state and try again.";
    case "base_changed":
      return "The YAML policy changed since you loaded it. Reload and review before saving.";
    case "mfa_not_enrolled":
      return "No confirmed MFA factor exists for this identity.";
    default:
      return p.message || `Request failed${p.status ? ` (${p.status})` : ""}.`;
  }
}
