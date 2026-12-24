export class PlaygroundError extends Error {}
export const playgroundLimits = {
  messages: 20,
  promptCharacters: 8000,
  responseBytes: 1 << 20,
  timeoutMS: 120000,
  streamLineCharacters: 65536,
  streamEventCharacters: 131072,
  streamEvents: 4096,
  streamTextCharacters: 65536,
};
export const playgroundFailures: Record<number, string> = {
  401: "The gateway key is invalid, expired or revoked.",
  413: "The request exceeds the gateway input limit.",
  429: "A request limit was reached. Wait before trying again.",
  503: "The gateway or configured provider is temporarily unavailable.",
};
export const unsupportedPlaygroundResponse =
  "The provider returned an unsupported response format.";
export const playgroundStreamTooLarge =
  "The response exceeded the playground display limit. No turn was saved.";

export function reportedCount(value: unknown): number | undefined {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0
    ? value
    : undefined;
}

export function playgroundTraceparent() {
  const bytes = crypto.getRandomValues(new Uint8Array(24));
  const hex = Array.from(bytes, (value) =>
    value.toString(16).padStart(2, "0"),
  ).join("");
  return `00-${hex.slice(0, 32)}-${hex.slice(32)}-01`;
}
