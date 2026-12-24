export type PricedModel = { source: string; pricing?: Record<string, unknown> };

function pricePerMillion(
  value: unknown,
  unit: "dollars" | "cents" | "per_million",
) {
  const amount =
    (typeof value === "string" && value.trim() !== "") ||
    typeof value === "number"
      ? Number(value)
      : NaN;
  if (!Number.isFinite(amount) || amount < 0) return null;
  const scaled =
    amount * (unit === "cents" ? 10000 : unit === "per_million" ? 1 : 1000000);
  if (!Number.isFinite(scaled)) return null;
  return new Intl.NumberFormat("en-US", {
    style: "currency",
    currency: "USD",
    maximumFractionDigits: 3,
  }).format(scaled);
}

export function priceLabel(model: PricedModel) {
  const p = model.pricing;
  if (!p) return "Pricing unpublished";
  if (model.source === "modelsdev") {
    const input = pricePerMillion(p.input, "per_million");
    const output = pricePerMillion(p.output, "per_million");
    return input && output
      ? `${input} input · ${output} output / 1M tokens`
      : "See rate details";
  }
  if (model.source === "xai") {
    // xAI publishes US cents per 100 million tokens.
    const format = (value: unknown) => {
      const amount = Number(value);
      if (value === undefined || !Number.isFinite(amount) || amount < 0)
        return null;
      return new Intl.NumberFormat("en-US", {
        style: "currency",
        currency: "USD",
        maximumFractionDigits: 3,
      }).format(amount / 10000);
    };
    const input = format(p.prompt_text_token_price);
    const output = format(p.completion_text_token_price);
    return input && output
      ? `${input} input · ${output} output / 1M tokens`
      : "See rate details";
  }
  if (model.source === "deepinfra") {
    if (p.type !== "tokens")
      return typeof p.short === "string" ? p.short : "See provider pricing";
    const input = pricePerMillion(p.cents_per_input_token, "cents");
    const output = pricePerMillion(p.cents_per_output_token, "cents");
    return input && output
      ? `${input} input · ${output} output / 1M tokens`
      : "See provider pricing";
  }
  if (model.source === "cost_map") {
    const input = pricePerMillion(p.input_cost_per_token, "dollars");
    const output = pricePerMillion(p.output_cost_per_token, "dollars");
    return input && output
      ? `${input} input · ${output} output / 1M tokens`
      : "See rate details";
  }
  const input = pricePerMillion(p.prompt, "dollars");
  const output = pricePerMillion(p.completion, "dollars");
  return input && output
    ? `${input} input · ${output} output / 1M tokens`
    : "Variable pricing";
}

export function deprecationLabel(
  value: boolean | number | string | null | undefined,
  now = Date.now(),
) {
  if (!value || value === "false") return "Listed";
  let date: Date | null = null;
  if (typeof value === "string") {
    const parsed = new Date(value);
    if (Number.isFinite(parsed.getTime())) date = parsed;
  } else if (typeof value === "number" && value > 1_000_000_000) {
    date = new Date(value > 1_000_000_000_000 ? value : value * 1000);
  }
  if (date && date.getTime() > now)
    return `Deprecates ${date.toISOString().slice(0, 10)}`;
  return "Deprecated";
}

// Media units priced from the catalog.
export const mediaUnitLabel: Record<string, string> = {
  per_image: "image",
  per_character: "character",
  per_audio_second: "second of audio",
  per_video_second: "second of video",
};

export function priceDisagreementLabel(confidence?: string) {
  return confidence === "higher_of_disagreeing"
    ? "Catalogs disagree; using the higher price"
    : "Catalogs disagree";
}

export function resolvedPriceLabel(price: {
  status: "available" | "unknown";
  input_per_million?: string;
  output_per_million?: string;
  unit?: string;
  unit_price?: string;
  // GPT Image prices by token category.
  image_tokens?: {
    text_input_per_million: string;
    text_output_per_million?: string;
    image_input_per_million: string;
    image_output_per_million: string;
  };
  reason?: string;
}) {
  if (
    price.status === "available" &&
    price.unit === "per_million_image_tokens" &&
    price.image_tokens
  ) {
    const t = price.image_tokens;
    return `$${t.text_input_per_million} text input · $${t.image_input_per_million} image input · $${t.image_output_per_million} image output${t.text_output_per_million === undefined ? "" : ` · $${t.text_output_per_million} text output`} / 1M tokens`;
  }
  if (
    price.status === "available" &&
    price.unit &&
    mediaUnitLabel[price.unit] &&
    price.unit_price !== undefined
  )
    return `$${price.unit_price} per ${mediaUnitLabel[price.unit]}`;
  if (
    price.status !== "available" ||
    price.input_per_million === undefined ||
    price.output_per_million === undefined
  ) {
    return `Price unknown${price.reason ? ` · ${price.reason.replaceAll("_", " ")}` : ""}`;
  }
  return `$${price.input_per_million} input · $${price.output_per_million} output / 1M text tokens`;
}
