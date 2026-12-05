export const customUser = {
  id: "usr_" + "1".repeat(32),
  name: "Scoped analyst",
  role: "team_viewer",
  team_ids: ["team_sample"],
  version: 7,
  created_at: "2030-01-01T00:00:00Z",
};
export const roleCatalog = (version = 1) => ({
  version,
  base_fingerprint: "a".repeat(64),
  stored_base_fingerprint: "a".repeat(64),
  base_mismatch: false,
  roles: [
    {
      id: "limited_analyst",
      name: "Limited analyst",
      base_role: "team_viewer",
      permissions: ["keys:read"],
      disabled: false,
      source: "console",
      declared: false,
    },
  ],
  bindings: [
    {
      user_id: customUser.id,
      role_id: "limited_analyst",
      source: "console",
      declared: false,
      user_version: 7,
    },
  ],
  permission_catalog: [
    {
      id: "models:read",
      base_roles: ["viewer", "operator"],
      kind: "read",
      requires_delegation: false,
    },
    {
      id: "keys:read",
      base_roles: ["viewer", "team_viewer"],
      kind: "read",
      requires_delegation: false,
    },
    {
      id: "keys:rotate",
      base_roles: ["team_viewer"],
      kind: "key_action",
      requires_delegation: true,
    },
    // The content permissions, each offered only to the bases
    // that hold it.
    {
      id: "content_structure:read",
      base_roles: ["viewer", "operator", "user", "team_viewer", "team_admin"],
      kind: "read",
      requires_delegation: false,
    },
    {
      id: "content_sent:read",
      base_roles: ["team_admin"],
      kind: "read",
      requires_delegation: false,
    },
  ],
  enabled: false,
  management_enabled: true,
  access: { write: true },
  limits: {
    max_roles: 64,
    max_bindings: 500,
    max_permissions: 64,
    id_max_bytes: 64,
    name_max_bytes: 128,
  },
});
