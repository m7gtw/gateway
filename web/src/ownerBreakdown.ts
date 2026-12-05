import type { AnalyticsFilters } from "./analyticsQuery";

// Owner breakdown of the Analytics screen. It reads the structured
// usage query with group_by=owner, so the server applies the same team scope,
// plan entitlements and identity_ownership flag as every analytics screen.
export type OwnerGrouping = "owner" | "owner,model" | "owner,team";
export type OwnerKind = "" | "user" | "workload" | "none";
export type OwnerRow = {
  owner: string;
  kind: "user" | "workload" | "";
  id: string;
  second: string;
  requests: number;
  errors: number;
  input_tokens: number;
  output_tokens: number;
};
export type OwnerTable = {
  rows: OwnerRow[];
  total: number;
  truncated: boolean;
};
export const ownerPattern =
  /^(user:usr_[a-f0-9]{32}|workload:[a-z][a-z0-9_-]{1,63})$/;
export const ownerGroupingLabels: Record<OwnerGrouping, string> = {
  owner: "Owner",
  "owner,model": "Owner and model",
  "owner,team": "Owner and team",
};
export const ownerKindLabels: Record<OwnerKind, string> = {
  "": "All owners",
  user: "People",
  workload: "Workloads",
  none: "No owner",
};
const metrics = ["requests", "errors", "input_tokens", "output_tokens"];

export function ownerQuery(
  filters: AnalyticsFilters,
  window: { from: string; to: string },
  grouping: OwnerGrouping,
  kind: OwnerKind,
  owner: string,
): string {
  const q = new URLSearchParams({
    from: window.from,
    to: window.to,
    group_by: grouping,
    metrics: metrics.join(","),
    order_by: "requests",
    limit: "50",
  });
  // The usage query names these dimensions as the screen's filters do.
  for (const key of [
    "team",
    "model",
    "provider",
    "key_id",
    "principal",
    "operation",
  ] as const) {
    const value = filters[key];
    if (value) q.append(key, value);
  }
  const endUser = filters.end_user?.trim();
  if (endUser) q.append("end_user", endUser);
  if (kind === "user" || kind === "workload") q.append("owner_kind", kind);
  // No owner is the empty value of the dimension.
  if (kind === "none") q.append("owner_kind", "");
  const exact = owner.trim();
  if (exact) {
    if (!ownerPattern.test(exact))
      throw new Error("Owner must be user:<id> or workload:<id>");
    q.append("owner", exact);
  }
  return q.toString();
}

const count = (v: unknown) =>
  typeof v === "number" && Number.isFinite(v) && v >= 0 ? v : 0;

export function readOwnerTable(
  value: unknown,
  grouping: OwnerGrouping,
): OwnerTable {
  const v = value as {
    columns?: unknown;
    rows?: unknown;
    total_groups?: unknown;
    truncated?: unknown;
  };
  const expected = [...grouping.split(","), ...metrics];
  if (
    !v ||
    !Array.isArray(v.columns) ||
    !Array.isArray(v.rows) ||
    v.columns.length !== expected.length ||
    v.columns.some((c, i) => c !== expected[i])
  )
    throw new Error("Invalid owner breakdown response");
  const second = grouping !== "owner";
  const rows = v.rows.map((raw): OwnerRow => {
    if (!Array.isArray(raw) || raw.length !== expected.length)
      throw new Error("Invalid owner breakdown response");
    const owner = typeof raw[0] === "string" ? raw[0] : "";
    const [kind, ...rest] = owner.split(":");
    const known = kind === "user" || kind === "workload";
    const offset = second ? 1 : 0;
    return {
      owner,
      kind: known ? kind : "",
      id: known ? rest.join(":") : "",
      second: second && typeof raw[1] === "string" ? raw[1] : "",
      requests: count(raw[1 + offset]),
      errors: count(raw[2 + offset]),
      input_tokens: count(raw[3 + offset]),
      output_tokens: count(raw[4 + offset]),
    };
  });
  return {
    rows,
    total: count(v.total_groups),
    truncated: v.truncated === true,
  };
}
