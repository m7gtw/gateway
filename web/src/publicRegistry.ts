import { docsSiteRoot } from "./docsSite.ts";
import { readPublishedEndpoints } from "./registryEndpoints.ts";
import {
  readRegistryFilterQuery,
  appendRegistryFilters,
  registryFilterKeys,
  readRegistryFacets,
  readRegistryResearch,
  type RegistryFilters,
  type RegistryResearch,
  type RegistryFacets,
} from "./registryFilters.ts";
export type RegistryRoute =
  | { kind: "list"; q: string; offset: number; filters?: RegistryFilters }
  | { kind: "model"; id: string }
  | { kind: "invalid" };
export const registryID = (value: unknown): value is string =>
  typeof value === "string" && /^m_[a-f0-9]{64}$/.test(value);
export function registryRoute(pathname: string, search: string): RegistryRoute {
  if (pathname === "/registry" || pathname === "/registry/") {
    const params = new URLSearchParams(search),
      q = params.get("q") || "",
      raw = params.get("offset") || "0";
    if (
      [...params.keys()].some(
        (key) => !["q", "offset", ...registryFilterKeys].includes(key),
      ) ||
      params.getAll("q").length > 1 ||
      params.getAll("offset").length > 1 ||
      !/^(0|[1-9]\d{0,8})$/.test(raw) ||
      Number(raw) > 10000 ||
      new TextEncoder().encode(q).length > 256 ||
      /[\p{Cc}]/u.test(q)
    )
      return { kind: "invalid" };
    const filters = readRegistryFilterQuery(params);
    if (!filters) return { kind: "invalid" };
    return {
      kind: "list",
      q,
      offset: Number(raw),
      ...(Object.keys(filters).length ? { filters } : {}),
    };
  }
  if (search) return { kind: "invalid" };
  const match = /^\/registry\/models\/(m_[a-f0-9]{64})\/?$/.exec(pathname);
  return match ? { kind: "model", id: match[1] } : { kind: "invalid" };
}
export function registryListURL(
  q = "",
  offset = 0,
  filters?: RegistryFilters,
): string {
  const params = new URLSearchParams();
  if (q) params.set("q", q);
  if (offset) params.set("offset", String(offset));
  if (filters) appendRegistryFilters(params, filters);
  return "/registry" + (params.size ? "?" + params.toString() : "");
}
export const registryModelURL = (id: string) =>
  registryID(id) ? `/registry/models/${id}` : "/registry";
export function publicRegistryLink(value: unknown): string | null {
  if (typeof value !== "string" || /[\p{Cc}]/u.test(value)) return null;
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

export const registrySourceURLs = {
  cost_map:
    "https://raw.githubusercontent.com/BerriAI/litellm/main/model_prices_and_context_window.json",
  modelsdev: "https://models.dev/api.json",
} as const;
export const registryLicenseURLs = {
  cost_map: "https://github.com/BerriAI/litellm/blob/main/LICENSE",
  modelsdev: "https://github.com/anomalyco/models.dev/blob/dev/LICENSE",
} as const;
export type RegistrySource = {
  source: "cost_map" | "modelsdev";
  source_url: string;
  data_sha256: string;
  fetched_at: string;
  stale: boolean;
  entry_count: number;
  included_offer_count?: number;
  excluded_entry_count?: number;
  license: "MIT";
  license_url: string;
  attribution: string;
  notice_url: "/docs/security/third-party/";
  license_notice: string;
};
export type RegistryPrice = {
  parameter: string;
  amount: string;
  currency: "USD" | "DBU";
  unit: string;
  condition?: string;
};
export type RegistryOffer = {
  id: string;
  provider: string;
  model_id: string;
  mode?: string;
  limits: {
    max_input_tokens?: number;
    max_output_tokens?: number;
    max_tokens?: number;
  };
  input_modalities: string[];
  output_modalities: string[];
  features: Record<string, boolean>;
  prices: RegistryPrice[];
  supported_endpoints: string[];
  source_url?: string;
  deprecation_date?: string;
  deprecation_url?: string;
  successor_model?: string;
  name?: string;
  release_date?: string;
  metadata_source?: "modelsdev";
};
export type RegistryModel = {
  id: string;
  model_id: string;
  name: string;
  mode?: string;
  providers: string[];
  offer_count: number;
  offers: RegistryOffer[];
  matching_offer_ids?: RegistryResearch["matching_offer_ids"];
  columns?: RegistryResearch["columns"];
};
export type RegistrySnapshot = {
  sources: RegistrySource[];
  method: string;
  warnings: string[];
  providers_enabled?: boolean;
  compare_enabled?: boolean;
  cost_comparison_enabled?: boolean;
  coding_benchmarks_enabled?: boolean;
  value_benchmarks_enabled?: boolean;
  lifecycle_enabled?: boolean;
  history_enabled?: boolean;
  rss_enabled?: boolean;
  general_benchmarks_enabled?: boolean;
  hub_enabled?: boolean;
  docs_enabled?: boolean;
  docs_site_url?: string;
};
export type RegistryList = RegistrySnapshot & {
  total: number;
  limit: number;
  offset: number;
  models: RegistryModel[];
  filters_enabled: boolean;
  facets: RegistryFacets;
};
export type RegistryDetail = RegistrySnapshot & { model: RegistryModel };
const object = (v: unknown): v is Record<string, unknown> =>
  v !== null && typeof v === "object" && !Array.isArray(v);
const text = (v: unknown): v is string =>
  typeof v === "string" && v.length > 0 && !/[\p{Cc}]/u.test(v);
const texts = (v: unknown): v is string[] =>
  Array.isArray(v) && v.every(text) && new Set(v).size === v.length;
const integer = (v: unknown): v is number =>
  Number.isSafeInteger(v) && Number(v) >= 0;
const decimal = (v: unknown): v is string =>
  typeof v === "string" && /^(0|[1-9]\d*)(?:\.\d+)?$/.test(v);
const date = (v: unknown): v is string =>
  typeof v === "string" &&
  /^\d{4}-\d{2}-\d{2}$/.test(v) &&
  Number.isFinite(Date.parse(v + "T00:00:00Z")) &&
  new Date(v + "T00:00:00Z").toISOString().slice(0, 10) === v;
const units = new Set(
  "per_token per_audio_token per_image_token per_video_token per_reasoning_token per_1k_tokens per_second per_audio_second per_video_second per_character per_image per_pixel per_query per_request per_text_message per_page per_credit per_session per_1k_calls per_gb_per_day per_unit".split(
    " ",
  ),
);
const registryFeatureKeys = new Set([
  "supports_adaptive_thinking",
  "supports_anthropic_compaction",
  "supports_anthropic_thinking_payload",
  "supports_assistant_prefill",
  "supports_audio_input",
  "supports_audio_output",
  "supports_bedrock_converse_tool_result_images",
  "supports_bedrock_native_structured_output",
  "supports_bedrock_runtime_chat_completions_inline_reasoning",
  "supports_bedrock_runtime_chat_completions_response_format",
  "supports_bedrock_runtime_chat_completions_tools_with_reasoning",
  "supports_box_questions",
  "supports_computer_use",
  "supports_continuation",
  "supports_embedding_image_input",
  "supports_fast_mode",
  "supports_forced_tool_use",
  "supports_function_calling",
  "supports_image_input",
  "supports_image_size",
  "supports_legacy_thinking",
  "supports_low_reasoning_effort",
  "supports_max_reasoning_effort",
  "supports_mid_conversation_system",
  "supports_minimal_reasoning_effort",
  "supports_multimodal",
  "supports_native_streaming",
  "supports_native_structured_output",
  "supports_none_reasoning_effort",
  "supports_nova_canvas_image_edit",
  "supports_output_config",
  "supports_parallel_function_calling",
  "supports_parallel_tool_use_config",
  "supports_pdf_input",
  "supports_prompt_cache_breakpoint",
  "supports_prompt_caching",
  "supports_reasoning",
  "supports_regex_lookaround",
  "supports_response_schema",
  "supports_sampling_params",
  "supports_speed",
  "supports_system_messages",
  "supports_thinking_cache_preservation",
  "supports_tool_choice",
  "supports_tool_search",
  "supports_url_context",
  "supports_video_input",
  "supports_vision",
  "supports_web_search",
  "supports_xhigh_reasoning_effort",
]);
export function readRegistryOffer(value: unknown): RegistryOffer {
  if (
    !object(value) ||
    !["id", "provider", "model_id"].every((key) => text(value[key])) ||
    !object(value.limits) ||
    !texts(value.input_modalities) ||
    !texts(value.output_modalities) ||
    !object(value.features) ||
    !Array.isArray(value.prices)
  )
    throw new Error("Invalid public offer.");
  const limits: RegistryOffer["limits"] = {};
  for (const key of [
    "max_input_tokens",
    "max_output_tokens",
    "max_tokens",
  ] as const)
    if (Object.hasOwn(value.limits, key)) {
      if (!integer(value.limits[key])) throw new Error("Invalid public limit.");
      limits[key] = value.limits[key];
    }
  const features: Record<string, boolean> = {};
  for (const [key, published] of Object.entries(value.features)) {
    if (!registryFeatureKeys.has(key) || typeof published !== "boolean")
      throw new Error("Invalid published feature.");
    features[key] = published;
  }
  const prices = value.prices.map((price): RegistryPrice => {
    if (
      !object(price) ||
      !text(price.parameter) ||
      !decimal(price.amount) ||
      !["USD", "DBU"].includes(String(price.currency)) ||
      !units.has(String(price.unit)) ||
      (Object.hasOwn(price, "condition") && !text(price.condition))
    )
      throw new Error("Invalid exact public price.");
    return {
      parameter: price.parameter,
      amount: price.amount,
      currency: price.currency as RegistryPrice["currency"],
      unit: price.unit as string,
      ...(price.condition ? { condition: price.condition as string } : {}),
    };
  });
  const offer: RegistryOffer = {
    id: value.id as string,
    provider: value.provider as string,
    model_id: value.model_id as string,
    limits,
    input_modalities: [...value.input_modalities],
    output_modalities: [...value.output_modalities],
    features,
    prices,
    supported_endpoints: readPublishedEndpoints(value.supported_endpoints),
  };
  for (const key of ["mode", "successor_model", "name"] as const)
    if (Object.hasOwn(value, key)) {
      if (!text(value[key])) throw new Error("Invalid public offer metadata.");
      offer[key] = value[key];
    }
  for (const key of ["source_url", "deprecation_url"] as const)
    if (Object.hasOwn(value, key)) {
      const safe = publicRegistryLink(value[key]);
      if (safe) offer[key] = safe;
    }
  for (const key of ["deprecation_date", "release_date"] as const)
    if (Object.hasOwn(value, key)) {
      if (!date(value[key])) throw new Error("Invalid public source date.");
      offer[key] = value[key];
    }
  if (Object.hasOwn(value, "metadata_source")) {
    if (value.metadata_source !== "modelsdev")
      throw new Error("Invalid metadata origin.");
    offer.metadata_source = "modelsdev";
  }
  if (
    (offer.name || offer.release_date) &&
    offer.metadata_source !== "modelsdev"
  )
    throw new Error("Unattributed enrichment.");
  return offer;
}
export function readRegistryModel(value: unknown): RegistryModel {
  if (
    !object(value) ||
    !registryID(value.id) ||
    !text(value.model_id) ||
    !text(value.name) ||
    !texts(value.providers) ||
    !integer(value.offer_count) ||
    !Array.isArray(value.offers) ||
    !value.offers.length ||
    value.offer_count !== value.offers.length ||
    value.offers.length > 5000 ||
    (Object.hasOwn(value, "mode") && !text(value.mode))
  )
    throw new Error("Invalid public model family.");
  const offers = value.offers.map(readRegistryOffer);
  if (
    new Set(offers.map((row) => row.id)).size !== offers.length ||
    offers.some((row) => !(value.providers as string[]).includes(row.provider))
  )
    throw new Error("Invalid family offer identity.");
  if (
    offers.some(
      (offer) => offer.model_id !== value.model_id || offer.mode !== value.mode,
    ) ||
    new Set(offers.map((offer) => offer.provider)).size !==
      (value.providers as string[]).length
  )
    throw new Error("Mixed source family identity.");
  return {
    id: value.id,
    model_id: value.model_id,
    name: value.name,
    providers: [...value.providers],
    offer_count: value.offer_count,
    offers,
    ...(value.mode ? { mode: value.mode as string } : {}),
  };
}
export function readRegistrySnapshot(value: unknown): RegistrySnapshot {
  if (
    !object(value) ||
    !Array.isArray(value.sources) ||
    !value.sources.length ||
    value.sources.length > 2 ||
    !text(value.method) ||
    !Array.isArray(value.warnings) ||
    !value.warnings.every((v) => typeof v === "string")
  )
    throw new Error("Invalid source snapshot.");
  const sources = value.sources.map((source): RegistrySource => {
    if (
      !object(source) ||
      !["cost_map", "modelsdev"].includes(String(source.source)) ||
      source.source_url !==
        registrySourceURLs[source.source as keyof typeof registrySourceURLs] ||
      !integer(source.entry_count) ||
      (Object.hasOwn(source, "included_offer_count") &&
        !integer(source.included_offer_count)) ||
      (Object.hasOwn(source, "excluded_entry_count") &&
        !integer(source.excluded_entry_count)) ||
      source.license !== "MIT" ||
      source.license_url !==
        registryLicenseURLs[source.source as keyof typeof registrySourceURLs] ||
      !text(source.attribution) ||
      source.notice_url !== "/docs/security/third-party/" ||
      typeof source.license_notice !== "string" ||
      !source.license_notice.trim() ||
      /[\p{Cc}]/u.test(source.license_notice.replace(/[\r\n\t]/g, "")) ||
      typeof source.data_sha256 !== "string" ||
      !/^[a-f0-9]{64}$/.test(source.data_sha256) ||
      typeof source.fetched_at !== "string" ||
      !Number.isFinite(Date.parse(source.fetched_at)) ||
      typeof source.stale !== "boolean"
    )
      throw new Error("Invalid public source provenance.");
    return {
      source: source.source as RegistrySource["source"],
      source_url: source.source_url as string,
      data_sha256: source.data_sha256,
      fetched_at: source.fetched_at,
      stale: source.stale,
      entry_count: source.entry_count as number,
      ...(source.included_offer_count !== undefined
        ? { included_offer_count: source.included_offer_count as number }
        : {}),
      ...(source.excluded_entry_count !== undefined
        ? { excluded_entry_count: source.excluded_entry_count as number }
        : {}),
      license: "MIT",
      license_url: source.license_url as string,
      attribution: source.attribution as string,
      notice_url: "/docs/security/third-party/",
      license_notice: source.license_notice as string,
    };
  });
  if (
    new Set(sources.map((source) => source.source)).size !== sources.length ||
    !sources.some((source) => source.source === "cost_map")
  )
    throw new Error("Missing original price source.");
  if (
    Object.hasOwn(value, "providers_enabled") &&
    typeof value.providers_enabled !== "boolean"
  )
    throw new Error("Invalid public provider availability.");
  if (
    Object.hasOwn(value, "compare_enabled") &&
    typeof value.compare_enabled !== "boolean"
  )
    throw new Error("Invalid comparison availability.");
  if (
    Object.hasOwn(value, "cost_comparison_enabled") &&
    typeof value.cost_comparison_enabled !== "boolean"
  )
    throw new Error("Invalid cost comparison availability.");
  for (const key of [
    "coding_benchmarks_enabled",
    "value_benchmarks_enabled",
    "lifecycle_enabled",
    "history_enabled",
    "rss_enabled",
    "general_benchmarks_enabled",
    "hub_enabled",
    "docs_enabled",
  ])
    if (Object.hasOwn(value, key) && typeof value[key] !== "boolean")
      throw new Error("Invalid public benchmark availability.");
  // An unusable documentation root only hides the links; it never
  // takes the registry page down.
  return {
    ...(docsSiteRoot(value.docs_site_url) !== undefined
      ? { docs_site_url: value.docs_site_url as string }
      : {}),
    ...(Object.hasOwn(value, "general_benchmarks_enabled")
      ? {
          general_benchmarks_enabled:
            value.general_benchmarks_enabled as boolean,
        }
      : {}),
    ...(Object.hasOwn(value, "docs_enabled")
      ? { docs_enabled: value.docs_enabled as boolean }
      : {}),
    ...(Object.hasOwn(value, "hub_enabled")
      ? { hub_enabled: value.hub_enabled as boolean }
      : {}),
    ...(Object.hasOwn(value, "lifecycle_enabled")
      ? { lifecycle_enabled: value.lifecycle_enabled as boolean }
      : {}),
    ...(Object.hasOwn(value, "history_enabled")
      ? { history_enabled: value.history_enabled as boolean }
      : {}),
    ...(Object.hasOwn(value, "rss_enabled")
      ? { rss_enabled: value.rss_enabled as boolean }
      : {}),
    ...(Object.hasOwn(value, "coding_benchmarks_enabled")
      ? {
          coding_benchmarks_enabled: value.coding_benchmarks_enabled as boolean,
        }
      : {}),
    ...(Object.hasOwn(value, "value_benchmarks_enabled")
      ? { value_benchmarks_enabled: value.value_benchmarks_enabled as boolean }
      : {}),
    ...(Object.hasOwn(value, "cost_comparison_enabled")
      ? { cost_comparison_enabled: value.cost_comparison_enabled as boolean }
      : {}),
    ...(Object.hasOwn(value, "compare_enabled")
      ? { compare_enabled: value.compare_enabled as boolean }
      : {}),
    ...(Object.hasOwn(value, "providers_enabled")
      ? { providers_enabled: value.providers_enabled as boolean }
      : {}),
    sources,
    method: value.method,
    warnings: [...value.warnings] as string[],
  };
}
export function readRegistryList(
  value: unknown,
  expected: { offset: number; limit: number },
): RegistryList {
  const snapshot = readRegistrySnapshot(value);
  if (
    !object(value) ||
    !integer(value.total) ||
    !integer(value.limit) ||
    value.limit < 1 ||
    value.limit > 200 ||
    !integer(value.offset) ||
    value.offset > 10000 ||
    value.offset !== expected.offset ||
    value.limit !== expected.limit ||
    !Array.isArray(value.models) ||
    value.models.length > value.limit ||
    value.models.length > Math.max(value.total - value.offset, 0)
  )
    throw new Error("Invalid catalog page.");
  let models = value.models.map(readRegistryModel);
  if (new Set(models.map((row) => row.id)).size !== models.length)
    throw new Error("Duplicate family ID.");
  if (typeof value.filters_enabled !== "boolean")
    throw new Error("Missing public filter state.");
  const facets = readRegistryFacets(value.facets, value.filters_enabled);
  if (value.filters_enabled)
    models = models.map((model, index) => ({
      ...model,
      ...readRegistryResearch((value.models as unknown[])[index], model),
    }));
  else if (
    (value.models as Record<string, unknown>[]).some(
      (model) =>
        Object.hasOwn(model, "matching_offer_ids") ||
        Object.hasOwn(model, "columns"),
    )
  )
    throw new Error("Unexpected disabled research fields.");
  return {
    ...snapshot,
    filters_enabled: value.filters_enabled,
    facets,
    total: value.total,
    limit: value.limit,
    offset: value.offset,
    models,
  };
}
export function readRegistryDetail(value: unknown, id: string): RegistryDetail {
  const snapshot = readRegistrySnapshot(value);
  if (!object(value)) throw new Error("Invalid model page.");
  const model = readRegistryModel(value.model);
  if (model.id !== id) throw new Error("Model identity mismatch.");
  return { ...snapshot, model };
}
export const registryRate = (price: RegistryPrice) =>
  `${price.currency === "USD" ? "$" : "DBU "}${price.amount} / ${price.unit.replace(/^per_/, "").replaceAll("_", " ")}`;

export const registryChatExample = [
  ': "${GATEWAY_BASE_URL:?Set your gateway URL}"',
  ': "${GATEWAY_MODEL_ALIAS:?Set an alias configured by your operator}"',
  ': "${GATEWAY_API_KEY:?Set your authorized gateway key}"',
  'jq -n --arg model "$GATEWAY_MODEL_ALIAS" \\',
  '  \'{model:$model,messages:[{role:"user",content:"Hello"}]}\' | \\',
  '  curl --fail-with-body -sS "$GATEWAY_BASE_URL/v1/chat/completions" \\',
  '  -H "Authorization: Bearer $GATEWAY_API_KEY" \\',
  "  -H 'Content-Type: application/json' --data-binary @-",
].join("\n");

export type RegistrySettingsView = {
  version: number;
  override: null | RegistryPolicy;
  effective: RegistryPolicy;
  sources: {
    fetch_timeout: "default" | "yaml" | "console";
    cache_ttl: "default" | "yaml" | "console";
    sources: "default" | "yaml" | "console";
  };
  restart_required: false;
  applies_to: "new_fetches_and_cache_lookups";
};
export type RegistryPolicy = {
  fetch_timeout: string;
  cache_ttl: string;
  sources: { cost_map: true; modelsdev: boolean };
};
export function readRegistrySettings(value: unknown): RegistrySettingsView {
  const policy = (v: unknown): v is RegistryPolicy =>
    object(v) &&
    text(v.fetch_timeout) &&
    text(v.cache_ttl) &&
    object(v.sources) &&
    v.sources.cost_map === true &&
    typeof v.sources.modelsdev === "boolean";
  if (
    !object(value) ||
    !integer(value.version) ||
    !policy(value.effective) ||
    (value.override !== null && !policy(value.override)) ||
    !object(value.sources) ||
    !["fetch_timeout", "cache_ttl", "sources"].every((key) =>
      ["default", "yaml", "console"].includes(
        String((value.sources as Record<string, unknown>)[key]),
      ),
    ) ||
    value.restart_required !== false ||
    value.applies_to !== "new_fetches_and_cache_lookups"
  )
    throw new Error("Invalid public registry policy.");
  const own = (v: RegistryPolicy): RegistryPolicy => ({
    fetch_timeout: v.fetch_timeout,
    cache_ttl: v.cache_ttl,
    sources: { cost_map: true, modelsdev: v.sources.modelsdev },
  });
  return {
    version: value.version,
    override:
      value.override === null ? null : own(value.override as RegistryPolicy),
    effective: own(value.effective),
    sources: {
      fetch_timeout: value.sources
        .fetch_timeout as RegistrySettingsView["sources"]["fetch_timeout"],
      cache_ttl: value.sources
        .cache_ttl as RegistrySettingsView["sources"]["cache_ttl"],
      sources: value.sources
        .sources as RegistrySettingsView["sources"]["sources"],
    },
    restart_required: false,
    applies_to: "new_fetches_and_cache_lookups",
  };
}

export const registryPythonExample = [
  "import os",
  "from openai import OpenAI",
  "",
  "client = OpenAI(",
  '    api_key=os.environ["GATEWAY_API_KEY"],',
  '    base_url=os.environ["GATEWAY_BASE_URL"].rstrip("/") + "/v1",',
  ")",
  "response = client.chat.completions.create(",
  '    model=os.environ["GATEWAY_MODEL_ALIAS"],',
  '    messages=[{"role": "user", "content": "Hello"}],',
  ")",
  "print(response.choices[0].message.content)",
].join("\n");
export const registryYAMLExample = [
  "# Configuration fragment: merge with your existing authorized gateway config.",
  "# OpenAI-compatible upstream only. Replace every operator placeholder.",
  "providers:",
  "  - id: operator-provider",
  "    protocol: openai",
  '    base_url: "<operator-provider-base-url>"',
  "    api_key_env: OPERATOR_PROVIDER_API_KEY",
  "models:",
  "  - id: operator-chat-alias",
  "    capabilities: [chat]",
  "    targets:",
  "      - provider: operator-provider",
  '        model: "<operator-upstream-model-id>"',
].join("\n");

export function uniqueSourceText(...groups: string[][]): string[] {
  return [...new Set(groups.flat())];
}
