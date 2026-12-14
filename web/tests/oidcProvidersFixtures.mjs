export const oidcLimits = {
  max_providers: 8,
  id_max_bytes: 64,
  label_max_bytes: 80,
  session_epoch_max_bytes: 64,
  max_subject_users: 1000,
  subject_max_bytes: 255,
  max_groups: 20,
  group_max_bytes: 256,
  group_claim_max_bytes: 64,
  max_scopes: 16,
  scope_max_bytes: 64,
};
export const oidcPolicy = () => ({
  label: "Work Keycloak",
  disabled: false,
  session_epoch: "epoch-1",
  subject_users: { "immutable-sub": "usr_" + "b".repeat(32) },
  group_policy: null,
});
export const oidcCatalog = () => ({
  version: 7,
  base_fingerprint: "a".repeat(64),
  stored_base_fingerprint: "a".repeat(64),
  base_mismatch: false,
  items: [
    {
      id: "work",
      generation: 3,
      source: "yaml",
      declared: oidcPolicy(),
      effective: oidcPolicy(),
      override: null,
      trust: {
        issuer_url: "https://idp.example/realms/work",
        client_id: "gateway",
        client_secret_env: "OIDC_WORK_SECRET",
        redirect_url:
          "https://gateway.example/api/v1/admin/auth/oidc/work/callback",
        allowed_endpoint_origins: [],
        allow_loopback_http: false,
        post_logout_redirect_url: "",
        restart_required: true,
      },
    },
  ],
  limits: { ...oidcLimits },
  enabled: { runtime: false, management: true },
  access: { write: true },
  restart_required: false,
});
