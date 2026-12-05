import type { Config } from "./api";
export type KeyTagsState = {
  key_id: string;
  version: number;
  tags: Record<string, string>;
  access: { write: boolean };
};
const token = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/;
export function validKeyMetadataToken(value: string): boolean {
  return value.trim() === value && token.test(value);
}
export function parseKeyTagsDraft(
  value: string,
): Record<string, string> | null {
  const result: Record<string, string> = {};
  if (!value.trim()) return result;
  for (const line of value.split("\n")) {
    const i = line.indexOf("=");
    if (i < 1) return null;
    const name = line.slice(0, i).trim(),
      v = line.slice(i + 1).trim();
    if (
      !validKeyMetadataToken(name) ||
      !validKeyMetadataToken(v) ||
      Object.hasOwn(result, name)
    )
      return null;
    Object.defineProperty(result, name, {
      value: v,
      enumerable: true,
      writable: true,
      configurable: true,
    });
  }
  return Object.keys(result).length <= 16 ? result : null;
}
export function keyTagsDraft(tags: Record<string, string>): string {
  return Object.entries(tags)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([k, v]) => `${k}=${v}`)
    .join("\n");
}
export function readKeyTags(value: unknown, id: string): KeyTagsState | null {
  if (!value || typeof value !== "object" || Array.isArray(value)) return null;
  const v = value as Record<string, unknown>;
  if (
    Object.keys(v).length !== 4 ||
    v.key_id !== id ||
    !Number.isSafeInteger(v.version) ||
    Number(v.version) < 0 ||
    !v.tags ||
    typeof v.tags !== "object" ||
    Array.isArray(v.tags) ||
    !v.access ||
    typeof v.access !== "object" ||
    Array.isArray(v.access)
  )
    return null;
  const access = v.access as Record<string, unknown>;
  if (Object.keys(access).length !== 1 || typeof access.write !== "boolean")
    return null;
  const tags = v.tags as Record<string, unknown>;
  if (Object.keys(tags).length > 16) return null;
  const result: Record<string, string> = {};
  for (const [key, val] of Object.entries(tags)) {
    if (
      typeof val !== "string" ||
      !validKeyMetadataToken(key) ||
      !validKeyMetadataToken(val)
    )
      return null;
    Object.defineProperty(result, key, {
      value: val,
      enumerable: true,
      writable: true,
      configurable: true,
    });
  }
  return {
    key_id: id,
    version: Number(v.version),
    tags: result,
    access: { write: access.write },
  };
}
export function keyManagementAuthority(config: Config, csrf: string): string {
  return JSON.stringify([
    config.admin_user_id,
    config.admin_role,
    config.custom_role_id,
    config.permissions,
    config.viewer_team_ids,
    config.admin_team_ids,
    config.member_key_actions,
    config.feature_access,
    config.version,
    config.key_policy_view,
    config.key_metadata_access,
    config.scheduled_rotation_access,
    config.features.identity_management,
    config.features.key_rotation,
    config.features.scheduled_key_rotation,
    config.features.key_metadata_tags,
    config.features.key_policies,
    config.license,
    csrf,
  ]);
}
