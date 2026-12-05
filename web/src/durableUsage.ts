import { analyticsQuery, initialAnalyticsFilters } from "./analyticsQuery.ts";
import type { Config } from "./api";

export type DurableFilters = ReturnType<typeof initialAnalyticsFilters> & {
  state: string;
  request_id: string;
  internal_event_id: string;
};
export function initialDurableFilters(config: Config | null): DurableFilters {
  return {
    ...initialAnalyticsFilters(config),
    state: "",
    request_id: "",
    internal_event_id: "",
  };
}
export function durableUsageQuery(
  filters: DurableFilters,
  now: Date,
  offset = 0,
) {
  if (filters.tag_dimension)
    throw new Error("Receipt filters do not support a tag breakdown dimension");
  const query = new URLSearchParams(analyticsQuery(filters, now));
  if (!Number.isInteger(offset) || offset < 0 || offset > 10000)
    throw new Error("Offset must be 0–10000");
  if (
    filters.state &&
    !["pending", "completed", "indeterminate"].includes(filters.state)
  )
    throw new Error("Select a valid receipt state");
  if (
    filters.request_id &&
    !/^[A-Za-z0-9._:-]{1,128}$/.test(filters.request_id)
  )
    throw new Error("Enter an exact valid request ID");
  if (
    filters.internal_event_id &&
    !/^[a-f0-9]{32}$/.test(filters.internal_event_id)
  )
    throw new Error(
      "Receipt ID must contain 32 lowercase hexadecimal characters",
    );
  for (const field of ["state", "request_id", "internal_event_id"] as const)
    if (filters[field]) query.set(field, filters[field]);
  query.set("offset", String(offset));
  return query.toString();
}

type DurableUsageReceipt = {
  tags?: Record<string, string>;
  internal_event_id: string;
  accepted_at: string;
  lease_until: string;
  updated_at: string;
  finalized_at: string | null;
  request_id: string;
  trace_id: string;
  principal: string;
  key_id: string;
  team: string;
  operation: string;
  model: string;
  provider: string;
  state: "pending" | "completed" | "indeterminate";
  reason: string;
  status: number | null;
  duration_ms: number | null;
  input_tokens: number | null;
  output_tokens: number | null;
  quota_reservation_id?: string;
  charge_resolution?:
    | "finalized"
    | "decided_elsewhere"
    | "recovered_measurement"
    | "recovered_held";
};
// The charge_accounting.* boot settings, under their YAML names.
export type ChargeAccountingSettings = {
  recovery_batch: number;
  recovery_grace_seconds: number;
  background_poll_seconds: number;
  background_max_age_seconds: number;
};
export type DurableChargeStatus = {
  linked: number;
  awaiting_recovery: number;
  recovered: number;
  held: number;
};
export type BackgroundResponsesStatus = {
  pending: number;
  settled: number;
  released: number;
  unknown: number;
  expired: number;
};
export type DurableUsageReport = {
  from: string;
  to: string;
  coverage: {
    events: number;
    pending: number;
    completed: number;
    indeterminate: number;
  };
  charge_accounting: ChargeAccountingSettings;
  single_charge?: DurableChargeStatus;
  background_responses?: BackgroundResponsesStatus;
  items: DurableUsageReceipt[];
  has_more: boolean;
  next_offset: number;
};
