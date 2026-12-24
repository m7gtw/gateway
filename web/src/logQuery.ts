import { setOriginQuery } from "./requestOrigin.ts";
import { appendUsageTagQuery } from "./usageTags.ts";
export type LogFilters = {
  tags?: string;
  sort?: "at" | "duration_ms" | "status";
  order?: "asc" | "desc";
  range: "15m" | "1h" | "24h" | "7d" | "30d" | "custom";
  from: string;
  to: string;
  request_id: string;
  trace_id: string;
  principal: string;
  team: string;
  organization?: string;
  project_id?: string;
  key_id: string;
  model: string;
  provider: string;
  operation: string;
  status: "all" | "success" | "error";
  status_code: string;
  owner?: string;
  end_user?: string;
  session_id?: string;
  // One address or CIDR, matched against stored client sources.
  client_ip?: string;
  // One origin (evaluation_tracing); empty is every origin.
  origin?: string;
  // The query language (trace_query), beside the filters above:
  // both narrow the same rows.
  q?: string;
};

// requestOrigins are the origins of a request, in display order.
export const requestOrigins = [
  "app",
  "evaluation",
  "experiment",
  "playground",
  "helper",
  "shadow",
  "replay",
] as const;

export const defaultLogFilters: LogFilters = {
  tags: "",
  sort: "at",
  order: "desc",
  range: "24h",
  from: "",
  to: "",
  request_id: "",
  trace_id: "",
  principal: "",
  team: "",
  organization: "",
  project_id: "",
  key_id: "",
  model: "",
  provider: "",
  operation: "",
  status: "all",
  status_code: "",
  owner: "",
};

const durations: Record<Exclude<LogFilters["range"], "custom">, number> = {
  "15m": 15 * 60_000,
  "1h": 60 * 60_000,
  "24h": 24 * 60 * 60_000,
  "7d": 7 * 24 * 60 * 60_000,
  "30d": 30 * 24 * 60 * 60_000,
};

export function buildLogQuery(
  filters: LogFilters,
  offset: number,
  now = new Date(),
  columnsEnabled = false,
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
  ) {
    throw new Error("Select a valid time range of up to 90 days");
  }
  const q = new URLSearchParams({
    from: from.toISOString(),
    to: to.toISOString(),
    limit: "50",
    offset: String(offset),
    status: filters.status,
  });
  if (columnsEnabled) {
    const sort = filters.sort || "at",
      order = filters.order || "desc";
    if (
      !["at", "duration_ms", "status"].includes(sort) ||
      !["asc", "desc"].includes(order)
    )
      throw new Error("Choose a valid request log ordering");
    q.set("sort", sort);
    q.set("order", order);
  }
  if (filters.status_code.trim()) {
    const code = Number(filters.status_code.trim());
    if (!Number.isInteger(code) || code < 100 || code > 599)
      throw new Error("HTTP status must be 100–599");
    q.set("status_code", String(code));
  }
  const endUser = filters.end_user?.trim() || "";
  if (endUser) {
    if (endUser.length > 128 || /[\u0000-\u001f\u007f]/.test(endUser))
      throw new Error("End user must be 1–128 printable characters");
    q.set("end_user", endUser);
  }
  const session = filters.session_id?.trim() || "";
  if (session) {
    if (session.length > 128 || /[\u0000-\u001f\u007f]/.test(session))
      throw new Error("Session must be 1–128 printable characters");
    q.set("session_id", session);
  }
  const clientIP = filters.client_ip?.trim() || "";
  if (clientIP) {
    if (clientIP.length > 64 || !/^[0-9A-Fa-f:.]+(\/\d{1,3})?$/.test(clientIP))
      throw new Error("Client address must be one IP address or CIDR");
    q.set("client_ip", clientIP);
  }
  // A helper sub-kind is "helper:<kind>".
  if (filters.origin) setOriginQuery(q, filters.origin, requestOrigins);
  const owner = filters.owner?.trim() || "";
  if (owner) {
    if (!/^(user:usr_[a-f0-9]{32}|workload:[a-z][a-z0-9_-]{1,63})$/.test(owner))
      throw new Error("Owner must be user:<id> or workload:<id>");
    q.set("owner", owner);
  }
  for (const key of [
    "request_id",
    "trace_id",
    "principal",
    "team",
    "key_id",
    "model",
    "provider",
    "operation",
  ] as const) {
    const value = filters[key];
    if (value) q.set(key, value);
  }
  for (const field of ["organization", "project_id"] as const) {
    const id = filters[field]?.trim();
    if (!id) continue;
    if (!/^[a-z][a-z0-9_-]{1,63}$/.test(id))
      throw new Error(
        field === "organization"
          ? "Enter an organization ID"
          : "Enter a project ID",
      );
    q.set(field, id);
  }
  appendUsageTagQuery(q, filters.tags);
  const query = filters.q?.trim() || "";
  if (query) {
    if (query.length > 4096)
      throw new Error("The query is longer than 4096 characters");
    q.set("q", query);
  }
  return q.toString();
}
