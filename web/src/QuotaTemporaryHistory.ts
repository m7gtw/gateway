import type { MoneyBudgetSubjectDefinition } from "./parameterCatalog";
import {
  quotaAbsoluteTime,
  quotaUSDUnits,
  readTemporaryIncrease,
} from "./QuotaTemporary.ts";
import type { TemporaryBudgetDefinition } from "./parameterCatalog.ts";
import type { QuotaPolicy } from "./QuotaTypes";
const record = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const integer = (v: unknown): v is number =>
  typeof v === "number" && Number.isSafeInteger(v) && v >= 0;
const id = (v: unknown): v is string =>
  typeof v === "string" && /^[a-z][a-z0-9_-]{1,63}$/.test(v);
export type TemporaryHistoryContext = Pick<
  QuotaPolicy,
  | "id"
  | "subject"
  | "subject_id"
  | "budget_usd"
  | "budget_period"
  | "disabled"
  | "temporary_budget_increase"
>;
export type TemporaryHistoryRow = {
  id: string;
  policy_id: string;
  quota_version: number;
  action: string;
  source: "yaml" | "effective";
  actor: string;
  request_id: string;
  trace_id: string;
  occurred_at: string;
  before_policy: TemporaryHistoryContext | null;
  after_policy: TemporaryHistoryContext | null;
};
export type TemporaryHistoryPage = {
  items: TemporaryHistoryRow[];
  total: number;
  limit: number;
  offset: number;
  truncated: boolean;
};
function context(
  v: unknown,
  policyID: string,
  definition: TemporaryBudgetDefinition,
  money: MoneyBudgetSubjectDefinition | null,
): boolean {
  if (v === null) return true;
  if (
    !record(v) ||
    Object.keys(v).length !== 7 ||
    v.id !== policyID ||
    ![
      "key",
      "team",
      "model",
      "user",
      "project",
      "organization",
      "end_user",
      ...(money ? money.values : []),
    ].includes(v.subject as string) ||
    typeof v.subject_id !== "string" ||
    v.subject_id.length > 256 ||
    typeof v.budget_usd !== "string" ||
    typeof v.budget_period !== "string" ||
    typeof v.disabled !== "boolean"
  )
    return false;
  if (v.subject === "global" && v.subject_id !== money?.global_subject_id)
    return false;
  if (v.subject === "provider" && !/^[a-z][a-z0-9_-]{1,63}$/.test(v.subject_id))
    return false;
  if (
    (v.subject === "global" || v.subject === "provider") &&
    v.budget_usd === ""
  )
    return false;
  if ((v.budget_usd === "") !== (v.budget_period === "")) return false;
  if (
    v.budget_usd !== "" &&
    !/^(?:0|[1-9]\d*)(?:\.\d{1,6})?$/.test(v.budget_usd)
  )
    return false;
  if (v.budget_usd !== "") {
    const money = quotaUSDUnits(v.budget_usd, 6);
    if (money === null || money <= 0n || money > 1000000000000000000n)
      return false;
  }
  if (
    v.budget_period !== "" &&
    !["day", "week", "month", "quarter", "year", "lifetime"].includes(
      v.budget_period,
    )
  )
    return false;
  return (
    readTemporaryIncrease(
      v.temporary_budget_increase,
      v as QuotaPolicy,
      definition,
    ) !== false
  );
}
export function readTemporaryHistory(
  raw: unknown,
  limit: number,
  offset: number,
  policyID: string,
  definition: TemporaryBudgetDefinition | null,
  money: MoneyBudgetSubjectDefinition | null = null,
): TemporaryHistoryPage | null {
  if (
    !definition ||
    !record(raw) ||
    Object.keys(raw).length !== 5 ||
    !Array.isArray(raw.items) ||
    !integer(raw.total) ||
    raw.limit !== limit ||
    raw.offset !== offset ||
    typeof raw.truncated !== "boolean" ||
    raw.items.length > limit ||
    raw.items.length > Math.max(0, raw.total - offset) ||
    raw.truncated !== offset + raw.items.length < raw.total
  )
    return null;
  let previous: bigint | null = null;
  for (const row of raw.items) {
    if (
      !record(row) ||
      Object.keys(row).length !== 11 ||
      typeof row.id !== "string" ||
      !/^[1-9]\d{0,18}$/.test(row.id) ||
      BigInt(row.id) > 9223372036854775807n ||
      !id(row.policy_id) ||
      (policyID !== "" && row.policy_id !== policyID) ||
      !integer(row.quota_version) ||
      ![
        "quota.policy.upsert",
        "quota.policy.revert",
        "quota.base.adopt",
      ].includes(row.action as string) ||
      !["yaml", "effective"].includes(row.source as string) ||
      typeof row.actor !== "string" ||
      row.actor.length > 256 ||
      typeof row.request_id !== "string" ||
      row.request_id.length > 256 ||
      typeof row.trace_id !== "string" ||
      (row.trace_id !== "" && !/^[0-9a-f]{32}$/.test(row.trace_id)) ||
      !quotaAbsoluteTime(row.occurred_at) ||
      !context(row.before_policy, row.policy_id, definition, money) ||
      !context(row.after_policy, row.policy_id, definition, money)
    )
      return null;
    if (previous !== null && BigInt(row.id) >= previous) return null;
    previous = BigInt(row.id);
  }
  return raw as unknown as TemporaryHistoryPage;
}
