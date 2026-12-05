import { metadata, offer } from "./registryFixtures.mjs";
export const historyCommit = "a".repeat(40),
  historyParent = "b".repeat(40);
export const historyEvent = (
  query,
  { kind = "price_changed", long = false } = {},
) => {
  const after = structuredClone(offer);
  delete after.private_credential;
  after.supported_endpoints = ["/v1/chat/completions"];
  if (query.offer_id) after.id = query.offer_id;
  if (query.model_id) after.model_id = query.model_id;
  if (query.provider) after.provider = query.provider;
  if (long) {
    after.id = "provider/" + "long-offer-name".repeat(25);
    after.model_id = "source-" + "long-model".repeat(30);
    after.provider = "provider-" + "verylong".repeat(15);
  }
  const before = structuredClone(after);
  before.prices[0].amount = "0.0000009";
  const event = {
    id: "e_" + "c".repeat(64),
    commit: historyCommit,
    parent: historyParent,
    source_url: "https://github.com/BerriAI/litellm/commit/" + historyCommit,
    source_timestamp: "2026-11-06T16:00:00Z",
    offer_id: after.id,
    model_id: after.model_id,
    provider: after.provider,
    kinds: [kind],
    changed_fields: ["prices"],
    ...(kind !== "listing_added" ? { before } : {}),
    ...(kind !== "listing_removed" ? { after } : {}),
  };
  return event;
};
export const historyResponse = (
  query,
  {
    empty = false,
    kind = query.view === "new"
      ? "listing_added"
      : query.kind === "all"
        ? "price_changed"
        : query.kind,
    long = false,
  } = {},
) => ({
  source: {
    source: "cost_map_history",
    source_url:
      "https://github.com/BerriAI/litellm/commits/main/model_prices_and_context_window.json",
    license: "MIT",
    license_url: empty
      ? "https://github.com/BerriAI/litellm/blob/main/LICENSE"
      : `https://raw.githubusercontent.com/BerriAI/litellm/${historyCommit}/LICENSE`,
    license_notice: "MIT License\nOriginal contributor notice retained.",
    attribution: "Original cost-map contributors",
    data_sha256: "d".repeat(64),
    fetched_at: "2026-11-06T18:00:00Z",
    stale: true,
    warnings: ["bounded_original_window"],
  },
  window: {
    selection: "latest_file_commits_first_parent_diff",
    page: query.page,
    commit_limit: 8,
    commit_count: empty ? 0 : 1,
    has_more: !empty,
    commits: empty ? [] : [historyCommit],
    complete: false,
    ...(empty
      ? {}
      : {
          oldest_timestamp: "2026-11-06T16:00:00Z",
          newest_timestamp: "2026-11-06T16:00:00Z",
        }),
  },
  method:
    "Original immutable commit first-parent diffs; bounded page, not complete history",
  warnings: ["catalog_recording_not_effective_price_or_launch"],
  history_enabled: true,
  lifecycle_enabled: true,
  rss_enabled: true,
  total: empty ? 0 : 1,
  limit: 50,
  offset: query.offset,
  events: empty ? [] : [historyEvent(query, { kind, long })],
});
export const lifecycleResponse = (
  query,
  { empty = false, long = false } = {},
) => {
  const row = historyEvent(query, { long }).after;
  row.deprecation_date = "2026-12-31";
  row.deprecation_url = "https://provider.example.com/notices";
  row.successor_model = long
    ? "source-" + "replacement".repeat(40)
    : "source-replacement-label";
  return {
    ...structuredClone(metadata),
    as_of: "2026-11-06T18:00:00Z",
    history_enabled: true,
    lifecycle_enabled: true,
    rss_enabled: true,
    total: empty ? 0 : 1,
    limit: 50,
    offset: query.offset,
    rows: empty ? [] : [{ offer: row, status: "scheduled" }],
  };
};
