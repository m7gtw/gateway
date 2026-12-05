import { family, list } from "./registryFixtures.mjs";
export const facets = {
  providers: ["lab-one", "lab-two"],
  modes: ["chat", "image_generation"],
  input_modalities: ["text", "image"],
  output_modalities: ["text", "image"],
};
export const model = () => ({
  ...structuredClone(family),
  matching_offer_ids: [family.offers[0].id],
  columns: {
    input_limit: {
      value: "131072",
      offer_id: family.offers[0].id,
      provider: "lab-one",
      parameter: "max_input_tokens",
      unit: "tokens",
      source: "cost_map",
    },
    input_price: {
      value: "0.000000123456789123456789",
      offer_id: family.offers[0].id,
      provider: "lab-one",
      parameter: "input_cost_per_token",
      unit: "per_token",
      currency: "USD",
      source: "cost_map",
    },
  },
});
export const page = () => ({
  ...list(0, [model()], 1),
  filters_enabled: true,
  facets,
});
