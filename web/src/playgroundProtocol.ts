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
export function reportedCount(value: unknown): number | undefined {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0
    ? value
    : undefined;
}
