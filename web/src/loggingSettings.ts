import { applicationEnumPolicy } from "./applicationPolicy.ts";
import { matchingParameterCatalog } from "./parameterCatalog.ts";
import type { LoggingBootSetting } from "./api";

// Only the captured main logger threshold. The legacy summary is not evidence
// of successful construction, and JSON format is fixed rather than a setting.
export function readLoggingBootSetting(
  value: unknown,
  catalog?: unknown,
): LoggingBootSetting | null {
  if (!matchingParameterCatalog(catalog)) return null;
  const spec = applicationEnumPolicy("logging.level");
  if (!Array.isArray(value) || value.length !== 1) return null;
  const row = value[0];
  const fields = [
    "key",
    "group",
    "value",
    "default",
    "source",
    "restart_required",
  ];
  if (
    !row ||
    typeof row !== "object" ||
    Array.isArray(row) ||
    Object.keys(row).length !== fields.length ||
    !fields.every((key) => Object.hasOwn(row, key)) ||
    row.key !== "logging.level" ||
    row.group !== "logging" ||
    row.default !== spec.default ||
    row.restart_required !== true
  )
    return null;
  if (!(row.value === null && row.source === null)) {
    if (
      !spec.values.includes(row.value) ||
      (row.source !== "default" && row.source !== "yaml") ||
      (row.source === "default" && row.value !== spec.default)
    )
      return null;
  }
  return {
    key: "logging.level",
    group: "logging",
    value: row.value,
    default: spec.default as LoggingBootSetting["default"],
    source: row.source,
    restart_required: true,
  };
}
