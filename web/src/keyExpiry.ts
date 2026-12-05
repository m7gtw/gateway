import { parameterDefinitions } from "./parameterCatalog.ts";
// Issuance expiry is always an explicit choice. Relative values are resolved
// by the authoritative database clock; the browser never invents a deadline.
export type KeyExpiryDraft = {
  mode: "never" | "duration" | "date";
  duration: string;
  date: string;
};
export type KeyExpiryInput = {
  expires_at?: string | null;
  expires_in?: string | null;
};
export const neverKeyExpiry = (): KeyExpiryDraft => ({
  mode: "never",
  duration: "",
  date: "",
});
export function keyExpiryInput(draft: KeyExpiryDraft): KeyExpiryInput | null {
  if (draft.mode === "never") return { expires_at: null };
  if (draft.mode === "duration") {
    if (
      draft.duration.trim() !== draft.duration ||
      !/^[1-9][0-9]*(s|m|h|d|w)$/.test(draft.duration)
    )
      return null;
    const units: Record<string, bigint> = {
      s: 1n,
      m: 60n,
      h: 3600n,
      d: 86400n,
      w: 604800n,
    };
    const seconds =
      BigInt(draft.duration.slice(0, -1)) * units[draft.duration.slice(-1)];
    const definition = parameterDefinitions("security").find(
      (d) => d.kind === "managed_key_policy",
    );
    if (
      !definition ||
      definition.kind !== "managed_key_policy" ||
      seconds > BigInt(definition.expiry.duration_maximum_seconds)
    )
      return null;
    return { expires_in: draft.duration };
  }
  if (draft.mode !== "date" || !absoluteKeyDate(draft.date)) return null;
  return { expires_at: draft.date };
}
export function absoluteKeyDate(value: string): boolean {
  // Keep caller precision and timezone: converting through Date would round
  // fractional seconds before the server can validate and normalize them.
  if (value.trim() !== value) return false;
  const m =
    /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?(Z|[+-]\d{2}:\d{2})$/.exec(
      value,
    );
  if (
    !m ||
    Number(m[1]) < 1 ||
    Number(m[2]) < 1 ||
    Number(m[2]) > 12 ||
    Number(m[4]) > 23 ||
    Number(m[5]) > 59 ||
    Number(m[6]) > 59
  )
    return false;
  const year = Number(m[1]),
    month = Number(m[2]);
  const days = [
    31,
    year % 4 === 0 && (year % 100 !== 0 || year % 400 === 0) ? 29 : 28,
    31,
    30,
    31,
    30,
    31,
    31,
    30,
    31,
    30,
    31,
  ];
  if (Number(m[3]) < 1 || Number(m[3]) > days[month - 1]) return false;
  if (
    m[8] !== "Z" &&
    (Number(m[8].slice(1, 3)) > 23 || Number(m[8].slice(4)) > 59)
  )
    return false;
  return Number.isFinite(Date.parse(value));
}
