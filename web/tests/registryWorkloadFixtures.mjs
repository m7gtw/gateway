import { metadata, family, familyID } from "./registryFixtures.mjs";
export { familyID };
export const workloadResponse = (
  body,
  { status = "available", compatibility = "compatible", long = false } = {},
) => {
  const media = body.quantity !== undefined,
    quantity = media
      ? body.quantity.replace(/(\.\d*?)0+$/, "$1").replace(/\.$/, "")
      : undefined;
  const row = {
    model_group_id: body.models?.[0] || familyID,
    model_id: long ? "Source-" + "LongLabel".repeat(35) : family.model_id,
    mode: media ? "image_generation" : "chat",
    offer_id: long
      ? "vendor/" + "exact-offer-".repeat(40)
      : family.offers[0].id,
    provider: long
      ? "vendor-" + "long-provider-".repeat(20)
      : family.offers[0].provider,
    compatibility,
    compatibility_reasons:
      compatibility === "unknown" ? ["published_input_limit_unknown"] : [],
    quote: {
      source: "cost_map",
      rate_source: "cost_map",
      model_id: "",
      provider_id: "",
      basis_id: "b".repeat(64),
      status,
      currency: "USD",
      unit: media ? body.unit : "per_million_text_tokens",
      ...(media
        ? { quantity }
        : {
            input_tokens: body.input_tokens || "0",
            output_tokens: body.output_tokens || "0",
          }),
      requests_per_day: body.requests_per_day || "1",
      source_url: metadata.sources[0].source_url,
      fetched_at: metadata.sources[0].fetched_at,
      stale: true,
      confidence: "published",
      warnings: ["minimum_billable_duration_not_modeled"],
      coverage: ["base_profile_only"],
      ...(media
        ? { unit_price: "0.04" }
        : { input_per_million: "0.15", output_per_million: "0.6" }),
      ...(status === "available"
        ? {
            total_usd: "0.000000123456789123456789",
            daily_usd: "0.0000123456789123456789",
            thirty_day_usd: "0.000370370367370370367",
          }
        : status === "partial"
          ? {
              known_subtotal_usd: "0.1",
              known_daily_subtotal_usd: "10",
              known_thirty_day_subtotal_usd: "300",
            }
          : { reason: "missing_published_rate" }),
    },
  };
  row.quote.model_id = row.offer_id;
  row.quote.provider_id = row.provider;
  if (status === "available" && compatibility === "compatible") row.rank = 1;
  return {
    ...structuredClone(metadata),
    cost_comparison_enabled: true,
    basis_id: "a".repeat(64),
    scope: { all_models: body.all_models === true, models: body.models || [] },
    coverage: {
      source_models: 100,
      source_offers: 140,
      profile_models: 90,
      profile_offers: 130,
      excluded_models: 10,
      excluded_offers: 10,
    },
    workload: {
      unit: row.quote.unit,
      requests_per_day: row.quote.requests_per_day,
      ...(media
        ? { quantity }
        : {
            input_tokens: row.quote.input_tokens,
            output_tokens: row.quote.output_tokens,
          }),
    },
    total: 1,
    limit: body.limit || 50,
    offset: body.offset || 0,
    rows: [row],
  };
};
