import { trustedParameterCatalog } from "../src/parameterCatalog.ts";
export const keyCatalog = () => trustedParameterCatalog(24);
export const keySettings = () => ({
  key_policy: {
    max_expiring_lifetime: "0s",
    require_owner: false,
    required_tags: [],
  },
  key_lifecycle: {
    interval: "30s",
    state_timeout: "5s",
    batch_size: 100,
    warning_before: ["168h", "24h", "0s"],
  },
});
export const keyPolicyFixture = (version = 4) => ({
  version,
  base_fingerprint: "a".repeat(64),
  stored_base_fingerprint: "",
  base_mismatch: false,
  source: "default",
  override: null,
  effective: keySettings(),
  defaults: keySettings(),
  enabled: { key_policies: false, key_expiry_warnings: false },
  access: { write: true },
  restart_required: false,
  applies_to: "new_managed_issuance_rotation_and_metadata_changes",
});
export const scheduleFixture = (id = "vk_sample") => ({
  key_id: id,
  version: 1,
  credential_id: "cr_sample",
  credential_version: 1,
  parent_credential_version: 0,
  status: "prepared",
  activate_at: "2032-01-01T00:00:00Z",
  overlap_seconds: 900,
  expires_at: null,
  expires_in: "30d",
  created_at: "2030-01-01T00:00:00Z",
  confirmed_at: null,
  activated_at: null,
  cancelled_at: null,
  last_error: "",
  request_id: "prepare-request",
  trace_id: "a".repeat(32),
});
