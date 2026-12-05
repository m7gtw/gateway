import {
  parameterDefinitions,
  matchingParameterCatalog,
  type AdmissionParameterDefinition,
} from "./parameterCatalog.ts";
const keys = [
  "max_inflight_requests",
  "max_buffered_request_mib",
  "max_relay_streams",
  "max_relay_buffer_mib",
  "admission_memory_percent",
  "stream_reservation_kib",
] as const;
type Key = (typeof keys)[number];
const specs = parameterDefinitions("network").filter(
  (d): d is AdmissionParameterDefinition => d.kind === "admission_integer",
);
export type AdmissionSettings = Record<Key, number | null> & {
  sources: Partial<Record<Key, "default" | "yaml" | "derived">>;
};
// Only six existing applied summary fields; input-zero policy descriptors do
// not turn a derived zero relay room into an invalid positive raw input.
export function readAdmissionSettings(
  value: unknown,
  catalog?: unknown,
): AdmissionSettings {
  const out = { sources: {} } as AdmissionSettings;
  for (const key of keys) out[key] = null;
  if (
    !matchingParameterCatalog(catalog) ||
    !value ||
    typeof value !== "object" ||
    Array.isArray(value)
  )
    return out;
  const input = value as Record<string, unknown>;
  const sources = input.admission_sources;
  const sourceMap =
    sources && typeof sources === "object" && !Array.isArray(sources)
      ? (sources as Record<string, unknown>)
      : {};
  for (const key of keys) {
    const d = specs.find((d) => d.key === "network." + key)!;
    const n = input[key];
    const minimum =
      key === "max_relay_streams" ? 0 : Number(d.minimum_positive);
    if (
      typeof n !== "number" ||
      !Number.isSafeInteger(n) ||
      n < minimum ||
      n > Number(d.maximum)
    )
      continue;
    const source = sourceMap[key];
    if (key === "max_relay_streams" && n === 0 && source !== "derived")
      continue;
    out[key] = n;
    if (
      source === "default" ||
      source === "yaml" ||
      ((key === "max_buffered_request_mib" ||
        key === "max_relay_streams" ||
        key === "max_relay_buffer_mib") &&
        source === "derived")
    )
      out.sources[key] = source;
  }
  return out;
}
