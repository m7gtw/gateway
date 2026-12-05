import type { QuotaStatus } from "./QuotaTypes";
import type {
  AuditEvent,
  ConsoleUser,
  Event,
  ManagedKey,
  RatePolicyStatus,
  Report,
  Team,
} from "./api";

export type IdentityResource = "keys" | "teams" | "users";
export type DetailSection = { state: string; note: string };
export type IdentityDetail = {
  kind: string;
  id: string;
  from: string;
  to: string;
  key?: ManagedKey & { status?: string; deleted_at?: string };
  team?: Team & { status?: string; deleted_at?: string };
  user?: ConsoleUser;
  policy: DetailSection & {
    enforced: boolean;
    source?: string;
    allowed_models?: string[];
    scopes?: string[];
    console_permissions?: string[];
  };
  usage: DetailSection & {
    recent_state: string;
    summary?: Report["summary"];
    recent?: Event[];
    has_more: boolean;
  };
  audit: DetailSection & { items?: AuditEvent[]; has_more: boolean };
  limits: DetailSection & {
    rpm_state: string;
    quotas_state: string;
    rpm?: RatePolicyStatus;
    quotas?: QuotaStatus;
  };
  operational_gates: Record<string, boolean>;
};
const record = (v: unknown): v is Record<string, unknown> =>
  !!v && typeof v === "object" && !Array.isArray(v);
const strings = (v: unknown): v is string[] =>
  Array.isArray(v) && v.every((x) => typeof x === "string");
const optionalText = (v: unknown) => v === undefined || typeof v === "string";
const count = (v: unknown) =>
  typeof v === "number" && Number.isFinite(v) && v >= 0;
const section = (v: unknown): v is Record<string, unknown> =>
  record(v) && typeof v.state === "string" && typeof v.note === "string";
// Reject a mismatched entity before rendering, including a successful response
// from an obsolete request or an incompatible backend deployment.
export function validIdentityDetail(
  value: unknown,
  resource: IdentityResource,
  id: string,
): value is IdentityDetail {
  if (
    !record(value) ||
    value.id !== id ||
    ![
      resource,
      resource === "keys" ? "key" : resource === "teams" ? "team" : "user",
    ].includes(String(value.kind)) ||
    typeof value.from !== "string" ||
    typeof value.to !== "string" ||
    !Number.isFinite(Date.parse(value.from)) ||
    !Number.isFinite(Date.parse(value.to)) ||
    Date.parse(value.from) >= Date.parse(value.to)
  )
    return false;
  const entity =
    value[resource === "keys" ? "key" : resource === "teams" ? "team" : "user"];
  if (!record(entity) || entity.id !== id) return false;
  if (resource !== "users" && value.user !== undefined) return false;
  if (
    value.team !== undefined &&
    (!record(value.team) ||
      typeof value.team.id !== "string" ||
      typeof value.team.name !== "string" ||
      typeof value.team.source !== "string" ||
      !Number.isSafeInteger(value.team.version) ||
      (value.team.version as number) < 0)
  )
    return false;
  if (
    resource === "keys" &&
    record(value.team) &&
    value.team.id !== entity.team
  )
    return false;
  if (
    resource === "users" &&
    (value.key !== undefined || value.team !== undefined)
  )
    return false;
  if (resource === "teams" && value.key !== undefined) return false;

  if (
    resource === "keys" &&
    (typeof entity.alias !== "string" ||
      typeof entity.principal !== "string" ||
      typeof entity.team !== "string" ||
      typeof entity.kind !== "string" ||
      !strings(entity.allowed_models) ||
      !strings(entity.scopes) ||
      typeof entity.source !== "string")
  )
    return false;
  if (resource !== "keys" && typeof entity.name !== "string") return false;
  if (
    resource === "users" &&
    (typeof entity.role !== "string" || !strings(entity.team_ids))
  )
    return false;
  if (
    !section(value.policy) ||
    !["configured", "missing", "console_role"].includes(
      String(value.policy.state),
    ) ||
    typeof value.policy.enforced !== "boolean" ||
    !optionalText(value.policy.source) ||
    (value.policy.allowed_models !== undefined &&
      !strings(value.policy.allowed_models)) ||
    (value.policy.scopes !== undefined && !strings(value.policy.scopes))
  )
    return false;
  if (
    !section(value.usage) ||
    !["available", "disabled", "restricted", "unavailable"].includes(
      String(value.usage.state),
    ) ||
    typeof value.usage.has_more !== "boolean" ||
    typeof value.usage.recent_state !== "string" ||
    !section(value.audit) ||
    typeof value.audit.has_more !== "boolean" ||
    !section(value.limits) ||
    typeof value.limits.rpm_state !== "string" ||
    typeof value.limits.quotas_state !== "string" ||
    !record(value.operational_gates) ||
    !Object.values(value.operational_gates).every((v) => typeof v === "boolean")
  )
    return false;
  if (
    value.usage.summary !== undefined &&
    (!record(value.usage.summary) ||
      ![
        "requests",
        "success",
        "errors",
        "average_latency_ms",
        "p95_latency_ms",
        "input_tokens",
        "output_tokens",
        "token_reports",
      ].every((k) =>
        count(
          (
            (value.usage as Record<string, unknown>).summary as Record<
              string,
              unknown
            >
          )[k],
        ),
      ))
  )
    return false;
  if (
    value.usage.recent !== undefined &&
    (!Array.isArray(value.usage.recent) ||
      value.usage.recent.length > 50 ||
      !value.usage.recent.every(
        (v) =>
          record(v) &&
          [
            "at",
            "request_id",
            "trace_id",
            "key_id",
            "team",
            "model",
            "provider",
            "operation",
          ].every((k) => typeof v[k] === "string") &&
          count(v.status) &&
          count(v.duration_ms),
      ))
  )
    return false;
  if (
    value.audit.items !== undefined &&
    (!Array.isArray(value.audit.items) ||
      value.audit.items.length > 50 ||
      !value.audit.items.every(
        (v) =>
          record(v) &&
          ["at", "source", "action", "target_id", "actor", "request_id"].every(
            (k) => typeof v[k] === "string",
          ),
      ))
  )
    return false;
  const rpm = value.limits.rpm;
  if (
    rpm !== undefined &&
    (!record(rpm) ||
      typeof rpm.window_start !== "string" ||
      typeof rpm.resets_at !== "string" ||
      !Array.isArray(rpm.items) ||
      !rpm.items.every(
        (v) =>
          record(v) &&
          typeof v.id === "string" &&
          ["rpm", "used", "remaining"].every((k) => count(v[k])),
      ))
  )
    return false;
  if (
    value.policy.console_permissions !== undefined &&
    !strings(value.policy.console_permissions)
  )
    return false;
  const quotas = value.limits.quotas;
  if (
    quotas !== undefined &&
    (!record(quotas) ||
      typeof quotas.observed_at !== "string" ||
      typeof quotas.tpm_enabled !== "boolean" ||
      typeof quotas.budget_enabled !== "boolean" ||
      !Array.isArray(quotas.items) ||
      !quotas.items.every(
        (v) =>
          record(v) &&
          typeof v.id === "string" &&
          ["key", "team"].includes(String(v.subject)) &&
          typeof v.subject_id === "string" &&
          ["tpm", "tokens_used", "tokens_remaining"].every(
            (k) => v[k] === undefined || count(v[k]),
          ) &&
          ["budget_usd", "committed_usd", "remaining_usd"].every(
            (k) => v[k] === undefined || typeof v[k] === "string",
          ),
      ))
  )
    return false;
  return true;
}
