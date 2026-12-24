import { useEffect, useRef, useState } from "react";
import { api } from "./api";

export type InventoryItem = { status?: string; deleted_at?: string };
export type InventoryPage<T> = {
  items: T[];
  total: number;
  limit: number;
  offset: number;
  truncated: boolean;
};
export type InventoryFilters = Record<string, string>;

function validInventoryItem(
  resource: "keys" | "teams" | "users",
  value: unknown,
): boolean {
  if (!value || typeof value !== "object" || Array.isArray(value)) return false;
  const row = value as Record<string, unknown>;
  const strings = (...fields: string[]) =>
    fields.every((field) => typeof row[field] === "string");
  const stringArray = (value: unknown) =>
    Array.isArray(value) && value.every((item) => typeof item === "string");
  const optionalString = (...fields: string[]) =>
    fields.every(
      (field) => row[field] === undefined || typeof row[field] === "string",
    );
  if (!strings("id") || !row.id || !optionalString("created_at", "deleted_at"))
    return false;
  if (resource === "keys")
    return (
      strings("alias", "principal", "team", "kind", "source") &&
      stringArray(row.scopes) &&
      stringArray(row.allowed_models) &&
      (row.updated_at === null || optionalString("updated_at")) &&
      optionalString("expires_at", "revoked_at", "status")
    );
  if (
    !strings("name") ||
    !Number.isSafeInteger(row.version) ||
    Number(row.version) < 0
  )
    return false;
  if (resource === "users")
    return (
      strings("role", "created_at") &&
      [
        "admin",
        "viewer",
        "operator",
        "user",
        "team_admin",
        "team_viewer",
      ].includes(String(row.role)) &&
      stringArray(row.team_ids) &&
      optionalString("disabled_at")
    );
  if (!strings("source") || !optionalString("status")) return false;
  if (row.policy !== undefined && row.policy !== null) {
    if (typeof row.policy !== "object" || Array.isArray(row.policy))
      return false;
    const policy = row.policy as Record<string, unknown>;
    if (
      typeof policy.source !== "string" ||
      !stringArray(policy.allowed_models) ||
      !stringArray(policy.scopes)
    )
      return false;
  }
  return true;
}

// Each request owns its result. Aborting is an optimization; the generation and
// signature checks also reject responses from transports that ignore abort.
export function useIdentityInventory<T>({
  resource,
  enabled,
  accessKey,
  initialFilters = {},
}: {
  resource: "keys" | "teams" | "users";
  enabled: boolean;
  accessKey: string;
  initialFilters?: InventoryFilters;
}) {
  const [applied, setApplied] = useState<InventoryFilters>(initialFilters);
  const [offset, setOffset] = useState(0);
  const [limit, setLimit] = useState(25);
  const [sort, setSort] = useState("created_at");
  const [order, setOrder] = useState("desc");
  const [revision, setRevision] = useState(0);
  const [result, setResult] = useState<{
    signature: string;
    page?: InventoryPage<T>;
    error?: string;
  } | null>(null);
  const generation = useRef(0);
  const signature = JSON.stringify([
    resource,
    enabled,
    accessKey,
    applied,
    offset,
    limit,
    sort,
    order,
    revision,
  ]);
  useEffect(() => {
    const current = ++generation.current;
    if (!enabled) return;
    const abort = new AbortController();
    const params = new URLSearchParams({
      limit: String(limit),
      offset: String(offset),
      sort,
      order,
    });
    for (const [key, value] of Object.entries(applied))
      if (value) params.set(key, value);
    void api<InventoryPage<T>>(`/${resource}/page?${params}`, {
      signal: abort.signal,
    })
      .then((page) => {
        if (
          !page ||
          !Array.isArray(page.items) ||
          !page.items.every((item) => validInventoryItem(resource, item)) ||
          !Number.isSafeInteger(page.total) ||
          page.total < 0 ||
          page.limit !== limit ||
          page.offset !== offset ||
          page.items.length > limit ||
          typeof page.truncated !== "boolean"
        )
          throw new Error(
            "Invalid inventory response; refresh or narrow the filters.",
          );
        if (!abort.signal.aborted && generation.current === current) {
          if (offset > 0 && page.items.length === 0 && page.total <= offset) {
            setOffset(
              Math.max(0, Math.floor((page.total - 1) / limit) * limit),
            );
            return;
          }
          setResult({ signature, page });
        }
      })
      .catch((error: Error) => {
        if (!abort.signal.aborted && generation.current === current)
          setResult({ signature, error: error.message });
      });
    return () => {
      abort.abort();
      ++generation.current;
    };
  }, [signature]);
  const current = enabled && result?.signature === signature ? result : null;
  return {
    resource,
    items: current?.page?.items ?? [],
    total: current?.page?.total ?? 0,
    loading: enabled && !current,
    error: current?.error ?? "",
    page: current?.page,
    offset,
    limit,
    apply(filters: InventoryFilters) {
      setApplied(filters);
      setOffset(0);
      setRevision((old) => old + 1);
    },
    refresh() {
      setRevision((old) => old + 1);
    },
    setOffset,
    sort,
    order,
    setSort(value: string) {
      setSort(value);
      setOffset(0);
    },
    setOrder(value: string) {
      setOrder(value);
      setOffset(0);
    },
    setLimit(value: number) {
      setLimit(value);
      setOffset(0);
    },
  };
}

export type InventoryControls = ReturnType<
  typeof useIdentityInventory<unknown>
>;
function InventoryPager({
  inventory,
  label,
}: {
  inventory: InventoryControls;
  label: string;
}) {
  const { page, loading, offset, limit } = inventory;
  return (
    <div
      className="identity-form-foot inventory-pager"
      data-records-filter
      aria-label={`${label} pagination`}
    >
      <span role="status">
        {loading
          ? "Loading inventory…"
          : page
            ? `${page.total ? offset + 1 : 0}–${offset + page.items.length} of ${page.total} matching records`
            : "Inventory unavailable"}
        {page?.truncated &&
          offset + limit > 10000 &&
          " · Navigation limit reached; narrow the filters."}
      </span>
      <div className="identity-actions">
        <label>
          Sort by{" "}
          <select
            aria-label={`${label} sort by`}
            value={inventory.sort}
            onChange={(event) => inventory.setSort(event.target.value)}
          >
            <option value="created_at">Created at</option>
            {inventory.resource === "keys" && (
              <option value="updated_at">Updated at</option>
            )}
            <option value="name">Name</option>
            <option value="id">ID</option>
          </select>
        </label>
        <label>
          Order{" "}
          <select
            aria-label={`${label} order`}
            value={inventory.order}
            onChange={(event) => inventory.setOrder(event.target.value)}
          >
            <option value="desc">Descending</option>
            <option value="asc">Ascending</option>
          </select>
        </label>
        <label>
          Rows per page{" "}
          <select
            aria-label={`${label} rows per page`}
            value={limit}
            onChange={(event) => inventory.setLimit(Number(event.target.value))}
          >
            {[25, 50, 100].map((size) => (
              <option key={size}>{size}</option>
            ))}
          </select>
        </label>
        <button
          type="button"
          className="identity-button"
          disabled={loading || offset === 0}
          onClick={() => inventory.setOffset(Math.max(0, offset - limit))}
        >
          Previous
        </button>
        <button
          type="button"
          className="identity-button"
          disabled={loading || !page?.truncated || offset + limit > 10000}
          onClick={() => inventory.setOffset(offset + limit)}
        >
          Next
        </button>
      </div>
    </div>
  );
}

export function InventoryNotice({
  inventory,
  label,
}: {
  inventory: InventoryControls;
  label: string;
}) {
  return (
    <>
      {inventory.error && (
        <div className="identity-message" role="alert">
          {inventory.error}
        </div>
      )}
      <InventoryPager inventory={inventory} label={label} />
    </>
  );
}

export function inventoryAccessKey(config: {
  admin_role: string;
  admin_user_id: string;
  viewer_team_ids: string[];
  permissions: string[];
}) {
  return JSON.stringify([
    config.admin_role,
    config.admin_user_id,
    config.viewer_team_ids,
    config.permissions,
  ]);
}

export function TeamInventoryPicker({
  accessKey,
  selected,
  onChange,
  multiple = false,
  onTeam,
  label = "Available teams",
  allowedIDs,
  organizationID,
}: {
  accessKey: string;
  selected: string[];
  onChange: (ids: string[]) => void;
  multiple?: boolean;
  onTeam?: (team: import("./api").Team) => void;
  label?: string;
  // Presentation-only narrowing (e.g. admin memberships); the server still
  // authorizes every write.
  allowedIDs?: string[];
  organizationID?: string;
}) {
  const inventory = useIdentityInventory<import("./api").Team>({
    resource: "teams",
    enabled: true,
    accessKey,
    initialFilters: { organization_id: organizationID || "" },
  });
  const [query, setQuery] = useState("");
  const previousAccess = useRef(accessKey);
  useEffect(() => {
    if (inventory.error || previousAccess.current !== accessKey) onChange([]);
    previousAccess.current = accessKey;
  }, [inventory.error, accessKey]);
  return (
    <div className="identity-form inventory-team-picker">
      <div className="identity-actions">
        <label>
          Find teams{" "}
          <input
            type="search"
            aria-label={`${label} search`}
            maxLength={128}
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === "Enter")
                inventory.apply({
                  search: query,
                  organization_id: organizationID || "",
                });
            }}
          />
        </label>
        <button
          type="button"
          className="identity-button"
          onClick={() =>
            inventory.apply({
              search: query,
              organization_id: organizationID || "",
            })
          }
        >
          Find teams
        </button>
      </div>
      {!inventory.error && !inventory.loading && selected.length > 0 && (
        <div className="identity-checks" aria-label="Selected team IDs">
          {selected.map((id) => (
            <button
              key={id}
              type="button"
              className="identity-button"
              onClick={() => onChange(selected.filter((value) => value !== id))}
            >
              Remove {id}
            </button>
          ))}
        </div>
      )}
      <div
        className="identity-checks inventory-team-options"
        aria-label={label}
      >
        {inventory.items
          .filter((team) => !allowedIDs || allowedIDs.includes(team.id))
          .map((team) => (
            <label key={team.id}>
              <input
                type={multiple ? "checkbox" : "radio"}
                name={multiple ? undefined : label}
                checked={selected.includes(team.id)}
                disabled={
                  multiple &&
                  selected.length >= 20 &&
                  !selected.includes(team.id)
                }
                onChange={(event) => {
                  onTeam?.(team);
                  onChange(
                    multiple
                      ? event.target.checked
                        ? [...selected, team.id]
                        : selected.filter((id) => id !== team.id)
                      : [team.id],
                  );
                }}
              />
              {team.name} <small>({team.id})</small>
            </label>
          ))}
      </div>
      {!inventory.loading &&
        !inventory.error &&
        inventory.items.length === 0 && (
          <p>No active teams match this search.</p>
        )}
      <InventoryNotice inventory={inventory} label={label} />
    </div>
  );
}
