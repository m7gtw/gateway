// Shared display formatters. Money stays an exact decimal string
// from the server: it is never parsed into a float, so the ledger's
// NUMERIC values print exactly, without the trailing zeros of the column
// (`US$0.00000186`, not `USD 0.000001860000000000000000`).

const decimal = /^(\d+)(?:\.(\d+))?$/;

export function formatUSD(amount: string | null | undefined): string {
  if (amount === null || amount === undefined) return "Unknown";
  const match = decimal.exec(amount.trim());
  if (!match) return amount;
  const whole = match[1]
    .replace(/^0+(?=\d)/, "")
    .replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  const fraction = (match[2] || "").replace(/0+$/, "");
  return `US$${whole}${fraction ? "." + fraction : ""}`;
}

// A cost aggregated from the ledger (experiment runs and items): the known
// part, and whether some requests could not be valued. Unknown is never
// shown as zero.
export type LedgerCost = {
  state: "known" | "partial" | "unknown";
  known_usd: string;
  requests: number;
  unvalued_requests: number;
};

export function formatLedgerCost(cost: LedgerCost | undefined | null): string {
  if (!cost || !cost.requests) return "—";
  if (cost.state === "unknown") return "Unknown";
  const amount = formatUSD(cost.known_usd);
  return cost.state === "partial" ? `${amount} (partial)` : amount;
}

export function ledgerCostTitle(cost: LedgerCost | undefined | null): string {
  if (!cost || !cost.requests) return "No request of this in the ledger";
  const valued = cost.requests - cost.unvalued_requests;
  return cost.unvalued_requests
    ? `${valued} of ${cost.requests} requests valued; the others have no known price`
    : `${cost.requests} requests, all valued`;
}

// middle keeps both ends of a long identifier: the prefix names its kind
// (eval., evalrule.) and the suffix tells siblings apart.
export function middle(value: string, max = 28): string {
  if (value.length <= max) return value;
  const tail = Math.floor((max - 1) / 2);
  const head = max - 1 - tail;
  return `${value.slice(0, head)}…${value.slice(value.length - tail)}`;
}

// Local time like the request table, with the exact UTC instant for a
// tooltip.
export function localTime(iso: string): string {
  const at = new Date(iso);
  return Number.isNaN(at.getTime()) ? iso : at.toLocaleString();
}

export function utcTitle(iso: string): string {
  const at = new Date(iso);
  return Number.isNaN(at.getTime()) ? iso : `${at.toISOString()} (UTC)`;
}

// The request journey permalink App.tsx opens (#/logs/request/<id>).
export function requestHref(id: string): string {
  return `#/logs/request/${encodeURIComponent(id)}`;
}

// A difference against a baseline with its sign: "+0.13",
// "−0.03" (a minus sign, not a hyphen) and "0.00" when it rounds to zero.
export function formatSignedDelta(value: number, digits = 2): string {
  const text = Math.abs(value).toFixed(digits);
  if (Number(text) === 0) return (0).toFixed(digits);
  return `${value > 0 ? "+" : "−"}${text}`;
}

// A token count with thousands separators; unknown is a dash, never zero.
export function formatTokens(value: number | undefined | null): string {
  return typeof value === "number" && Number.isFinite(value)
    ? Math.round(value).toLocaleString("en")
    : "—";
}

// An exact decimal without the trailing zeros of the column ("0.00000622"),
// for files: no currency sign and no thousands separators.
export function exactDecimal(amount: string): string {
  const match = decimal.exec(amount.trim());
  if (!match) return amount;
  const whole = match[1].replace(/^0+(?=\d)/, "");
  const fraction = (match[2] || "").replace(/0+$/, "");
  return fraction ? `${whole}.${fraction}` : whole;
}

// A ledger cost in a CSV export: the same states as the screen, in USD.
export function ledgerCostCSV(cost: LedgerCost | undefined | null): string {
  if (!cost || !cost.requests) return "";
  if (cost.state === "unknown") return "unknown";
  const amount = exactDecimal(cost.known_usd);
  return cost.state === "partial" ? `${amount} (partial)` : amount;
}

// formatUSD for an amount that may be negative (a credit, an adjustment):
// "-US$0.2". Anything that is not a decimal is returned as it is.
export function formatSignedUSD(amount: string | null | undefined): string {
  if (amount === null || amount === undefined) return "Unknown";
  const text = amount.trim();
  return text.startsWith("-") && decimal.test(text.slice(1))
    ? `-${formatUSD(text.slice(1))}`
    : formatUSD(text);
}

// A dashboard amount: cents for anything from one cent, "< US$0.01" below
// it (the exact amount stays in `exact`, for a tooltip), never a zero for an
// amount that is not zero.
export function dashboardUSD(amount: number): { text: string; exact: string } {
  const exact = formatUSD(String(amount));
  if (amount === 0) return { text: formatUSD("0"), exact };
  if (Math.abs(amount) < 0.01) return { text: `< ${formatUSD("0.01")}`, exact };
  return { text: formatUSD(amount.toFixed(2)), exact };
}

// A small amount with two significant digits (US$0.000085), for a cost per
// request far below a cent; from a cent up, cents.
export function smallUSD(v: number): string {
  if (v === 0 || v >= 0.01) return dashboardUSD(v).text;
  const digits = Math.max(2, -Math.floor(Math.log10(v)) + 1);
  return `US$${v.toFixed(digits)}`;
}
