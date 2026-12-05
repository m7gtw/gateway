export type HubPublication = {
  published: boolean;
  title?: string;
  description?: string;
  tags?: string[];
};

export type PublicHubModel = {
  id: string;
  title: string;
  description: string;
  tags: string[];
  capabilities: string[];
};
const record = (value: unknown): value is Record<string, unknown> =>
  !!value && typeof value === "object" && !Array.isArray(value);
const controls = /[\p{Cc}]/u;
const text = (value: unknown, limit: number, multiline = false) =>
  typeof value === "string" &&
  [...value].length <= limit &&
  !controls.test(multiline ? value.replace(/[\n\t]/g, "") : value);

export const isHubWildcard = (id: string) => id.endsWith("/*") && id.length > 2;

export function validHubPublication(
  value: unknown,
): value is HubPublication | undefined {
  if (value === undefined) return true;
  if (!record(value) || typeof value.published !== "boolean") return false;
  if (
    Object.keys(value).some(
      (key) => !["published", "title", "description", "tags"].includes(key),
    )
  )
    return false;
  if (Object.hasOwn(value, "title") && !text(value.title, 128)) return false;
  if (
    Object.hasOwn(value, "description") &&
    !text(value.description, 1024, true)
  )
    return false;
  if (Object.hasOwn(value, "tags")) {
    if (!Array.isArray(value.tags) || value.tags.length > 16) return false;
    if (value.tags.some((tag) => !text(tag, 64) || !(tag as string).trim()))
      return false;
    if (new Set(value.tags).size !== value.tags.length) return false;
  }
  return true;
}

// This public DTO never reuses an admin Config/Model object: unknown/private
// server fields are ignored rather than being copied into the rendered state.
export function readPublicHub(value: unknown): PublicHubModel[] {
  if (!record(value) || !Array.isArray(value.data))
    throw new Error("Unexpected public hub response");
  const ids = new Set<string>();
  return value.data.map((row): PublicHubModel => {
    if (
      !record(row) ||
      typeof row.id !== "string" ||
      !row.id ||
      ids.has(row.id) ||
      isHubWildcard(row.id) ||
      controls.test(row.id) ||
      !text(row.title, 128) ||
      !text(row.description, 1024, true) ||
      !Array.isArray(row.tags) ||
      !Array.isArray(row.capabilities) ||
      !row.capabilities.length ||
      !validHubPublication({
        published: true,
        title: row.title,
        description: row.description,
        tags: row.tags,
      }) ||
      row.capabilities.some(
        (capability) =>
          typeof capability !== "string" ||
          !/^[a-z][a-z0-9_]*$/.test(capability),
      ) ||
      new Set(row.capabilities).size !== row.capabilities.length
    )
      throw new Error("Unexpected published model");
    ids.add(row.id);
    return {
      id: row.id,
      title: row.title as string,
      description: row.description as string,
      tags: [...row.tags] as string[],
      capabilities: [...row.capabilities] as string[],
    };
  });
}

export function filterPublicHub(
  models: PublicHubModel[],
  query: string,
  capability: string,
): PublicHubModel[] {
  const needle = query.trim().toLocaleLowerCase();
  return models.filter(
    (model) =>
      (!capability || model.capabilities.includes(capability)) &&
      (!needle ||
        [model.id, model.title, model.description, ...model.tags]
          .join(" ")
          .toLocaleLowerCase()
          .includes(needle)),
  );
}

export function validModelPublication(model: {
  id: string;
  hub?: HubPublication;
}): boolean {
  if (!validHubPublication(model.hub)) return false;
  if (!model.hub?.published) return true;
  return (
    !isHubWildcard(model.id) &&
    !controls.test(model.id) &&
    (Boolean(model.hub.title) || [...model.id].length <= 128)
  );
}

export function restoreSavedPublication<T extends { hub?: HubPublication }>(
  model: T,
  saved?: HubPublication,
): T {
  return { ...model, hub: saved ? structuredClone(saved) : undefined };
}
