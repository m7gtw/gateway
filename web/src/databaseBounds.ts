import { bootDurationNanoseconds } from "./bootSettings.ts";

// The database settings of GET /database-settings: the three step bounds
// (editable, saved now and applied at the next restart) and the pool's
// lock_timeout and connection shares (read-only). The reader refuses the
// whole response when a row is missing, unknown or inconsistent.

export const databaseBoundKeys = [
  "admission_timeout",
  "admin_timeout",
  "background_timeout",
] as const;
export type DatabaseBoundKey = (typeof databaseBoundKeys)[number];

export const databaseSettingLabels: Record<string, string> = {
  admission_timeout: "Request admission timeout",
  admin_timeout: "Console and admin API step timeout",
  background_timeout: "Background job step timeout",
  lock_timeout: "Lock wait timeout (database side)",
  admission_reserved_connections: "Connections reserved for admission",
  admin_max_connections: "Most connections for console steps",
  background_max_connections: "Most connections for background steps",
};
const settingOrder = Object.keys(databaseSettingLabels);
const sources = ["default", "derived", "yaml", "console", "connection"];

export type DatabaseSettingRow = {
  name: string;
  label: string;
  kind: "duration" | "integer";
  value: string;
  source: string;
  default: string;
  minimum: string;
  maximum: string;
  yaml: string | null;
  desired: string;
  desired_source: string;
  editable: boolean;
  derived_from: string | null;
};
export type DatabaseBoundWarning = {
  check: string;
  setting: string;
  value: string;
  bound: string;
  bound_value: string;
};
export type DatabaseBounds = Record<DatabaseBoundKey, string>;
export type DatabaseSettingsState = {
  version: number;
  process_instance_id: string;
  manageable: boolean;
  override: DatabaseBounds | null;
  settings: DatabaseSettingRow[];
  warnings: DatabaseBoundWarning[];
  desired_warnings: DatabaseBoundWarning[];
  pending_restart: boolean;
};

function object(value: unknown): value is Record<string, unknown> {
  return !!value && typeof value === "object" && !Array.isArray(value);
}

function bounds(value: unknown): DatabaseBounds | null {
  if (!object(value)) return null;
  const out = {} as DatabaseBounds;
  for (const key of databaseBoundKeys) {
    const raw = value[key];
    if (typeof raw !== "string" || !validBound(raw)) return null;
    out[key] = raw;
  }
  return out;
}

function warnings(value: unknown): DatabaseBoundWarning[] | null {
  if (!Array.isArray(value)) return null;
  const out: DatabaseBoundWarning[] = [];
  for (const w of value) {
    if (
      !object(w) ||
      ["check", "setting", "value", "bound", "bound_value"].some(
        (k) => typeof w[k] !== "string",
      )
    )
      return null;
    out.push({
      check: w.check as string,
      setting: w.setting as string,
      value: w.value as string,
      bound: w.bound as string,
      bound_value: w.bound_value as string,
    });
  }
  return out;
}

export function readDatabaseSettings(
  value: unknown,
): DatabaseSettingsState | null {
  if (
    !object(value) ||
    !Number.isSafeInteger(value.version) ||
    (value.version as number) < 0 ||
    typeof value.process_instance_id !== "string" ||
    typeof value.manageable !== "boolean" ||
    typeof value.pending_restart !== "boolean" ||
    value.restart_required !== true ||
    !Array.isArray(value.settings) ||
    value.settings.length !== settingOrder.length
  )
    return null;
  const override = value.override === null ? null : bounds(value.override);
  if (value.override !== null && !override) return null;
  const now = warnings(value.warnings),
    next = warnings(value.desired_warnings);
  if (!now || !next) return null;
  const rows: DatabaseSettingRow[] = [];
  for (const [i, row] of value.settings.entries()) {
    if (!object(row)) return null;
    const name = settingOrder[i];
    const editable = (databaseBoundKeys as readonly string[]).includes(name);
    if (
      row.key !== `storage.database.${name}` ||
      (row.kind !== "duration" && row.kind !== "integer") ||
      row.editable !== editable ||
      row.reload_to_apply !== true ||
      ["value", "default", "minimum", "maximum", "desired"].some(
        (k) => typeof row[k] !== "string",
      ) ||
      !sources.includes(row.source as string) ||
      !sources.includes(row.desired_source as string) ||
      !(row.yaml === null || typeof row.yaml === "string") ||
      !(row.derived_from === null || typeof row.derived_from === "string")
    )
      return null;
    rows.push({
      name,
      label: databaseSettingLabels[name],
      kind: row.kind,
      value: row.value as string,
      source: row.source as string,
      default: row.default as string,
      minimum: row.minimum as string,
      maximum: row.maximum as string,
      yaml: row.yaml as string | null,
      desired: row.desired as string,
      desired_source: row.desired_source as string,
      editable,
      derived_from: row.derived_from as string | null,
    });
  }
  return {
    version: value.version as number,
    process_instance_id: value.process_instance_id,
    manageable: value.manageable,
    override,
    settings: rows,
    warnings: now,
    desired_warnings: next,
    pending_restart: value.pending_restart,
  };
}

const minimum = bootDurationNanoseconds("250ms")!,
  maximum = bootDurationNanoseconds("30s")!;

// A step bound is a Go duration from 250ms to 30s, the server's range.
export function validBound(raw: string): boolean {
  const ns = bootDurationNanoseconds(raw.trim());
  return ns !== null && ns >= minimum && ns <= maximum;
}

// The PUT body: the three bounds together, under the version read.
export function databaseBoundsBody(
  version: number,
  draft: DatabaseBounds,
): string | null {
  if (!databaseBoundKeys.every((key) => validBound(draft[key]))) return null;
  const { admission_timeout, admin_timeout, background_timeout } = draft;
  return JSON.stringify({
    version,
    database: {
      admission_timeout: admission_timeout.trim(),
      admin_timeout: admin_timeout.trim(),
      background_timeout: background_timeout.trim(),
    },
  });
}

// The draft starts from what the next restart applies.
export function databaseBoundsDraft(
  state: DatabaseSettingsState,
): DatabaseBounds {
  const desired = (name: string) =>
    state.settings.find((row) => row.name === name)!.desired;
  return {
    admission_timeout: desired("admission_timeout"),
    admin_timeout: desired("admin_timeout"),
    background_timeout: desired("background_timeout"),
  };
}

// Saving writes all three bounds: an admin_timeout the next restart would
// derive from admission_timeout is then saved as the value shown, and stops
// following admission_timeout. The panel says so before the save.
export function savePinsDerivedAdmin(state: DatabaseSettingsState): boolean {
  return (
    state.settings.find((row) => row.name === "admin_timeout")
      ?.desired_source === "derived"
  );
}

// A source in words: a derived value names what it was derived from.
export function describeSource(
  row: DatabaseSettingRow,
  source: string,
): string {
  return source === "derived" && row.derived_from
    ? `derived from ${row.derived_from.replace(/^storage\.database\./, "")}`
    : source;
}

// A warning in words: only key names and values, as the server sent them.
export function describeWarning(w: DatabaseBoundWarning): string {
  const key = (k: string) => k.replace(/^storage\.database\./, "");
  return `${key(w.setting)} ${w.value} against ${key(w.bound)} ${w.bound_value} (${w.check.replaceAll("_", " ")})`;
}
