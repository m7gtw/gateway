import {
  readRegistrySnapshot,
  readRegistryOffer,
  type RegistrySnapshot,
  type RegistryOffer,
  registryID,
  publicRegistryLink,
} from "./publicRegistry.ts";
export const providerSorts = {
  provider: "Provider",
  models: "Model/service listings",
  offers: "Original offers",
  input_lowest: "Lowest input rate count",
  output_lowest: "Lowest output rate count",
  cache_read_lowest: "Lowest cache read count",
  cache_write_lowest: "Lowest cache write count",
} as const;
export type ProviderSort = keyof typeof providerSorts;
export type ProviderRoute =
  | {
      kind: "index";
      q: string;
      offset: number;
      endpoint?: string;
      sort?: ProviderSort;
      direction?: "asc" | "desc";
    }
  | {
      kind: "provider";
      id: string;
      q: string;
      offset: number;
      endpoint?: string;
    }
  | { kind: "invalid" };
export const registryProviderID = (v: unknown): v is string =>
  typeof v === "string" && /^p_[a-f0-9]{64}$/.test(v);
export const registryProviderPath = (id: string) =>
  registryProviderID(id) ? `/registry/providers/${id}` : "/registry/providers";
export { validPublishedEndpoint } from "./registryEndpoints.ts";
import { validPublishedEndpoint } from "./registryEndpoints.ts";
export function registryProviderRoute(
  path: string,
  search: string,
): ProviderRoute {
  const index =
      path === "/registry/providers" || path === "/registry/providers/",
    match = /^\/registry\/providers\/(p_[a-f0-9]{64})\/?$/.exec(path);
  if (!index && !match) return { kind: "invalid" };
  const p = new URLSearchParams(search),
    allowed = index
      ? ["q", "offset", "endpoint", "sort", "direction"]
      : ["q", "offset", "endpoint"];
  if (
    [...p.keys()].some(
      (key) => !allowed.includes(key) || p.getAll(key).length > 1,
    )
  )
    return { kind: "invalid" };
  const q = p.get("q") || "",
    offset = p.get("offset") || "0",
    endpoint = p.get("endpoint"),
    sort = p.get("sort"),
    direction = p.get("direction");
  if (
    new TextEncoder().encode(q).length > 256 ||
    /[\p{Cc}]/u.test(q) ||
    !/^(0|[1-9]\d{0,4})$/.test(offset) ||
    Number(offset) > 10000 ||
    (endpoint !== null && !validPublishedEndpoint(endpoint)) ||
    (sort !== null && !Object.hasOwn(providerSorts, sort)) ||
    (direction !== null && !["asc", "desc"].includes(direction))
  )
    return { kind: "invalid" };
  const common = {
    q,
    offset: Number(offset),
    ...(endpoint !== null ? { endpoint } : {}),
  };
  return index
    ? {
        kind: "index",
        ...common,
        ...(sort !== null ? { sort: sort as ProviderSort } : {}),
        ...(direction !== null
          ? { direction: direction as "asc" | "desc" }
          : {}),
      }
    : { kind: "provider", id: match![1], ...common };
}
export function registryProviderURL(
  route: Exclude<ProviderRoute, { kind: "invalid" }>,
  patch: Partial<{
    q: string;
    offset: number;
    endpoint: string | undefined;
    sort: ProviderSort | undefined;
    direction: "asc" | "desc" | undefined;
  }> = {},
): string {
  const state = { ...route, ...patch },
    p = new URLSearchParams();
  if (state.q) p.set("q", state.q);
  if (state.offset) p.set("offset", String(state.offset));
  if (state.endpoint) p.set("endpoint", state.endpoint);
  if (state.kind === "index") {
    if (state.sort) p.set("sort", state.sort);
    if (state.direction) p.set("direction", state.direction);
  }
  return (
    (state.kind === "index"
      ? "/registry/providers"
      : registryProviderPath(state.id)) + (p.size ? "?" + p.toString() : "")
  );
}
export const registryProviderSearchURL = (provider: string) =>
  new TextEncoder().encode(provider).length <= 256
    ? registryProviderURL({ kind: "index", q: provider, offset: 0 })
    : "/registry/providers";
export type PriceCoverage = {
  priced_models: number;
  eligible_models: number;
  lowest_models: number;
  tied_models: number;
};
export const coverageKeys = [
  "input_price",
  "output_price",
  "cache_read_price",
  "cache_write_price",
] as const;
export type ProviderRecord = {
  id: string;
  provider_id: string;
  name: string;
  docs_url?: string;
  api_url?: string;
  metadata_source?: "modelsdev";
  model_count: number;
  offer_count: number;
  modes: string[];
  supported_endpoints: string[];
  price_coverage: Record<(typeof coverageKeys)[number], PriceCoverage>;
};
export type ProviderOffer = {
  model_group_id: string;
  model_id: string;
  mode?: string;
  offer: RegistryOffer;
};
export type ProviderIndex = RegistrySnapshot & {
  providers_enabled: true;
  total: number;
  limit: number;
  offset: number;
  providers: ProviderRecord[];
  facets: { supported_endpoints: string[] };
};
export type ProviderDetail = RegistrySnapshot & {
  providers_enabled: true;
  provider: ProviderRecord;
  total: number;
  limit: number;
  offset: number;
  offers: ProviderOffer[];
};
const object = (v: unknown): v is Record<string, unknown> =>
  v !== null && typeof v === "object" && !Array.isArray(v);
const text = (v: unknown): v is string =>
  typeof v === "string" && !!v && !/[\p{Cc}]/u.test(v);
const integer = (v: unknown): v is number =>
  Number.isSafeInteger(v) && Number(v) >= 0;
const strings = (v: unknown): v is string[] =>
  Array.isArray(v) && v.every(text) && new Set(v).size === v.length;
const endpoints = (v: unknown): v is string[] =>
  strings(v) && v.every(validPublishedEndpoint);
function readProvider(value: unknown): ProviderRecord {
  if (
    !object(value) ||
    !registryProviderID(value.id) ||
    !text(value.provider_id) ||
    !text(value.name) ||
    !integer(value.model_count) ||
    !integer(value.offer_count) ||
    value.model_count < 1 ||
    value.offer_count < 1 ||
    value.model_count > value.offer_count ||
    !strings(value.modes) ||
    !endpoints(value.supported_endpoints) ||
    !object(value.price_coverage)
  )
    throw new Error("Invalid public source provider.");
  const coverage = {} as ProviderRecord["price_coverage"];
  for (const key of coverageKeys) {
    const item = value.price_coverage[key];
    if (
      !object(item) ||
      ![
        "priced_models",
        "eligible_models",
        "lowest_models",
        "tied_models",
      ].every((name) => integer(item[name])) ||
      Number(item.priced_models) > value.model_count ||
      Number(item.eligible_models) > Number(item.priced_models) ||
      Number(item.lowest_models) > Number(item.eligible_models) ||
      Number(item.tied_models) > Number(item.lowest_models)
    )
      throw new Error("Invalid comparable source counts.");
    coverage[key] = {
      priced_models: item.priced_models as number,
      eligible_models: item.eligible_models as number,
      lowest_models: item.lowest_models as number,
      tied_models: item.tied_models as number,
    };
  }
  const provider: ProviderRecord = {
    id: value.id,
    provider_id: value.provider_id,
    name: value.name,
    model_count: value.model_count,
    offer_count: value.offer_count,
    modes: [...value.modes],
    supported_endpoints: [...value.supported_endpoints],
    price_coverage: coverage,
  };
  if (Object.hasOwn(value, "metadata_source")) {
    if (value.metadata_source !== "modelsdev")
      throw new Error("Unknown provider metadata origin.");
    provider.metadata_source = "modelsdev";
  }
  if (
    !provider.metadata_source &&
    (value.name !== value.provider_id ||
      value.docs_url !== undefined ||
      value.api_url !== undefined)
  )
    throw new Error("Unattributed provider metadata.");
  for (const key of ["docs_url", "api_url"] as const)
    if (Object.hasOwn(value, key)) {
      const url = publicRegistryLink(value[key]);
      if (url && !/[{}]|%7[bBdD]/.test(url)) provider[key] = url;
    }
  return provider;
}
function readPage(value: unknown, expected: { offset: number; limit: number }) {
  const snapshot = readRegistrySnapshot(value);
  if (
    !object(value) ||
    value.providers_enabled !== true ||
    !integer(value.total) ||
    !integer(value.limit) ||
    value.limit < 1 ||
    value.limit > 200 ||
    !integer(value.offset) ||
    value.offset > 10000 ||
    value.offset !== expected.offset ||
    value.limit !== expected.limit
  )
    throw new Error("Invalid provider research page.");
  return {
    ...snapshot,
    providers_enabled: true as const,
    total: value.total,
    limit: value.limit,
    offset: value.offset,
  };
}
export function readProviderIndex(
  value: unknown,
  expected: { offset: number; limit: number },
): ProviderIndex {
  const page = readPage(value, expected);
  if (
    !object(value) ||
    !Array.isArray(value.providers) ||
    value.providers.length > page.limit ||
    value.providers.length > Math.max(page.total - page.offset, 0) ||
    !object(value.facets) ||
    !endpoints(value.facets.supported_endpoints)
  )
    throw new Error("Invalid provider index.");
  const providers = value.providers.map(readProvider);
  if (
    providers.some((provider) => provider.metadata_source === "modelsdev") &&
    !page.sources.some((source) => source.source === "modelsdev")
  )
    throw new Error("Missing provider metadata source snapshot.");
  if (
    new Set(providers.map((row) => row.id)).size !== providers.length ||
    new Set(providers.map((row) => row.provider_id)).size !== providers.length
  )
    throw new Error("Duplicate public provider identity.");
  return {
    ...page,
    providers,
    facets: { supported_endpoints: [...value.facets.supported_endpoints] },
  };
}
export function readProviderDetail(
  value: unknown,
  id: string,
  expected: { offset: number; limit: number },
): ProviderDetail {
  const page = readPage(value, expected);
  if (
    !object(value) ||
    !Array.isArray(value.offers) ||
    value.offers.length > page.limit ||
    value.offers.length > Math.max(page.total - page.offset, 0)
  )
    throw new Error("Invalid provider offers page.");
  const provider = readProvider(value.provider);
  if (
    provider.metadata_source === "modelsdev" &&
    !page.sources.some((source) => source.source === "modelsdev")
  )
    throw new Error("Missing provider metadata source snapshot.");
  if (page.total > provider.offer_count)
    throw new Error("Provider page exceeds full source offers.");
  if (provider.id !== id) throw new Error("Provider identity changed.");
  const offers = value.offers.map((row): ProviderOffer => {
    if (!object(row) || !registryID(row.model_group_id) || !text(row.model_id))
      throw new Error("Invalid provider family link.");
    const offer = readRegistryOffer(row.offer);
    if (
      offer.provider !== provider.provider_id ||
      offer.model_id !== row.model_id ||
      offer.mode !== row.mode
    )
      throw new Error("Mismatched original provider offer.");
    return {
      model_group_id: row.model_group_id,
      model_id: row.model_id,
      offer,
      ...(offer.mode ? { mode: offer.mode } : {}),
    };
  });
  if (new Set(offers.map((row) => row.offer.id)).size !== offers.length)
    throw new Error("Duplicate original provider offer.");
  return { ...page, provider, offers };
}
