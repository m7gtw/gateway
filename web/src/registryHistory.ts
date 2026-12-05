import {
  readRegistryOffer,
  readRegistrySnapshot,
  type RegistryOffer,
  type RegistrySnapshot,
} from "./publicRegistry.ts";
export const historyKinds = {
  all: "All source changes",
  listing_added: "Added listings",
  listing_removed: "Removed listings",
  provider_added: "Added providers",
  provider_changed: "Provider changes",
  price_changed: "Price changes",
  capability_changed: "Capability changes",
  lifecycle_changed: "Lifecycle changes",
  metadata_changed: "Other metadata",
} as const;
export type HistoryKind = keyof typeof historyKinds;
export type UpdatesView = "history" | "new" | "declared" | "replacement";
export type UpdatesQuery = {
  view: UpdatesView;
  kind: HistoryKind;
  page: number;
  provider: string;
  offer_id: string;
  model_id: string;
  q: string;
  offset: number;
};
export const defaultUpdates = (): UpdatesQuery => ({
  view: "history",
  kind: "all",
  page: 1,
  provider: "",
  offer_id: "",
  model_id: "",
  q: "",
  offset: 0,
});
const bounded = (v: string, max: number) =>
  v === v.trim() &&
  new TextEncoder().encode(v).length <= max &&
  !/[\p{Cc}]/u.test(v);
export function registryUpdatesURL(query: UpdatesQuery): string {
  if (
    !["history", "new", "declared", "replacement"].includes(query.view) ||
    !Object.hasOwn(historyKinds, query.kind) ||
    !Number.isSafeInteger(query.page) ||
    query.page < 1 ||
    query.page > 1000 ||
    !Number.isSafeInteger(query.offset) ||
    query.offset < 0 ||
    query.offset > 10000 ||
    !bounded(query.q, 256) ||
    [query.provider, query.offer_id, query.model_id].some(
      (v) => !bounded(v, 4096),
    ) ||
    (query.view !== "history" && query.kind !== "all") ||
    (["declared", "replacement"].includes(query.view) && query.page !== 1)
  )
    throw new Error(
      "Use bounded exact source filters and a canonical source/event page.",
    );
  const p = new URLSearchParams({ view: query.view });
  if (query.view === "history" && query.kind !== "all")
    p.set("kind", query.kind);
  if (["history", "new"].includes(query.view) && query.page !== 1)
    p.set("page", String(query.page));
  for (const key of ["provider", "offer_id", "model_id", "q"] as const)
    if (query[key]) p.set(key, query[key]);
  if (query.offset) p.set("offset", String(query.offset));
  return "/registry/updates?" + p;
}
export function registryUpdatesRoute(
  path: string,
  search: string,
): { valid: true; query: UpdatesQuery } | { valid: false } {
  if (path !== "/registry/updates" && path !== "/registry/updates/")
    return { valid: false };
  const p = new URLSearchParams(search);
  if (
    [...p.keys()].some(
      (key) =>
        ![
          "view",
          "kind",
          "page",
          "provider",
          "offer_id",
          "model_id",
          "q",
          "offset",
        ].includes(key) || p.getAll(key).length > 1,
    )
  )
    return { valid: false };
  const page = p.get("page") ?? "1",
    offset = p.get("offset") ?? "0";
  if (!/^[1-9]\d{0,3}$/.test(page) || !/^(0|[1-9]\d{0,4})$/.test(offset))
    return { valid: false };
  for (const key of ["provider", "offer_id", "model_id"])
    if (p.has(key) && p.get(key) === "") return { valid: false };
  const query: UpdatesQuery = {
    view: (p.get("view") ?? "history") as UpdatesView,
    kind: (p.get("kind") ?? "all") as HistoryKind,
    page: Number(page),
    provider: p.get("provider") ?? "",
    offer_id: p.get("offer_id") ?? "",
    model_id: p.get("model_id") ?? "",
    q: p.get("q") ?? "",
    offset: Number(offset),
  };
  try {
    registryUpdatesURL(query);
  } catch {
    return { valid: false };
  }
  return { valid: true, query };
}
export function updatesAPIQuery(query: UpdatesQuery, rss = false): string {
  registryUpdatesURL(query);
  const p = new URLSearchParams({
    limit: "50",
    offset: rss ? "0" : String(query.offset),
  });
  if (["history", "new"].includes(query.view) || rss) {
    p.set(
      "kind",
      query.view === "new"
        ? "listing_added"
        : query.view === "history"
          ? query.kind
          : "all",
    );
    p.set(
      "page",
      String(["history", "new"].includes(query.view) ? query.page : 1),
    );
  } else p.set("state", query.view);
  for (const key of ["provider", "offer_id", "model_id", "q"] as const)
    if (query[key]) p.set(key, query[key]);
  return (
    "/v1/registry/" +
    (rss
      ? "history.rss"
      : ["history", "new"].includes(query.view)
        ? "history"
        : "lifecycle") +
    "?" +
    p
  );
}
export type HistorySource = {
  source: "cost_map_history";
  source_url: string;
  license: "MIT";
  license_url: string;
  license_notice: string;
  attribution: string;
  data_sha256: string;
  fetched_at: string;
  stale: boolean;
  warnings: string[];
};
export type HistoryWindow = {
  selection: "latest_file_commits_first_parent_diff";
  page: number;
  commit_limit: 8;
  commit_count: number;
  has_more: boolean;
  oldest_timestamp?: string;
  newest_timestamp?: string;
  commits: string[];
  complete: false;
};
export type HistoryEvent = {
  id: string;
  commit: string;
  parent: string;
  source_url: string;
  source_timestamp: string;
  offer_id: string;
  model_id: string;
  provider: string;
  kinds: Exclude<HistoryKind, "all">[];
  changed_fields: string[];
  before?: RegistryOffer;
  after?: RegistryOffer;
};
export type HistorySnapshot = {
  source: HistorySource;
  window: HistoryWindow;
  method: string;
  warnings: string[];
  history_enabled: boolean;
  lifecycle_enabled: boolean;
  rss_enabled: boolean;
  total: number;
  limit: number;
  offset: number;
  events: HistoryEvent[];
};
export type LifecycleRow = {
  offer: RegistryOffer;
  status: "scheduled" | "effective_date_passed" | "date_unpublished";
};
export type LifecycleSnapshot = RegistrySnapshot & {
  as_of: string;
  history_enabled: boolean;
  lifecycle_enabled: boolean;
  rss_enabled: boolean;
  total: number;
  limit: number;
  offset: number;
  rows: LifecycleRow[];
};
const record = (v: unknown): v is Record<string, unknown> =>
  v !== null && typeof v === "object" && !Array.isArray(v);
const text = (v: unknown): v is string =>
  typeof v === "string" && !!v && !/[\p{Cc}]/u.test(v);
const strings = (v: unknown): v is string[] =>
  Array.isArray(v) && v.every((x) => typeof x === "string");
const count = (v: unknown): v is number =>
  Number.isSafeInteger(v) && Number(v) >= 0;
const stamp = (v: unknown): v is string =>
  typeof v === "string" && Number.isFinite(Date.parse(v));
const sha = (v: unknown): v is string =>
  typeof v === "string" && /^[a-f0-9]{40}$/.test(v);
function envelope(v: unknown, q: UpdatesQuery) {
  if (
    !record(v) ||
    !text(v.method) ||
    !strings(v.warnings) ||
    !["history_enabled", "lifecycle_enabled", "rss_enabled"].every(
      (key) => typeof v[key] === "boolean",
    ) ||
    !count(v.total) ||
    v.limit !== 50 ||
    v.offset !== q.offset
  )
    throw new Error("Invalid source updates response.");
  return v;
}
export function readRegistryHistory(
  value: unknown,
  query: UpdatesQuery,
): HistorySnapshot {
  const v = envelope(value, query);
  if (
    v.history_enabled !== true ||
    !record(v.source) ||
    !record(v.window) ||
    !Array.isArray(v.events) ||
    v.events.length > 50 ||
    v.events.length > Math.max(Number(v.total) - query.offset, 0)
  )
    throw new Error("Invalid public source history.");
  const s = v.source,
    w = v.window;
  if (
    w.selection !== "latest_file_commits_first_parent_diff" ||
    w.page !== query.page ||
    w.commit_limit !== 8 ||
    !count(w.commit_count) ||
    w.commit_count > 8 ||
    typeof w.has_more !== "boolean" ||
    w.complete !== false ||
    !Array.isArray(w.commits) ||
    w.commits.length !== w.commit_count ||
    !w.commits.every(sha) ||
    new Set(w.commits).size !== w.commits.length ||
    (w.commit_count === 0 &&
      (w.has_more ||
        Object.hasOwn(w, "oldest_timestamp") ||
        Object.hasOwn(w, "newest_timestamp") ||
        v.events.length ||
        v.total !== 0)) ||
    (w.commit_count > 0 &&
      (!stamp(w.oldest_timestamp) || !stamp(w.newest_timestamp)))
  )
    throw new Error("Invalid bounded original commit window.");
  const license = w.commit_count
    ? `https://raw.githubusercontent.com/BerriAI/litellm/${w.commits[0]}/LICENSE`
    : "https://github.com/BerriAI/litellm/blob/main/LICENSE";
  if (
    s.source !== "cost_map_history" ||
    s.source_url !==
      "https://github.com/BerriAI/litellm/commits/main/model_prices_and_context_window.json" ||
    s.license !== "MIT" ||
    s.license_url !== license ||
    typeof s.license_notice !== "string" ||
    !s.license_notice.trim() ||
    /[\p{Cc}]/u.test(s.license_notice.replace(/[\r\n\t]/g, "")) ||
    !text(s.attribution) ||
    typeof s.data_sha256 !== "string" ||
    !/^[a-f0-9]{64}$/.test(s.data_sha256) ||
    !stamp(s.fetched_at) ||
    typeof s.stale !== "boolean" ||
    !strings(s.warnings)
  )
    throw new Error("Unproven original history provenance.");
  const seen = new Set<string>();
  const events = v.events.map((e): HistoryEvent => {
    if (
      !record(e) ||
      typeof e.id !== "string" ||
      !/^e_[a-f0-9]{64}$/.test(e.id) ||
      seen.has(e.id) ||
      !sha(e.commit) ||
      !(w.commits as string[]).includes(e.commit) ||
      !sha(e.parent) ||
      e.parent === e.commit ||
      e.source_url !==
        `https://github.com/BerriAI/litellm/commit/${e.commit}` ||
      !stamp(e.source_timestamp) ||
      !text(e.offer_id) ||
      !text(e.model_id) ||
      !text(e.provider) ||
      !strings(e.kinds) ||
      !e.kinds.length ||
      e.kinds.some((k) => k === "all" || !Object.hasOwn(historyKinds, k)) ||
      new Set(e.kinds).size !== e.kinds.length ||
      !strings(e.changed_fields) ||
      !e.changed_fields.length ||
      e.changed_fields.some((f) => !text(f)) ||
      (!Object.hasOwn(e, "before") && !Object.hasOwn(e, "after"))
    )
      throw new Error("Invalid original history event.");
    const before = Object.hasOwn(e, "before")
        ? readRegistryOffer(e.before)
        : undefined,
      after = Object.hasOwn(e, "after")
        ? readRegistryOffer(e.after)
        : undefined,
      current = after ?? before!;
    if (
      (before && before.id !== e.offer_id) ||
      (after && after.id !== e.offer_id) ||
      current.model_id !== e.model_id ||
      current.provider !== e.provider ||
      (query.offer_id && query.offer_id !== e.offer_id) ||
      (query.provider &&
        ![before?.provider, after?.provider].includes(query.provider)) ||
      (query.model_id &&
        ![before?.model_id, after?.model_id].includes(query.model_id)) ||
      ((query.view === "new" || query.kind !== "all") &&
        !e.kinds.includes(
          query.view === "new" ? "listing_added" : query.kind,
        )) ||
      (e.kinds.includes("listing_added") && before !== undefined) ||
      (e.kinds.includes("listing_removed") && after !== undefined)
    )
      throw new Error("History event identity or selected filter changed.");
    seen.add(e.id);
    return {
      id: e.id,
      commit: e.commit,
      parent: e.parent,
      source_url: e.source_url as string,
      source_timestamp: e.source_timestamp,
      offer_id: e.offer_id,
      model_id: e.model_id,
      provider: e.provider,
      kinds: [...e.kinds] as HistoryEvent["kinds"],
      changed_fields: [...e.changed_fields],
      ...(before ? { before } : {}),
      ...(after ? { after } : {}),
    };
  });
  return {
    source: {
      source: "cost_map_history",
      source_url: s.source_url as string,
      license: "MIT",
      license_url: s.license_url as string,
      license_notice: s.license_notice,
      attribution: s.attribution,
      data_sha256: s.data_sha256,
      fetched_at: s.fetched_at,
      stale: s.stale,
      warnings: [...s.warnings],
    },
    window: {
      selection: "latest_file_commits_first_parent_diff",
      page: query.page,
      commit_limit: 8,
      commit_count: w.commit_count,
      has_more: w.has_more,
      commits: [...w.commits] as string[],
      complete: false,
      ...(w.oldest_timestamp !== undefined
        ? { oldest_timestamp: w.oldest_timestamp as string }
        : {}),
      ...(w.newest_timestamp !== undefined
        ? { newest_timestamp: w.newest_timestamp as string }
        : {}),
    },
    method: v.method as string,
    warnings: [...(v.warnings as string[])],
    history_enabled: true,
    lifecycle_enabled: v.lifecycle_enabled as boolean,
    rss_enabled: v.rss_enabled as boolean,
    total: v.total as number,
    limit: 50,
    offset: query.offset,
    events,
  };
}
export function readRegistryLifecycle(
  value: unknown,
  query: UpdatesQuery,
): LifecycleSnapshot {
  const v = envelope(value, query),
    snapshot = readRegistrySnapshot(value);
  if (
    v.lifecycle_enabled !== true ||
    !stamp(v.as_of) ||
    !Array.isArray(v.rows) ||
    v.rows.length > 50 ||
    v.rows.length > Math.max(Number(v.total) - query.offset, 0)
  )
    throw new Error("Invalid current published lifecycle.");
  const asOf = new Date(v.as_of).toISOString().slice(0, 10),
    seen = new Set<string>();
  const rows = v.rows.map((r): LifecycleRow => {
    if (
      !record(r) ||
      !["scheduled", "effective_date_passed", "date_unpublished"].includes(
        String(r.status),
      )
    )
      throw new Error("Invalid source lifecycle status.");
    const offer = readRegistryOffer(r.offer),
      expected = offer.deprecation_date
        ? offer.deprecation_date > asOf
          ? "scheduled"
          : "effective_date_passed"
        : "date_unpublished";
    if (
      seen.has(offer.id) ||
      r.status !== expected ||
      (!offer.deprecation_date &&
        !offer.deprecation_url &&
        !offer.successor_model) ||
      (query.offer_id && query.offer_id !== offer.id) ||
      (query.provider && query.provider !== offer.provider) ||
      (query.model_id && query.model_id !== offer.model_id) ||
      (query.view === "declared" &&
        !offer.deprecation_date &&
        !offer.deprecation_url) ||
      (query.view === "replacement" && !offer.successor_model)
    )
      throw new Error("Unproven source lifecycle or filter.");
    seen.add(offer.id);
    return { offer, status: r.status as LifecycleRow["status"] };
  });
  return {
    ...snapshot,
    as_of: v.as_of,
    history_enabled: v.history_enabled as boolean,
    lifecycle_enabled: true,
    rss_enabled: v.rss_enabled as boolean,
    total: v.total as number,
    limit: 50,
    offset: query.offset,
    rows,
  };
}
