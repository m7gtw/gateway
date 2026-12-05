import type { Catalog, Organization, Team } from "./entitlementTypes";
const record = (value: unknown): value is Record<string, unknown> =>
  !!value && typeof value === "object" && !Array.isArray(value);
const strings = (value: unknown): value is string[] =>
  Array.isArray(value) && value.every((item) => typeof item === "string");
const version = (value: Record<string, unknown>) =>
  ["yaml", "console", "none"].includes(String(value.source)) &&
  Number.isSafeInteger(value.version) &&
  Number(value.version) >= 0;
// The server owns the extensible right catalog. Validate its shape and each
// plan's explicit subset instead of duplicating the commercial catalog here.
export function validEntitlementCatalog(value: unknown): value is Catalog {
  if (
    !record(value) ||
    typeof value.base_fingerprint !== "string" ||
    !/^[a-f0-9]{64}$/.test(value.base_fingerprint) ||
    !strings(value.rights) ||
    new Set(value.rights).size !== value.rights.length ||
    value.rights.some((right) => !/^[a-z][a-z0-9_]{0,63}$/.test(right)) ||
    !Array.isArray(value.plans) ||
    !Array.isArray(value.team_bindings)
  )
    return false;
  if (Object.hasOwn(value, "feature_catalog")) {
    if (
      !Array.isArray(value.feature_catalog) ||
      value.feature_catalog.length > 512
    )
      return false;
    const features = new Set<string>(),
      tenant = new Set<string>();
    for (const feature of value.feature_catalog) {
      if (
        !record(feature) ||
        typeof feature.id !== "string" ||
        !/^[a-z][a-z0-9_]{0,63}$/.test(feature.id) ||
        features.has(feature.id) ||
        typeof feature.group !== "string" ||
        !feature.group.trim() ||
        typeof feature.description !== "string" ||
        !feature.description.trim() ||
        !["tenant", "operator"].includes(String(feature.scope)) ||
        typeof feature.enforcement !== "string" ||
        !feature.enforcement.trim() ||
        typeof feature.enterprise !== "boolean" ||
        typeof feature.license_available !== "boolean"
      )
        return false;
      features.add(feature.id);
      if (feature.scope === "tenant") tenant.add(feature.id);
    }
    // Metadata and the authoritative assignable list must agree in both directions.
    if (
      tenant.size !== value.rights.length ||
      !value.rights.every((right) => tenant.has(right))
    )
      return false;
  }
  const ids = new Set<string>();
  for (const plan of value.plans) {
    if (
      !record(plan) ||
      typeof plan.id !== "string" ||
      !plan.id ||
      ids.has(plan.id) ||
      typeof plan.name !== "string" ||
      !strings(plan.rights) ||
      new Set(plan.rights).size !== plan.rights.length ||
      !plan.rights.every((right) =>
        (value.rights as string[]).includes(right),
      ) ||
      typeof plan.disabled !== "boolean" ||
      !version(plan)
    )
      return false;
    ids.add(plan.id);
  }
  const teams = new Set<string>();
  for (const binding of value.team_bindings) {
    if (
      !record(binding) ||
      typeof binding.team_id !== "string" ||
      !binding.team_id ||
      teams.has(binding.team_id) ||
      typeof binding.plan_id !== "string" ||
      typeof binding.disabled !== "boolean" ||
      !version(binding)
    )
      return false;
    teams.add(binding.team_id);
  }
  if (Object.hasOwn(value, "organization_bindings")) {
    if (
      !Array.isArray(value.organization_bindings) ||
      value.organization_bindings.length > 5000
    )
      return false;
    const organizations = new Set<string>();
    for (const binding of value.organization_bindings) {
      if (
        !record(binding) ||
        typeof binding.organization_id !== "string" ||
        !/^[A-Za-z0-9_-]{1,128}$/.test(binding.organization_id) ||
        organizations.has(binding.organization_id) ||
        typeof binding.plan_id !== "string" ||
        typeof binding.disabled !== "boolean" ||
        !version(binding)
      )
        return false;
      organizations.add(binding.organization_id);
    }
  }
  return true;
}
export function validEntitlementTeams(
  value: unknown,
): value is { data: Team[] } {
  return (
    record(value) &&
    Array.isArray(value.data) &&
    value.data.every(
      (item) =>
        record(item) &&
        typeof item.id === "string" &&
        typeof item.name === "string",
    )
  );
}
export function validEntitlementOrganizations(
  value: unknown,
): value is { data: Organization[] } {
  if (!record(value) || !Array.isArray(value.data) || value.data.length > 500)
    return false;
  const ids = new Set<string>();
  for (const item of value.data) {
    if (
      !record(item) ||
      typeof item.id !== "string" ||
      !/^[A-Za-z0-9_-]{1,128}$/.test(item.id) ||
      ids.has(item.id) ||
      typeof item.name !== "string"
    )
      return false;
    ids.add(item.id);
  }
  return true;
}
