import {
  validApplicationDuration,
  validApplicationInteger,
  realtimeMapPolicy,
  applicationPolicy,
} from "./applicationPolicy.ts";
import { bootDurationNanoseconds } from "./bootSettings.ts";
export type RealtimePolicy = {
  max_session: string;
  max_sessions_per_key: number;
  key_session_limits: Record<string, number>;
  default_max_output_tokens: number;
};
export const realtimeFields = [
  "max_session",
  "max_sessions_per_key",
  "key_session_limits",
  "default_max_output_tokens",
] as const;
export type RealtimeSources = Record<
  (typeof realtimeFields)[number],
  "default" | "yaml" | "console" | null
>;
export type RealtimePolicyState = {
  version: number;
  override: RealtimePolicy | null;
  effective: RealtimePolicy;
  sources: RealtimeSources;
  restart_required: false;
  applies_to: "new_sessions";
};
const defaultDuration = applicationPolicy("realtime.max_session").default;
const defaultSessions = Number(
  applicationPolicy("realtime.max_sessions_per_key").default,
);
const defaultOutput = Number(
  applicationPolicy("realtime.default_max_output_tokens").default,
);
function closed(
  v: unknown,
  keys: readonly string[],
): v is Record<string, unknown> {
  return (
    !!v &&
    typeof v === "object" &&
    !Array.isArray(v) &&
    Object.keys(v).length === keys.length &&
    keys.every((k) => Object.hasOwn(v, k))
  );
}
export function readRealtimePolicy(
  v: unknown,
  raw = false,
): RealtimePolicy | null {
  if (
    !closed(v, realtimeFields) ||
    !validApplicationDuration("realtime.max_session", v.max_session, raw) ||
    !validApplicationInteger(
      "realtime.max_sessions_per_key",
      v.max_sessions_per_key,
      raw,
    ) ||
    !validApplicationInteger(
      "realtime.default_max_output_tokens",
      v.default_max_output_tokens,
      raw,
    )
  )
    return null;
  const m = v.key_session_limits;
  if (
    !m ||
    typeof m !== "object" ||
    Array.isArray(m) ||
    Object.keys(m).length > realtimeMapPolicy().maximum_entries
  )
    return null;
  const entries = Object.entries(m);
  if (
    entries.some(
      ([id, n]) =>
        !id ||
        new TextEncoder().encode(id).length >
          realtimeMapPolicy().maximum_key_bytes ||
        !validApplicationInteger("realtime.max_sessions_per_key", n),
    )
  )
    return null;
  return {
    max_session: v.max_session as string,
    max_sessions_per_key: v.max_sessions_per_key as number,
    key_session_limits: Object.fromEntries(entries),
    default_max_output_tokens: v.default_max_output_tokens as number,
  };
}
export function readRealtimePolicyState(
  v: unknown,
): RealtimePolicyState | null {
  if (
    !closed(v, [
      "version",
      "override",
      "effective",
      "sources",
      "restart_required",
      "applies_to",
    ]) ||
    !Number.isSafeInteger(v.version) ||
    (v.version as number) < 0 ||
    v.restart_required !== false ||
    v.applies_to !== "new_sessions" ||
    !closed(v.sources, realtimeFields)
  )
    return null;
  const effective = readRealtimePolicy(v.effective),
    override =
      v.override === null ? null : readRealtimePolicy(v.override, true);
  if (!effective || (v.override !== null && !override)) return null;
  const values = Object.values(v.sources);
  if (
    values.some(
      (x) =>
        x !== null && !["default", "yaml", "console"].includes(x as string),
    ) ||
    (override
      ? values.some((x) => x !== "console")
      : values.includes("console"))
  )
    return null;
  if (
    override &&
    (bootDurationNanoseconds(override.max_session || defaultDuration) !==
      bootDurationNanoseconds(effective.max_session) ||
      (override.max_sessions_per_key || defaultSessions) !==
        effective.max_sessions_per_key ||
      (override.default_max_output_tokens || defaultOutput) !==
        effective.default_max_output_tokens ||
      JSON.stringify(Object.entries(override.key_session_limits).sort()) !==
        JSON.stringify(Object.entries(effective.key_session_limits).sort()))
  )
    return null;
  if (
    !override &&
    ((v.sources.max_session === "default" &&
      bootDurationNanoseconds(effective.max_session) !==
        bootDurationNanoseconds(defaultDuration)) ||
      (v.sources.max_sessions_per_key === "default" &&
        effective.max_sessions_per_key !== defaultSessions) ||
      (v.sources.default_max_output_tokens === "default" &&
        effective.default_max_output_tokens !== defaultOutput) ||
      (v.sources.key_session_limits === "default" &&
        Object.keys(effective.key_session_limits).length !== 0))
  )
    return null;
  return {
    version: v.version as number,
    override,
    effective,
    sources: { ...v.sources } as RealtimeSources,
    restart_required: false,
    applies_to: "new_sessions",
  };
}
export type RealtimeDraft = {
  max_session: string;
  max_sessions_per_key: string;
  default_max_output_tokens: string;
  keys: { id: string; limit: string }[];
};
export function realtimeDraft(p: RealtimePolicy): RealtimeDraft {
  return {
    max_session: p.max_session,
    max_sessions_per_key: String(p.max_sessions_per_key),
    default_max_output_tokens: String(p.default_max_output_tokens),
    keys: Object.entries(p.key_session_limits).map(([id, n]) => ({
      id,
      limit: String(n),
    })),
  };
}
export function parseRealtimeDraft(d: RealtimeDraft): RealtimePolicy | null {
  const decimal = (s: string) =>
    /^(0|[1-9][0-9]*)$/.test(s) ? Number(s) : NaN;
  if (new Set(d.keys.map((x) => x.id)).size !== d.keys.length) return null;
  return readRealtimePolicy(
    {
      max_session: d.max_session,
      max_sessions_per_key: decimal(d.max_sessions_per_key),
      default_max_output_tokens: decimal(d.default_max_output_tokens),
      key_session_limits: Object.fromEntries(
        d.keys.map((x) => [x.id, decimal(x.limit)]),
      ),
    },
    true,
  );
}
