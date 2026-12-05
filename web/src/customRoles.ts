import type { Config } from "./api";
export const customRoleBases = [
  "viewer",
  "operator",
  "user",
  "team_viewer",
  "team_admin",
] as const;
export type CustomRole = {
  id: string;
  name: string;
  base_role: string;
  permissions: string[];
  disabled: boolean;
};
export type CustomRoleRow = CustomRole & {
  source: "yaml" | "console";
  declared: boolean;
};
export type CustomBinding = {
  user_id: string;
  role_id: string | null;
  source: "yaml" | "console";
  declared: boolean;
  user_version: number;
};
export type CustomRoleCatalog = {
  version: number;
  base_fingerprint: string;
  stored_base_fingerprint: string;
  base_mismatch: boolean;
  roles: CustomRoleRow[];
  bindings: CustomBinding[];
  permission_catalog: {
    id: string;
    base_roles: string[];
    kind: "read" | "key_action" | "prompt_action";
    requires_delegation: boolean;
  }[];
  enabled: boolean;
  management_enabled: boolean;
  access: { write: boolean };
  limits: {
    max_roles: number;
    max_bindings: number;
    max_permissions: number;
    id_max_bytes: number;
    name_max_bytes: number;
  };
};
const obj = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const fields = (v: Record<string, unknown>, names: string[]) =>
  Object.keys(v).length === names.length &&
  names.every((k) => Object.hasOwn(v, k));
const integer = (v: unknown) => Number.isSafeInteger(v) && Number(v) >= 0;
const id = (v: unknown): v is string =>
  typeof v === "string" &&
  /^[a-z][a-z0-9_-]{1,63}$/.test(v) &&
  !customRoleBases.includes(v as (typeof customRoleBases)[number]) &&
  v !== "admin";
const strings = (v: unknown): v is string[] =>
  Array.isArray(v) &&
  v.every((x) => typeof x === "string") &&
  new Set(v).size === v.length;
const source = (v: unknown) => v === "yaml" || v === "console";
const fp = (v: unknown) => typeof v === "string" && /^[a-f0-9]{64}$/.test(v);
export function readCustomRoles(raw: unknown): CustomRoleCatalog | null {
  if (
    !obj(raw) ||
    !fields(raw, [
      "version",
      "base_fingerprint",
      "stored_base_fingerprint",
      "base_mismatch",
      "roles",
      "bindings",
      "permission_catalog",
      "enabled",
      "management_enabled",
      "access",
      "limits",
    ]) ||
    !integer(raw.version) ||
    !fp(raw.base_fingerprint) ||
    !(raw.stored_base_fingerprint === "" || fp(raw.stored_base_fingerprint)) ||
    typeof raw.base_mismatch !== "boolean" ||
    raw.base_mismatch !==
      (raw.stored_base_fingerprint !== "" &&
        raw.stored_base_fingerprint !== raw.base_fingerprint) ||
    typeof raw.enabled !== "boolean" ||
    typeof raw.management_enabled !== "boolean" ||
    !obj(raw.access) ||
    !fields(raw.access, ["write"]) ||
    typeof raw.access.write !== "boolean" ||
    (raw.access.write && !raw.management_enabled) ||
    !obj(raw.limits) ||
    !fields(raw.limits, [
      "max_roles",
      "max_bindings",
      "max_permissions",
      "id_max_bytes",
      "name_max_bytes",
    ]) ||
    Object.values(raw.limits).some((v) => !integer(v) || Number(v) < 1)
  )
    return null;
  const limits = raw.limits as CustomRoleCatalog["limits"];
  if (
    !Array.isArray(raw.permission_catalog) ||
    raw.permission_catalog.length > 256 ||
    !Array.isArray(raw.roles) ||
    raw.roles.length > limits.max_roles ||
    !Array.isArray(raw.bindings) ||
    raw.bindings.length > limits.max_bindings
  )
    return null;
  const permissions = new Map<string, string[]>();
  for (const p of raw.permission_catalog) {
    if (
      !obj(p) ||
      !fields(p, ["id", "base_roles", "kind", "requires_delegation"]) ||
      typeof p.id !== "string" ||
      !p.id ||
      permissions.has(p.id) ||
      !strings(p.base_roles) ||
      !p.base_roles.length ||
      p.base_roles.some(
        (b) => !customRoleBases.includes(b as (typeof customRoleBases)[number]),
      ) ||
      (p.kind !== "read" &&
        p.kind !== "key_action" &&
        p.kind !== "prompt_action") ||
      typeof p.requires_delegation !== "boolean" ||
      (p.kind === "key_action" || p.kind === "prompt_action") !==
        p.requires_delegation
    )
      return null;
    permissions.set(p.id, p.base_roles);
  }
  const ids = new Set<string>();
  for (const r of raw.roles) {
    if (
      !obj(r) ||
      !fields(r, [
        "id",
        "name",
        "base_role",
        "permissions",
        "disabled",
        "source",
        "declared",
      ]) ||
      !id(r.id) ||
      ids.has(r.id) ||
      typeof r.name !== "string" ||
      !r.name ||
      r.name.trim() !== r.name ||
      new TextEncoder().encode(r.name).length > limits.name_max_bytes ||
      /[\p{Cc}]/u.test(r.name) ||
      typeof r.base_role !== "string" ||
      !customRoleBases.includes(
        r.base_role as (typeof customRoleBases)[number],
      ) ||
      !strings(r.permissions) ||
      r.permissions.length > limits.max_permissions ||
      r.permissions.some(
        (p) => !permissions.get(p)?.includes(r.base_role as string),
      ) ||
      typeof r.disabled !== "boolean" ||
      !source(r.source) ||
      typeof r.declared !== "boolean"
    )
      return null;
    ids.add(r.id);
  }
  const users = new Set<string>();
  for (const b of raw.bindings) {
    if (
      !obj(b) ||
      !fields(b, [
        "user_id",
        "role_id",
        "source",
        "declared",
        "user_version",
      ]) ||
      typeof b.user_id !== "string" ||
      !/^usr_[a-f0-9]{32}$/.test(b.user_id) ||
      users.has(b.user_id) ||
      !(b.role_id === null || id(b.role_id)) ||
      !source(b.source) ||
      typeof b.declared !== "boolean" ||
      !integer(b.user_version)
    )
      return null;
    users.add(b.user_id);
  }
  return raw as CustomRoleCatalog;
}
export function customRoleError(
  role: CustomRole,
  catalog: CustomRoleCatalog,
): string {
  if (!id(role.id))
    return "Use a new lowercase role ID, excluding built-in roles.";
  if (
    !role.name.trim() ||
    role.name !== role.name.trim() ||
    new TextEncoder().encode(role.name).length >
      catalog.limits.name_max_bytes ||
    /[\p{Cc}]/u.test(role.name)
  )
    return "Enter a bounded name without surrounding whitespace or controls.";
  if (
    !customRoleBases.includes(
      role.base_role as (typeof customRoleBases)[number],
    )
  )
    return "Choose a built-in base role.";
  if (
    new Set(role.permissions).size !== role.permissions.length ||
    role.permissions.length > catalog.limits.max_permissions ||
    role.permissions.some(
      (p) =>
        !catalog.permission_catalog
          .find((x) => x.id === p)
          ?.base_roles.includes(role.base_role),
    )
  )
    return "Choose only permissions admitted for this base role.";
  return "";
}
export const customRoleAuthority = (config: Config, csrf: string) =>
  JSON.stringify([
    config.version,
    config.admin_role,
    config.admin_user_id,
    config.permissions,
    config.features.console_users,
    config.features.custom_roles,
    config.features.custom_roles_management,
    config.license,
    csrf,
  ]);

// A read row also carries provenance. Only these five fields are writable.
export function editableCustomRole(role: CustomRole): CustomRole {
  return {
    id: role.id,
    name: role.name,
    base_role: role.base_role,
    permissions: [...role.permissions],
    disabled: role.disabled,
  };
}
