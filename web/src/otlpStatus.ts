const sourceLabels: Record<string, string> = {
  default: "Default",
  yaml: "YAML",
  environment: "Environment",
};

// Only captured boot metadata is presented. A configured destination does not
// report collector availability, and unknown DTO fields never become UI text.
export function otlpStatus(value: unknown): string {
  if (!value || typeof value !== "object" || Array.isArray(value))
    return "Unavailable";
  const signal = value as Record<string, unknown>;
  const keys = ["enabled", "configured", "source", "restart_required"];
  if (
    Object.keys(signal).length !== keys.length ||
    !keys.every((key) => Object.hasOwn(signal, key)) ||
    typeof signal.enabled !== "boolean" ||
    typeof signal.configured !== "boolean" ||
    signal.restart_required !== true
  )
    return "Unavailable";
  if (!signal.enabled)
    return signal.configured === false && signal.source === null
      ? "Disabled"
      : "Unavailable";
  if (!signal.configured)
    return signal.source === null ? "Enabled · Unavailable" : "Unavailable";
  if (
    typeof signal.source !== "string" ||
    !Object.hasOwn(sourceLabels, signal.source)
  )
    return "Unavailable";
  return `Enabled · Configured · ${sourceLabels[signal.source]}`;
}
