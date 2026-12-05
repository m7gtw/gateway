import {
  validApplicationInteger,
  applicationIntegerPolicy,
} from "./applicationPolicy.ts";
export const destinationTypes = [
  "s3",
  "gcs",
  "azure_blob",
  "langfuse",
  "datadog",
  "http",
] as const;
export type DestinationRow = {
  id: string;
  template_id: string;
  flush_seconds: number;
  max_batch: number;
  prefix: string;
  service: string;
};
export type DestinationTemplate = {
  id: string;
  type: (typeof destinationTypes)[number];
  target: string;
};
export type DestinationPolicyState = {
  version: number;
  override: DestinationRow[] | null;
  effective: DestinationRow[];
  templates: DestinationTemplate[];
  source: "yaml" | "console";
  restart_required: false;
  applies_to: "new_completions";
  trust_requires_restart: true;
};
const id = (v: unknown): v is string =>
  typeof v === "string" && /^[a-z][a-z0-9_-]{0,63}$/.test(v);
function closed(v: unknown, keys: string[]): v is Record<string, unknown> {
  return (
    !!v &&
    typeof v === "object" &&
    !Array.isArray(v) &&
    Object.keys(v).length === keys.length &&
    keys.every((k) => Object.hasOwn(v, k))
  );
}
export function readDestinationRows(
  v: unknown,
  templates: DestinationTemplate[],
  raw = false,
  legacyService = false,
): DestinationRow[] | null {
  if (!Array.isArray(v) || v.length > 10) return null;
  const seen = new Set<string>(),
    known = new Set(templates.map((t) => t.id)),
    // The log_destinations rows of the policy, in the YAML block's name.
    log_destinations: DestinationRow[] = [];
  for (const row of v) {
    if (
      !closed(row, [
        "id",
        "template_id",
        "flush_seconds",
        "max_batch",
        "prefix",
        "service",
      ]) ||
      !id(row.id) ||
      seen.has(row.id) ||
      !id(row.template_id) ||
      !known.has(row.template_id) ||
      !validApplicationInteger(
        "log_destinations[].flush_seconds",
        row.flush_seconds,
        raw,
      ) ||
      !validApplicationInteger(
        "log_destinations[].max_batch",
        row.max_batch,
        raw,
      ) ||
      typeof row.prefix !== "string" ||
      !/^[A-Za-z0-9._/-]{0,200}$/.test(row.prefix) ||
      row.prefix.includes("..") ||
      row.prefix.startsWith("/") ||
      typeof row.service !== "string" ||
      (!legacyService && new TextEncoder().encode(row.service).length > 256)
    )
      return null;
    seen.add(row.id);
    log_destinations.push({
      id: row.id,
      template_id: row.template_id,
      flush_seconds: row.flush_seconds,
      max_batch: row.max_batch,
      prefix: row.prefix,
      service: row.service,
    } as DestinationRow);
  }
  return log_destinations;
}
function safeTarget(v: unknown, type: string): v is string {
  if (typeof v !== "string" || !v) return false;
  if (type === "datadog" && !v.includes("://"))
    return /^(?:[a-z0-9-]+\.)*datadoghq\.(?:com|eu)$|^ddog-gov\.com$/.test(v);
  try {
    const u = new URL(v);
    return (
      ["s3:", "gs:", "https:", "http:"].includes(u.protocol) &&
      !!u.host &&
      !u.username &&
      !u.password &&
      !u.search &&
      !u.hash
    );
  } catch {
    return false;
  }
}
export function readDestinationPolicyState(
  v: unknown,
): DestinationPolicyState | null {
  if (
    !closed(v, [
      "version",
      "override",
      "effective",
      "templates",
      "source",
      "restart_required",
      "applies_to",
      "trust_requires_restart",
    ]) ||
    !Number.isSafeInteger(v.version) ||
    (v.version as number) < 0 ||
    v.restart_required !== false ||
    v.trust_requires_restart !== true ||
    v.applies_to !== "new_completions" ||
    !Array.isArray(v.templates) ||
    v.templates.length > 10 ||
    !["yaml", "console"].includes(v.source as string)
  )
    return null;
  const templates: DestinationTemplate[] = [],
    seen = new Set<string>();
  for (const t of v.templates) {
    if (
      !closed(t, ["id", "type", "target"]) ||
      !id(t.id) ||
      seen.has(t.id) ||
      !destinationTypes.includes(t.type as DestinationTemplate["type"]) ||
      !safeTarget(t.target, t.type as string)
    )
      return null;
    seen.add(t.id);
    templates.push({ ...t } as DestinationTemplate);
  }
  const effective = readDestinationRows(
      v.effective,
      templates,
      false,
      v.source === "yaml" && v.override === null,
    ),
    override =
      v.override === null
        ? null
        : readDestinationRows(v.override, templates, true);
  if (
    !effective ||
    (v.override !== null && !override) ||
    (v.override === null ? v.source !== "yaml" : v.source !== "console")
  )
    return null;
  if (override) {
    const normalize = (r: DestinationRow) => ({
      ...r,
      flush_seconds:
        r.flush_seconds ||
        Number(
          applicationIntegerPolicy("log_destinations[].flush_seconds").default,
        ),
      max_batch:
        r.max_batch ||
        Number(
          applicationIntegerPolicy("log_destinations[].max_batch").default,
        ),
    });
    if (JSON.stringify(override.map(normalize)) !== JSON.stringify(effective))
      return null;
  }
  return {
    version: v.version as number,
    override,
    effective,
    templates,
    source: v.source as "yaml" | "console",
    restart_required: false,
    applies_to: "new_completions",
    trust_requires_restart: true,
  };
}
export type DestinationDraftRow = Omit<
  DestinationRow,
  "flush_seconds" | "max_batch"
> & { flush_seconds: string; max_batch: string };
export function destinationDraft(
  rows: DestinationRow[],
): DestinationDraftRow[] {
  return rows.map((r) => ({
    ...r,
    flush_seconds: String(r.flush_seconds),
    max_batch: String(r.max_batch),
  }));
}
export function parseDestinationDraft(
  rows: DestinationDraftRow[],
  templates: DestinationTemplate[],
): DestinationRow[] | null {
  const decimal = (s: string) =>
    /^(0|[1-9][0-9]*)$/.test(s) ? Number(s) : NaN;
  return readDestinationRows(
    rows.map((r) => ({
      ...r,
      flush_seconds: decimal(r.flush_seconds),
      max_batch: decimal(r.max_batch),
    })),
    templates,
    true,
  );
}
