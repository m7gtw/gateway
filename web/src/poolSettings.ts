import type { PoolBootSetting } from "./api";

import {
  parameterDefinitions,
  matchingParameterCatalog,
  type IntegerParameterDefinition,
} from "./parameterCatalog.ts";

const poolKeys = [
  "network.max_connections_per_host",
  "storage.database.max_connections",
  "storage.database.min_connections",
] as const;
const definitions = [
  ...parameterDefinitions("network"),
  ...parameterDefinitions("database"),
];
export const poolBootDefinitions = Object.freeze(
  poolKeys.map((key) => {
    const d = definitions.find(
      (value) => value.key === key,
    ) as IntegerParameterDefinition;
    return Object.freeze({ ...d, sources: Object.freeze([...d.sources]) });
  }),
);
const specs = poolBootDefinitions;

// Captured connection ceilings, not live usage or a generic configuration view.
export function readPoolBootSettings(
  value: unknown,
  catalog?: unknown,
): PoolBootSetting[] | null {
  if (!matchingParameterCatalog(catalog)) return null;
  if (!Array.isArray(value) || value.length !== specs.length) return null;
  const fields = [
    "key",
    "group",
    "value",
    "default",
    "source",
    "restart_required",
  ];
  const rows: PoolBootSetting[] = [];
  for (const spec of specs) {
    const matches = value.filter(
      (row) =>
        row &&
        typeof row === "object" &&
        !Array.isArray(row) &&
        row.key === spec.key,
    );
    if (matches.length !== 1) return null;
    const row = matches[0];
    if (
      Object.keys(row).length !== fields.length ||
      !fields.every((field) => Object.hasOwn(row, field)) ||
      row.group !== spec.group ||
      row.default !== spec.default ||
      row.restart_required !== true
    )
      return null;
    if (!(row.value === null && row.source === null)) {
      if (
        (row.source !== "default" && row.source !== "yaml") ||
        typeof row.value !== "string" ||
        !/^(?:0|[1-9]\d{0,4})$/.test(row.value)
      )
        return null;
      const number = Number(row.value);
      if (
        number < Number(spec.minimum) ||
        number > Number(spec.maximum) ||
        (row.source === "default" && row.value !== spec.default)
      )
        return null;
    }
    rows.push({
      key: spec.key as PoolBootSetting["key"],
      group: spec.group as PoolBootSetting["group"],
      value: row.value,
      default: spec.default,
      source: row.source,
      restart_required: true,
    });
  }
  if (
    rows[1].value !== null &&
    rows[2].value !== null &&
    Number(rows[2].value) > Number(rows[1].value)
  )
    return null;
  return rows;
}
