import { test } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import {
  defaultUpdates,
  registryUpdatesRoute,
  registryUpdatesURL,
  updatesAPIQuery,
  readRegistryHistory,
  readRegistryLifecycle,
} from "../src/registryHistory.ts";
import {
  historyResponse,
  lifecycleResponse,
  historyEvent,
} from "./registryHistoryFixtures.mjs";
import { endpoints } from "../src/endpointCatalog.ts";
import { endpointState, exampleFor } from "../src/endpointReference.ts";
import { fixtures } from "./browser/fixtures.mjs";
test("typed updates URLs separate source commit pages from event pagination and current lifecycle", () => {
  const q = {
      ...defaultUpdates(),
      view: "new",
      page: 2,
      provider: "vendor-one",
      offer_id: "vendor/Original ID",
      q: "recorded source",
      offset: 50,
    },
    url = new URL(registryUpdatesURL(q), "http://localhost");
  assert.deepEqual(registryUpdatesRoute(url.pathname, url.search), {
    valid: true,
    query: q,
  });
  const api = new URL(updatesAPIQuery(q), "http://localhost");
  assert.equal(api.pathname, "/v1/registry/history");
  assert.equal(api.searchParams.get("kind"), "listing_added");
  assert.equal(api.searchParams.get("page"), "2");
  assert.equal(api.searchParams.get("offset"), "50");
  const rss = new URL(updatesAPIQuery(q, true), "http://localhost");
  assert.equal(rss.pathname, "/v1/registry/history.rss");
  assert.equal(rss.searchParams.get("offset"), "0");
  const life = new URL(
    updatesAPIQuery({ ...defaultUpdates(), view: "replacement" }),
    "http://localhost",
  );
  assert.equal(life.pathname, "/v1/registry/lifecycle");
  assert.equal(life.searchParams.has("page"), false);
  for (const s of [
    "view=private",
    "view=new&kind=price_changed",
    "view=declared&page=2",
    "page=01",
    "page=1001",
    "offer_id=",
    "provider=%20padded",
    "q=" + encodeURIComponent("é".repeat(129)),
    "kind=all&kind=price_changed",
    "offset=10001",
    "unknown=true",
  ])
    assert.equal(
      registryUpdatesRoute("/registry/updates", "?" + s).valid,
      false,
      s,
    );
});
test("history binds original commit identities and exact before/after offers, retains unknown rates without financial math", () => {
  const q = defaultUpdates(),
    raw = historyResponse(q);
  raw.secret = "PRIVATE_CANARY";
  raw.events[0].before.secret = "PRIVATE_CANARY";
  const data = readRegistryHistory(raw, q);
  assert.equal(data.events[0].before.prices[0].amount, "0.0000009");
  assert.equal(
    data.events[0].after.prices[0].amount,
    "0.000000123456789123456789",
  );
  assert.equal(data.source.stale, true);
  assert.equal(data.window.complete, false);
  assert.equal(JSON.stringify(data).includes("PRIVATE_CANARY"), false);
  const added = { ...q, view: "new" };
  assert.equal(
    readRegistryHistory(historyResponse(added), added).events[0].before,
    undefined,
  );
  const removed = { ...q, kind: "listing_removed" };
  assert.equal(
    readRegistryHistory(historyResponse(removed), removed).events[0].after,
    undefined,
  );
  assert.equal(
    readRegistryHistory(historyResponse({ ...q, page: 5 }, { empty: true }), {
      ...q,
      page: 5,
    }).window.commit_count,
    0,
  );
});
test("history provider/model filters retain transitions from either old or new source identity", () => {
  const q = {
      ...defaultUpdates(),
      provider: "old-provider",
      model_id: "old-model",
    },
    raw = historyResponse(defaultUpdates());
  raw.events[0].before.provider = "old-provider";
  raw.events[0].before.model_id = "old-model";
  raw.events[0].kinds = ["provider_changed"];
  assert.equal(readRegistryHistory(raw, q).events[0].provider, "lab-one");
  assert.throws(() =>
    readRegistryHistory(raw, { ...q, provider: "third-provider" }),
  );
});
test("corrupt commit windows, source provenance and listing/event substitutions never form a plausible timeline", () => {
  const q = defaultUpdates();
  for (const mutate of [
    (r) => (r.source.license_url = "https://evil.example/LICENSE"),
    (r) => (r.window.page = 2),
    (r) => (r.window.complete = true),
    (r) => (r.window.commit_count = 2),
    (r) => (r.window.commits = ["d".repeat(40)]),
    (r) => (r.events[0].source_url = "https://evil.example/event"),
    (r) => (r.events[0].parent = r.events[0].commit),
    (r) => (r.events[0].offer_id = "other"),
    (r) => (r.events[0].provider = "other"),
    (r) => (r.events[0].kinds = ["listing_added"]),
    (r) => (r.events[0].changed_fields = []),
    (r) => r.events.push(structuredClone(r.events[0])),
    (r) => (r.history_enabled = false),
  ]) {
    const raw = historyResponse(q);
    mutate(raw);
    assert.throws(() => readRegistryHistory(raw, q));
  }
  const empty = historyResponse(q, { empty: true });
  empty.window.has_more = true;
  assert.throws(() => readRegistryHistory(empty, q));
});
test("lifecycle status is tied to capture UTC date, not local wall clock or presumed provider health", () => {
  const q = { ...defaultUpdates(), view: "declared" },
    raw = lifecycleResponse(q);
  assert.equal(readRegistryLifecycle(raw, q).rows[0].status, "scheduled");
  raw.rows[0].offer.deprecation_date = "2026-11-06";
  raw.rows[0].status = "effective_date_passed";
  assert.equal(
    readRegistryLifecycle(raw, q).rows[0].status,
    "effective_date_passed",
  );
  raw.rows[0].status = "scheduled";
  assert.throws(() => readRegistryLifecycle(raw, q));
  delete raw.rows[0].offer.deprecation_date;
  raw.rows[0].status = "date_unpublished";
  assert.equal(
    readRegistryLifecycle(raw, q).rows[0].status,
    "date_unpublished",
  );
  delete raw.rows[0].offer.deprecation_url;
  assert.throws(() => readRegistryLifecycle(raw, q));
  assert.equal(
    readRegistryLifecycle(raw, { ...q, view: "replacement" }).rows[0].status,
    "date_unpublished",
  );
  delete raw.rows[0].offer.successor_model;
  assert.throws(() =>
    readRegistryLifecycle(raw, { ...q, view: "replacement" }),
  );
});
test("history/lifecycle/RSS access examples are independent public operator flags with bounded source queries", () => {
  for (const [path, flag] of [
    ["/v1/registry/history", "model_registry_history"],
    ["/v1/registry/lifecycle", "model_registry_lifecycle"],
    ["/v1/registry/history.rss", "model_registry_rss"],
  ]) {
    const endpoint = endpoints.find((e) => e.path === path),
      config = {
        ...fixtures.config,
        features: { ...fixtures.config.features, [flag]: true },
      };
    assert.equal(endpoint.feature, flag);
    assert.equal(endpoint.publicAuth, true);
    assert.equal(endpointState(endpoint, config), "Available");
    const example = exampleFor(endpoint, config, "http://localhost:8080");
    assert.doesNotMatch(example, /Authorization|Bearer|admin\//);
    execFileSync("bash", ["-n"], { input: example });
    config.features[flag] = false;
    assert.equal(endpointState(endpoint, config), "Disabled by flag");
  }
});
