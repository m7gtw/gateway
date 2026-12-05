export const publicCatalogSources: Record<string, string> = {
  openrouter: "OpenRouter",
  deepinfra: "DeepInfra",
  cost_map: "Community cost map",
  modelsdev: "models.dev",
};

export type CatalogModel = {
  id: string;
  name: string;
  source: string;
  provider?: string;
  mode?: string;
  context_length?: number;
  input_modalities?: string[];
  output_modalities?: string[];
  tags?: string[];
  parameters?: string[];
  pricing?: Record<string, unknown>;
  metadata?: Record<string, unknown>;
  active?: boolean;
  deprecated?: boolean | number | string | null;
  shutdown_date?: string;
  expiration_date?: string;
  replaced_by?: string;
};
export type CatalogSnapshot = {
  source: string;
  source_url: string;
  fetched_at: string;
  stale?: boolean;
  models: CatalogModel[];
};
export type CatalogSourceState = {
  source: string;
  state: "fresh" | "stale" | "unknown" | "unavailable";
  fetched_at?: string;
  source_url?: string;
};
export type CatalogResult = {
  models: CatalogModel[];
  sources: CatalogSourceState[];
};

const record = (value: unknown): value is Record<string, unknown> =>
  value !== null && typeof value === "object" && !Array.isArray(value);
const stringList = (value: unknown) =>
  Array.isArray(value) && value.every((entry) => typeof entry === "string");

// Validate typed published data before any map/join/render. Unknown extension
// fields are ignored; malformed present fields never become optimistic defaults.
export function readCatalogSnapshot(
  value: unknown,
  expectedSource: string,
): CatalogSnapshot {
  if (
    !record(value) ||
    typeof value.source !== "string" ||
    !value.source ||
    value.source !== expectedSource ||
    typeof value.source_url !== "string" ||
    typeof value.fetched_at !== "string" ||
    !Number.isFinite(Date.parse(value.fetched_at)) ||
    (Object.hasOwn(value, "stale") && typeof value.stale !== "boolean") ||
    !Array.isArray(value.models)
  )
    throw new Error("Unexpected catalog response");
  const models = value.models.map((entry): CatalogModel => {
    if (
      !record(entry) ||
      typeof entry.id !== "string" ||
      !entry.id ||
      typeof entry.name !== "string" ||
      (Object.hasOwn(entry, "source") &&
        (typeof entry.source !== "string" ||
          (expectedSource !== "connection" && entry.source !== value.source)))
    )
      throw new Error("Unexpected catalog model");
    for (const field of [
      "provider",
      "mode",
      "shutdown_date",
      "expiration_date",
      "replaced_by",
    ])
      if (Object.hasOwn(entry, field) && typeof entry[field] !== "string")
        throw new Error("Unexpected catalog model");
    for (const field of [
      "input_modalities",
      "output_modalities",
      "tags",
      "parameters",
    ])
      if (Object.hasOwn(entry, field) && !stringList(entry[field]))
        throw new Error("Unexpected catalog model");
    if (
      Object.hasOwn(entry, "context_length") &&
      (typeof entry.context_length !== "number" ||
        !Number.isSafeInteger(entry.context_length) ||
        entry.context_length < 0)
    )
      throw new Error("Unexpected catalog context");
    if (Object.hasOwn(entry, "active") && typeof entry.active !== "boolean")
      throw new Error("Unexpected catalog lifecycle");
    if (
      Object.hasOwn(entry, "deprecated") &&
      entry.deprecated !== null &&
      !["boolean", "number", "string"].includes(typeof entry.deprecated)
    )
      throw new Error("Unexpected catalog lifecycle");
    if (
      typeof entry.deprecated === "number" &&
      !Number.isFinite(entry.deprecated)
    )
      throw new Error("Unexpected catalog lifecycle");
    for (const field of ["pricing", "metadata"])
      if (
        Object.hasOwn(entry, field) &&
        entry[field] !== null &&
        !record(entry[field])
      )
        throw new Error("Unexpected catalog details");
    return {
      ...entry,
      ...(entry.pricing === null ? { pricing: undefined } : {}),
      ...(entry.metadata === null ? { metadata: undefined } : {}),
      source:
        expectedSource === "connection"
          ? entry.source || value.source
          : value.source,
    } as CatalogModel;
  });
  return {
    source: value.source,
    source_url: value.source_url,
    fetched_at: value.fetched_at,
    ...(Object.hasOwn(value, "stale") ? { stale: value.stale as boolean } : {}),
    models,
  };
}

export function catalogResult(snapshot: CatalogSnapshot): CatalogResult {
  return {
    models: snapshot.models,
    sources: [
      {
        source: snapshot.source,
        source_url: snapshot.source_url,
        fetched_at: snapshot.fetched_at,
        state:
          snapshot.stale === true
            ? "stale"
            : snapshot.stale === false
              ? "fresh"
              : "unknown",
      },
    ],
  };
}

// Each feed retains its own identity and timestamp; failures never masquerade
// as a successful combined snapshot or expose a transport's raw error text.
export function mergeCatalogResults(
  sources: string[],
  results: PromiseSettledResult<unknown>[],
): CatalogResult {
  const combined: CatalogResult = { models: [], sources: [] };
  sources.forEach((source, index) => {
    const result = results[index];
    try {
      if (!result || result.status !== "fulfilled")
        throw new Error("Unavailable");
      const parsed = catalogResult(readCatalogSnapshot(result.value, source));
      combined.models.push(...parsed.models);
      combined.sources.push(...parsed.sources);
    } catch {
      combined.sources.push({ source, state: "unavailable" });
    }
  });
  return combined;
}

// Only known public feed hosts become navigation targets. Account/connection
// URLs remain server metadata, not links or executable input from the response.
export function catalogSourceLink(
  source: string,
  value: string | undefined,
): string | null {
  const hosts: Record<string, string> = {
    openrouter: "openrouter.ai",
    deepinfra: "api.deepinfra.com",
    cost_map: "raw.githubusercontent.com",
    modelsdev: "models.dev",
  };
  if (!value || !hosts[source]) return null;
  try {
    const url = new URL(value);
    return url.protocol === "https:" &&
      url.host === hosts[source] &&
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
