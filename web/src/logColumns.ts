import type { LogPage } from "./api";
export const logColumnCatalog = [
  { id: "status", label: "HTTP status" },
  { id: "at", label: "Time" },
  { id: "principal", label: "Principal" },
  { id: "organization_id", label: "Organization" },
  { id: "team", label: "Team" },
  { id: "project_id", label: "Project" },
  { id: "key_id", label: "Key ID" },
  { id: "owner", label: "Owner" },
  { id: "created_by", label: "Created by" },
  { id: "operation", label: "Operation" },
  { id: "model", label: "Model" },
  { id: "provider", label: "Provider" },
  { id: "duration_ms", label: "Latency" },
  { id: "request_id", label: "Request ID", required: true },
  { id: "trace_id", label: "Trace ID" },
  { id: "input_tokens", label: "Input tokens" },
  { id: "output_tokens", label: "Output tokens" },
  { id: "tags", label: "Usage tags" },
  { id: "end_user", label: "End user" },
  { id: "ttfb_ms", label: "Time to first byte" },
  { id: "session_id", label: "Session" },
  { id: "attempts", label: "Attempts" },
  { id: "timeout_kind", label: "Timeout" },
  { id: "stream_settle", label: "Settle on disconnect" },
] as const;
export type LogColumn = (typeof logColumnCatalog)[number]["id"];
export const defaultLogColumns: LogColumn[] = [
  "status",
  "at",
  "principal",
  "organization_id",
  "team",
  "operation",
  "model",
  "provider",
  "duration_ms",
  "request_id",
];
export function selectedLogColumns(
  value: readonly string[],
  tagsEnabled: boolean,
): LogColumn[] {
  const selected = new Set([...value, "request_id"]);
  return logColumnCatalog
    .filter(
      (column) =>
        selected.has(column.id) && (column.id !== "tags" || tagsEnabled),
    )
    .map((column) => column.id);
}

export function validRequestLogPage(value: unknown): value is LogPage {
  if (!value || typeof value !== "object" || Array.isArray(value)) return false;
  const page = value as Record<string, unknown>;
  return (
    Array.isArray(page.items) &&
    page.items.length <= 50 &&
    typeof page.has_more === "boolean" &&
    Number.isSafeInteger(page.next_offset) &&
    Number(page.next_offset) >= 0 &&
    page.items.every((value) => {
      if (!value || typeof value !== "object" || Array.isArray(value))
        return false;
      const row = value as Record<string, unknown>;
      return (
        [
          "at",
          "request_id",
          "trace_id",
          "principal",
          "key_id",
          "team",
          "operation",
          "model",
          "provider",
        ].every((key) => typeof row[key] === "string") &&
        Number.isFinite(Date.parse(String(row.at))) &&
        Number.isInteger(row.status) &&
        Number(row.status) >= 0 &&
        Number(row.status) <= 599 &&
        typeof row.duration_ms === "number" &&
        Number.isFinite(row.duration_ms) &&
        row.duration_ms >= 0 &&
        ["input_tokens", "output_tokens"].every(
          (key) =>
            row[key] === undefined ||
            (Number.isSafeInteger(row[key]) && Number(row[key]) >= 0),
        ) &&
        [
          "organization_id",
          "organization_name",
          "team_name",
          "project_id",
          "project_name",
          "owner_name",
          "created_by_name",
          "created_by",
          "owner_kind",
          "owner_id",
          "end_user",
          "session_id",
          "requested_model",
        ].every(
          (key) => row[key] === undefined || typeof row[key] === "string",
        ) &&
        (row.valuation === undefined || validLogValuation(row.valuation)) &&
        (row.timeout_kind === undefined ||
          [
            "first_byte",
            "idle",
            "max_duration",
            "client_stall",
            "request",
            "attempt",
          ].includes(row.timeout_kind as string)) &&
        (row.stream_settle === undefined ||
          /^(on|off):(key|alias|global)$/.test(String(row.stream_settle))) &&
        (row.attempts === undefined ||
          (Number.isSafeInteger(row.attempts) && Number(row.attempts) >= 1)) &&
        (row.ttfb_ms === undefined ||
          (Number.isSafeInteger(row.ttfb_ms) && Number(row.ttfb_ms) >= 0)) &&
        (row.tags === undefined ||
          (!!row.tags &&
            typeof row.tags === "object" &&
            !Array.isArray(row.tags) &&
            Object.values(row.tags).every(
              (value) => typeof value === "string",
            )))
      );
    })
  );
}

function validLogValuation(value: unknown): boolean {
  if (!value || typeof value !== "object" || Array.isArray(value)) return false;
  const cost = value as Record<string, unknown>;
  return (
    typeof cost.state === "string" &&
    [
      "reason",
      "rate_snapshot_id",
      "original_rate_snapshot_id",
      "price_rule",
    ].every(
      (key) => cost[key] === undefined || typeof cost[key] === "string",
    ) &&
    (cost.revalued === undefined || typeof cost.revalued === "boolean") &&
    (cost.amount_usd === undefined ||
      (typeof cost.amount_usd === "string" &&
        /^\d+(\.\d+)?$/.test(cost.amount_usd))) &&
    (cost.basis === undefined ||
      (Array.isArray(cost.basis) &&
        cost.basis.every((item) => typeof item === "string")))
  );
}
