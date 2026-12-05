import { applicationEnumPolicy } from "./applicationPolicy.ts";

export type LogLevel = "info" | "warn" | "error";
export type LoggingSource = "default" | "yaml" | "console" | null;
export type LoggingControlState = {
  version: number;
  override: LogLevel | null;
  effective: { level: LogLevel; source: LoggingSource };
  applied: { level: LogLevel | null; source: LoggingSource };
  restart_required: false;
};

export const loggingLevels = applicationEnumPolicy("logging.level")
  .values as readonly LogLevel[];

function object(
  value: unknown,
  keys: string[],
): value is Record<string, unknown> {
  return (
    !!value &&
    typeof value === "object" &&
    !Array.isArray(value) &&
    Object.keys(value).length === keys.length &&
    keys.every((key) => Object.hasOwn(value, key))
  );
}
const level = (value: unknown): value is LogLevel =>
  typeof value === "string" && loggingLevels.includes(value as LogLevel);
const source = (value: unknown): value is LoggingSource =>
  value === null || ["default", "yaml", "console"].includes(value as string);

// Read only this closed, non-private contract; never echo an unknown response.
export function readLoggingControl(value: unknown): LoggingControlState | null {
  if (
    !object(value, [
      "version",
      "override",
      "effective",
      "applied",
      "restart_required",
    ]) ||
    !Number.isSafeInteger(value.version) ||
    (value.version as number) < 0 ||
    value.restart_required !== false ||
    !(value.override === null || level(value.override)) ||
    !object(value.effective, ["level", "source"]) ||
    !object(value.applied, ["level", "source"])
  )
    return null;
  const effective = value.effective,
    applied = value.applied;
  if (
    !level(effective.level) ||
    !source(effective.source) ||
    (effective.source === "default" && effective.level !== "info") ||
    (value.override === null
      ? effective.source === "console"
      : effective.source !== "console" || effective.level !== value.override) ||
    !(
      (applied.level === null && applied.source === null) ||
      (level(applied.level) &&
        effective.source !== null &&
        applied.level === effective.level &&
        applied.source === effective.source)
    )
  )
    return null;
  return {
    version: value.version as number,
    override: value.override as LogLevel | null,
    effective: { level: effective.level, source: effective.source },
    applied: {
      level: applied.level as LogLevel | null,
      source: applied.source as LoggingSource,
    },
    restart_required: false,
  };
}
