import {
  parameterDefinitions,
  type ManagedDurationParameterDefinition,
  type ManagedIntegerParameterDefinition,
} from "./parameterCatalog.ts";

export const managedDefinitions = Object.freeze(
  (["stream_clocks", "routing", "resilience"] as const)
    .flatMap((g) => parameterDefinitions(g))
    .filter(
      (
        d,
      ): d is
        | ManagedDurationParameterDefinition
        | ManagedIntegerParameterDefinition =>
        d.kind === "managed_duration" || d.kind === "managed_integer",
    )
    .map((d) =>
      Object.freeze({ ...d, sources: Object.freeze([...d.sources]) }),
    ),
);
export function managedPolicy(key: string) {
  const definition = managedDefinitions.find((d) => d.key === key);
  if (!definition) throw new Error("Unknown managed policy");
  return definition;
}
export function managedPreset(key: string): string {
  const value = managedPolicy(key).creation_preset;
  if (value === null) throw new Error("Policy has no creation preset");
  return value;
}
export function managedRange(key: string): string {
  const d = managedPolicy(key);
  return `${d.minimum}–${d.maximum}`;
}

const units: Record<string, bigint> = {
  ns: 1n,
  us: 1000n,
  µs: 1000n,
  μs: 1000n,
  ms: 1000000n,
  s: 1000000000n,
  m: 60000000000n,
  h: 3600000000000n,
};
const limit = 1n << 63n;
// Go time.ParseDuration's component grammar and int64/fraction arithmetic.
// Unlike normalized boot observations, raw managed policy has no global text cap.
export function managedDurationNanoseconds(value: unknown): bigint | null {
  if (typeof value !== "string") return null;
  const negative = value.startsWith("-");
  const text = /^[+-]/.test(value) ? value.slice(1) : value;
  if (text === "0") return 0n;
  if (!text) return null;
  let total = 0n,
    consumed = 0;
  for (const match of text.matchAll(
    /(\d+(?:\.\d*)?|\.\d+)(h|ms|m|s|us|µs|μs|ns)/gy,
  )) {
    if (match.index !== consumed) return null;
    const [whole, fraction = ""] = match[1].split(".");
    let integer = 0n;
    for (const digit of whole || "") {
      integer = integer * 10n + BigInt(digit);
      if (integer > limit) return null;
    }
    const unit = units[match[2]];
    if (integer > limit / unit) return null;
    let component = integer * unit;
    let f = 0n,
      scale = 1,
      overflow = false;
    for (const digit of fraction) {
      if (overflow) continue;
      if (f > (limit - 1n) / 10n) {
        overflow = true;
        continue;
      }
      const next = f * 10n + BigInt(digit);
      if (next > limit) {
        overflow = true;
        continue;
      }
      f = next;
      scale *= 10;
    }
    if (f > 0n)
      component += BigInt(Math.trunc(Number(f) * (Number(unit) / scale)));
    total += component;
    if (component > limit || total > limit) return null;
    consumed += match[0].length;
  }
  if (
    consumed !== text.length ||
    consumed === 0 ||
    (!negative && total === limit)
  )
    return null;
  return negative ? -total : total;
}
export function validManagedDuration(
  key: string,
  value: unknown,
  allowEmpty = false,
): boolean {
  const d = managedPolicy(key);
  if (d.kind !== "managed_duration") return false;
  if (value === "") return allowEmpty && d.presence !== "required";
  if (
    typeof value !== "string" ||
    (d.maximum_text_length !== null &&
      new TextEncoder().encode(value).length > d.maximum_text_length)
  )
    return false;
  const ns = managedDurationNanoseconds(value);
  return (
    ns !== null &&
    ns >= managedDurationNanoseconds(d.minimum)! &&
    ns <= managedDurationNanoseconds(d.maximum)!
  );
}
export function validManagedInteger(key: string, value: unknown): boolean {
  const d = managedPolicy(key);
  return (
    d.kind === "managed_integer" &&
    typeof value === "number" &&
    Number.isSafeInteger(value) &&
    value >= Number(d.minimum) &&
    value <= Number(d.maximum)
  );
}
