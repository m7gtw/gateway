import type { Config } from "./api";
export const promptDelegationActions = [
  "prompts:write",
  "prompts:publish",
  "prompts:delete",
] as const;
export type PromptDelegationAction = (typeof promptDelegationActions)[number];
export type PromptDelegation = {
  team: string;
  actions: PromptDelegationAction[];
};
export type PromptActions = {
  write: boolean;
  publish: boolean;
  delete: boolean;
};
export type PromptDelegationCatalog = {
  version: number;
  base_fingerprint: string;
  stored_base_fingerprint: string;
  base_mismatch: boolean;
  source: "default" | "yaml" | "console";
  declared: PromptDelegation[];
  effective: PromptDelegation[];
  override: PromptDelegation[] | null;
  actions: PromptDelegationAction[];
  limits: { max_teams: number; max_actions: number };
  enabled: { write: boolean; publish: boolean; management: boolean };
  access: { write: boolean; publish: boolean; adopt: boolean };
};
const object = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const exact = (v: Record<string, unknown>, keys: string[]) =>
  Object.keys(v).length === keys.length &&
  keys.every((k) => Object.hasOwn(v, k));
const fp = (v: unknown) => typeof v === "string" && /^[a-f0-9]{64}$/.test(v);
export function readPromptActions(v: unknown): PromptActions | null {
  return object(v) &&
    exact(v, ["write", "publish", "delete"]) &&
    Object.values(v).every((x) => typeof x === "boolean")
    ? (v as PromptActions)
    : null;
}
export function readPromptDelegations(
  v: unknown,
  maxTeams: number,
  maxActions: number,
): PromptDelegation[] | null {
  if (!Array.isArray(v) || v.length > maxTeams) return null;
  const seen = new Set<string>();
  for (const r of v) {
    if (
      !object(r) ||
      !exact(r, ["team", "actions"]) ||
      typeof r.team !== "string" ||
      !/^[a-z][a-z0-9_-]{1,63}$/.test(r.team) ||
      seen.has(r.team) ||
      !Array.isArray(r.actions) ||
      r.actions.length > maxActions ||
      new Set(r.actions).size !== r.actions.length ||
      r.actions.some(
        (a) => !promptDelegationActions.includes(a as PromptDelegationAction),
      )
    )
      return null;
    seen.add(r.team);
  }
  return v.map((r) => ({ team: r.team, actions: [...r.actions] }));
}
export function readPromptDelegationCatalog(
  v: unknown,
): PromptDelegationCatalog | null {
  if (
    !object(v) ||
    !exact(v, [
      "version",
      "base_fingerprint",
      "stored_base_fingerprint",
      "base_mismatch",
      "source",
      "declared",
      "effective",
      "override",
      "actions",
      "limits",
      "enabled",
      "access",
    ]) ||
    !Number.isSafeInteger(v.version) ||
    Number(v.version) < 0 ||
    !fp(v.base_fingerprint) ||
    !(v.stored_base_fingerprint === "" || fp(v.stored_base_fingerprint)) ||
    typeof v.base_mismatch !== "boolean" ||
    v.base_mismatch !==
      (v.stored_base_fingerprint !== "" &&
        v.stored_base_fingerprint !== v.base_fingerprint) ||
    !["default", "yaml", "console"].includes(String(v.source)) ||
    !object(v.limits) ||
    !exact(v.limits, ["max_teams", "max_actions"]) ||
    Object.values(v.limits).some(
      (n) => !Number.isSafeInteger(n) || Number(n) < 1,
    ) ||
    !object(v.enabled) ||
    !exact(v.enabled, ["write", "publish", "management"]) ||
    Object.values(v.enabled).some((x) => typeof x !== "boolean") ||
    !object(v.access) ||
    !exact(v.access, ["write", "publish", "adopt"]) ||
    Object.values(v.access).some((x) => typeof x !== "boolean") ||
    ((v.access.publish || v.access.adopt) && !v.access.write) ||
    (v.access.write && !v.enabled.management) ||
    JSON.stringify(v.actions) !== JSON.stringify(promptDelegationActions)
  )
    return null;
  const limits = v.limits as PromptDelegationCatalog["limits"];
  if (
    !readPromptDelegations(v.declared, limits.max_teams, limits.max_actions) ||
    !readPromptDelegations(v.effective, limits.max_teams, limits.max_actions) ||
    (v.override !== null &&
      !readPromptDelegations(
        v.override,
        limits.max_teams,
        limits.max_actions,
      )) ||
    (v.source === "console") !== (v.override !== null)
  )
    return null;
  return v as PromptDelegationCatalog;
}
export function promptAuthorTeams(config: Config): string[] {
  const v = config.prompt_author_teams;
  return Array.isArray(v) &&
    new Set(v).size === v.length &&
    v.every((x) => typeof x === "string" && /^[a-z][a-z0-9_-]{1,63}$/.test(x))
    ? [...v]
    : [];
}
export function promptAuthority(config: Config, csrf: string): string {
  return JSON.stringify([
    config.version,
    config.admin_user_id,
    config.admin_role,
    config.custom_role_id,
    config.permissions,
    config.viewer_team_ids,
    config.prompt_author_teams,
    config.features.prompt_registry,
    config.features.prompt_management,
    config.features.prompt_scoped_read,
    config.features.prompt_scoped_write,
    config.features.prompt_scoped_publish,
    config.features.prompt_delegation_management,
    config.features.prompt_json_schema,
    config.features.prompt_entitlements,
    config.features.plan_entitlements,
    config.features.organization_plan_entitlements,
    config.features.feature_plan_entitlements,
    config.feature_access,
    config.license,
    csrf,
  ]);
}

export function promptPublisherTeams(rows: PromptDelegation[]): string[] {
  return rows
    .filter((row) => row.actions.includes("prompts:publish"))
    .map((row) => row.team)
    .sort();
}
