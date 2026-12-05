import {
  family,
  imageFamily,
  familyID,
  otherID,
  metadata,
} from "./registryFixtures.mjs";
export { familyID, otherID };
export const compareModel = () => ({
  ...structuredClone(family),
  matching_offer_ids: family.offers.map((offer) => offer.id),
  columns: {
    input_price: {
      value: family.offers[0].prices[0].amount,
      offer_id: family.offers[0].id,
      provider: "lab-one",
      parameter: "input_cost_per_token",
      unit: "per_token",
      currency: "USD",
      source: "cost_map",
    },
    input_limit: {
      value: "131072",
      offer_id: family.offers[0].id,
      provider: "lab-one",
      parameter: "max_input_tokens",
      unit: "tokens",
      source: "cost_map",
    },
  },
});
export const compareImage = () => ({
  ...structuredClone(imageFamily),
  matching_offer_ids: imageFamily.offers.map((offer) => offer.id),
  columns: {},
});
export const eciSource = {
  source: "epoch_eci",
  source_url: "https://epoch.ai/eci",
  data_url: "https://epoch.ai/data/benchmark_data.zip",
  license: "CC BY 4.0",
  license_url: "https://creativecommons.org/licenses/by/4.0/",
  attribution: "Epoch AI, original ECI source",
  method: "General capability composite index; score-desc/source-ID order",
  window: "Cumulative source snapshot",
  unit: "eci_points",
  data_sha256: "e".repeat(64),
  fetched_at: "2026-11-06T15:00:00Z",
  stale: true,
  warnings: ["Sample counts unavailable"],
};
export const compareResponse = (
  ids = [familyID, otherID],
  include = false,
) => ({
  ...metadata,
  compare_enabled: true,
  general_eci_requested: include,
  ...(include && ids.some((id) => id !== otherID)
    ? { general_eci_source: eciSource }
    : {}),
  models: ids.map((id) => {
    const model = id === otherID ? compareImage() : compareModel();
    return {
      model,
      general_eci: {
        status: include
          ? model.mode === "chat"
            ? "matched"
            : "not_applicable"
          : "not_requested",
        ...(include && model.mode === "chat"
          ? {
              result: {
                rank: 151,
                model: model.model_id,
                name: "Original ECI model",
                score: "131.770000000000000001",
                ci_low: "130.1",
                ci_high: "133.2",
                source_date: "2026-01-01",
              },
            }
          : {}),
      },
    };
  }),
});
