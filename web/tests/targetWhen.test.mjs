import test from "node:test";
import assert from "node:assert/strict";
import { trustedParameterCatalog } from "../src/parameterCatalog.ts";
import {
  targetWhenDefinition,
  targetWhenError,
  targetConditionAccess,
} from "../src/targetWhen.ts";
import { readProviderPoolDefinition } from "../src/providerCredentials.ts";
import { rateDefinition } from "../src/ratePolicyState.ts";
import { calendarDefinition } from "../src/QuotaCalendar.ts";
import { moneySubjectDefinition } from "../src/QuotaScopes.ts";
const d = () => targetWhenDefinition(trustedParameterCatalog(19));
test("V19 append preserves every accepted existing descriptor and exposes one finite when profile", () => {
  assert.equal(trustedParameterCatalog(18).parameters.length, 106);
  assert.equal(trustedParameterCatalog(19).parameters.length, 107);
  assert.equal(targetWhenDefinition(trustedParameterCatalog(18)), null);
  assert.deepEqual(d().fields, ["key_ids", "team_ids", "tags"]);
  assert.ok(readProviderPoolDefinition(trustedParameterCatalog(19)));
  assert.ok(rateDefinition(trustedParameterCatalog(19)));
  assert.ok(calendarDefinition(trustedParameterCatalog(19)));
  assert.ok(moneySubjectDefinition(trustedParameterCatalog(19)));
  const bad = trustedParameterCatalog(19);
  bad.parameters.at(-1).id_max_items++;
  assert.equal(targetWhenDefinition(bad), null);
});
test("when readers preserve literal dotted/slashed/unicode IDs and reject empty/unknown/ambiguous domains", () => {
  assert.equal(targetWhenError(undefined, null), "");
  assert.equal(
    targetWhenError(
      {
        key_ids: ["foo/bar", ".", "..", "Bootstrap.Key", "é"],
        team_ids: ["team_1"],
        tags: { tier: ["gold", "silver"] },
      },
      d(),
    ),
    "",
  );
  for (const v of [
    null,
    {},
    [],
    { key_ids: [] },
    { team_ids: null },
    { key_ids: ["a", "a"] },
    { key_ids: [" a"] },
    { key_ids: ["a\n"] },
    { key_ids: ["é".repeat(129)] },
    { key_ids: ["a"], unknown: true },
    { tags: {} },
    { tags: { tier: [] } },
    { tags: { tier: ["gold", "gold"] } },
    { tags: { tier: ["not admitted token"] } },
    { key_ids: ["\ud800"] },
  ])
    assert.ok(targetWhenError(v, d()));
  assert.ok(targetWhenError({ key_ids: ["a"] }, null));
});
test("canonical Go JSON byte bound includes HTML escapes and capability is closed", () => {
  const benign = {
    key_ids: Array.from({ length: 32 }, (_, i) => String(i) + "a".repeat(250)),
    team_ids: Array.from({ length: 32 }, (_, i) => String(i) + "b".repeat(250)),
  };
  assert.equal(targetWhenError(benign, d()), "");
  const html = {
    key_ids: Array.from({ length: 32 }, (_, i) => String(i) + "<".repeat(250)),
  };
  assert.ok(targetWhenError(html, d()));
  assert.equal(targetConditionAccess({ write: true }), true);
  for (const v of [
    null,
    { write: 1 },
    { write: true, extra: true },
    { write: false },
  ])
    assert.equal(targetConditionAccess(v), false);
});
