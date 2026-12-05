import { bootIntegerValue, httpBootSettings } from "./bootSettings.ts";
import { managedDurationNanoseconds as ns } from "./managedPolicy.ts";
export const bootPolicyDurationKeys = [
  "read_timeout",
  "read_header_timeout",
  "idle_timeout",
] as const;
export const bootPolicyKeys = [
  ...bootPolicyDurationKeys,
  "listen_backlog",
] as const;
export type BootPolicyKey = (typeof bootPolicyKeys)[number];
type BootPolicyDurationKey = (typeof bootPolicyDurationKeys)[number];
// listen_backlog 0 selects the compiled default, like an empty duration.
export type BootPolicy = Record<BootPolicyDurationKey, string> & {
  listen_backlog: number;
};
// The editor keeps every field as typed text; only draftBootPolicy turns it
// into the wire policy.
export type BootPolicyDraft = Record<BootPolicyKey, string>;
export type BootPolicySources = Record<
  BootPolicyKey,
  "default" | "yaml" | "console" | "environment"
>;
export type BootPolicyState = {
  version: number;
  process_instance_id: string;
  override: BootPolicy | null;
  desired: BootPolicy | null;
  desired_sources: BootPolicySources | null;
  applied: BootPolicy | null;
  applied_sources: BootPolicySources | null;
  pending_restart: boolean | null;
  restart_required: true;
};
export const bootPolicySpecs = bootPolicyKeys.map((key) => {
  const spec = httpBootSettings.find((p) => p.key === `server.${key}`);
  if (!spec) throw new Error("Missing HTTP boot policy");
  return { ...spec, key };
});
type BootPolicySpec = (typeof bootPolicySpecs)[number];
// One comparable scale per kind: nanoseconds for durations, the integer
// itself for the backlog (a wire number or catalog decimal text).
function comparable(spec: BootPolicySpec, value: unknown): bigint | null {
  if (spec.kind !== "integer") return ns(value);
  const n = typeof value === "number" ? value : bootIntegerValue(value);
  return n !== null && Number.isSafeInteger(n) ? BigInt(n) : null;
}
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
// A raw override may omit listen_backlog: the server omits the default zero,
// and overrides stored before the backlog existed have only the durations.
export function readBootPolicy(v: unknown, raw = false): BootPolicy | null {
  const keys =
    raw && !!v && typeof v === "object" && !Object.hasOwn(v, "listen_backlog")
      ? bootPolicyDurationKeys
      : bootPolicyKeys;
  if (!closed(v, keys)) return null;
  const policy: Record<string, unknown> = {
    ...v,
    listen_backlog: Object.hasOwn(v, "listen_backlog") ? v.listen_backlog : 0,
  };
  for (const spec of bootPolicySpecs) {
    const value = policy[spec.key];
    if (spec.kind === "integer") {
      if (typeof value !== "number" || !Number.isSafeInteger(value))
        return null;
      if (raw && value === 0) continue;
    } else if (raw && value === "") continue;
    const n = comparable(spec, value);
    if (
      n === null ||
      n < comparable(spec, spec.minimum)! ||
      n > comparable(spec, spec.maximum)!
    )
      return null;
  }
  return policy as BootPolicy;
}
// A console override never inherits YAML, so the default backlog and zero
// select the same listener. Both are kept as zero ("" in the editor): a
// stored explicit default would be a fourth field that replicas from before
// the backlog existed cannot parse, breaking their control sync and boot.
const backlogDefault = Number(
  bootPolicySpecs.find((p) => p.key === "listen_backlog")!.default,
);
export function bootPolicyDraft(policy: BootPolicy): BootPolicyDraft {
  return {
    read_timeout: policy.read_timeout,
    read_header_timeout: policy.read_header_timeout,
    idle_timeout: policy.idle_timeout,
    listen_backlog:
      policy.listen_backlog === 0 || policy.listen_backlog === backlogDefault
        ? ""
        : String(policy.listen_backlog),
  };
}
// Empty backlog text selects the default; any other text must be canonical
// decimal digits, so "1e3" or " 300" never reaches the server as a number.
export function draftBootPolicy(draft: BootPolicyDraft): BootPolicy | null {
  const backlog =
    draft.listen_backlog === "" ? 0 : bootIntegerValue(draft.listen_backlog);
  if (backlog === null) return null;
  return readBootPolicy(
    {
      ...draft,
      listen_backlog: backlog === backlogDefault ? 0 : backlog,
    },
    true,
  );
}
// The PUT body omits a default backlog, so the request has the three-field
// shape that a replica from before the backlog also accepts.
export function bootPolicyBody(
  policy: BootPolicy,
): Omit<BootPolicy, "listen_backlog"> & { listen_backlog?: number } {
  const { listen_backlog, ...durations } = policy;
  return listen_backlog === 0 ? durations : policy;
}
function readSources(v: unknown): BootPolicySources | null {
  if (
    !closed(v, bootPolicyKeys) ||
    bootPolicyKeys.some(
      (k) =>
        !["default", "yaml", "console", "environment"].includes(v[k] as string),
    ) ||
    v.read_header_timeout === "environment" ||
    v.idle_timeout === "environment" ||
    v.listen_backlog === "environment"
  )
    return null;
  return { ...v } as BootPolicySources;
}
export function readBootPolicyState(v: unknown): BootPolicyState | null {
  if (
    !closed(v, [
      "version",
      "process_instance_id",
      "override",
      "desired",
      "desired_sources",
      "applied",
      "applied_sources",
      "pending_restart",
      "restart_required",
    ]) ||
    !Number.isSafeInteger(v.version) ||
    (v.version as number) < 0 ||
    typeof v.process_instance_id !== "string" ||
    !/^[a-f0-9]{32}$/.test(v.process_instance_id) ||
    v.restart_required !== true
  )
    return null;
  const override =
    v.override === null ? null : readBootPolicy(v.override, true);
  if (v.override !== null && !override) return null;
  const unknown = [
    v.desired,
    v.desired_sources,
    v.applied,
    v.applied_sources,
    v.pending_restart,
  ];
  if (unknown.every((x) => x === null))
    return {
      version: v.version as number,
      process_instance_id: v.process_instance_id,
      override,
      desired: null,
      desired_sources: null,
      applied: null,
      applied_sources: null,
      pending_restart: null,
      restart_required: true,
    };
  const desired = readBootPolicy(v.desired),
    applied = readBootPolicy(v.applied),
    ds = readSources(v.desired_sources),
    as = readSources(v.applied_sources);
  if (
    !desired ||
    !applied ||
    !ds ||
    !as ||
    typeof v.pending_restart !== "boolean"
  )
    return null;
  for (const spec of bootPolicySpecs) {
    const k = spec.key,
      fallback = comparable(spec, spec.default);
    if (
      (ds[k] === "default" && comparable(spec, desired[k]) !== fallback) ||
      (as[k] === "default" && comparable(spec, applied[k]) !== fallback)
    )
      return null;
    if (override) {
      const chosen = override[k] || spec.default;
      if (
        ds[k] !== "environment" &&
        (ds[k] !== "console" ||
          comparable(spec, desired[k]) !== comparable(spec, chosen))
      )
        return null;
    } else if (ds[k] === "console") return null;
  }
  const pending = bootPolicySpecs.some(
    (spec) =>
      comparable(spec, desired[spec.key]) !==
        comparable(spec, applied[spec.key]) || ds[spec.key] !== as[spec.key],
  );
  if (pending !== v.pending_restart) return null;
  return {
    version: v.version as number,
    process_instance_id: v.process_instance_id,
    override,
    desired,
    desired_sources: ds,
    applied,
    applied_sources: as,
    pending_restart: pending,
    restart_required: true,
  };
}
