import { deprecationLabel } from "./catalogPricing.ts";

export type CatalogEntry = {
  id: string;
  name: string;
  provider?: string;
  mode?: string;
  context_length?: number;
  input_modalities?: string[];
  output_modalities?: string[];
  tags?: string[];
  parameters?: string[];
  active?: boolean;
  deprecated?: boolean | number | string | null;
  shutdown_date?: string;
  expiration_date?: string;
  replaced_by?: string;
};

export type CatalogFilters = {
  query: string;
  provider: string;
  mode: string;
  modality: string;
  minContext: number;
  lifecycle?: "" | "listed" | "scheduled" | "deprecated" | "inactive";
  sort: "published" | "name" | "context";
};

export function exploreCatalog<T extends CatalogEntry>(
  models: T[],
  filters: CatalogFilters,
  now = Date.now(),
): T[] {
  const query = filters.query.trim().toLowerCase();
  const matches = models.filter((model) => {
    if (
      filters.lifecycle &&
      catalogLifecycle(model, now).state !== filters.lifecycle
    )
      return false;
    if (filters.provider && model.provider !== filters.provider) return false;
    if (filters.mode && model.mode !== filters.mode) return false;
    if (
      filters.modality &&
      ![
        ...(model.input_modalities || []),
        ...(model.output_modalities || []),
      ].includes(filters.modality)
    )
      return false;
    if (filters.minContext && (model.context_length || 0) < filters.minContext)
      return false;
    if (!query) return true;
    return `${model.id} ${model.name} ${model.provider || ""} ${model.mode || ""} ${(model.tags || []).join(" ")} ${(model.parameters || []).join(" ")} ${model.replaced_by || ""} ${model.shutdown_date || ""} ${model.expiration_date || ""}`
      .toLowerCase()
      .includes(query);
  });
  if (filters.sort === "name")
    return matches.sort(
      (a, b) => a.name.localeCompare(b.name) || a.id.localeCompare(b.id),
    );
  if (filters.sort === "context")
    return matches.sort(
      (a, b) =>
        (b.context_length || 0) - (a.context_length || 0) ||
        a.id.localeCompare(b.id),
    );
  return matches;
}

export function catalogPage<T>(
  items: T[],
  requestedPage: number,
  pageSize = 25,
) {
  const size =
    Number.isFinite(pageSize) && pageSize > 0 ? Math.trunc(pageSize) || 1 : 25;
  const pages = Math.max(1, Math.ceil(items.length / size));
  const page = Number.isFinite(requestedPage)
    ? Math.min(Math.max(Math.trunc(requestedPage), 1), pages)
    : 1;
  return { page, pages, items: items.slice((page - 1) * size, page * size) };
}

export function catalogLifecycle(
  model: CatalogEntry,
  now = Date.now(),
): {
  state: "listed" | "scheduled" | "deprecated" | "inactive";
  label: string;
} {
  if (model.active === false) return { state: "inactive", label: "Inactive" };
  const shutdown = model.shutdown_date || model.expiration_date;
  if (shutdown && Number.isFinite(Date.parse(shutdown))) {
    const state = Date.parse(shutdown) > now ? "scheduled" : "inactive";
    return {
      state,
      label: `${model.shutdown_date ? "Shuts down" : "Expires"} ${shutdown}`,
    };
  }
  const label = deprecationLabel(model.deprecated, now);
  return {
    state: label.startsWith("Deprecates ")
      ? "scheduled"
      : label === "Deprecated"
        ? "deprecated"
        : "listed",
    label,
  };
}
