import { test } from "node:test";
import assert from "node:assert/strict";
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

test("independent comparison selection remains ordered, bounded and immutable through share URLs", () => {
  const ids = [otherID, familyID],
    url = new URL(registryCompareURL(ids, true), "https://gateway.example");
  assert.deepEqual(registryCompareRoute(url.pathname, url.search), {
    valid: true,
    ids,
    includeECI: true,
  });
  assert.deepEqual(moveComparisonID(ids, 1, -1), [familyID, otherID]);
  assert.deepEqual(ids, [otherID, familyID]);
  for (const search of [
    "?models=" + familyID + "," + familyID,
    "?models=Exact",
    "?models=" + familyID + "&models=" + otherID,
    "?models=" + familyID + "&include_general_eci=1",
    "?models=" +
      Array.from({ length: 7 }, (_, i) => "m_" + String(i).repeat(64)).join(
        ",",
      ),
  ])
    assert.deepEqual(registryCompareRoute("/registry/compare", search), {
      valid: false,
    });
  const swapped = compareResponse([familyID, otherID], true);
  assert.throws(() =>
    readRegistryComparison(swapped, { ids, includeECI: true }),
  );
});

test("independent comparison preserves original global ECI precision and per-offer false versus unknown", () => {
  const raw = compareResponse([familyID, otherID], true),
    out = readRegistryComparison(raw, {
      ids: [familyID, otherID],
      includeECI: true,
    });
  assert.equal(
    out.models[0].general_eci.result.score,
    "131.770000000000000001",
  );
  assert.equal(out.models[0].general_eci.result.rank, 151);
  assert.equal(out.models[1].general_eci.status, "not_applicable");
  const model = compareModel();
  assert.deepEqual(featureCoverage(model, "supports_function_calling"), {
    yes: 1,
    no: 1,
    unknown: 0,
  });
  assert.deepEqual(featureCoverage(model, "supports_response_schema"), {
    yes: 0,
    no: 0,
    unknown: 2,
  });
  assert.equal(modalityProfiles(model, "input_modalities").length, 2);
  for (const change of [
    (row) => (row.general_eci.result.model = model.model_id.toUpperCase()),
    (row) => (row.general_eci.result.ci_low = "132"),
    (row) => (row.general_eci.result.ci_high = "131"),
    (row) => row.model.matching_offer_ids.pop(),
  ]) {
    const bad = compareResponse([familyID, otherID], true);
    change(bad.models[0]);
    assert.throws(() =>
      readRegistryComparison(bad, {
        ids: [familyID, otherID],
        includeECI: true,
      }),
    );
  }
  const implicit = compareResponse([familyID], true);
  implicit.general_eci_requested = false;
  assert.throws(() =>
    readRegistryComparison(implicit, { ids: [familyID], includeECI: false }),
  );
  const privateInput = compareResponse([familyID], true);
  privateInput.private_key = "PRIVATE_CANARY";
  privateInput.models[0].general_eci.result.provider_secret = "PRIVATE_CANARY";
  assert.equal(
    JSON.stringify(
      readRegistryComparison(privateInput, {
        ids: [familyID],
        includeECI: true,
      }),
    ).includes("PRIVATE_CANARY"),
    false,
  );
});
