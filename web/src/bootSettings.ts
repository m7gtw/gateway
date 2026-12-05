import type { HTTPBootSetting } from "./api";
import {
  parameterDefinitions,
  matchingParameterCatalog,
} from "./parameterCatalog.ts";

const labels = {
  "server.read_timeout": "Request read timeout",
  "server.read_header_timeout": "Header read timeout",
  "server.idle_timeout": "Connection idle timeout",
  "server.listen_backlog": "Listen backlog (Windows accept queue)",
} as const;
export const httpBootSettings = Object.freeze(
  parameterDefinitions("server")
    .map((spec) => ({
      ...spec,
      sources: Object.freeze([...spec.sources]),
      key: spec.key as HTTPBootSetting["key"],
      label: labels[spec.key as HTTPBootSetting["key"]],
    }))
    .map((spec) => Object.freeze(spec)),
);

const units: Record<string, bigint> = {
  h: 3_600_000_000_000n,
  m: 60_000_000_000n,
  s: 1_000_000_000n,
  ms: 1_000_000n,
  us: 1_000n,
  µs: 1_000n,
  μs: 1_000n,
  ns: 1n,
};

// Parse positive Go duration components without floating-point boundary drift.
// The API emits normalized durations; raw strings are never used as labels.
function duration(value: unknown): bigint | null {
  if (typeof value !== "string" || value.length > 80) return null;
  let total = 0n;
  let position = /^[+-]/.test(value) ? 1 : 0;
  const sign = value.startsWith("-") ? -1n : 1n;
  const components = value.slice(position);
  let consumed = 0;
  for (const match of components.matchAll(
    /(\d+(?:\.\d*)?|\.\d+)(h|ms|m|s|us|µs|μs|ns)/g,
  )) {
    if (match.index !== consumed) return null;
    const unit = units[match[2]];
    const [whole, fraction] = match[1].split(".");
    total += BigInt(whole || "0") * unit;
    if (fraction)
      total += (BigInt(fraction) * unit) / 10n ** BigInt(fraction.length);
    consumed += match[0].length;
  }
  position += consumed;
  return position === value.length && consumed > 0 ? total * sign : null;
}

export { duration as bootDurationNanoseconds };

// Integer rows are canonical decimal text without sign, padding or exponent,
// so a spelling difference can never pass as an equal bound.
function integer(value: unknown): number | null {
  return typeof value === "string" && /^(0|[1-9][0-9]{0,8})$/.test(value)
    ? Number(value)
    : null;
}
export { integer as bootIntegerValue };

// Reject the complete snapshot when a row is missing, unknown or inconsistent.
// This allowlist is intentionally limited to the four consumed HTTP settings.
export function readHTTPBootSettings(
  value: unknown,
  catalog?: unknown,
): HTTPBootSetting[] | null {
  if (!matchingParameterCatalog(catalog)) return null;
  if (!Array.isArray(value) || value.length !== httpBootSettings.length)
    return null;
  const rows: HTTPBootSetting[] = [];
  const fields = [
    "key",
    "group",
    "value",
    "default",
    "source",
    "restart_required",
  ];
  for (const spec of httpBootSettings) {
    const matches = value.filter(
      (row) =>
        row &&
        typeof row === "object" &&
        !Array.isArray(row) &&
        row.key === spec.key,
    );
    if (matches.length !== 1) return null;
    const row = matches[0] as Record<string, unknown>;
    const parse = spec.kind === "integer" ? integer : duration;
    if (
      Object.keys(row).length !== fields.length ||
      !fields.every((key) => Object.hasOwn(row, key)) ||
      row.group !== "server" ||
      parse(row.default) === null ||
      parse(row.default) !== parse(spec.default) ||
      row.restart_required !== true
    )
      return null;
    if (row.value === null && row.source === null) {
      rows.push({
        key: spec.key,
        group: "server",
        value: null,
        default: spec.default,
        source: null,
        restart_required: true,
      });
      continue;
    }
    if (
      row.source !== "default" &&
      row.source !== "yaml" &&
      row.source !== "environment"
    )
      return null;
    if (
      !spec.sources.includes(row.source as "default" | "yaml" | "environment")
    )
      return null;
    const parsed = parse(row.value);
    if (
      parsed === null ||
      parsed < parse(spec.minimum)! ||
      parsed > parse(spec.maximum)! ||
      (row.source === "default" && parsed !== parse(spec.default))
    )
      return null;
    rows.push({
      key: spec.key,
      group: "server",
      value: row.value as string,
      default: spec.default,
      source: row.source,
      restart_required: true,
    });
  }
  return rows;
}
