import type { Config } from "./api";
export type OIDCMFA = {
  context_claim: "acr" | "acrs";
  allowed_acr: string[];
  required_amr: string[];
  max_auth_age_seconds: number | null;
};
export type SAMLMFA = {
  allowed_authn_contexts: string[];
  max_auth_age_seconds: number | null;
};
export type MFARequirement =
  | { provider_id: string; oidc: OIDCMFA; saml?: never }
  | { provider_id: string; saml: SAMLMFA; oidc?: never };
export type MFAProvider = {
  id: string;
  label: string;
  protocol: "oidc" | "saml";
};
export type MFALimits = {
  max_policies: number;
  max_contexts: number;
  max_methods: number;
  max_value_bytes: number;
  max_auth_age_seconds: number;
};
export type MFACatalog = {
  version: number;
  base_fingerprint: string;
  stored_base_fingerprint: string;
  base_mismatch: boolean;
  source: "default" | "yaml" | "console";
  declared: MFARequirement[];
  effective: MFARequirement[];
  override: MFARequirement[] | null;
  epochs: Record<string, number>;
  providers: MFAProvider[];
  limits: MFALimits;
  defaults: {
    policies: [];
    oidc_context_claim: "acr";
    max_auth_age_seconds: null;
    clock_skew_seconds: number;
  };
  enabled: boolean;
  access: { write: boolean };
  restart_required: false;
};
const object = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const keys = (v: Record<string, unknown>, k: string[]) =>
  Object.keys(v).length === k.length && k.every((n) => Object.hasOwn(v, n));
const integer = (v: unknown, min: number, max: number): v is number =>
  typeof v === "number" && Number.isSafeInteger(v) && v >= min && v <= max;
const text = (v: unknown, min: number, max: number): v is string =>
  typeof v === "string" &&
  new TextEncoder().encode(v).length >= min &&
  new TextEncoder().encode(v).length <= max &&
  !/[\p{Cc}\uD800-\uDFFF]/u.test(v);
const id = (v: unknown): v is string =>
  text(v, 1, 64) && /^[a-z][a-z0-9_-]{0,63}$/.test(v);
const list = (v: unknown, max: number, bytes: number): v is string[] =>
  Array.isArray(v) &&
  v.length <= max &&
  v.every((s) => text(s, 1, bytes) && !/\p{White_Space}/u.test(s)) &&
  new Set(v).size === v.length;
const fingerprint = (v: unknown) =>
  typeof v === "string" && /^[a-f0-9]{64}$/.test(v);
export function mfaRequirementError(raw: unknown, l: MFALimits): string {
  if (!object(raw) || !id(raw.provider_id))
    return "Choose a configured provider.";
  const age = (v: unknown) =>
    v === null || integer(v, 0, l.max_auth_age_seconds);
  if (Object.hasOwn(raw, "oidc")) {
    if (
      !keys(raw, ["provider_id", "oidc"]) ||
      !object(raw.oidc) ||
      !keys(raw.oidc, [
        "context_claim",
        "allowed_acr",
        "required_amr",
        "max_auth_age_seconds",
      ])
    )
      return "Invalid OIDC proof policy.";
    const p = raw.oidc;
    if (
      !(p.context_claim === "acr" || p.context_claim === "acrs") ||
      !list(p.allowed_acr, l.max_contexts, l.max_value_bytes) ||
      !list(p.required_amr, l.max_methods, l.max_value_bytes) ||
      !age(p.max_auth_age_seconds)
    )
      return "Use exact, unique proof values and a whole-second authentication age within the published limits.";
    if (p.allowed_acr.length + p.required_amr.length === 0)
      return "Require at least one signed context or authentication method; freshness alone is not MFA.";
  } else {
    if (
      !keys(raw, ["provider_id", "saml"]) ||
      !object(raw.saml) ||
      !keys(raw.saml, ["allowed_authn_contexts", "max_auth_age_seconds"])
    )
      return "Invalid SAML proof policy.";
    if (
      !list(
        raw.saml.allowed_authn_contexts,
        l.max_contexts,
        l.max_value_bytes,
      ) ||
      raw.saml.allowed_authn_contexts.length === 0 ||
      !age(raw.saml.max_auth_age_seconds)
    )
      return "Require at least one exact signed SAML context and a valid authentication age.";
  }
  return "";
}
export function mfaPoliciesError(
  raw: unknown,
  l: MFALimits,
  providers?: MFAProvider[],
): string {
  if (!Array.isArray(raw) || raw.length > l.max_policies)
    return "The policy count exceeds the published limit.";
  const seen = new Set<string>();
  for (const p of raw) {
    const error = mfaRequirementError(p, l);
    if (error) return error;
    const item = p as MFARequirement;
    if (seen.has(item.provider_id))
      return "Each provider can have only one requirement.";
    seen.add(item.provider_id);
    if (providers) {
      const provider = providers.find((v) => v.id === item.provider_id);
      if (
        !provider ||
        (provider.protocol === "oidc") !== Object.hasOwn(item, "oidc")
      )
        return "Every requirement must match a currently configured provider and protocol.";
    }
  }
  return "";
}
function normalized(policies: MFARequirement[]) {
  return policies
    .map((p) => ({
      provider_id: p.provider_id,
      ...(p.oidc
        ? {
            oidc: {
              ...p.oidc,
              allowed_acr: [...p.oidc.allowed_acr].sort(),
              required_amr: [...p.oidc.required_amr].sort(),
            },
          }
        : {
            saml: {
              ...p.saml,
              allowed_authn_contexts: [...p.saml.allowed_authn_contexts].sort(),
            },
          }),
    }))
    .sort((a, b) => a.provider_id.localeCompare(b.provider_id));
}
const same = (a: MFARequirement[], b: MFARequirement[]) =>
  JSON.stringify(normalized(a)) === JSON.stringify(normalized(b));
export function readMFACatalog(raw: unknown): MFACatalog | null {
  if (
    !object(raw) ||
    !keys(raw, [
      "version",
      "base_fingerprint",
      "stored_base_fingerprint",
      "base_mismatch",
      "source",
      "declared",
      "effective",
      "override",
      "epochs",
      "providers",
      "limits",
      "defaults",
      "enabled",
      "access",
      "restart_required",
    ])
  )
    return null;
  if (
    !integer(raw.version, 0, Number.MAX_SAFE_INTEGER) ||
    !fingerprint(raw.base_fingerprint) ||
    !(
      raw.stored_base_fingerprint === "" ||
      fingerprint(raw.stored_base_fingerprint)
    ) ||
    typeof raw.base_mismatch !== "boolean" ||
    raw.base_mismatch !==
      (raw.base_fingerprint !== raw.stored_base_fingerprint) ||
    typeof raw.source !== "string" ||
    !["default", "yaml", "console"].includes(raw.source) ||
    typeof raw.enabled !== "boolean" ||
    raw.restart_required !== false ||
    !object(raw.access) ||
    !keys(raw.access, ["write"]) ||
    typeof raw.access.write !== "boolean"
  )
    return null;
  const l = raw.limits;
  if (
    !object(l) ||
    !keys(l, [
      "max_policies",
      "max_contexts",
      "max_methods",
      "max_value_bytes",
      "max_auth_age_seconds",
    ]) ||
    l.max_policies !== 10 ||
    l.max_contexts !== 16 ||
    l.max_methods !== 16 ||
    l.max_value_bytes !== 256 ||
    l.max_auth_age_seconds !== 86400
  )
    return null;
  const limits = l as MFALimits,
    d = raw.defaults;
  if (
    !object(d) ||
    !keys(d, [
      "policies",
      "oidc_context_claim",
      "max_auth_age_seconds",
      "clock_skew_seconds",
    ]) ||
    !Array.isArray(d.policies) ||
    d.policies.length !== 0 ||
    d.oidc_context_claim !== "acr" ||
    d.max_auth_age_seconds !== null ||
    d.clock_skew_seconds !== 30
  )
    return null;
  if (
    !Array.isArray(raw.providers) ||
    raw.providers.length > limits.max_policies
  )
    return null;
  const known = new Map<string, string>();
  for (const p of raw.providers) {
    if (
      !object(p) ||
      !keys(p, ["id", "label", "protocol"]) ||
      !id(p.id) ||
      !text(p.label, 1, 80) ||
      (p.protocol !== "oidc" && p.protocol !== "saml") ||
      known.has(p.id) ||
      (p.id === "saml") !== (p.protocol === "saml")
    )
      return null;
    known.set(p.id, String(p.protocol));
  }
  for (const policies of [
    raw.declared,
    raw.effective,
    ...(raw.override === null ? [] : [raw.override]),
  ]) {
    if (mfaPoliciesError(policies, limits)) return null;
    for (const p of policies as MFARequirement[]) {
      const protocol = known.get(p.provider_id);
      if (
        (!protocol && !raw.base_mismatch) ||
        (protocol && (protocol === "oidc") !== Object.hasOwn(p, "oidc"))
      )
        return null;
    }
  }
  if (
    !object(raw.epochs) ||
    Object.keys(raw.epochs).length > limits.max_policies ||
    Object.entries(raw.epochs).some(
      ([k, v]) => !id(k) || !integer(v, 0, Number.MAX_SAFE_INTEGER),
    )
  )
    return null;
  const v = raw as unknown as MFACatalog;
  if (v.override !== null) {
    if (v.source !== "console" || !same(v.override, v.effective)) return null;
  } else if (
    v.source === "console" ||
    (!v.base_mismatch && !same(v.declared, v.effective))
  )
    return null;
  return v;
}
export const cloneMFAPolicies = (v: MFARequirement[]) => structuredClone(v);
export function mfaAuthority(c: Config, csrf: string) {
  return JSON.stringify([
    c.version,
    c.admin_user_id,
    c.admin_role,
    c.custom_role_id,
    c.permissions,
    c.features.federated_mfa,
    c.license,
    c.feature_access,
    csrf,
  ]);
}

export const proofLines = (value: string): string[] =>
  value === "" ? [] : value.split("\n");
