import { test } from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import {
  registryCompareRoute,
  registryCompareURL,
  moveComparisonID,
  readRegistryComparison,
  featureCoverage,
  modalityProfiles,
} from "../src/registryCompare.ts";
import {
  compareResponse,
  compareModel,
  familyID,
  otherID,
} from "./registryCompareFixtures.mjs";
import { endpoints } from "../src/endpointCatalog.ts";
import { exampleFor } from "../src/endpointReference.ts";
test("comparison URL preserves exact unique ordered selection and explicit opt-in", () => {
  const ids = [otherID, familyID],
    url = registryCompareURL(ids, true);
  assert.deepEqual(
    registryCompareRoute(
      "/registry/compare",
      new URL(url, "http://localhost").search,
    ),
    { valid: true, ids, includeECI: true },
  );
  assert.deepEqual(registryCompareRoute("/registry/compare", ""), {
    valid: true,
    ids: [],
    includeECI: false,
  });
  assert.deepEqual(moveComparisonID(ids, 0, 1), [familyID, otherID]);
  for (const q of [
    "models=",
    `models=${familyID},${familyID}`,
    "models=" +
      Array.from({ length: 7 }, (_, i) => "m_" + String(i).repeat(64)).join(
        ",",
      ),
    `models=${familyID}&models=${otherID}`,
    `models=${familyID}&include_general_eci=True`,
    `models=${familyID}&private=1`,
    "models=guessed-provider/model",
    "include_general_eci=true",
  ])
    assert.equal(
      registryCompareRoute("/registry/compare", "?" + q).valid,
      false,
      q,
    );
});
test("comparison owns source facts and exact ECI points with full-snapshot rank", () => {
  const raw = structuredClone(compareResponse([familyID, otherID], true));
  raw.private_key = "PRIVATE_CANARY";
  raw.models[0].general_eci.result.secret = "PRIVATE_CANARY";
  const view = readRegistryComparison(raw, {
    ids: [familyID, otherID],
    includeECI: true,
  });
  assert.equal(
    view.models[0].model.columns.input_price.value,
    "0.000000123456789123456789",
  );
  assert.equal(
    view.models[0].general_eci.result.score,
    "131.770000000000000001",
  );
  assert.equal(view.models[0].general_eci.result.rank, 151);
  assert.equal(view.models[1].general_eci.status, "not_applicable");
  assert.equal(JSON.stringify(view).includes("PRIVATE_CANARY"), false);
  raw.models[0].model.offers[0].features.supports_reasoning = true;
  assert.equal(
    view.models[0].model.offers[0].features.supports_reasoning,
    false,
  );
  assert.equal(view.general_eci_source.models, undefined);
});
test("selection/ECI identity, interval and applicability contradictions fail closed", () => {
  for (const mutate of [
    (s) => s.models.reverse(),
    (s) => (s.general_eci_requested = false),
    (s) => s.models[0].model.matching_offer_ids.pop(),
    (s) => (s.models[0].general_eci.result.model = "Orion Research"),
    (s) => (s.models[0].general_eci.result.model = "ORION-2026-11-01"),
    (s) => (s.models[0].general_eci.result.score = 131.77),
    (s) => (s.models[0].general_eci.result.ci_low = "140"),
    (s) => delete s.models[0].general_eci.result.ci_high,
    (s) => (s.models[0].general_eci.result.source_date = "2026-02-31"),
    (s) =>
      (s.models[1].general_eci = {
        status: "matched",
        result: s.models[0].general_eci.result,
      }),
    (s) => delete s.general_eci_source,
    (s) => (s.general_eci_source.unit = "percent"),
  ]) {
    const raw = structuredClone(compareResponse([familyID, otherID], true));
    mutate(raw);
    assert.throws(() =>
      readRegistryComparison(raw, {
        ids: [familyID, otherID],
        includeECI: true,
      }),
    );
  }
});
test("unmatched/unavailable/off states never acquire fabricated score", () => {
  const off = readRegistryComparison(compareResponse(), {
    ids: [familyID, otherID],
    includeECI: false,
  });
  assert.equal(off.general_eci_source, undefined);
  assert.equal(off.models[0].general_eci.status, "not_requested");
  const raw = structuredClone(compareResponse([familyID], true));
  raw.models[0].general_eci = { status: "unmatched" };
  assert.equal(
    readRegistryComparison(raw, { ids: [familyID], includeECI: true }).models[0]
      .general_eci.status,
    "unmatched",
  );
  delete raw.general_eci_source;
  raw.models[0].general_eci = { status: "unavailable" };
  assert.equal(
    readRegistryComparison(raw, { ids: [familyID], includeECI: true }).models[0]
      .general_eci.result,
    undefined,
  );
});
test("feature/modality facts preserve mixed false and unknown per original offer", () => {
  const model = compareModel();
  assert.deepEqual(featureCoverage(model, "supports_function_calling"), {
    yes: 1,
    no: 1,
    unknown: 0,
  });
  assert.deepEqual(featureCoverage(model, "supports_reasoning"), {
    yes: 0,
    no: 1,
    unknown: 1,
  });
  model.offers[0].input_modalities = ["text,image"];
  model.offers[1].input_modalities = ["text", "image"];
  assert.equal(modalityProfiles(model, "input_modalities").length, 2);
});
test("public compare example requires explicit IDs and ECI defaults off", () => {
  const endpoint = endpoints.find((e) => e.path === "/v1/registry/compare");
  assert.equal(endpoint.publicAuth, true);
  assert.equal(endpoint.feature, "model_registry_compare");
  const fromAsset = JSON.parse(JSON.stringify(endpoint));
  const example = exampleFor(fromAsset, null, "http://localhost:8080");
  assert.ok(example.startsWith("BASE_URL='http://localhost:8080'\n"));
  assert.match(example, /INCLUDE_GENERAL_ECI:-false/);
  assert.match(example, /--data-urlencode "models=\$REGISTRY_MODEL_IDS"/);
  assert.doesNotMatch(example, /admin|Bearer|PRIVATE/);
  execFileSync("bash", ["-n"], { input: example });
});

test("nontext-only ECI opt-in has no source metadata or inferred score", () => {
  const view = readRegistryComparison(compareResponse([otherID], true), {
    ids: [otherID],
    includeECI: true,
  });
  assert.equal(view.general_eci_source, undefined);
  assert.equal(view.models[0].general_eci.status, "not_applicable");
});
