// Public hub listings for MCP servers, agents and skills. Like the model hub,
// rows are rebuilt from an explicit allowlist: unknown or private server
// fields are dropped, never copied into rendered state.

export type HubListingKind = "mcp_servers" | "agents" | "skills";

export type HubListing = {
  id: string;
  published: boolean;
  title?: string;
  description?: string;
  tags?: string[];
};
export type HubCachePolicy = {
  ttl: string;
  error_ttl: string;
  read_timeout: string;
};
export type HubListings = Record<HubListingKind, HubListing[]> & {
  cache?: Partial<HubCachePolicy>;
};

export const defaultHubCachePolicy: HubCachePolicy = {
  ttl: "30s",
  error_ttl: "5s",
  read_timeout: "5s",
};

export function effectiveHubCachePolicy(
  configured?: Partial<HubCachePolicy>,
  defaults: HubCachePolicy = defaultHubCachePolicy,
): HubCachePolicy {
  return readHubCachePolicy({
    ttl: configured?.ttl || defaults.ttl,
    error_ttl: configured?.error_ttl || defaults.error_ttl,
    read_timeout: configured?.read_timeout || defaults.read_timeout,
  });
}

// This reader validates the server's complete effective/default policy; the
// API still accepts sparse YAML/API policies, whose defaults are filled there.
export function readHubCachePolicy(value: unknown): HubCachePolicy {
  if (
    !record(value) ||
    Object.keys(value).length !== 3 ||
    !["ttl", "error_ttl", "read_timeout"].every(
      (k) => typeof value[k] === "string" && (value[k] as string).length <= 64,
    )
  )
    throw new Error("Unexpected public hub cache policy");
  return {
    ttl: value.ttl as string,
    error_ttl: value.error_ttl as string,
    read_timeout: value.read_timeout as string,
  };
}

type Common = {
  id: string;
  title: string;
  description: string;
  tags: string[];
};
export type PublicHubMCPServer = Common & {
  transport: string;
  tools_path: string;
  call_path: string;
};
export type PublicHubAgent = Common & { endpoint: string; card_path: string };
export type PublicHubSkill = Common & {
  revision: number;
  files_sha256: string;
  files: string[];
  bundle_path: string;
};
export type PublicHubItem =
  | PublicHubMCPServer
  | PublicHubAgent
  | PublicHubSkill;

export const hubKinds: { kind: HubListingKind; label: string; path: string }[] =
  [
    { kind: "mcp_servers", label: "MCP servers", path: "/v1/hub/mcp-servers" },
    { kind: "agents", label: "Agents", path: "/v1/hub/agents" },
    { kind: "skills", label: "Skills", path: "/v1/hub/skills" },
  ];

const record = (value: unknown): value is Record<string, unknown> =>
  !!value && typeof value === "object" && !Array.isArray(value);
const controls = /[\p{Cc}]/u;
const text = (value: unknown, limit: number, multiline = false) =>
  typeof value === "string" &&
  [...value].length <= limit &&
  !controls.test(multiline ? value.replace(/[\n\t]/g, "") : value);
const strings = (value: unknown, limit: number, max = 256) =>
  Array.isArray(value) &&
  value.length <= max &&
  value.every((item) => text(item, limit) && item !== "");
// Gateway-relative paths only: a listing must never carry an absolute or
// protocol-relative URL. Paths are shown as text, never as links.
export const gatewayPath = (value: unknown) =>
  typeof value === "string" &&
  !value.startsWith("//") &&
  /^\/[A-Za-z0-9._~%/-]*$/.test(value);

function common(row: unknown, ids: Set<string>): Common {
  if (
    !record(row) ||
    !text(row.id, 128) ||
    !row.id ||
    ids.has(row.id as string) ||
    !text(row.title, 128) ||
    !text(row.description, 2048, true) ||
    !strings(row.tags, 64, 16)
  )
    throw new Error("Unexpected public hub response");
  ids.add(row.id as string);
  return {
    id: row.id as string,
    title: (row.title as string) || (row.id as string),
    description: row.description as string,
    tags: [...(row.tags as string[])],
  };
}

export function readHubListing(
  kind: HubListingKind,
  value: unknown,
): PublicHubItem[] {
  if (!record(value) || !Array.isArray(value.data))
    throw new Error("Unexpected public hub response");
  const ids = new Set<string>();
  return value.data.map((row): PublicHubItem => {
    const base = common(row, ids);
    const r = row as Record<string, unknown>;
    if (kind === "mcp_servers") {
      if (
        !text(r.transport, 64) ||
        !gatewayPath(r.tools_path) ||
        !gatewayPath(r.call_path)
      )
        throw new Error("Unexpected public hub response");
      return {
        ...base,
        transport: r.transport as string,
        tools_path: r.tools_path as string,
        call_path: r.call_path as string,
      };
    }
    if (kind === "agents") {
      if (!gatewayPath(r.endpoint) || !gatewayPath(r.card_path))
        throw new Error("Unexpected public hub response");
      return {
        ...base,
        endpoint: r.endpoint as string,
        card_path: r.card_path as string,
      };
    }
    if (
      typeof r.revision !== "number" ||
      !Number.isInteger(r.revision) ||
      r.revision < 0 ||
      !/^[a-f0-9]{64}$/.test(String(r.files_sha256)) ||
      !strings(r.files, 128, 32) ||
      !gatewayPath(r.bundle_path)
    )
      throw new Error("Unexpected public hub response");
    return {
      ...base,
      revision: r.revision,
      files_sha256: r.files_sha256 as string,
      files: [...(r.files as string[])],
      bundle_path: r.bundle_path as string,
    };
  });
}

export function filterHubItems(items: PublicHubItem[], query: string) {
  const needle = query.trim().toLowerCase();
  if (!needle) return items;
  return items.filter((item) =>
    [item.id, item.title, item.description, ...item.tags].some((value) =>
      value.toLowerCase().includes(needle),
    ),
  );
}

// Toggling one item keeps every other listing (and this item's own text)
// exactly as reviewed; a new item enters with no extra public text.
export function toggleHubListing(
  listings: HubListings,
  kind: HubListingKind,
  id: string,
  published: boolean,
): HubListings {
  const next: HubListings = {
    ...(listings.cache ? { cache: { ...listings.cache } } : {}),
    mcp_servers: listings.mcp_servers.map((l) => ({ ...l })),
    agents: listings.agents.map((l) => ({ ...l })),
    skills: listings.skills.map((l) => ({ ...l })),
  };
  const found = next[kind].find((l) => l.id === id);
  if (found) found.published = published;
  else if (published) next[kind].push({ id, published: true });
  return next;
}
