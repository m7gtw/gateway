import type { Config } from "./api";
// Changes in trust presentation remount the reader, aborting its content,
// revision and bundle requests. This signature never decides entitlement.
export function skillAccessSignature(
  config: Pick<
    Config,
    | "admin_role"
    | "admin_user_id"
    | "viewer_team_ids"
    | "permissions"
    | "features"
  >,
): string {
  return JSON.stringify([
    config.admin_role,
    config.admin_user_id,
    config.viewer_team_ids,
    config.permissions,
    !!config.features.skill_registry,
    !!config.features.skill_management,
    !!config.features.skill_entitlements,
    !!config.features.plan_entitlements,
    !!config.features.organization_plan_entitlements,
    !!config.features.feature_plan_entitlements,
  ]);
}
