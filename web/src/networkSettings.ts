import type { NetworkBootSetting } from "./api";
import { bootDurationNanoseconds } from "./bootSettings.ts";
import {
  parameterDefinitions,
  matchingParameterCatalog,
  type ParameterDefinition,
} from "./parameterCatalog.ts";

const presentation = {
  "network.request_timeout": {
    label: "Default operation timeout",
    policy: true,
  },
  "network.response_header_timeout": {
    label: "Response header timeout",
    policy: false,
  },
  "network.connect_timeout": { label: "TCP connect timeout", policy: false },
  "network.tls_handshake_timeout": {
    label: "TLS handshake timeout",
    policy: false,
  },
  "network.idle_connection_timeout": {
    label: "Idle connection timeout",
    policy: false,
  },
  "network.max_idle_connections": {
    label: "Total idle connections",
    policy: false,
  },
  "network.max_idle_connections_per_host": {
    label: "Idle connections per host",
    policy: false,
  },
  "network.force_ipv4": { label: "IPv4 TCP first hop", policy: false },
  "network.inflight_wait": { label: "Admission wait", policy: true },
} as const;
export const networkBootSettings = Object.freeze(
  parameterDefinitions("network")
    .filter(
      (
        spec,
      ): spec is Extract<
        ParameterDefinition,
        { kind: "duration" | "integer" | "boolean" }
      > =>
        Object.hasOwn(presentation, spec.key) &&
        (spec.kind === "duration" ||
          spec.kind === "integer" ||
          spec.kind === "boolean"),
    )
    .map((spec) =>
      Object.freeze({
        ...spec,
        sources: Object.freeze([...spec.sources]),
        key: spec.key as NetworkBootSetting["key"],
        ...presentation[spec.key as NetworkBootSetting["key"]],
      }),
    ),
);

// Nine existing startup values only; failed/unknown snapshots never echo data
// or infer trustworthy construction from the older compatibility summary.
export function readNetworkBootSettings(
  value: unknown,
  catalog?: unknown,
): NetworkBootSetting[] | null {
  if (!matchingParameterCatalog(catalog)) return null;
  if (!Array.isArray(value) || value.length !== networkBootSettings.length)
    return null;
  const fields = [
    "key",
    "group",
    "value",
    "default",
    "source",
    "restart_required",
  ];
  const rows: NetworkBootSetting[] = [];
  for (const spec of networkBootSettings) {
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
      row.group !== "network" ||
      row.restart_required !== true
    )
      return null;
    const sameDefault =
      spec.kind === "duration"
        ? bootDurationNanoseconds(row.default) ===
          bootDurationNanoseconds(spec.default)
        : row.default === String(spec.default);
    if (!sameDefault) return null;
    if (!(row.value === null && row.source === null)) {
      if (
        !spec.sources.includes(row.source as "default" | "yaml") ||
        typeof row.value !== "string"
      )
        return null;
      if (spec.kind === "duration") {
        const ns = bootDurationNanoseconds(row.value);
        if (
          ns === null ||
          ns < bootDurationNanoseconds(spec.minimum)! ||
          ns > bootDurationNanoseconds(spec.maximum)! ||
          (row.source === "default" &&
            ns !== bootDurationNanoseconds(spec.default))
        )
          return null;
      } else if (spec.kind === "integer") {
        if (
          row.value.length > spec.maximum.length ||
          !/^[1-9]\d*$/.test(row.value) ||
          BigInt(row.value) < BigInt(spec.minimum) ||
          BigInt(row.value) > BigInt(spec.maximum) ||
          (row.source === "default" && row.value !== String(spec.default))
        )
          return null;
      } else if (
        (row.value !== "false" && row.value !== "true") ||
        (row.source === "default" && row.value !== String(spec.default))
      )
        return null;
    }
    rows.push({
      key: spec.key,
      group: "network",
      value: row.value,
      default: String(spec.default),
      source: row.source,
      restart_required: true,
    });
  }
  if (
    rows[5].value !== null &&
    rows[6].value !== null &&
    Number(rows[6].value) > Number(rows[5].value)
  )
    return null;
  return rows;
}
