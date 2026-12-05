import { absoluteKeyDate } from "./keyExpiry.ts";
export type KeySchedule = {
  key_id: string;
  version: number;
  credential_id: string;
  credential_version: number;
  parent_credential_version: number;
  status: "prepared" | "armed" | "activated" | "cancelled" | "blocked";
  activate_at: string;
  overlap_seconds: number;
  expires_at: string | null;
  expires_in: string;
  created_at: string;
  confirmed_at: string | null;
  activated_at: string | null;
  cancelled_at: string | null;
  last_error: string;
  request_id: string;
  trace_id: string;
};
export type KeyScheduleState = {
  key_id: string;
  version: number;
  credential_version: number;
  schedule: KeySchedule | null;
  access: { prepare: boolean; confirm: boolean; cancel: boolean };
};
const integer = (v: unknown) => Number.isSafeInteger(v) && Number(v) >= 0;
export function readKeySchedule(
  value: unknown,
  id: string,
): KeySchedule | null {
  if (!value || typeof value !== "object" || Array.isArray(value)) return null;
  const v = value as Record<string, unknown>;
  if (
    Object.keys(v).length !== 17 ||
    v.key_id !== id ||
    !integer(v.version) ||
    !integer(v.credential_version) ||
    !integer(v.parent_credential_version) ||
    typeof v.credential_id !== "string" ||
    !/^[a-z][a-z0-9_-]{1,127}$/.test(v.credential_id) ||
    !["prepared", "armed", "activated", "cancelled", "blocked"].includes(
      v.status as string,
    ) ||
    !integer(v.overlap_seconds) ||
    Number(v.overlap_seconds) > 86400
  )
    return null;
  for (const key of ["activate_at", "created_at"])
    if (typeof v[key] !== "string" || !absoluteKeyDate(v[key] as string))
      return null;
  for (const key of [
    "expires_at",
    "confirmed_at",
    "activated_at",
    "cancelled_at",
  ])
    if (
      v[key] !== null &&
      (typeof v[key] !== "string" || !absoluteKeyDate(v[key] as string))
    )
      return null;
  for (const key of ["expires_in", "last_error", "request_id", "trace_id"])
    if (
      typeof v[key] !== "string" ||
      (v[key] as string).length > 256 ||
      /[\r\n\0]/.test(v[key] as string)
    )
      return null;
  if (
    v.expires_in !== "" &&
    !/^[1-9][0-9]*[smhdw]$/.test(v.expires_in as string)
  )
    return null;
  if (
    (v.status === "activated" && v.activated_at === null) ||
    (v.status === "cancelled" && v.cancelled_at === null) ||
    (v.status === "armed" && v.confirmed_at === null)
  )
    return null;
  return { ...v } as KeySchedule;
}
export function readKeyScheduleState(
  value: unknown,
  id: string,
): KeyScheduleState | null {
  if (!value || typeof value !== "object" || Array.isArray(value)) return null;
  const v = value as Record<string, unknown>;
  if (
    Object.keys(v).length !== 5 ||
    v.key_id !== id ||
    !integer(v.version) ||
    !integer(v.credential_version) ||
    !v.access ||
    typeof v.access !== "object" ||
    Array.isArray(v.access)
  )
    return null;
  const access = v.access as Record<string, unknown>;
  if (
    Object.keys(access).length !== 3 ||
    ["prepare", "confirm", "cancel"].some((k) => typeof access[k] !== "boolean")
  )
    return null;
  const schedule = v.schedule === null ? null : readKeySchedule(v.schedule, id);
  if (
    (v.schedule !== null && !schedule) ||
    (schedule && schedule.version !== v.version)
  )
    return null;
  return {
    key_id: id,
    version: Number(v.version),
    credential_version: Number(v.credential_version),
    schedule,
    access: access as KeyScheduleState["access"],
  };
}
