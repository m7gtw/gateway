/** Display names for the pricing sources in the console calculator. */

export const calculatorSources = {
  openrouter: "OpenRouter",
  deepinfra: "DeepInfra",
  cost_map: "Community cost map",
  modelsdev: "models.dev",
  configured: "Configured target",
} as const;
export type CalculatorSource = keyof typeof calculatorSources;
export type CalculatorSelection = {
  source: CalculatorSource;
  model_id: string;
  alias?: string;
  provider_id?: string;
  unit?: string;
};
export const calculatorUnits = {
  per_image: "Images",
  per_character: "Characters",
  per_audio_second: "Seconds of audio",
  per_video_second: "Seconds of video",
} as const;
export type CalculatorUnit = keyof typeof calculatorUnits;
// Service tiers a text quote can price; standard sends none.
export const calculatorTiers = {
  default: "Standard",
  priority: "Priority",
  flex: "Flex",
  batch: "Batch",
} as const;
export type CalculatorTier = keyof typeof calculatorTiers;
export type CalculatorRequest = CalculatorSelection & {
  input_tokens?: string;
  output_tokens?: string;
  quantity?: string;
  expected_basis_id?: string;
  requests_per_day?: string;
  service_tier?: Exclude<CalculatorTier, "default">;
};
export type CalculatorQuote = {
  status: "available" | "partial" | "unknown" | "conflict";
  currency: "USD";
  basis_id: string;
  source: CalculatorSource;
  model_id: string;
  alias?: string;
  provider_id?: string;
  rate_source?: string;
  source_url?: string;
  fetched_at?: string;
  stale: boolean;
  confidence?: string;
  unit: string;
  input_per_million?: string;
  output_per_million?: string;
  unit_price?: string;
  input_tokens?: string;
  output_tokens?: string;
  quantity?: string;
  known_subtotal_usd?: string;
  total_usd?: string;
  requests_per_day: string;
  daily_usd?: string;
  thirty_day_usd?: string;
  known_daily_subtotal_usd?: string;
  known_thirty_day_subtotal_usd?: string;
  effective_from?: string;
  manual_fallback?: boolean;
  override?: boolean;
  reason?: string;
  service_tier?: string;
  warnings: string[];
  coverage: string[];
};
const record = (value: unknown): value is Record<string, unknown> =>
  value !== null && typeof value === "object" && !Array.isArray(value);
export const tokenQuantity = (value: string) =>
  /^(0|[1-9]\d{0,17})$/.test(value);
export const mediaQuantity = (value: string) =>
  /^(0|[1-9]\d{0,17})(?:\.\d{1,9})?$/.test(value);
export const normalizedQuantity = (value: string) =>
  value.includes(".") ? value.replace(/0+$/, "").replace(/\.$/, "") : value;
const decimal = (value: unknown): value is string =>
  typeof value === "string" && /^(0|[1-9]\d*)(?:\.\d+)?$/.test(value);
const list = (value: unknown): value is string[] =>
  Array.isArray(value) && value.every((item) => typeof item === "string");
export const selectionKey = (s: CalculatorSelection) =>
  JSON.stringify([s.source, s.model_id, s.alias || "", s.provider_id || ""]);

export function calculatorRequest(
  selection: CalculatorSelection,
  profile: "text" | "media",
  input: string,
  output: string,
  quantity: string,
  unit: CalculatorUnit,
  expectedBasis?: string,
  requestsPerDay = "1",
  serviceTier: CalculatorTier = "default",
): CalculatorRequest {
  if (
    !Object.hasOwn(calculatorSources, selection.source) ||
    !selection.model_id.trim() ||
    new TextEncoder().encode(selection.model_id).length > 4096 ||
    (selection.source === "configured" &&
      (!selection.alias ||
        !selection.provider_id ||
        new TextEncoder().encode(selection.alias).length > 4096 ||
        new TextEncoder().encode(selection.provider_id).length > 4096))
  )
    throw new Error("Choose an exact catalog model or configured target.");
  const body: CalculatorRequest = {
    source: selection.source,
    model_id: selection.model_id,
    ...(selection.source === "configured"
      ? { alias: selection.alias, provider_id: selection.provider_id }
      : {}),
  };
  if (profile === "text") {
    if (!tokenQuantity(input) || !tokenQuantity(output))
      throw new Error(
        "Token quantities must be nonnegative integers of up to 18 digits.",
      );
    body.input_tokens = input;
    body.output_tokens = output;
    if (!Object.hasOwn(calculatorTiers, serviceTier))
      throw new Error("Choose a published service tier.");
    if (serviceTier !== "default") body.service_tier = serviceTier;
  } else {
    if (!mediaQuantity(quantity) || !Object.hasOwn(calculatorUnits, unit))
      throw new Error(
        "Use a nonnegative quantity with up to 18 integer and 9 decimal digits.",
      );
    body.quantity = quantity;
    body.unit = unit;
  }
  if (!tokenQuantity(requestsPerDay))
    throw new Error(
      "Requests per day must be a nonnegative integer of up to 18 digits.",
    );
  body.requests_per_day = requestsPerDay;
  if (expectedBasis) body.expected_basis_id = expectedBasis;
  return body;
}

// Quotes are server calculations, not client arithmetic. Unknown values never
// coerce to zero, and a subtotal can never masquerade as the complete amount.
export function readCalculatorQuote(
  value: unknown,
  request: CalculatorRequest,
): CalculatorQuote {
  if (
    !record(value) ||
    !["available", "partial", "unknown", "conflict"].includes(
      String(value.status),
    ) ||
    value.currency !== "USD" ||
    typeof value.basis_id !== "string" ||
    !/^[a-f0-9]{64}$/.test(value.basis_id) ||
    value.source !== request.source ||
    value.model_id !== request.model_id ||
    (request.source === "configured" &&
      (value.alias !== request.alias ||
        value.provider_id !== request.provider_id)) ||
    typeof value.requests_per_day !== "string" ||
    !tokenQuantity(value.requests_per_day) ||
    value.requests_per_day !== (request.requests_per_day || "1") ||
    (request.expected_basis_id !== undefined &&
      value.basis_id !== request.expected_basis_id) ||
    (request.quantity !== undefined
      ? value.quantity !== normalizedQuantity(request.quantity)
      : value.input_tokens !== (request.input_tokens || "0") ||
        value.output_tokens !== (request.output_tokens || "0")) ||
    typeof value.stale !== "boolean" ||
    value.service_tier !== request.service_tier ||
    typeof value.unit !== "string" ||
    !list(value.warnings) ||
    !list(value.coverage)
  )
    throw new Error("The calculator returned an unexpected quote.");
  for (const key of [
    "input_per_million",
    "output_per_million",
    "unit_price",
    "known_subtotal_usd",
    "total_usd",
    "daily_usd",
    "thirty_day_usd",
    "known_daily_subtotal_usd",
    "known_thirty_day_subtotal_usd",
  ])
    if (Object.hasOwn(value, key) && !decimal(value[key]))
      throw new Error("The calculator returned an invalid exact amount.");
  for (const key of [
    "alias",
    "provider_id",
    "rate_source",
    "source_url",
    "fetched_at",
    "confidence",
    "input_tokens",
    "output_tokens",
    "quantity",
    "reason",
    "effective_from",
  ])
    if (Object.hasOwn(value, key) && typeof value[key] !== "string")
      throw new Error("The calculator returned malformed metadata.");
  if (
    (value.effective_from !== undefined &&
      !Number.isFinite(Date.parse(value.effective_from as string))) ||
    (value.fetched_at !== undefined &&
      !Number.isFinite(Date.parse(value.fetched_at as string))) ||
    (Object.hasOwn(value, "manual_fallback") &&
      typeof value.manual_fallback !== "boolean") ||
    (Object.hasOwn(value, "override") && typeof value.override !== "boolean") ||
    (value.status === "available" &&
      (!decimal(value.total_usd) ||
        !decimal(value.daily_usd) ||
        !decimal(value.thirty_day_usd))) ||
    (value.status !== "available" &&
      ["total_usd", "daily_usd", "thirty_day_usd"].some((key) =>
        Object.hasOwn(value, key),
      )) ||
    (value.status === "partial" &&
      (!decimal(value.known_subtotal_usd) ||
        !decimal(value.known_daily_subtotal_usd) ||
        !decimal(value.known_thirty_day_subtotal_usd))) ||
    (request.quantity !== undefined && value.unit !== request.unit) ||
    (request.quantity === undefined && value.unit !== "per_million_text_tokens")
  )
    throw new Error("The calculator returned inconsistent coverage.");
  const keys = [
    "status",
    "currency",
    "basis_id",
    "source",
    "model_id",
    "alias",
    "provider_id",
    "rate_source",
    "source_url",
    "fetched_at",
    "stale",
    "confidence",
    "unit",
    "input_per_million",
    "output_per_million",
    "unit_price",
    "input_tokens",
    "output_tokens",
    "quantity",
    "known_subtotal_usd",
    "total_usd",
    "daily_usd",
    "thirty_day_usd",
    "known_daily_subtotal_usd",
    "known_thirty_day_subtotal_usd",
    "requests_per_day",
    "effective_from",
    "manual_fallback",
    "override",
    "reason",
    "service_tier",
  ];
  return Object.fromEntries([
    ...keys
      .filter((key) => Object.hasOwn(value, key))
      .map((key) => [key, value[key]]),
    ["warnings", [...value.warnings]],
    ["coverage", [...value.coverage]],
  ]) as CalculatorQuote;
}
export function quoteSourceLink(value: string | undefined): string | null {
  if (!value) return null;
  try {
    const url = new URL(value);
    return url.protocol === "https:" &&
      !url.username &&
      !url.password &&
      !url.search &&
      !url.hash
      ? url.href
      : null;
  } catch {
    return null;
  }
}
