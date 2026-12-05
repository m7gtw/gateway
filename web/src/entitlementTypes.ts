export type Plan = {
  id: string;
  name: string;
  rights: string[];
  disabled: boolean;
};
export type Binding = { team_id: string; plan_id: string; disabled: boolean };
export type OrganizationBinding = {
  organization_id: string;
  plan_id: string;
  disabled: boolean;
};
export type Versioned = {
  source: "yaml" | "console" | "none";
  version: number;
};
export type EntitlementFeature = {
  id: string;
  group: string;
  description: string;
  scope: "tenant" | "operator";
  enforcement: string;
  enterprise: boolean;
  license_available: boolean;
};
export type Catalog = {
  feature_catalog?: EntitlementFeature[];
  base_fingerprint: string;
  rights: string[];
  plans: (Plan & Versioned)[];
  team_bindings: (Binding & Versioned)[];
  organization_bindings?: (OrganizationBinding & Versioned)[];
};
export type Draft<T> = {
  value: T;
  version: number;
  fingerprint: string;
  existing: boolean;
};
export type Team = { id: string; name: string };
export type Organization = { id: string; name: string };
