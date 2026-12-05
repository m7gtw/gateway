type FinanceLine = {
  import_id: string;
  id: string;
  provider_id: string;
  connection: string;
  upstream_model: string;
  inference_id: string;
  kind: string;
  amount_usd: string;
  match_state: string;
  estimated_usd?: string;
};
export type FinanceReport = {
  version: number;
  currency: "USD";
  trust: string;
  invoice_coverage: string;
  total_lines: number;
  matched_lines: number;
  unmatched_lines: number;
  aggregate_lines: number;
  charges_usd: string;
  credits_usd: string;
  taxes_usd: string;
  adjustments_usd: string;
  net_usd: string;
  linked_estimated_usd: string;
  linked_estimate_lines?: number;
  linked_unestimated_lines?: number;
  imports: {
    id: string;
    source: string;
    account_id: string;
    coverage: string;
    source_sha256: string;
    fingerprint: string;
  }[];
  lines: FinanceLine[];
  has_more: boolean;
};
export type FinanceRetention = {
  version: number;
  retain_days: number;
  limit: number;
  cutoff: string;
  fingerprint: string;
  eligible: number;
  archived: number;
  unknown_preserved: number;
  reserved_preserved: number;
  archive_total: number;
  confirmation: string;
};
export function validFinanceReport(value: FinanceReport): boolean {
  return (
    !!value &&
    Number.isSafeInteger(value.version) &&
    value.version >= 0 &&
    value.currency === "USD" &&
    [value.linked_estimate_lines, value.linked_unestimated_lines].every(
      (v) => v === undefined || (Number.isSafeInteger(v) && v >= 0),
    ) &&
    Array.isArray(value.imports) &&
    Array.isArray(value.lines) &&
    [
      value.net_usd,
      value.charges_usd,
      value.credits_usd,
      value.taxes_usd,
      value.adjustments_usd,
      value.linked_estimated_usd,
    ].every((v) => typeof v === "string" && /^-?\d+(\.\d{1,12})?$/.test(v))
  );
}
// Keep the original JSON bytes so the server can reject duplicate keys and
// invalid scalar types instead of silently accepting JSON.parse's last value.
export function financeImportBody(version: number, raw: string): string {
  if (!Number.isSafeInteger(version) || version < 0 || raw.length > 512 * 1024)
    throw new Error("Invalid import version or size");
  const value: unknown = JSON.parse(raw);
  if (!value || Array.isArray(value) || typeof value !== "object")
    throw new Error("A billing statement object is required");
  return `{"version":${version},"statement":${raw}}`;
}
