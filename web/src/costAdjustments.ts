export type Adjustments = {
  discounts: Record<string, number>;
  margins: Record<string, { percent?: number; fixed_usd?: number }>;
};
export type CostSnapshot = {
  version: number;
  source: "default" | "yaml" | "console";
  cost_adjustments: Adjustments;
  base: Adjustments;
  override_ignored: string;
  editable: boolean;
};
export type CostRow = {
  provider: string;
  discount: string;
  margin: string;
  fixed: string;
};
function object(x: unknown): x is Record<string, unknown> {
  return !!x && typeof x === "object" && !Array.isArray(x);
}
function fields(x: unknown, keys: string[]): x is Record<string, unknown> {
  return (
    object(x) &&
    Object.keys(x).length === keys.length &&
    keys.every((k) => Object.hasOwn(x, k))
  );
}
function adjustments(x: unknown, providers: string[]): x is Adjustments {
  if (
    !fields(x, ["discounts", "margins"]) ||
    !object(x.discounts) ||
    !object(x.margins)
  )
    return false;
  const known = (id: string) => id === "global" || providers.includes(id);
  for (const [id, n] of Object.entries(x.discounts)) {
    if (
      !known(id) ||
      typeof n !== "number" ||
      !Number.isFinite(n) ||
      n < 0 ||
      n >= 1
    )
      return false;
  }
  for (const [id, m] of Object.entries(x.margins)) {
    if (
      !known(id) ||
      !object(m) ||
      Object.keys(m).some((k) => k !== "percent" && k !== "fixed_usd")
    )
      return false;
    for (const n of Object.values(m)) {
      if (typeof n !== "number" || !Number.isFinite(n) || n < 0 || n > 10)
        return false;
    }
  }
  return true;
}
export function readCostSnapshot(
  x: unknown,
  providers: string[],
): CostSnapshot | null {
  if (
    !fields(x, [
      "version",
      "source",
      "cost_adjustments",
      "base",
      "override_ignored",
      "editable",
    ]) ||
    !Number.isSafeInteger(x.version) ||
    Number(x.version) < 0 ||
    typeof x.source !== "string" ||
    !["default", "yaml", "console"].includes(x.source) ||
    typeof x.editable !== "boolean" ||
    typeof x.override_ignored !== "string" ||
    x.override_ignored.length > 65536 ||
    !adjustments(x.cost_adjustments, providers) ||
    !adjustments(x.base, providers)
  )
    return null;
  return x as CostSnapshot;
}
// Decimal text shifts avoid precision truncation in percentage form controls.
// IEEE-754 values are still the existing API's numbers; this is no new money type.
function shift(value: string, places: number): string {
  const m = /^(\d+)(?:\.(\d*))?(?:e([+-]?\d+))?$/i.exec(value);
  if (!m) throw new Error("Enter finite nonnegative numbers.");
  const exponent = Number(m[3] || 0);
  if (!Number.isInteger(exponent) || Math.abs(exponent) > 400)
    throw new Error("Enter a representable number.");
  const digits = m[1] + (m[2] || ""),
    point = m[1].length + exponent + places;
  const raw =
    point <= 0
      ? "0." + "0".repeat(-point) + digits
      : point >= digits.length
        ? digits + "0".repeat(point - digits.length)
        : digits.slice(0, point) + "." + digits.slice(point);
  return raw
    .replace(/^0+(?=\d)/, "")
    .replace(/(\.\d*?)0+$/, "$1")
    .replace(/\.$/, "");
}
export function costRows(a: Adjustments): CostRow[] {
  const ids = [
    ...new Set([...Object.keys(a.discounts), ...Object.keys(a.margins)]),
  ].sort((a, b) =>
    a === "global" ? -1 : b === "global" ? 1 : a.localeCompare(b),
  );
  return ids.map((provider) => {
    const margin = Object.hasOwn(a.margins, provider)
      ? a.margins[provider]
      : undefined;
    return {
      provider,
      discount: Object.hasOwn(a.discounts, provider)
        ? shift(String(a.discounts[provider]), 2)
        : "",
      margin: margin ? shift(String(margin.percent ?? 0), 2) : "",
      fixed: margin?.fixed_usd === undefined ? "" : String(margin.fixed_usd),
    };
  });
}
export function costPayload(rows: CostRow[], providers: string[]): Adjustments {
  const out: Adjustments = {
    discounts: Object.create(null),
    margins: Object.create(null),
  };
  const seen = new Set();
  for (const row of rows) {
    if (
      seen.has(row.provider) ||
      (row.provider !== "global" && !providers.includes(row.provider))
    )
      throw new Error("Each configured provider can have one row only.");
    seen.add(row.provider);
    const number = (
      value: string,
      max: number,
      exclusive = false,
      percentage = false,
    ) => {
      const n = Number(value);
      if (!Number.isFinite(n) || n < 0 || (exclusive ? n >= max : n > max))
        throw new Error(
          "Discount must be below 100%; margins up to 1000% and fees up to US$10.",
        );
      return Number(shift(value, percentage ? -2 : 0));
    };
    if (row.discount !== "")
      out.discounts[row.provider] = number(row.discount, 100, true, true);
    if (row.margin !== "" || row.fixed !== "")
      out.margins[row.provider] = {
        ...(row.margin !== ""
          ? { percent: number(row.margin, 1000, false, true) }
          : {}),
        ...(row.fixed !== "" ? { fixed_usd: number(row.fixed, 10) } : {}),
      };
  }
  return out;
}
