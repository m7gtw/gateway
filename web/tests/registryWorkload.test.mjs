import { test } from "node:test";
import assert from "node:assert/strict";
import {
  defaultWorkload,
  workloadRequest,
  workloadContext,
  registryWorkloadURL,
  registryWorkloadRoute,
  readWorkloadComparison,
} from "../src/registryWorkload.ts";
import { workloadResponse, familyID } from "./registryWorkloadFixtures.mjs";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor } from "../src/endpointReference.ts";
test("workload typed URLs preserve canonical exact quantities and reject ambiguous scope/profile", () => {
  const d = {
    ...defaultWorkload(),
    allModels: false,
    ids: [familyID],
    input: "999999999999999999",
    output: "0",
    requests: "100",
  };
  const url = new URL(
    registryWorkloadURL(d, 50, "a".repeat(64)),
    "http://localhost",
  );
  const r = registryWorkloadRoute(url.pathname, url.search);
  assert.equal(r.valid, true);
  assert.deepEqual(r.draft, d);
  assert.equal(r.offset, 50);
  assert.equal(r.basis, "a".repeat(64));
  assert.equal(workloadRequest(d).input_tokens, "999999999999999999");
  for (const q of [
    "all_models=true&input_tokens=1&requests_per_day=",
    "all_models=true&input_tokens=1&offset=",
    "all_models=true&input_tokens=01",
    "all_models=true&input_tokens=1e3",
    "all_models=true&quantity=1&unit=per_token",
    "all_models=true&quantity=1&unit=per_image&input_tokens=1",
    "all_models=true&input_tokens=1&unknown=x",
    `all_models=true&models=${familyID}&input_tokens=1`,
    `models=${familyID},${familyID}&input_tokens=1`,
    "all_models=false&input_tokens=1",
    "all_models=true&input_tokens=1&offset=10001",
    "all_models=true&input_tokens=1&input_tokens=2",
  ])
    assert.equal(
      registryWorkloadRoute("/registry/calculator", "?" + q).valid,
      false,
      q,
    );
  assert.equal(
    registryWorkloadRoute("/registry/calculator/no", "").valid,
    false,
  );
  assert.equal(registryWorkloadRoute("/registry/calculator", "").run, false);
});
test("rate basis context excludes quantities/day but retains exact selection/profile/unit", () => {
  const d = defaultWorkload();
  assert.equal(
    workloadContext(d),
    workloadContext({ ...d, input: "2", requests: "3" }),
  );
  assert.notEqual(
    workloadContext(d),
    workloadContext({ ...d, profile: "media" }),
  );
  assert.notEqual(
    workloadContext({ ...d, profile: "media" }),
    workloadContext({ ...d, profile: "media", unit: "per_video_second" }),
  );
});
test("quotes retain exact server amounts, per-offer origin and explicit partial/unknown state", () => {
  const b = workloadRequest(defaultWorkload());
  for (const status of ["available", "partial", "unknown"]) {
    const raw = workloadResponse(b, { status });
    raw.secret = "PRIVATE_CANARY";
    raw.rows[0].quote.secret = "PRIVATE_CANARY";
    const view = readWorkloadComparison(raw, b);
    assert.equal(JSON.stringify(view).includes("PRIVATE_CANARY"), false);
    assert.equal(
      view.rows[0].quote.total_usd,
      status === "available" ? "0.000000123456789123456789" : undefined,
    );
    assert.equal(
      view.rows[0].quote.known_subtotal_usd,
      status === "partial" ? "0.1" : undefined,
    );
  }
  const media = workloadRequest({
    ...defaultWorkload(),
    profile: "media",
    quantity: "1.00",
  });
  assert.equal(
    readWorkloadComparison(workloadResponse(media), media).workload.quantity,
    "1",
  );
  const unknown = readWorkloadComparison(
    workloadResponse(b, { compatibility: "unknown" }),
    b,
  );
  assert.equal(unknown.rows[0].rank, undefined);
  assert.ok(unknown.rows[0].quote.total_usd);
});
test("malformed financial/identity/selection/basis replies never become plausible cheapest results", () => {
  const b = workloadRequest(defaultWorkload());
  for (const mutate of [
    (r) => (r.rows[0].quote.provider_id = "other"),
    (r) => (r.rows[0].quote.fetched_at = "2026-01-01T00:00:00Z"),
    (r) => (r.rows[0].quote.stale = false),
    (r) => (r.rows[0].rank = 2),
    (r) => delete r.rows[0].rank,
    (r) => (r.rows[0].quote.model_id = "other"),
    (r) => (r.rows[0].quote.source = "configured"),
    (r) => (r.workload.input_tokens = "2"),
    (r) => (r.scope.models = [familyID]),
    (r) => (r.rows[0].quote.total_usd = 0),
    (r) => (r.rows[0].quote.status = "partial"),
    (r) => (r.rows[0].compatibility = "unknown"),
    (r) => (r.rows[0].compatibility = "incompatible"),
    (r) => r.rows.push(structuredClone(r.rows[0])),
    (r) => (r.coverage.source_offers = -1),
    (r) => (r.cost_comparison_enabled = false),
  ]) {
    const raw = workloadResponse(b);
    mutate(raw);
    assert.throws(() => readWorkloadComparison(raw, b));
  }
  assert.throws(() =>
    readWorkloadComparison(workloadResponse(b), {
      ...b,
      expected_basis_id: "c".repeat(64),
    }),
  );
  const selected = {
    ...b,
    all_models: undefined,
    models: ["m_" + "c".repeat(64)],
  };
  const raw = workloadResponse(selected);
  raw.rows[0].model_group_id = familyID;
  assert.throws(() => readWorkloadComparison(raw, selected));
});
test("public endpoint example is runnable read-only JSON without credentials or provider calls", () => {
  const endpoint = endpoints.find(
    (e) => e.path === "/v1/registry/cost-comparison",
  );
  assert.equal(endpoint.publicAuth, true);
  assert.equal(endpoint.feature, "model_registry_cost_comparison");
  const curl = exampleFor(endpoint, null, "http://localhost:8080");
  assert.match(curl, /all_models/);
  assert.match(curl, /input_tokens/);
  assert.doesNotMatch(
    curl,
    /Authorization|GATEWAY_API_KEY|admin\/|chat\/completions/,
  );
});

test("source coverage conserves profile plus excluded models and offers", () => {
  const body = workloadRequest(defaultWorkload());
  const valid = workloadResponse(body);
  assert.doesNotThrow(() => readWorkloadComparison(valid, body));
  for (const coverage of [
    { ...valid.coverage, excluded_offers: 0 },
    { ...valid.coverage, excluded_models: 0 },
    { ...valid.coverage, source_offers: 129 },
    { ...valid.coverage, profile_models: 101 },
    {
      source_models: 200,
      source_offers: 140,
      profile_models: 90,
      profile_offers: 130,
      excluded_models: 110,
      excluded_offers: 10,
    },
    {
      source_models: 100,
      source_offers: 140,
      profile_models: 90,
      profile_offers: 80,
      excluded_models: 10,
      excluded_offers: 60,
    },
    {
      source_models: 100,
      source_offers: 140,
      profile_models: 10,
      profile_offers: 135,
      excluded_models: 90,
      excluded_offers: 5,
    },
  ])
    assert.throws(
      () => readWorkloadComparison({ ...valid, coverage }, body),
      /coverage/,
    );
  // Some retained groups can lose offers, so zero excluded models with positive excluded offers is valid.
  assert.doesNotThrow(() =>
    readWorkloadComparison(
      {
        ...valid,
        coverage: {
          source_models: 100,
          source_offers: 140,
          profile_models: 100,
          profile_offers: 130,
          excluded_models: 0,
          excluded_offers: 10,
        },
      },
      body,
    ),
  );
});
