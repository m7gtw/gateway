import { test } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import {
  defaultQuality,
  registryQualityRoute,
  registryQualityURL,
  readRegistryQuality,
} from "../src/registryQuality.ts";
import { readRankingRow, readRankingsSnapshot } from "../src/modelRankings.ts";
import { readRegistrySnapshot } from "../src/publicRegistry.ts";
import { qualityResponse } from "./registryQualityFixtures.mjs";
import { metadata } from "./registryFixtures.mjs";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor } from "../src/endpointReference.ts";
test("public general-quality URL preserves exact source organization and canonical pagination", () => {
  const q = { q: "original", organization: "Published Lab", offset: 50 },
    url = new URL(registryQualityURL(q), "http://localhost");
  assert.deepEqual(registryQualityRoute(url.pathname, url.search), {
    valid: true,
    query: q,
  });
  for (const s of [
    "organization=",
    "offset=01",
    "offset=10001",
    "q=%20padded",
    "organization=Published&organization=Other",
    "q=" + encodeURIComponent("é".repeat(129)),
    "private=true",
  ])
    assert.equal(
      registryQualityRoute("/registry/quality", "?" + s).valid,
      false,
      s,
    );
  assert.equal(
    registryQualityRoute("/registry/quality/private", "").valid,
    false,
  );
});
test("filtered ECI retains original global rank gaps, exact point/interval scale and owned source facts", () => {
  const q = { ...defaultQuality(), organization: "Published Lab" },
    raw = qualityResponse(q);
  raw.secret = "PRIVATE_CANARY";
  raw.rows[0].private_alias = "PRIVATE_CANARY";
  const data = readRegistryQuality(raw, q);
  assert.deepEqual(
    data.rows.slice(0, 3).map((r) => r.rank),
    [1, 3, 5],
  );
  assert.equal(data.rows[0].score, "200.123456789123456789");
  assert.equal(data.rows[0].ci_low, "199.123456789123456789");
  assert.equal(data.rows[1].ci_low, undefined);
  assert.equal(JSON.stringify(data).includes("PRIVATE_CANARY"), false);
  assert.equal(data.hub_enabled, false);
  assert.equal(data.docs_enabled, false);
});
test("row parser reuse preserves full-profile continuous order while public page keeps original positions", () => {
  const q = defaultQuality(),
    raw = qualityResponse(q),
    row = { ...raw.rows[0], rank: 55 };
  assert.equal(readRankingRow(row).rank, 55);
  assert.throws(() => readRankingsSnapshot({ ...raw.source, models: [row] }));
  const page = qualityResponse({ ...q, offset: 50 });
  assert.equal(
    readRegistryQuality(page, { ...q, offset: 50 }).rows[0].rank,
    51,
  );
});
test("source confusion, intervals, rank reorder, facets, identities and forged flag metadata fail closed", () => {
  const q = defaultQuality();
  for (const mutate of [
    (r) => (r.source.source_url = "https://evil.example/eci"),
    (r) => (r.source.unit = "percentage"),
    (r) => (r.rows[0].ci_low = "201"),
    (r) => (r.rows[0].source_date = "2026-02-31"),
    (r) => (r.rows[1].rank = 1),
    (r) => (r.rows[1].model = r.rows[0].model),
    (r) => (r.rows[0].organization = "Unknown Lab"),
    (r) => (r.facets.organizations = ["Published Lab", "Published Lab"]),
    (r) => (r.general_benchmarks_enabled = false),
    (r) => (r.hub_enabled = "true"),
    (r) => (r.docs_enabled = "true"),
    (r) => (r.rows[1].score = "999"),
  ]) {
    const raw = qualityResponse(q);
    mutate(raw);
    assert.throws(() => readRegistryQuality(raw, q));
  }
  const raw = qualityResponse(q);
  assert.throws(() =>
    readRegistryQuality(raw, { ...q, organization: "Other Lab" }),
  );
  for (const key of [
    "hub_enabled",
    "docs_enabled",
    "general_benchmarks_enabled",
  ])
    assert.throws(() => readRegistrySnapshot({ ...metadata, [key]: "true" }));
});
test("full public ECI operation is independently flagged and curl contains no private/session credentials", () => {
  const endpoint = endpoints.find((e) => e.path === "/v1/registry/quality");
  assert.equal(endpoint.feature, "model_registry_general_benchmarks");
  assert.equal(endpoint.publicAuth, true);
  const curl = exampleFor(endpoint, null, "http://localhost:8080");
  assert.match(curl, /registry\/quality/);
  assert.doesNotMatch(curl, /Authorization|Bearer|admin\/|GATEWAY_API_KEY/);
  execFileSync("bash", ["-n"], { input: curl });
});
