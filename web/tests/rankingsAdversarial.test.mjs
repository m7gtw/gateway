import { test } from "node:test";
import assert from "node:assert/strict";
import { readRankingsSnapshot, filterRankings } from "../src/modelRankings.ts";

const rows = [
  {
    rank: 1,
    model: "lab/leading",
    name: "Leading reference",
    organization: "Lab",
    score: "169.07",
    ci_low: "166.16",
    ci_high: "172.28",
    source_date: "2026-09-03",
  },
  {
    rank: 2,
    model: "lab/unknown-coverage",
    name: "Unpublished interval reference",
    score: "150.01",
    source_date: "2026-09-02",
  },
];
const snapshot = {
  source: "epoch_eci",
  source_url: "https://epoch.ai/eci",
  data_url: "https://epoch.ai/data/benchmark_data.zip",
  license: "CC BY 4.0",
  license_url: "https://creativecommons.org/licenses/by/4.0/",
  attribution: "Epoch AI, Epoch Capabilities Index",
  method:
    "General capability composite; descending ECI scores, stable source identifiers.",
  window: "cumulative_source_snapshot",
  unit: "eci_points",
  data_sha256: "a".repeat(64),
  fetched_at: "2026-11-06T14:00:00Z",
  stale: false,
  warnings: ["sample_counts_unavailable"],
  models: rows,
};

test("independent rankings response never invents missing uncertainty or grants local model identity", () => {
  const input = {
    ...structuredClone(snapshot),
    private_targets: ["fixture-canary"],
  };
  const parsed = readRankingsSnapshot(input);
  assert.equal(Object.hasOwn(parsed, "private_targets"), false);
  assert.equal(Object.hasOwn(parsed.models[1], "ci_low"), false);
  assert.equal(Object.hasOwn(parsed.models[1], "organization"), false);
  assert.equal(parsed.models[0].score, "169.07");
  input.models[0].name = "Changed outside snapshot";
  input.warnings.push("changed");
  assert.equal(parsed.models[0].name, "Leading reference");
  assert.deepEqual(parsed.warnings, ["sample_counts_unavailable"]);
  const filtered = filterRankings(parsed.models, "unpublished", "");
  assert.equal(filtered.length, 1);
  assert.equal(filtered[0].rank, 2);
  assert.deepEqual(
    filterRankings(parsed.models, "", "unknown").map((r) => r.rank),
    [2],
  );
});

test("independent rankings response rejects source confusion and plausible malformed rankings", () => {
  for (const changed of [
    { source: "local_usage" },
    { source_url: "https://epoch.ai.attacker.invalid/eci" },
    { data_url: "https://epoch.ai/data/benchmark_data.zip?token=private" },
    { license_url: "javascript:alert(1)" },
    { unit: "percent" },
    { stale: "false" },
    { data_sha256: "not-a-digest" },
    { models: [{ ...rows[0], rank: 2 }, rows[1]] },
    { models: [rows[1], rows[0]] },
    { models: [rows[0], { ...rows[1], rank: 3 }] },
    { models: [{ ...rows[0], source_date: "2026-02-31" }, rows[1]] },
    { models: [{ ...rows[0], ci_low: "170", ci_high: "169" }, rows[1]] },
    { models: [{ ...rows[0], ci_low: "1", ci_high: "2" }, rows[1]] },
    { models: [{ ...rows[0], ci_high: undefined }, rows[1]] },
    { models: [{ ...rows[0], score: 169.07 }, rows[1]] },
  ])
    assert.throws(
      () => readRankingsSnapshot({ ...snapshot, ...changed }),
      JSON.stringify(changed),
    );
});
