import type { RegistryModel } from "./publicRegistry";
export const registrySorts = {
  model: "Model",
  release: "Release date",
  input_limit: "Input limit",
  output_limit: "Output limit",
  input_price: "Input rate",
  output_price: "Output rate",
  cache_read_price: "Cache read rate",
  cache_write_price: "Cache write rate",
} as const;
export type RegistrySort = keyof typeof registrySorts;
export type RegistryFilters = {
  provider?: string;
  mode?: string;
  input_modalities?: string[];
  output_modality?: string;
  min_input_tokens?: string;
  min_output_tokens?: string;
  tools?: boolean;
  json?: boolean;
  reasoning?: boolean;
  cache?: boolean;
  zero_listed_price?: boolean;
  deprecation?: "published" | "unknown";
  sort?: RegistrySort;
  direction?: "asc" | "desc";
};
export const registryFilterKeys = [
  "provider",
  "mode",
  "input_modalities",
  "output_modality",
  "min_input_tokens",
  "min_output_tokens",
  "tools",
  "json",
  "reasoning",
  "cache",
  "zero_listed_price",
  "deprecation",
  "sort",
  "direction",
] as const;
export function readRegistryFilterQuery(
  params: URLSearchParams,
): RegistryFilters | null {
  const out: RegistryFilters = {};
  for (const key of registryFilterKeys) {
    if (params.getAll(key).length > 1) return null;
    const value = params.get(key);
    if (value === null) continue;
    if (!value || /[\p{Cc}]/u.test(value)) return null;
    if (key === "provider" || key === "mode") {
      if (
        new TextEncoder().encode(value).length > 4096 ||
        value.trim() !== value
      )
        return null;
      out[key] = value;
    } else if (key === "input_modalities") {
      const parts = value.split(",");
      if (
        parts.length > 8 ||
        new Set(parts).size !== parts.length ||
        parts.some(
          (item) =>
            !item ||
            new TextEncoder().encode(item).length > 64 ||
            item.trim() !== item,
        )
      )
        return null;
      out[key] = parts;
    } else if (key === "output_modality") {
      if (new TextEncoder().encode(value).length > 64 || value.trim() !== value)
        return null;
      out[key] = value;
    } else if (key === "min_input_tokens" || key === "min_output_tokens") {
      if (
        !/^(0|[1-9]\d{0,15})$/.test(value) ||
        BigInt(value) > 9007199254740991n
      )
        return null;
      out[key] = value;
    } else if (key === "sort") {
      if (!Object.hasOwn(registrySorts, value)) return null;
      out.sort = value as RegistrySort;
    } else if (key === "direction") {
      if (value !== "asc" && value !== "desc") return null;
      out.direction = value;
    } else if (key === "deprecation") {
      if (value !== "published" && value !== "unknown") return null;
      out.deprecation = value;
    } else {
      if (value !== "true" && value !== "false") return null;
      out[key] = value === "true";
    }
  }
  return out;
}
export function appendRegistryFilters(
  params: URLSearchParams,
  filters: RegistryFilters,
) {
  for (const key of registryFilterKeys) {
    const value = filters[key];
    if (value !== undefined)
      params.set(key, Array.isArray(value) ? value.join(",") : String(value));
  }
  return params;
}
export type RegistryFacets = {
  providers: string[];
  modes: string[];
  input_modalities: string[];
  output_modalities: string[];
};
export type RegistryMetric = {
  value: string;
  offer_id: string;
  provider: string;
  parameter: string;
  unit: "tokens" | "date" | "per_token";
  source: "cost_map" | "modelsdev";
  currency?: "USD";
};
export type RegistryColumns = Partial<
  Record<Exclude<RegistrySort, "model">, RegistryMetric>
>;
export type RegistryResearch = {
  matching_offer_ids: string[];
  columns: RegistryColumns;
};
const object = (v: unknown): v is Record<string, unknown> =>
  v !== null && typeof v === "object" && !Array.isArray(v);
const text = (v: unknown): v is string =>
  typeof v === "string" && !!v && !/[\p{Cc}]/u.test(v);
const strings = (v: unknown): v is string[] =>
  Array.isArray(v) && v.every(text) && new Set(v).size === v.length;
const decimal = (v: unknown): v is string =>
  typeof v === "string" && /^(0|[1-9]\d*)(?:\.\d+)?$/.test(v);
const date = (v: unknown): v is string =>
  typeof v === "string" &&
  /^\d{4}-\d{2}-\d{2}$/.test(v) &&
  Number.isFinite(Date.parse(v + "T00:00:00Z")) &&
  new Date(v + "T00:00:00Z").toISOString().slice(0, 10) === v;
export function readRegistryFacets(
  value: unknown,
  enabled: boolean,
): RegistryFacets {
  if (
    !object(value) ||
    !["providers", "modes", "input_modalities", "output_modalities"].every(
      (key) =>
        strings(value[key]) &&
        (enabled || (value[key] as string[]).length === 0),
    )
  )
    throw new Error("Invalid public filter facets.");
  return {
    providers: [...(value.providers as string[])],
    modes: [...(value.modes as string[])],
    input_modalities: [...(value.input_modalities as string[])],
    output_modalities: [...(value.output_modalities as string[])],
  };
}
const parameters = {
  input_limit: "max_input_tokens",
  output_limit: "max_output_tokens",
  release: "release_date",
  input_price: "input_cost_per_token",
  output_price: "output_cost_per_token",
  cache_read_price: "cache_read_input_token_cost",
  cache_write_price: "cache_creation_input_token_cost",
} as const;
export function readRegistryResearch(
  value: unknown,
  model: RegistryModel,
): RegistryResearch {
  if (
    !object(value) ||
    !strings(value.matching_offer_ids) ||
    !value.matching_offer_ids.length ||
    !object(value.columns)
  )
    throw new Error("Invalid matching public offers.");
  const ids = [...value.matching_offer_ids];
  if (ids.some((id) => !model.offers.some((offer) => offer.id === id)))
    throw new Error("Unknown matching public offer.");
  const columns: RegistryColumns = {};
  for (const key of Object.keys(value.columns)) {
    if (!Object.hasOwn(parameters, key))
      throw new Error("Unknown research column.");
    const name = key as keyof typeof parameters,
      metric = value.columns[key];
    if (
      !object(metric) ||
      !text(metric.offer_id) ||
      !ids.includes(metric.offer_id) ||
      !text(metric.provider) ||
      metric.parameter !== parameters[name]
    )
      throw new Error("Unattributed research metric.");
    const offer = model.offers.find((offer) => offer.id === metric.offer_id)!;
    if (offer.provider !== metric.provider)
      throw new Error("Research provider mismatch.");
    if (name === "release") {
      if (
        !date(metric.value) ||
        metric.unit !== "date" ||
        metric.source !== "modelsdev" ||
        metric.currency !== undefined ||
        offer.metadata_source !== "modelsdev" ||
        offer.release_date !== metric.value
      )
        throw new Error("Unproven source release date.");
    } else if (name === "input_limit" || name === "output_limit") {
      if (
        typeof metric.value !== "string" ||
        !/^(0|[1-9]\d*)$/.test(metric.value) ||
        metric.unit !== "tokens" ||
        metric.source !== "cost_map" ||
        metric.currency !== undefined ||
        String(offer.limits[parameters[name]]) !== metric.value
      )
        throw new Error("Unproven named token limit.");
    } else if (
      !decimal(metric.value) ||
      metric.unit !== "per_token" ||
      metric.source !== "cost_map" ||
      metric.currency !== "USD" ||
      !offer.prices.some(
        (price) =>
          price.parameter === metric.parameter &&
          price.amount === metric.value &&
          price.currency === "USD" &&
          price.unit === "per_token" &&
          price.condition === undefined,
      )
    )
      throw new Error("Unproven base text price.");
    columns[name] = {
      value: metric.value as string,
      offer_id: metric.offer_id,
      provider: metric.provider,
      parameter: metric.parameter as string,
      unit: metric.unit as RegistryMetric["unit"],
      source: metric.source as RegistryMetric["source"],
      ...(metric.currency === "USD" ? { currency: "USD" as const } : {}),
    };
  }
  return { matching_offer_ids: ids, columns };
}
