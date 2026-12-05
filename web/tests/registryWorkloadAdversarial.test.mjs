import { test } from "node:test";
import assert from "node:assert/strict";
import {
  defaultWorkload,
  workloadRequest,
  registryWorkloadURL,
  registryWorkloadRoute,
  readWorkloadComparison,
} from "../src/registryWorkload.ts";
import { workloadResponse, familyID } from "./registryWorkloadFixtures.mjs";

test("independent workload inputs preserve exact strings and source scope across share URLs", () => {
  const draft = {
    ...defaultWorkload(),
    allModels: false,
    ids: [familyID],
    input: "999999999999999999",
    output: "0",
    requests: "999999999999999999",
  };
  const request = workloadRequest(draft, 50, "a".repeat(64));
  assert.equal(request.input_tokens, "999999999999999999");
  assert.equal(request.requests_per_day, "999999999999999999");
  assert.equal(typeof request.input_tokens, "string");
  const url = new URL(
    registryWorkloadURL(draft, 50, "a".repeat(64)),
    "https://gateway.example",
  );
  const restored = registryWorkloadRoute(url.pathname, url.search);
  assert.equal(restored.valid, true);
  assert.deepEqual(
    workloadRequest(restored.draft, restored.offset, restored.basis),
    request,
  );
  for (const patch of [
    { input: "1e3" },
    { input: "01" },
    { input: "-0" },
    { input: "1000000000000000000" },
    { requests: "1.5" },
    { ids: [familyID, familyID] },
    { ids: ["PRIVATE_ALIAS_CANARY"] },
    { profile: "media", quantity: "1.1234567891" },
  ])
    assert.throws(() => workloadRequest({ ...draft, ...patch }));
});

test("independent workload response keeps partial and uncertain amounts outside competitive ranks", () => {
  const request = workloadRequest({
    ...defaultWorkload(),
    input: "3",
    output: "7",
    requests: "11",
  });
  const raw = workloadResponse(request);
  const view = readWorkloadComparison(raw, request);
  assert.equal(view.rows[0].quote.total_usd, "0.000000123456789123456789");
  assert.equal(view.rows[0].rank, 1);
  raw.rows[0].quote.total_usd = "999";
  assert.equal(view.rows[0].quote.total_usd, "0.000000123456789123456789");
  const partial = workloadResponse(request, { status: "partial" });
  partial.rows[0].quote.known_subtotal_usd = "0";
  partial.rows[0].quote.known_daily_subtotal_usd = "0";
  partial.rows[0].quote.known_thirty_day_subtotal_usd = "0";
  const p = readWorkloadComparison(partial, request);
  assert.equal(p.rows[0].quote.total_usd, undefined);
  assert.equal(p.rows[0].rank, undefined);
  assert.equal(p.rows[0].quote.known_subtotal_usd, "0");
  partial.rows[0].rank = 1;
  assert.throws(() => readWorkloadComparison(partial, request));
  const uncertain = workloadResponse(request, { compatibility: "unknown" });
  assert.equal(
    readWorkloadComparison(uncertain, request).rows[0].rank,
    undefined,
  );
  uncertain.rows[0].rank = 1;
  assert.throws(() => readWorkloadComparison(uncertain, request));
  for (const change of [
    (r) => (r.rows[0].quote.provider_id = "other"),
    (r) => (r.rows[0].quote.source = "configured"),
    (r) => (r.rows[0].quote.fetched_at = "2026-01-01T00:00:00Z"),
    (r) => (r.rows[0].quote.stale = false),
    (r) => (r.rows[0].quote.source_url = "https://private.example/prices"),
    (r) => (r.rows[0].rank = 2),
    (r) => (r.coverage.excluded_offers = 0),
  ]) {
    const invalid = workloadResponse(request);
    change(invalid);
    assert.throws(() => readWorkloadComparison(invalid, request));
  }
  const reviewed = { ...request, expected_basis_id: "f".repeat(64) };
  assert.throws(() =>
    readWorkloadComparison(workloadResponse(request), reviewed),
  );
});
