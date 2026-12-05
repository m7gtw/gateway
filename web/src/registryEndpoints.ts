const endpointPattern = /^\/[A-Za-z0-9/_{}.~:-]+$/;
export const validPublishedEndpoint = (value: string) =>
  new TextEncoder().encode(value).length <= 2048 &&
  endpointPattern.test(value) &&
  !value.includes("//") &&
  !value.split("/").some((segment) => segment === ".." || segment === ".");
export function readPublishedEndpoints(value: unknown): string[] {
  if (value === undefined) return [];
  if (
    !Array.isArray(value) ||
    value.some(
      (path) => typeof path !== "string" || !validPublishedEndpoint(path),
    ) ||
    new Set(value).size !== value.length
  )
    throw new Error("Invalid published model endpoint paths.");
  return [...value] as string[];
}
