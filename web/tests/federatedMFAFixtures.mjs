export const mfaLimits = {
  max_policies: 10,
  max_contexts: 16,
  max_methods: 16,
  max_value_bytes: 256,
  max_auth_age_seconds: 86400,
};
export const oidcRequirement = () => ({
  provider_id: "work",
  oidc: {
    context_claim: "acr",
    allowed_acr: ["urn:gateway:loa:2"],
    required_amr: ["otp"],
    max_auth_age_seconds: 300,
  },
});
export const samlRequirement = () => ({
  provider_id: "saml",
  saml: {
    allowed_authn_contexts: [
      "urn:oasis:names:tc:SAML:2.0:ac:classes:TimeSyncToken",
    ],
    max_auth_age_seconds: null,
  },
});
export const mfaCatalog = () => ({
  version: 7,
  base_fingerprint: "a".repeat(64),
  stored_base_fingerprint: "a".repeat(64),
  base_mismatch: false,
  source: "yaml",
  declared: [oidcRequirement(), samlRequirement()],
  effective: [oidcRequirement(), samlRequirement()],
  override: null,
  epochs: { oidc: 0, work: 2, saml: 1 },
  providers: [
    { id: "oidc", label: "Legacy OIDC", protocol: "oidc" },
    { id: "work", label: "Work OIDC", protocol: "oidc" },
    { id: "saml", label: "Corporate SAML", protocol: "saml" },
  ],
  limits: { ...mfaLimits },
  defaults: {
    policies: [],
    oidc_context_claim: "acr",
    max_auth_age_seconds: null,
    clock_skew_seconds: 30,
  },
  enabled: false,
  access: { write: true },
  restart_required: false,
});
