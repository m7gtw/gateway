import {
  metadata,
  family,
  offer,
  familyID,
  source,
} from "./registryFixtures.mjs";
export const providerID = "p_" + "a".repeat(64),
  otherProviderID = "p_" + "b".repeat(64);
export const endpoints = ["/v1/chat/completions", "/v1/messages"];
const coverage = {
  priced_models: 4,
  eligible_models: 3,
  lowest_models: 2,
  tied_models: 1,
};
export const provider = {
  id: providerID,
  provider_id: "lab-one",
  name: "Lab One Research",
  metadata_source: "modelsdev",
  docs_url: "https://lab.example.com/docs",
  api_url: "https://api.lab.example.com/v1",
  model_count: 4,
  offer_count: 5,
  modes: ["chat"],
  supported_endpoints: endpoints,
  price_coverage: {
    input_price: coverage,
    output_price: { ...coverage, lowest_models: 1, tied_models: 0 },
    cache_read_price: {
      priced_models: 1,
      eligible_models: 0,
      lowest_models: 0,
      tied_models: 0,
    },
    cache_write_price: {
      priced_models: 0,
      eligible_models: 0,
      lowest_models: 0,
      tied_models: 0,
    },
  },
  private_connection: "PRIVATE_CANARY",
};
export const plainProvider = {
  ...provider,
  id: otherProviderID,
  provider_id: "lab-two",
  name: "lab-two",
  metadata_source: undefined,
  docs_url: undefined,
  api_url: undefined,
  supported_endpoints: [],
};
delete plainProvider.metadata_source;
delete plainProvider.docs_url;
delete plainProvider.api_url;
export const providerMetadata = {
  ...metadata,
  providers_enabled: true,
  sources: [
    source,
    {
      ...source,
      source: "modelsdev",
      source_url: "https://models.dev/api.json",
      license_url: "https://github.com/anomalyco/models.dev/blob/dev/LICENSE",
      attribution: "Synthetic models.dev metadata",
      entry_count: 12,
    },
  ],
  method:
    "Per-column lowest-model counts with eligible denominators; exact source labels and mode only",
};
export const providerIndex = (
  offset = 0,
  providers = [provider, plainProvider],
  total = 51,
) => ({
  ...providerMetadata,
  total,
  limit: 50,
  offset,
  providers,
  facets: { supported_endpoints: endpoints },
});
export const providerDetail = (
  offset = 0,
  offers = [
    {
      model_group_id: familyID,
      model_id: family.model_id,
      mode: "chat",
      offer: {
        ...offer,
        supported_endpoints: endpoints,
        prices: [
          ...offer.prices,
          {
            parameter: "cache_read_input_token_cost",
            amount: "0.00000001",
            currency: "USD",
            unit: "per_token",
          },
          {
            parameter: "input_cost_per_token_batches",
            amount: "0.00000002",
            currency: "USD",
            unit: "per_token",
          },
          {
            parameter: "input_cost_per_token_above_128k_tokens",
            amount: "0.00000003",
            currency: "USD",
            unit: "per_token",
          },
          {
            parameter: "input_cost_per_token_priority",
            amount: "0.00000004",
            currency: "USD",
            unit: "per_token",
          },
          {
            parameter: "input_dbu_cost_per_token",
            amount: "0.00006",
            currency: "DBU",
            unit: "per_token",
          },
        ],
      },
    },
  ],
  total = 5,
) => ({ ...providerMetadata, provider, total, limit: 50, offset, offers });

for (const source of providerMetadata.sources)
  if (source.source === "modelsdev") {
    delete source.included_offer_count;
    delete source.excluded_entry_count;
  }
