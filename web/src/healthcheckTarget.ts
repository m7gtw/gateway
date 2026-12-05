// Startup provenance is not the outcome or destination of any probe. Only
// reviewed selection/source pairs become text; private or future DTO fields
// never reach the view, including when the known fields are otherwise valid.
export function healthcheckTargetStatus(value: unknown): string {
  if (!value || typeof value !== "object" || Array.isArray(value))
    return "Unavailable";
  const target = value as Record<string, unknown>;
  const fields = ["selection", "source", "restart_required"];
  if (
    Object.keys(target).length !== fields.length ||
    !fields.every((key) => Object.hasOwn(target, key)) ||
    target.restart_required !== true
  )
    return "Unavailable";
  if (target.selection === "configured") {
    if (target.source === "yaml") return "Configured · YAML";
    if (target.source === "environment") return "Configured · Environment";
  }
  if (target.selection === "derived" && target.source === "derived")
    return "Derived from listen";
  return "Unavailable";
}
