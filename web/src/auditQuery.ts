export type AuditFilters = {
  range: "1h" | "24h" | "7d" | "30d" | "custom";
  from: string;
  to: string;
  request_id: string;
  actor: string;
  action: string;
  target_id: string;
};

export const defaultAuditFilters: AuditFilters = {
  range: "24h",
  from: "",
  to: "",
  request_id: "",
  actor: "",
  action: "",
  target_id: "",
};

const durations = {
  "1h": 3_600_000,
  "24h": 86_400_000,
  "7d": 604_800_000,
  "30d": 2_592_000_000,
};

export function buildAuditQuery(
  filters: AuditFilters,
  offset: number,
  now = new Date(),
): string {
  if (!Number.isInteger(offset) || offset < 0 || offset > 10_000)
    throw new Error("Invalid page offset");
  const to = filters.range === "custom" ? new Date(filters.to) : now;
  const from =
    filters.range === "custom"
      ? new Date(filters.from)
      : new Date(now.getTime() - durations[filters.range]);
  if (
    Number.isNaN(from.getTime()) ||
    Number.isNaN(to.getTime()) ||
    from >= to ||
    to.getTime() > now.getTime() + 60_000 ||
    to.getTime() - from.getTime() > 90 * 86_400_000
  )
    throw new Error("Select a valid time range of up to 90 days");
  const query = new URLSearchParams({
    from: from.toISOString(),
    to: to.toISOString(),
    limit: "50",
    offset: String(offset),
  });
  for (const name of ["request_id", "actor", "action", "target_id"] as const) {
    const value = filters[name].trim();
    if (value.length > 128) throw new Error(`${name} is too long`);
    if (value) query.set(name, value);
  }
  return query.toString();
}
