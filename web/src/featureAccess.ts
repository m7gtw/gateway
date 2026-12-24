import type { Config } from "./api";

export type FeatureContext = Pick<
  Config,
  "admin_role" | "features" | "feature_access"
> &
  Partial<
    Pick<
      Config,
      | "admin_user_id"
      | "admin_organization_id"
      | "admin_team_ids"
      | "viewer_team_ids"
      | "permissions"
    >
  >;
const scopedRoles = ["user", "team_viewer", "team_admin"];

export function scopedFeatureMode(
  config: FeatureContext | null | undefined,
): boolean {
  return (
    !!config?.features.feature_plan_entitlements &&
    scopedRoles.includes(config.admin_role)
  );
}
function validProjection(value: unknown): value is Record<string, boolean> {
  if (!value || typeof value !== "object" || Array.isArray(value)) return false;
  const entries = Object.entries(value);
  return (
    entries.length <= 512 &&
    entries.every(
      ([id, enabled]) =>
        /^[a-z][a-z0-9_]{0,63}$/.test(id) && typeof enabled === "boolean",
    )
  );
}

// Availability is a presentation ceiling, never an authorization decision.
// Keep the operator's feature map intact; missing scoped evidence denies.
export function featureAvailable(
  config: FeatureContext | null | undefined,
  id: string,
): boolean {
  if (config?.features[id] !== true) return false;
  if (!config.features.feature_plan_entitlements) return true;
  if (["admin", "viewer", "operator"].includes(config.admin_role)) return true;
  return (
    scopedRoles.includes(config.admin_role) &&
    validProjection(config.feature_access) &&
    Object.hasOwn(config.feature_access, id) &&
    config.feature_access[id] === true
  );
}

// A new presentation context invalidates held responses and captured exports.
export function featureAccessKey(
  config: FeatureContext | null | undefined,
): string {
  return JSON.stringify([
    config?.admin_role,
    config?.admin_user_id,
    config?.admin_organization_id,
    config?.admin_team_ids,
    config?.viewer_team_ids,
    config?.permissions,
    !!config?.features.feature_plan_entitlements,
    scopedFeatureMode(config)
      ? validProjection(config?.feature_access)
        ? config.feature_access
        : null
      : null,
  ]);
}
