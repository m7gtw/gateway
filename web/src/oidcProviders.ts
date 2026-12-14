import type { Config } from "./api";
export type OIDCGroupPolicy = {
  claim: string;
  match: "any" | "all";
  required_groups: string[];
};
export type OIDCPolicy = {
  label: string;
  disabled: boolean;
  session_epoch: string;
  subject_users: Record<string, string>;
  group_policy: OIDCGroupPolicy | null;
  // Absent: the provider asks for openid alone.
  scopes?: string[];
};
export type OIDCLimits = {
  max_providers: number;
  id_max_bytes: number;
  label_max_bytes: number;
  session_epoch_max_bytes: number;
  max_subject_users: number;
  subject_max_bytes: number;
  max_groups: number;
  group_max_bytes: number;
  group_claim_max_bytes: number;
  max_scopes: number;
  scope_max_bytes: number;
};
export type OIDCTrust = {
  issuer_url: string;
  client_id: string;
  client_secret_env: string;
  redirect_url: string;
  allowed_endpoint_origins: string[];
  allow_loopback_http: boolean;
  post_logout_redirect_url: string;
  restart_required: true;
};
export type OIDCProvider = {
  id: string;
  generation: number;
  source: "yaml" | "console";
  declared: OIDCPolicy;
  effective: OIDCPolicy;
  override: OIDCPolicy | null;
  trust: OIDCTrust;
};
export type OIDCProviderCatalog = {
  version: number;
  base_fingerprint: string;
  stored_base_fingerprint: string;
  base_mismatch: boolean;
  items: OIDCProvider[];
  limits: OIDCLimits;
  enabled: { runtime: boolean; management: boolean };
  access: { write: boolean };
  restart_required: false;
};
const obj = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const keys = (v: Record<string, unknown>, names: string[]) =>
  Object.keys(v).length === names.length &&
  names.every((n) => Object.hasOwn(v, n));
const str = (v: unknown, max: number) =>
  typeof v === "string" &&
  new TextEncoder().encode(v).length <= max &&
  !/[\p{Cc}\uD800-\uDFFF]/u.test(v);
const fp = (v: unknown) => typeof v === "string" && /^[a-f0-9]{64}$/.test(v);
export const validOIDCProviderID = (id: unknown): id is string =>
  typeof id === "string" &&
  /^[a-z][a-z0-9_-]{0,63}$/.test(id) &&
  !["oidc", "saml"].includes(id);
const reservedClaims = [
  "iss",
  "sub",
  "aud",
  "exp",
  "nbf",
  "iat",
  "nonce",
  "azp",
  "sid",
  "auth_time",
  "acr",
  "amr",
  "email",
  "email_verified",
  "preferred_username",
  "roles",
  "realm_access",
  "resource_access",
];
// RFC 6749 scope-token, as the gateway checks it.
const scopeToken = /^[\x21\x23-\x5B\x5D-\x7E]+$/;
// The scope list's problem, or "": absent or empty keeps openid alone; a
// list is the whole request and names openid once.
function oidcScopesError(v: unknown, l: OIDCLimits): string {
  if (v === undefined || (Array.isArray(v) && v.length === 0)) return "";
  if (
    !Array.isArray(v) ||
    v.length > l.max_scopes ||
    new Set(v).size !== v.length ||
    v.some(
      (x) =>
        typeof x !== "string" ||
        x.length > l.scope_max_bytes ||
        !scopeToken.test(x),
    ) ||
    !v.includes("openid")
  )
    return `Scopes are up to ${l.max_scopes} unique tokens without spaces or quotes, and include openid.`;
  return "";
}
const policyFields = [
  "label",
  "disabled",
  "session_epoch",
  "subject_users",
  "group_policy",
];
export function oidcPolicyError(v: unknown, l: OIDCLimits): string {
  if (
    !obj(v) ||
    !(
      keys(v, policyFields) ||
      (Object.hasOwn(v, "scopes") && keys(v, [...policyFields, "scopes"]))
    ) ||
    !str(v.label, l.label_max_bytes) ||
    !(v.label as string).trim() ||
    v.label !== (v.label as string).trim() ||
    typeof v.disabled !== "boolean" ||
    typeof v.session_epoch !== "string" ||
    v.session_epoch.length > l.session_epoch_max_bytes ||
    !/^[A-Za-z0-9_-]+$/.test(v.session_epoch) ||
    !obj(v.subject_users) ||
    Object.keys(v.subject_users).length > l.max_subject_users ||
    (!v.disabled && Object.keys(v.subject_users).length === 0)
  )
    return "Use a label, explicit session epoch and at least one subject link for an enabled provider.";
  for (const [sub, user] of Object.entries(v.subject_users))
    if (
      !sub ||
      !str(sub, l.subject_max_bytes) ||
      typeof user !== "string" ||
      !/^usr_[a-f0-9]{32}$/.test(user)
    )
      return "Each immutable subject must map to an existing local usr_ identifier.";
  if (v.group_policy !== null) {
    const g = v.group_policy;
    if (
      !obj(g) ||
      !keys(g, ["claim", "match", "required_groups"]) ||
      typeof g.claim !== "string" ||
      g.claim.length > l.group_claim_max_bytes ||
      !/^[A-Za-z_][A-Za-z0-9_.-]*$/.test(g.claim) ||
      reservedClaims.includes(g.claim) ||
      !["any", "all"].includes(String(g.match)) ||
      !Array.isArray(g.required_groups) ||
      g.required_groups.length < 1 ||
      g.required_groups.length > l.max_groups ||
      new Set(g.required_groups).size !== g.required_groups.length ||
      g.required_groups.some(
        (x) => typeof x !== "string" || !x || !str(x, l.group_max_bytes),
      )
    )
      return "Use a nonreserved group claim, any/all match and unique required groups.";
  }
  return oidcScopesError(v.scopes, l);
}
export function cloneOIDCPolicy(p: OIDCPolicy): OIDCPolicy {
  return {
    label: p.label,
    disabled: p.disabled,
    session_epoch: p.session_epoch,
    subject_users: { ...p.subject_users },
    group_policy: p.group_policy
      ? {
          ...p.group_policy,
          required_groups: [...p.group_policy.required_groups],
        }
      : null,
    ...(p.scopes?.length ? { scopes: [...p.scopes] } : {}),
  };
}
function trust(v: unknown, id: string): v is OIDCTrust {
  if (
    !obj(v) ||
    !keys(v, [
      "issuer_url",
      "client_id",
      "client_secret_env",
      "redirect_url",
      "allowed_endpoint_origins",
      "allow_loopback_http",
      "post_logout_redirect_url",
      "restart_required",
    ]) ||
    v.restart_required !== true ||
    typeof v.allow_loopback_http !== "boolean" ||
    !str(v.issuer_url, 2048) ||
    !str(v.client_id, 512) ||
    !v.client_id ||
    typeof v.client_secret_env !== "string" ||
    !/^[A-Za-z_][A-Za-z0-9_]{0,127}$/.test(v.client_secret_env) ||
    !str(v.redirect_url, 2048) ||
    !str(v.post_logout_redirect_url, 2048) ||
    !Array.isArray(v.allowed_endpoint_origins) ||
    v.allowed_endpoint_origins.length > 8 ||
    v.allowed_endpoint_origins.some((x) => !str(x, 2048))
  )
    return false;
  try {
    const u = new URL(String(v.redirect_url));
    return (
      ["https:", "http:"].includes(u.protocol) &&
      u.pathname === `/api/v1/admin/auth/oidc/${id}/callback` &&
      !u.username &&
      !u.password &&
      !u.search &&
      !u.hash
    );
  } catch {
    return false;
  }
}
export function readOIDCProviders(v: unknown): OIDCProviderCatalog | null {
  if (
    !obj(v) ||
    !keys(v, [
      "version",
      "base_fingerprint",
      "stored_base_fingerprint",
      "base_mismatch",
      "items",
      "limits",
      "enabled",
      "access",
      "restart_required",
    ]) ||
    !Number.isSafeInteger(v.version) ||
    Number(v.version) < 0 ||
    !fp(v.base_fingerprint) ||
    !(v.stored_base_fingerprint === "" || fp(v.stored_base_fingerprint)) ||
    typeof v.base_mismatch !== "boolean" ||
    v.base_mismatch !==
      (v.stored_base_fingerprint !== "" &&
        v.stored_base_fingerprint !== v.base_fingerprint) ||
    v.restart_required !== false ||
    !obj(v.enabled) ||
    !keys(v.enabled, ["runtime", "management"]) ||
    Object.values(v.enabled).some((x) => typeof x !== "boolean") ||
    !obj(v.access) ||
    !keys(v.access, ["write"]) ||
    typeof v.access.write !== "boolean" ||
    (v.access.write && !v.enabled.management) ||
    !obj(v.limits) ||
    !keys(v.limits, [
      "max_providers",
      "id_max_bytes",
      "label_max_bytes",
      "session_epoch_max_bytes",
      "max_subject_users",
      "subject_max_bytes",
      "max_groups",
      "group_max_bytes",
      "group_claim_max_bytes",
      "max_scopes",
      "scope_max_bytes",
    ]) ||
    Object.values(v.limits).some(
      (x) => !Number.isSafeInteger(x) || Number(x) < 1 || Number(x) > 1000,
    ) ||
    !Array.isArray(v.items) ||
    v.items.length > Number(v.limits.max_providers)
  )
    return null;
  const l = v.limits as OIDCLimits,
    seen = new Set<string>();
  if (
    l.max_providers > 8 ||
    l.id_max_bytes > 64 ||
    l.label_max_bytes > 80 ||
    l.session_epoch_max_bytes > 64 ||
    l.max_subject_users > 1000 ||
    l.subject_max_bytes > 255 ||
    l.max_groups > 20 ||
    l.group_max_bytes > 256 ||
    l.group_claim_max_bytes > 64 ||
    l.max_scopes > 16 ||
    l.scope_max_bytes > 64
  )
    return null;
  for (const p of v.items) {
    if (
      !obj(p) ||
      !keys(p, [
        "id",
        "generation",
        "source",
        "declared",
        "effective",
        "override",
        "trust",
      ]) ||
      !validOIDCProviderID(p.id) ||
      seen.has(p.id) ||
      !Number.isSafeInteger(p.generation) ||
      Number(p.generation) < 1 ||
      !["yaml", "console"].includes(String(p.source)) ||
      oidcPolicyError(p.declared, l) ||
      oidcPolicyError(p.effective, l) ||
      (p.override !== null && oidcPolicyError(p.override, l)) ||
      !trust(p.trust, p.id) ||
      p.source !== (p.override === null ? "yaml" : "console")
    )
      return null;
    seen.add(p.id);
  }
  return v as OIDCProviderCatalog;
}
export function oidcManagementAuthority(c: Config, csrf: string): string {
  return JSON.stringify([
    c.version,
    c.admin_user_id,
    c.admin_role,
    c.custom_role_id,
    c.permissions,
    c.features.oidc_login,
    c.features.oidc_providers,
    c.features.oidc_provider_management,
    c.features.oidc_group_policy,
    c.license,
    c.feature_access,
    csrf,
  ]);
}
