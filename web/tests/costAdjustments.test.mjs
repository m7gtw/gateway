import assert from "node:assert/strict";
import test from "node:test";
import {
  costRows,
  costPayload,
  readCostSnapshot,
} from "../src/costAdjustments.ts";
const plain = (x) => JSON.parse(JSON.stringify(x));
const snapshot = () => ({
  version: 0,
  source: "default",
  cost_adjustments: { discounts: {}, margins: {} },
  base: { discounts: {}, margins: {} },
  override_ignored: "",
  editable: true,
});
test("precise unchanged money values roundtrip without truncation or inherited provider entries", () => {
  for (const n of [0, 0.12345678901234567, 0.9999999999999999, 5e-324, 1e-20]) {
    const a = { discounts: { constructor: n }, margins: {} };
    const rows = costRows(a);
    assert.equal(rows[0].margin, "");
    assert.deepEqual(plain(costPayload(rows, ["constructor"])), a);
  }
  const a = {
    discounts: { global: 0.1, provider: 0 },
    margins: {
      global: { percent: 0.12345678901234567, fixed_usd: 0.000001 },
      provider: { percent: 0 },
    },
  };
  assert.deepEqual(plain(costPayload(costRows(a), ["provider"])), a);
});
test("invalid forms and malformed snapshots never silently become zero or disclose unknown data", () => {
  for (const discount of ["NaN", "Infinity", "100", "-1", "1e-9999"]) {
    assert.throws(() =>
      costPayload(
        [{ provider: "global", discount, margin: "", fixed: "" }],
        [],
      ),
    );
  }
  for (const mutate of [
    (x) => (x.version = Number.MAX_SAFE_INTEGER + 1),
    (x) => (x.source = "private"),
    (x) => (x.base.url = "https://private"),
    (x) => (x.cost_adjustments.discounts.global = NaN),
    (x) => (x.cost_adjustments.margins.global = { Percent: 1 }),
    (x) => (x.cost_adjustments.discounts.unknown = 0.1),
    (x) => (x.editable = null),
    (x) => (x.cost_adjustments.margins.global = null),
  ]) {
    const x = snapshot();
    mutate(x);
    assert.equal(readCostSnapshot(x, []), null);
  }
  assert.ok(readCostSnapshot(snapshot(), []));
  const x = snapshot();
  x.cost_adjustments.discounts.constructor = 0.1;
  assert.ok(readCostSnapshot(x, ["constructor"]));
});

test("legacy endpoint switches distinguish omitted defaults, explicit disabled and emergency recovery", async () => {
  const { endpoints } = await import("../src/endpointCatalog.ts");
  const { endpointState } = await import("../src/endpointReference.ts");
  const { fixtures } = await import("./browser/fixtures.mjs");
  for (const [method, path, flag] of [
    ["POST", "/api/v1/admin/panic", "emergency_stop"],
    ["POST", "/api/v1/admin/models/{id}/test", "model_test"],
    ["GET", "/api/v1/admin/provider-presets", "provider_presets"],
  ]) {
    const e = endpoints.find((e) => e.method === method && e.path === path);
    const c = structuredClone(fixtures.config);
    c.features[flag] = false;
    assert.equal(endpointState(e, c), "Disabled by flag");
    delete c.features[flag];
    assert.equal(endpointState(e, c), "Available");
  }
  const c = structuredClone(fixtures.config);
  c.features.emergency_stop = false;
  for (const method of ["GET", "DELETE"]) {
    const e = endpoints.find(
      (e) => e.method === method && e.path === "/api/v1/admin/panic",
    );
    assert.equal(endpointState(e, c), "Available");
  }
});
