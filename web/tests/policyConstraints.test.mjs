import test from "node:test";
import assert from "node:assert/strict";
import { quotaConstraint, policyEnum } from "../src/policyConstraints.ts";
import {
  trustedParameterCatalog,
  matchingParameterCatalog,
} from "../src/parameterCatalog.ts";
import { createHash } from "node:crypto";

test("V10 preserves V9 literal bytes and fixed policy definitions", () => {
  const prior = trustedParameterCatalog(9),
    current = trustedParameterCatalog(10);
  assert.equal(current.version, 10);
  assert.equal(current.parameters.length, 96);
  assert.deepEqual(current.parameters.slice(0, 86), prior.parameters);
  // Fixed byte oracle uses Go producer's stable wire order; JS copies preserve it.
  assert.equal(
    createHash("sha256").update(JSON.stringify(prior)).digest("hex"),
    "ab7556160638dd971c2a6580371bf4909ec65d3a89ec18079d3e37d8b27a1fe8",
  );
  for (const [key, def, min, max] of [
    ["max_input_tokens", "2000000", "1", "100000000"],
    ["max_items", "1024", "1", "100000"],
    ["max_tools", "128", "1", "4096"],
    ["max_content_parts", "128", "1", "4096"],
    ["overrun_alert_tolerance_percent", "0", "0", "1000"],
    ["overrun_alert_dedupe_seconds", "0", "0", "86400"],
  ]) {
    const d = quotaConstraint(key);
    assert.equal(d.default, def);
    assert.equal(d.minimum, min);
    assert.equal(d.maximum, max);
    assert.equal(d.restart_required, false);
    assert.equal(d.yaml_requires_restart, true);
    assert.throws(() => d.sources.push("private"));
    assert.throws(() => (d.maximum = "999999999"));
  }
  for (const [key, def, values] of [
    ["models[].routing_strategy", "ordered", ["ordered", "cost", "least_busy"]],
    ["models[].auto_route.strategy", "semantic", ["semantic", "complexity"]],
    ["guardrails[].mode", null, ["mask", "block"]],
    ["guardrails[].provider.on_error", "block", ["block", "allow"]],
  ]) {
    const d = policyEnum(key);
    assert.equal(d.default, def);
    assert.deepEqual(d.values, values);
    assert.throws(() => d.values.push("private"));
  }
  assert.throws(() => quotaConstraint("unknown"));
  assert.throws(() => policyEnum("unknown"));
});
test("known legacy catalogs remain trusted; malformed new policies never change authority", () => {
  for (let v = 1; v <= 10; v++)
    assert.equal(matchingParameterCatalog(trustedParameterCatalog(v)), true);
  assert.equal(matchingParameterCatalog(undefined), true);
  for (const mutate of [
    (c) => (c.parameters[86].maximum = "999999999"),
    (c) => (c.parameters[90].default = null),
    (c) => (c.parameters[90].minimum = "1"),
    (c) => (c.parameters[94].default = "mask"),
    (c) => c.parameters[94].sources.push("default"),
    (c) => delete c.parameters[92].values[0],
    (c) => c.parameters[92].values.push("private"),
    (c) => delete c.parameters[86],
    (c) => (c.version = 12),
  ]) {
    const c = trustedParameterCatalog(10);
    mutate(c);
    assert.equal(matchingParameterCatalog(c), false);
  }
  assert.equal(policyEnum("guardrails[].mode").default, null);
});
