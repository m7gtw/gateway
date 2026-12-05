import { quotaUSDUnits } from "./QuotaTemporary.ts";
import {
  matchingParameterCatalog,
  type MoneyBudgetSubjectDefinition,
} from "./parameterCatalog.ts";
import type { QuotaPolicy } from "./QuotaTypes";
const record = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
export function moneySubjectDefinition(
  v: unknown,
): MoneyBudgetSubjectDefinition | null {
  if (
    !record(v) ||
    (v.version !== 18 &&
      v.version !== 19 &&
      v.version !== 20 &&
      v.version !== 21 &&
      v.version !== 22 &&
      v.version !== 23 &&
      v.version !== 24 &&
      v.version !== 25 &&
      v.version !== 26 &&
      v.version !== 27) ||
    !matchingParameterCatalog(v) ||
    !Array.isArray(v.parameters)
  )
    return null;
  const row = v.parameters.find(
    (p) => record(p) && p.kind === "money_budget_subject",
  );
  return row ? (structuredClone(row) as MoneyBudgetSubjectDefinition) : null;
}
export const moneyScope = (p: unknown) => p === "global" || p === "provider";
export function moneySubjectError(
  p: QuotaPolicy,
  definition: MoneyBudgetSubjectDefinition | null,
  providers?: readonly string[],
): string {
  if (!moneyScope(p.subject)) return "";
  if (!definition)
    return "Global/provider metadata is unavailable; reload before editing this scope.";
  if (p.subject === "global" && p.subject_id !== definition.global_subject_id)
    return "Global budgets use the fixed gateway installation scope.";
  if (
    p.subject === "provider" &&
    (!/^[a-z][a-z0-9_-]{1,63}$/.test(p.subject_id) ||
      (providers && !providers.includes(p.subject_id)))
  )
    return "Select an exact provider from the reviewed configuration.";
  if (
    quotaUSDUnits(p.budget_usd, 6) === null ||
    quotaUSDUnits(p.budget_usd, 6)! <= 0n ||
    quotaUSDUnits(p.budget_usd, 6)! > 1000000000000000000n ||
    (p.tpm !== undefined && p.tpm !== 0) ||
    (p.tpd !== undefined && p.tpd !== 0)
  )
    return "Global and provider policies require a positive USD ceiling; token limits belong to existing scopes.";
  return "";
}
