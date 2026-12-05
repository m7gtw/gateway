export type SAMLPolicy = {
  label: string;
  entity_id: string;
  acs_url: string;
  idp_entity_id: string;
  idp_sso_url: string;
  idp_signing_certificates_pem: string[];
  subject_users: Record<string, string>;
  session_epoch: string;
  request_ttl: string;
  assertion_max_age: string;
  clock_skew: string;
  max_response_bytes: number;
  max_xml_tokens: number;
  max_concurrent_callbacks: number;
  // Optional; omitted means plain assertions are accepted and sign-out
  // stays local.
  require_encrypted_assertions?: boolean;
  idp_slo_url?: string;
  slo_url?: string;
};
export type SAMLDefaults = Pick<
  SAMLPolicy,
  | "label"
  | "request_ttl"
  | "assertion_max_age"
  | "clock_skew"
  | "max_response_bytes"
  | "max_xml_tokens"
  | "max_concurrent_callbacks"
>;
export type SAMLSettingsView = {
  version: number;
  source: "yaml" | "console" | "default";
  saml: SAMLPolicy | null;
  defaults: SAMLDefaults;
  metadata_url: string | null;
  enabled: boolean;
};
function record(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === "object" && !Array.isArray(value);
}
const text = (value: unknown, max: number) =>
  typeof value === "string" && value.length > 0 && value.length <= max;
const integer = (value: unknown, min: number, max: number) =>
  typeof value === "number" &&
  Number.isSafeInteger(value) &&
  value >= min &&
  value <= max;
export function validSAMLDefaults(
  value: unknown,
): value is SAMLDefaults & Record<string, unknown> {
  return (
    record(value) &&
    text(value.label, 80) &&
    text(value.request_ttl, 32) &&
    text(value.assertion_max_age, 32) &&
    text(value.clock_skew, 32) &&
    integer(value.max_response_bytes, 16384, 1048576) &&
    integer(value.max_xml_tokens, 1000, 50000) &&
    integer(value.max_concurrent_callbacks, 1, 64)
  );
}
export function validSAMLPolicy(value: unknown): value is SAMLPolicy {
  if (!record(value) || !validSAMLDefaults(value)) return false;
  const keys = [
    "label",
    "entity_id",
    "acs_url",
    "idp_entity_id",
    "idp_sso_url",
    "idp_signing_certificates_pem",
    "subject_users",
    "session_epoch",
    "request_ttl",
    "assertion_max_age",
    "clock_skew",
    "max_response_bytes",
    "max_xml_tokens",
    "max_concurrent_callbacks",
  ];
  const optional = ["require_encrypted_assertions", "idp_slo_url", "slo_url"];
  if (
    keys.some((k) => !(k in value)) ||
    Object.keys(value).some((k) => !keys.includes(k) && !optional.includes(k))
  )
    return false;
  if (
    ("require_encrypted_assertions" in value &&
      typeof value.require_encrypted_assertions !== "boolean") ||
    ("idp_slo_url" in value && !text(value.idp_slo_url, 2048)) ||
    ("slo_url" in value && !text(value.slo_url, 2048))
  )
    return false;
  return (
    [
      "entity_id",
      "acs_url",
      "idp_entity_id",
      "idp_sso_url",
      "session_epoch",
    ].every((k) => text(value[k], k === "session_epoch" ? 64 : 2048)) &&
    Array.isArray(value.idp_signing_certificates_pem) &&
    value.idp_signing_certificates_pem.length >= 1 &&
    value.idp_signing_certificates_pem.length <= 8 &&
    value.idp_signing_certificates_pem.every((v) => text(v, 16384)) &&
    record(value.subject_users) &&
    Object.keys(value.subject_users).length >= 1 &&
    Object.keys(value.subject_users).length <= 1000 &&
    Object.entries(value.subject_users).every(
      ([subject, user]) =>
        text(subject, 255) &&
        typeof user === "string" &&
        /^usr_[a-f0-9]{32}$/.test(user),
    )
  );
}
export function readSAMLSettings(value: unknown): SAMLSettingsView {
  if (
    !record(value) ||
    !integer(value.version, 0, Number.MAX_SAFE_INTEGER) ||
    !["yaml", "console", "default"].includes(String(value.source)) ||
    typeof value.enabled !== "boolean" ||
    !validSAMLDefaults(value.defaults) ||
    !(value.saml === null || validSAMLPolicy(value.saml)) ||
    !(value.metadata_url === null || typeof value.metadata_url === "string")
  )
    throw new Error("Invalid SAML settings response");
  if (typeof value.metadata_url === "string") {
    const u = new URL(value.metadata_url);
    if (
      u.protocol !== "https:" ||
      u.username ||
      u.password ||
      u.search ||
      u.hash ||
      u.pathname !== "/api/v1/admin/saml/metadata"
    )
      throw new Error("Invalid SAML metadata URL");
  }
  return value as SAMLSettingsView;
}
// The gateway's own SAML addresses for a console served at origin: its
// entity ID and the one ACS path the gateway accepts. The ACS must be
// HTTPS, so a console reached over plain HTTP (behind no TLS, or a local
// port) prefills nothing: the person enters the address the IdP reaches.
export function samlServiceAddresses(origin: string): {
  entity_id: string;
  acs_url: string;
} | null {
  if (!/^https:\/\/[^/?#@]+$/.test(origin)) return null;
  return {
    entity_id: origin + "/saml",
    acs_url: origin + "/api/v1/admin/saml/callback",
  };
}

export function blankSAMLPolicy(
  defaults: SAMLDefaults,
  origin = "",
): SAMLPolicy {
  const own = samlServiceAddresses(origin);
  return {
    ...defaults,
    entity_id: own?.entity_id ?? "",
    acs_url: own?.acs_url ?? "",
    idp_entity_id: "",
    idp_sso_url: "",
    idp_signing_certificates_pem: [""],
    subject_users: {},
    session_epoch: "",
  };
}
