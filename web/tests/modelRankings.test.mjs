import { test } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import {
  readRankingsSnapshot,
  filterRankings,
  rankingLinks,
  readRankingsSettings,
} from "../src/modelRankings.ts";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor } from "../src/endpointReference.ts";
export const snapshot = () => ({
  source: "epoch_eci",
  ...rankingLinks,
  license: "CC BY 4.0",
  attribution: "Epoch AI",
  method: "Composite general capability index",
  window: "Cumulative source snapshot",
  unit: "eci_points",
  data_sha256: "a".repeat(64),
  fetched_at: "2026-11-06T12:00:00Z",
  stale: false,
  warnings: ["Sampling counts unavailable"],
  models: [
    {
      rank: 1,
      model: "epoch-exact-one",
      name: "Published model",
      organization: "Lab",
      score: "125.123456789123456789",
      ci_low: "120.1",
      ci_high: "130.2",
      source_date: "2026-01-01",
    },
    {
      rank: 2,
      model: "epoch-exact-two",
      name: "Other model",
      score: "-4.5",
      source_date: "2025-02-28",
    },
  ],
});
test("rankings own only attributed exact public fields with unconstrained point scale", () => {
  const raw = snapshot();
  raw.secret = "private";
  raw.models[0].provider_key = "private";
  const view = readRankingsSnapshot(raw);
  assert.equal(view.models[0].score, "125.123456789123456789");
  assert.equal(view.models[1].score, "-4.5");
  assert.equal(view.models[1].organization, undefined);
  assert.equal(view.models[1].ci_low, undefined);
  assert.equal(view.secret, undefined);
  assert.equal(view.models[0].provider_key, undefined);
  raw.warnings.push("new");
  raw.models[0].name = "mutated";
  assert.equal(view.warnings.length, 1);
  assert.equal(view.models[0].name, "Published model");
});
test("source identity, trusted links, freshness, dates and paired exact intervals are validated", () => {
  for (const overrides of [
    { source: "private" },
    { unit: "percent" },
    { source_url: "https://epoch.ai.evil.test/eci" },
    { source_url: "https://epoch.ai/eci?key=private" },
    { license_url: "javascript:alert(1)" },
    { data_url: "https://user:secret@epoch.ai/data/benchmark_data.zip" },
    { data_sha256: "bad" },
    { fetched_at: "bad" },
    { stale: null },
    { warnings: null },
    { models: null },
  ])
    assert.throws(() => readRankingsSnapshot({ ...snapshot(), ...overrides }));
  for (const overrides of [
    { rank: 0 },
    { rank: 1.5 },
    { model: "" },
    { score: 125 },
    { score: "NaN" },
    { ci_high: undefined },
    { ci_low: null },
    { source_date: "2025-02-30" },
    { source_date: "yesterday" },
    { organization: null },
  ]) {
    const raw = snapshot();
    raw.models[0] = { ...raw.models[0], ...overrides };
    assert.throws(() => readRankingsSnapshot(raw));
  }
  const dup = snapshot();
  dup.models[1].model = dup.models[0].model;
  assert.throws(() => readRankingsSnapshot(dup));
});
test("filters preserve source ranks and separate unknown organization from organization names", () => {
  const rows = readRankingsSnapshot(snapshot()).models;
  assert.deepEqual(
    filterRankings(rows, "other", "unknown").map((row) => row.rank),
    [2],
  );
  assert.deepEqual(
    filterRankings(rows, "epoch-exact", "org:Lab").map((row) => row.rank),
    [1],
  );
  assert.equal(filterRankings(rows, "absent", "").length, 0);
  assert.deepEqual(
    filterRankings(
      [{ ...rows[0], organization: "unknown" }, rows[1]],
      "",
      "unknown",
    ).map((row) => row.rank),
    [2],
  );
});
test("rankings access example is a flagged authenticated read with explicit source", () => {
  const endpoint = endpoints.find(
    (value) => value.path === "/api/v1/admin/model-rankings",
  );
  assert.equal(endpoint.feature, "model_rankings");
  assert.equal(endpoint.publicAuth, undefined);
  assert.match(
    exampleFor(endpoint, null, "http://localhost:8080"),
    /model-rankings\?source=epoch_eci/,
  );
});
test("source order, credible bounds and complete rank sequence stay consistent", () => {
  for (const mutate of [
    (s) => (s.models[0].ci_low = "140"),
    (s) => (s.models[0].ci_high = "100"),
    (s) => (s.models[0].rank = 2),
    (s) => (s.models[1].rank = 3),
    (s) => (s.models[1].score = "140"),
  ]) {
    const raw = snapshot();
    mutate(raw);
    assert.throws(() => readRankingsSnapshot(raw));
  }
});

test("typed ranking settings keep version, provenance and hot-apply contract", () => {
  const raw = {
    version: 3,
    override: null,
    effective: { fetch_timeout: "30s", cache_ttl: "15m" },
    sources: { fetch_timeout: "yaml", cache_ttl: "default" },
    restart_required: false,
    applies_to: "new_fetches_and_cache_lookups",
  };
  const view = readRankingsSettings(raw);
  raw.effective.fetch_timeout = "mutated";
  assert.equal(view.effective.fetch_timeout, "30s");
  for (const patch of [
    { version: -1 },
    { version: 1.2 },
    { override: {} },
    { sources: { fetch_timeout: "unknown", cache_ttl: "default" } },
    { restart_required: true },
    { applies_to: "all_inflight" },
  ])
    assert.throws(() => readRankingsSettings({ ...raw, ...patch }));
});

test("ranking setting mutation examples read current version without embedding credentials", () => {
  for (const method of ["PUT", "DELETE"]) {
    const endpoint = endpoints.find(
      (value) =>
        value.path === "/api/v1/admin/model-rankings/settings" &&
        value.method === method,
    );
    const example = exampleFor(endpoint, null, "http://localhost:8080");
    assert.match(example, /VERSION=\$\(curl/);
    assert.match(example, /--argjson version "\$VERSION"/);
    assert.match(example, /printf '%s' "\$GATEWAY_ADMIN_TOKEN"/);
    assert.doesNotMatch(example, /Bearer sk-/);
    execFileSync("bash", ["-n"], { input: example });
  }
});
