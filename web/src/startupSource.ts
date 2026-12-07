// Where a startup setting's value in effect came from. Only the reviewed
// sources become text; anything else, a future source included, reads
// "Unavailable" instead of being shown raw.
export function startupSource(source: unknown): string {
  if (source === "yaml") return "YAML";
  if (source === "environment") return "Environment";
  return "Unavailable";
}
