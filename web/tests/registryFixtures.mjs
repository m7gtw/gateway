export const familyID = "m_" + "a".repeat(64);
export const otherID = "m_" + "b".repeat(64);
export const source = {
  source: "cost_map",
  source_url:
    "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json",
  data_sha256: "c".repeat(64),
  fetched_at: "2026-11-06T15:00:00Z",
  stale: true,
  entry_count: 4759,
  included_offer_count: 4696,
  excluded_entry_count: 63,
  license: "MIT",
  license_url: "https://github.com/BerriAI/litellm/blob/main/LICENSE",
  attribution: "Public community cost-map contributors",
  notice_url: "/docs/security/third-party/",
  license_notice:
    "MIT License\nCopyright public source contributors\nPermission is hereby granted, free of charge.",
};
export const offer = {
  id: "lab-one/orion-2026-11-01",
  provider: "lab-one",
  model_id: "orion-2026-11-01",
  mode: "chat",
  limits: { max_input_tokens: 131072, max_output_tokens: 8192 },
  input_modalities: ["text", "image"],
  output_modalities: ["text"],
  features: { supports_function_calling: true, supports_reasoning: false },
  prices: [
    {
      parameter: "input_cost_per_token",
      amount: "0.000000123456789123456789",
      currency: "USD",
      unit: "per_token",
    },
    {
      parameter: "output_cost_per_token",
      amount: "0.0000004",
      currency: "USD",
      unit: "per_token",
    },
  ],
  source_url: "https://provider.example.com/docs",
  private_credential: "PRIVATE_SENTINEL",
};
export const family = {
  id: familyID,
  model_id: "orion-2026-11-01",
  name: "Orion Research",
  mode: "chat",
  providers: ["lab-one", "lab-two"],
  offer_count: 2,
  offers: [
    offer,
    {
      ...offer,
      id: "lab-two/orion-2026-11-01",
      provider: "lab-two",
      limits: {},
      input_modalities: [],
      output_modalities: [],
      features: { supports_function_calling: false },
      prices: [
        {
          parameter: "input_dbu_cost_per_token",
          amount: "0.00003",
          currency: "DBU",
          unit: "per_token",
        },
        {
          parameter: "search_context_cost_per_query",
          amount: "0",
          currency: "USD",
          unit: "per_query",
          condition: "low_context",
        },
      ],
      source_url: "https://unsafe.example.com/?secret=PRIVATE_SENTINEL",
    },
  ],
  private_origin: "PRIVATE_SENTINEL",
};
export const imageFamily = {
  id: otherID,
  model_id: "image/original/version-2",
  name: "Image Research",
  mode: "image_generation",
  providers: ["lab-one"],
  offer_count: 1,
  offers: [
    {
      ...offer,
      id: "lab-one/image-original",
      model_id: "image/original/version-2",
      mode: "image_generation",
      input_modalities: ["text"],
      output_modalities: ["image"],
      limits: {},
      features: { supports_image_size: true },
      prices: [
        {
          parameter: "output_cost_per_image",
          amount: "0.04",
          currency: "USD",
          unit: "per_image",
        },
      ],
    },
  ],
};
export const metadata = {
  sources: [source],
  method:
    "Exact mode and source model label after one declared provider namespace; versions remain distinct",
  warnings: ["Selected published fields only; missing facts are unknown"],
};
export const list = (
  offset = 0,
  models = [family, imageFamily],
  total = 51,
) => ({
  ...metadata,
  total,
  limit: 50,
  offset,
  models,
  filters_enabled: false,
  facets: {
    providers: [],
    modes: [],
    input_modalities: [],
    output_modalities: [],
  },
});
export const detail = (model = family) => ({ ...metadata, model });
export const settings = () => ({
  version: 3,
  override: null,
  effective: {
    fetch_timeout: "30s",
    cache_ttl: "15m",
    sources: { cost_map: true, modelsdev: false },
  },
  sources: { fetch_timeout: "yaml", cache_ttl: "default", sources: "default" },
  restart_required: false,
  applies_to: "new_fetches_and_cache_lookups",
});
