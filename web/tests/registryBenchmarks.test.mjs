import { readRegistrySnapshot } from "../src/publicRegistry.ts";
import { metadata } from "./registryFixtures.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import {
  registryBenchmarksRoute,
  registryBenchmarksURL,
  readRegistryBenchmarks,
  benchmarkQuery,
} from "../src/registryBenchmarks.ts";
import { benchmarkResponse } from "./registryBenchmarksFixtures.mjs";
import { endpoints } from "../src/endpointCatalog.ts";
import { endpointState, exampleFor } from "../src/endpointReference.ts";
import { fixtures } from "./browser/fixtures.mjs";
test("benchmark URL owns explicit profile/cohort, exact model filter and canonical bounded query", () => {
  const query = {
    ...benchmarkQuery(),
    profile: "value",
    model_id: "vendor/model-exact",
    q: "Agent one",
    offset: 50,
  };
  const url = new URL(registryBenchmarksURL(query), "http://localhost");
  assert.deepEqual(registryBenchmarksRoute(url.pathname, url.search), {
    valid: true,
    query,
    chosen: true,
  });
  assert.equal(
    registryBenchmarksRoute("/registry/benchmarks", "").chosen,
    false,
  );
  for (const q of [
    "profile=coding",
    "cohort=terminal_bench_4",
    "profile=overall&cohort=terminal_bench_4",
    "profile=value&cohort=other",
    "profile=value&cohort=terminal_bench_4&offset=01",
    "profile=coding&cohort=terminal_bench_4&profile=value",
    "profile=coding&cohort=terminal_bench_4&model_id=",
    "profile=coding&cohort=terminal_bench_4&q=%20padded",
    "profile=coding&cohort=terminal_bench_4&q=" +
      encodeURIComponent("é".repeat(129)),
    "profile=coding&cohort=terminal_bench_4&private=1",
  ])
    assert.equal(
      registryBenchmarksRoute("/registry/benchmarks", "?" + q).valid,
      false,
      q,
    );
  assert.equal(
    registryBenchmarksRoute("/registry/benchmarks/private", "").valid,
    false,
  );
});
test("separate coding and value profiles preserve original same-run facts and unknown coverage", () => {
  for (const profile of ["coding", "value"]) {
    const q = { ...benchmarkQuery(), profile },
      raw = benchmarkResponse(q);
    raw.secret = "PRIVATE_CANARY";
    raw.rows[0].secret = "PRIVATE_CANARY";
    const data = readRegistryBenchmarks(raw, q);
    assert.equal(
      data.rows[0].coding?.decimal,
      profile === "coding" ? "50.000000" : undefined,
    );
    assert.equal(
      data.rows[0].value.status,
      profile === "coding" ? "unknown" : "available",
    );
    assert.equal(data.rows[0].cost_coverage, "unknown");
    assert.equal(data.rows[0].time_coverage, "unknown");
    assert.equal(JSON.stringify(data).includes("PRIVATE_CANARY"), false);
  }
  const q = { ...benchmarkQuery(), profile: "value" },
    unknown = readRegistryBenchmarks(
      benchmarkResponse(q, { unknown: true }),
      q,
    );
  assert.equal(unknown.rows[0].reported_total_cost_usd, "0");
  assert.equal(unknown.rows[0].value.decimal, undefined);
  const raw = benchmarkResponse(q);
  raw.rows[0].reported_total_cost_usd = "0.000000000000000001";
  raw.rows[0].value.denominator = "0.000000000000000001";
  raw.rows[0].value.decimal = "1000000000000000000000.000000";
  assert.equal(
    readRegistryBenchmarks(raw, q).rows[0].value.decimal,
    "1000000000000000000000.000000",
  );
});
test("corrupt source, cohort, run identity, exact fraction or profile escalation is refused", () => {
  for (const profile of ["coding", "value"]) {
    const q = { ...benchmarkQuery(), profile };
    for (const mutate of [
      (r) => (r.source.revision = "a".repeat(40)),
      (r) => (r.source.license = "MIT"),
      (r) => (r.cohorts[0].dataset_ref = "other"),
      (r) => (r.rows[0].source_url = "https://evil.example/secret"),
      (r) => (r.rows[0].source_date = "2026-02-31"),
      (r) => (r.rows[0].successes = 21),
      (r) => (r.rows[0].cost_coverage = "complete"),
      (r) => (r.rows[0].time_coverage = "complete"),
      (r) =>
        (r.rows[0].value = {
          status: "unknown",
          unit: "successful_trials_per_100_usd",
          decimal: "0",
        }),
      (r) =>
        profile === "coding"
          ? (r.rows[0].coding.numerator = "1")
          : (r.rows[0].value.denominator = "26"),
      (r) =>
        profile === "coding"
          ? (r.rows[0].value = {
              ...r.rows[0].value,
              status: "available",
              numerator: "1000",
              denominator: "25",
              decimal: "40.000000",
              rounding: "half_up_6_decimal_places",
            })
          : (r.rows[0].coding = {
              numerator: "1000",
              denominator: "20",
              decimal: "50.000000",
              rounding: "half_up_6_decimal_places",
            }),
      (r) => r.rows.push(structuredClone(r.rows[0])),
    ]) {
      const raw = benchmarkResponse(q);
      mutate(raw);
      assert.throws(() => readRegistryBenchmarks(raw, q));
    }
  }
  const q = { ...benchmarkQuery(), model_id: "vendor/other" },
    raw = benchmarkResponse(q);
  raw.rows[0].model_id = "vendor/orion-model";
  assert.throws(() => readRegistryBenchmarks(raw, q));
});
test("reasoning absence and distinct configurations retain source facts without inferred defaults", () => {
  const q = benchmarkQuery(),
    raw = benchmarkResponse(q);
  raw.rows[0].reasoning_label = "";
  const data = readRegistryBenchmarks(raw, q);
  assert.equal(data.rows[0].reasoning_label, "");
  assert.equal(data.rows[0].reasoning_effort, null);
  const second = structuredClone(raw.rows[0]);
  second.id = "r_" + "c".repeat(64);
  second.agent_version = "2";
  second.source_id = "second.json";
  second.source_url = second.source_url.replace(
    "original-run.json",
    "second.json",
  );
  raw.rows.push(second);
  raw.total = 2;
  assert.equal(readRegistryBenchmarks(raw, q).rows.length, 2);
});
test("single API catalog operation supports value-only flag and both-disabled inverse", () => {
  const e = endpoints.find((e) => e.path === "/v1/registry/benchmarks"),
    config = {
      ...fixtures.config,
      features: {
        ...fixtures.config.features,
        model_registry: true,
        model_registry_coding_benchmarks: false,
        model_registry_value_benchmarks: true,
      },
    };
  assert.equal(endpointState(e, config), "Available");
  let curl = exampleFor(e, config, "http://localhost:8080");
  assert.match(curl, /profile=value/);
  assert.match(curl, /cohort=terminal_bench_4/);
  assert.doesNotMatch(curl, /Authorization|admin\/|Bearer/);
  execFileSync("bash", ["-n"], { input: curl });
  config.features.model_registry_value_benchmarks = false;
  assert.equal(endpointState(e, config), "Disabled by flag");
  config.features.model_registry_coding_benchmarks = true;
  curl = exampleFor(e, config, "http://localhost:8080");
  assert.match(curl, /profile=coding/);
});

test("public availability is typed and each independent benchmark flag survives safe projection", () => {
  const raw = {
    ...metadata,
    coding_benchmarks_enabled: false,
    value_benchmarks_enabled: true,
  };
  const view = readRegistrySnapshot(raw);
  assert.equal(view.coding_benchmarks_enabled, false);
  assert.equal(view.value_benchmarks_enabled, true);
  for (const key of ["coding_benchmarks_enabled", "value_benchmarks_enabled"])
    assert.throws(() => readRegistrySnapshot({ ...raw, [key]: "true" }));
});
